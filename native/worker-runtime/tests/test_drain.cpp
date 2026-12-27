#include "ol/worker_runtime/http_client.hpp"
#include "ol/worker_runtime/http_server.hpp"

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>

#include <atomic>
#include <chrono>
#include <cstdlib>
#include <functional>
#include <iostream>
#include <string>
#include <thread>

namespace asio = boost::asio;
namespace http = boost::beast::http;

namespace {

using ol::worker_runtime::HttpClient;
using ol::worker_runtime::HttpRequest;
using ol::worker_runtime::HttpResponse;
using ol::worker_runtime::HttpServer;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

bool wait_until(const std::function<bool()>& condition,
                std::chrono::milliseconds timeout) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    while (std::chrono::steady_clock::now() < deadline) {
        if (condition()) {
            return true;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{2});
    }
    return condition();
}

void test_idle_connection_is_closed() {
    asio::io_context io;
    HttpServerOptions options;
    options.host = "127.0.0.1";
    options.port = 0;
    HttpServer server(io, options, [](const Request&) {
        Response response{http::status::ok, 11};
        response.body() = "ok";
        return response;
    });
    server.start();
    const auto port = server.port();
    std::thread io_thread([&] { io.run(); });

    asio::io_context client_io;
    asio::ip::tcp::socket idle(client_io);
    boost::system::error_code ec;
    idle.connect(asio::ip::tcp::endpoint(
                     asio::ip::make_address("127.0.0.1"), port),
                 ec);
    if (ec) {
        fail("could not open an idle connection");
    }
    std::this_thread::sleep_for(std::chrono::milliseconds{100});

    std::atomic<bool> drained{false};
    server.drain([&] { drained.store(true); });
    if (!wait_until([&] { return drained.load(); },
                    std::chrono::milliseconds{3000})) {
        fail("drain did not finish with an idle connection");
    }

    idle.non_blocking(true, ec);
    bool closed = false;
    for (int attempt = 0; attempt < 100; ++attempt) {
        char byte = 0;
        ec.clear();
        const std::size_t read = idle.read_some(asio::buffer(&byte, 1), ec);
        if (!ec && read == 0) {
            closed = true;
            break;
        }
        if (!ec) {
            fail("idle connection unexpectedly returned data");
        }
        if (ec == asio::error::would_block || ec == asio::error::try_again) {
            std::this_thread::sleep_for(std::chrono::milliseconds{10});
            continue;
        }
        closed = true;
        break;
    }
    if (!closed) {
        fail("idle keep-alive connection was not closed by drain");
    }

    server.stop();
    io.stop();
    io_thread.join();
}

} // namespace

int main() {
    asio::io_context io;
    HttpServerOptions options;
    options.host = "127.0.0.1";
    options.port = 0;

    std::atomic<bool> entered{false};
    std::atomic<bool> release{false};
    HttpServer server(io, options, [&](const Request&) {
        entered.store(true);
        while (!release.load()) {
            std::this_thread::sleep_for(std::chrono::milliseconds{1});
        }
        Response response{http::status::ok, 11};
        response.body() = "drained";
        return response;
    });
    server.start();
    const auto port = server.port();
    std::thread io_thread([&] { io.run(); });

    HttpRequest request;
    request.method = http::verb::get;
    request.url = "http://127.0.0.1:" + std::to_string(port) + "/slow";
    request.timeout = std::chrono::milliseconds{5000};
    HttpResponse response;
    std::thread client_thread(
        [&] { response = HttpClient::send(request); });

    if (!wait_until([&] { return entered.load(); },
                    std::chrono::milliseconds{3000})) {
        fail("request handler never started");
    }

    std::atomic<bool> drained{false};
    server.drain([&] { drained.store(true); });
    std::this_thread::sleep_for(std::chrono::milliseconds{50});
    if (drained.load()) {
        fail("drain completed while a request was still in flight");
    }

    release.store(true);
    client_thread.join();
    if (!response.ok || response.status != 200 || response.body != "drained") {
        fail("in-flight request did not finish during drain");
    }
    if (!wait_until([&] { return drained.load(); },
                    std::chrono::milliseconds{3000})) {
        fail("drain callback did not run after the request completed");
    }

    std::this_thread::sleep_for(std::chrono::milliseconds{50});
    HttpRequest rejected;
    rejected.method = http::verb::get;
    rejected.url = "http://127.0.0.1:" + std::to_string(port) + "/slow";
    rejected.timeout = std::chrono::milliseconds{300};
    const HttpResponse after_drain = HttpClient::send(rejected);
    if (after_drain.ok || after_drain.status != 0) {
        fail("server accepted a new connection after drain");
    }

    server.stop();
    io.stop();
    io_thread.join();

    test_idle_connection_is_closed();
    std::cout << "PASS: http graceful drain\n";
    return 0;
}
