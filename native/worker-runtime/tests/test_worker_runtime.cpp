#include "ol/worker_runtime/worker_runtime.hpp"

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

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
using ol::worker_runtime::ApiAuthOrder;
using ol::worker_runtime::UnauthorizedFormat;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::Router;
using ol::worker_runtime::WorkerAdapter;
using ol::worker_runtime::WorkerRuntime;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

class FakeAdapter final : public WorkerAdapter {
public:
    std::string name() const override {
        return "fake-worker";
    }

    void register_routes(Router& router, const ApiAuth& auth) override {
        router.get("/health", [](const Request&) {
            Response response{http::status::ok, 11};
            response.set(http::field::content_type, "application/json");
            response.body() = R"({"status":"ok"})";
            return response;
        });
        router.get("/protected", auth.wrap([](const Request&) {
            Response response{http::status::ok, 11};
            response.body() = "protected-ok";
            return response;
        }));
    }

    void start() override {
        ++start_calls;
    }

    void stop() noexcept override {
        ++stop_calls;
    }

    int start_calls = 0;
    int stop_calls = 0;
};

Response client_request(std::uint16_t port,
                        const std::string& target,
                        const http::fields* headers = nullptr,
                        http::verb method = http::verb::get) {
    asio::io_context io;
    tcp::resolver resolver(io);
    tcp::socket socket(io);
    auto endpoints = resolver.resolve("127.0.0.1", std::to_string(port));
    asio::connect(socket, endpoints);

    http::request<http::string_body> request{method, target, 11};
    request.set(http::field::host, "127.0.0.1");
    if (headers != nullptr) {
        for (const auto& field : *headers) {
            request.insert(field.name_string(), field.value());
        }
    }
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
    asio::io_context io;
    HttpServerOptions options;
    options.host = "127.0.0.1";
    options.port = 0;

    auto adapter = std::make_unique<FakeAdapter>();
    FakeAdapter* adapter_ptr = adapter.get();
    WorkerRuntime runtime(
        io,
        options,
        ApiAuth{"secret-token", ApiAuthOrder::x_api_token_first, true,
                UnauthorizedFormat::genapi},
        std::move(adapter));
    runtime.start();

    if (adapter_ptr->start_calls != 1) {
        fail("adapter start was not called exactly once");
    }

    std::thread io_thread([&io] { io.run(); });

    const Response health = client_request(runtime.port(), "/health");
    if (health.result() != http::status::ok || health.body() != R"({"status":"ok"})") {
        fail("runtime health route failed");
    }

    const Response denied = client_request(runtime.port(), "/protected");
    if (denied.result() != http::status::unauthorized ||
        denied.body().find("\"code\":\"unauthorized\"") == std::string::npos) {
        fail("runtime protected route accepted an unauthenticated request");
    }

    const Response unknown_without_token =
        client_request(runtime.port(), "/unknown");
    if (unknown_without_token.result() != http::status::unauthorized) {
        fail("before-routing auth must reject an unknown path without a token");
    }

    const Response health_wrong_method =
        client_request(runtime.port(), "/health", nullptr, http::verb::post);
    if (health_wrong_method.result() != http::status::method_not_allowed) {
        fail("before-routing auth must exempt /health from auth");
    }

    http::fields headers;
    headers.set(http::field::authorization, "Bearer secret-token");
    const Response allowed = client_request(runtime.port(), "/protected", &headers);
    if (allowed.result() != http::status::ok || allowed.body() != "protected-ok") {
        fail("runtime protected route rejected a valid token");
    }

    const Response unknown_with_token =
        client_request(runtime.port(), "/unknown", &headers);
    if (unknown_with_token.result() != http::status::not_found) {
        fail("unknown path with a valid token must reach the router 404");
    }

    runtime.stop();
    if (adapter_ptr->stop_calls != 1) {
        fail("adapter stop was not called exactly once");
    }
    io.stop();
    io_thread.join();

    std::cout << "PASS: worker runtime composition/auth\n";
    return 0;
}
