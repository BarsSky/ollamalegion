#include "ol/worker_runtime/http_server.hpp"

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

#include <cstdlib>
#include <iostream>
#include <stdexcept>
#include <string>
#include <thread>
#include <vector>

namespace asio = boost::asio;
namespace beast = boost::beast;
namespace http = beast::http;
using tcp = asio::ip::tcp;

namespace {

using ol::worker_runtime::Handler;
using ol::worker_runtime::HttpServer;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

Response handler(const Request& request) {
    if (request.target() == "/throw") {
        throw std::runtime_error("intentional handler failure");
    }
    if (request.target() == "/fixed") {
        Response response{http::status::ok, 11};
        response.set(http::field::content_type, "text/plain");
        response.body() = "fixed-body";
        return response;
    }
    if (request.target() == "/explicit-head") {
        Response response{http::status::ok, 11};
        response.set(http::field::content_type, "application/octet-stream");
        response.content_length(12345);
        return response;
    }
    if (request.method() == http::verb::get && request.target() == "/health") {
        Response response{http::status::ok, 11};
        response.set(http::field::content_type, "application/json");
        response.body() = R"({"status":"ok"})";
        return response;
    }
    if (request.method() == http::verb::post && request.target() == "/echo") {
        Response response{http::status::ok, 11};
        response.set(http::field::content_type, "text/plain");
        response.body() = request.body();
        return response;
    }
    Response response{http::status::not_found, 11};
    response.set(http::field::content_type, "text/plain");
    response.body() = "not found";
    return response;
}

Response client_request(std::uint16_t port,
                        http::verb method,
                        const std::string& target,
                        const std::string& body = {}) {
    asio::io_context io;
    tcp::resolver resolver(io);
    tcp::socket socket(io);
    auto endpoints = resolver.resolve("127.0.0.1", std::to_string(port));
    asio::connect(socket, endpoints);

    http::request<http::string_body> request{method, target, 11};
    request.set(http::field::host, "127.0.0.1");
    if (!body.empty()) {
        request.set(http::field::content_type, "text/plain");
        request.body() = body;
        request.prepare_payload();
    }
    request.keep_alive(false);

    http::write(socket, request);
    beast::flat_buffer buffer;
    http::response_parser<http::string_body> parser;
    if (method == http::verb::head) {
        http::read_header(socket, buffer, parser);
    } else {
        http::read(socket, buffer, parser);
    }
    http::response<http::string_body> response = parser.release();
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
    options.max_body_bytes = 16;
    HttpServer server(io, options, handler);
    server.start();

    const std::uint16_t port = server.port();
    if (port == 0) {
        fail("server did not bind an ephemeral port");
    }

    std::thread io_thread([&io] { io.run(); });

    const Response health = client_request(port, http::verb::get, "/health");
    if (health.result() != http::status::ok) {
        fail("GET /health returned non-200");
    }
    if (health.body() != R"({"status":"ok"})") {
        fail("GET /health body is wrong: " + health.body());
    }

    const Response missing = client_request(port, http::verb::get, "/missing");
    if (missing.result() != http::status::not_found) {
        fail("GET /missing did not return 404");
    }
    const Response thrown = client_request(port, http::verb::get, "/throw");
    if (thrown.result() != http::status::internal_server_error) {
        fail("throwing handler did not return 500");
    }
    const Response after_throw = client_request(port, http::verb::get, "/health");
    if (after_throw.result() != http::status::ok) {
        fail("server did not survive a throwing handler");
    }

    const Response head = client_request(port, http::verb::head, "/fixed");
    if (head.result() != http::status::ok || !head.body().empty()) {
        fail("HEAD did not suppress the response body");
    }
    if (head[http::field::content_length] != "10") {
        fail("HEAD lost the GET content length");
    }
    const Response explicit_head =
        client_request(port, http::verb::head, "/explicit-head");
    if (explicit_head.result() != http::status::ok ||
        !explicit_head.body().empty() ||
        explicit_head[http::field::content_length] != "12345") {
        fail("HEAD did not preserve an explicit Content-Length");
    }

    const Response echo = client_request(port, http::verb::post, "/echo", "hello");
    if (echo.result() != http::status::ok || echo.body() != "hello") {
        fail("POST /echo did not echo the body");
    }

    const Response too_large =
        client_request(port, http::verb::post, "/echo", std::string(64, 'x'));
    if (too_large.result() != http::status::payload_too_large) {
        fail("oversized body did not return 413");
    }

    std::vector<std::thread> clients;
    std::vector<int> results(8, 1);
    for (std::size_t i = 0; i < results.size(); ++i) {
        clients.emplace_back([port, i, &results] {
            const Response response = client_request(port, http::verb::get, "/health");
            results[i] = response.result() == http::status::ok ? 0 : 1;
        });
    }
    for (auto& client : clients) {
        client.join();
    }
    for (int result : results) {
        if (result != 0) {
            fail("concurrent GET /health failed");
        }
    }

    server.stop();
    io.stop();
    io_thread.join();

    std::cout << "PASS: http server health/404/echo/body-limit/concurrency\n";
    return 0;
}
