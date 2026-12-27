#include "ol/worker_runtime/worker_runtime.hpp"

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

#include <chrono>
#include <cstdint>
#include <cstdlib>
#include <iostream>
#include <memory>
#include <string>
#include <thread>

namespace asio = boost::asio;
namespace beast = boost::beast;
namespace http = beast::http;
using tcp = asio::ip::tcp;

namespace {

using ol::worker_runtime::ApiAuth;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::Router;
using ol::worker_runtime::StreamResponse;
using ol::worker_runtime::StreamWriter;
using ol::worker_runtime::WorkerAdapter;
using ol::worker_runtime::WorkerRuntime;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

class StreamAdapter final : public WorkerAdapter {
public:
    std::string name() const override {
        return "stream-test";
    }

    void register_routes(Router& router, const ApiAuth&) override {
        router.stream_get("/stream", [](const Request&) {
            StreamResponse stream;
            stream.content_type = "text/event-stream";
            stream.headers.emplace_back("X-Stream", "sync");
            stream.start = [](StreamWriter writer) {
                writer.write("data: one\n\n");
                writer.write("data: two\n\n");
                writer.finish();
            };
            return stream;
        });

        router.stream_get("/async-stream", [](const Request&) {
            StreamResponse stream;
            stream.content_type = "application/x-ndjson";
            stream.start = [](StreamWriter writer) {
                std::thread(
                    [writer = std::move(writer)]() mutable {
                        std::this_thread::sleep_for(std::chrono::milliseconds(20));
                        writer.write("first\n");
                        writer.write("second\n");
                        writer.finish();
                    })
                    .detach();
            };
            return stream;
        });
    }
};

Response client_request(std::uint16_t port, const std::string& target) {
    asio::io_context io;
    tcp::resolver resolver(io);
    tcp::socket socket(io);
    auto endpoints = resolver.resolve("127.0.0.1", std::to_string(port));
    asio::connect(socket, endpoints);

    http::request<http::string_body> request{http::verb::get, target, 11};
    request.set(http::field::host, "127.0.0.1");
    request.keep_alive(false);
    http::write(socket, request);

    beast::flat_buffer buffer;
    http::response<http::string_body> response;
    http::read(socket, buffer, response);
    boost::system::error_code ignored;
    socket.shutdown(tcp::socket::shutdown_both, ignored);
    return response;
}

} // namespace

int main() {
    {
        bool closed = false;
        StreamWriter probe(
            [](std::string) {}, [] {}, [&closed] { return closed; });
        if (probe.closed()) fail("fresh StreamWriter must be open");
        closed = true;
        if (!probe.closed()) fail("closed StreamWriter must report closed");
    }

    asio::io_context io;
    HttpServerOptions options;
    options.host = "127.0.0.1";
    options.port = 0;
    auto adapter = std::make_unique<StreamAdapter>();
    WorkerRuntime runtime(io, options, ApiAuth{}, std::move(adapter));
    runtime.start();

    std::thread io_thread([&io] { io.run(); });

    const Response sync = client_request(runtime.port(), "/stream");
    if (sync.result() != http::status::ok) {
        fail("sync stream status is not 200");
    }
    if (std::string(sync[http::field::content_type]) != "text/event-stream") {
        fail("sync stream content-type is wrong");
    }
    if (std::string(sync["X-Stream"]) != "sync") {
        fail("sync stream custom header is wrong");
    }
    if (sync.body() != "data: one\n\ndata: two\n\n") {
        fail("sync stream body is wrong");
    }

    const Response async = client_request(runtime.port(), "/async-stream");
    if (async.result() != http::status::ok) {
        fail("async stream status is not 200");
    }
    if (std::string(async[http::field::content_type]) != "application/x-ndjson") {
        fail("async stream content-type is wrong");
    }
    if (async.body() != "first\nsecond\n") {
        fail("async stream body is wrong");
    }

    runtime.stop();
    io.stop();
    io_thread.join();

    std::cout << "PASS: streaming chunked response\n";
    return 0;
}
