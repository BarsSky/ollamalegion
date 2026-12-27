#include "ol/worker_runtime/http_client.hpp"
#include "ol/worker_runtime/http_server.hpp"

#include <boost/asio/io_context.hpp>
#include <boost/beast/http.hpp>

#include <chrono>
#include <cstdlib>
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

Response handler(const Request& request) {
    if (request.target() == "/head") {
        Response response{http::status::ok, 11};
        response.set(http::field::content_type, "text/plain");
        response.body() = "head-body";
        return response;
    }
    if (request.method() == http::verb::get && request.target() == "/hello") {
        Response response{http::status::ok, 11};
        response.set("X-Test", "hello-header");
        response.body() = "hello";
        return response;
    }
    if (request.method() == http::verb::get && request.target().rfind("/query", 0) == 0) {
        Response response{http::status::ok, 11};
        response.body() = std::string{request.target().data(), request.target().size()};
        return response;
    }
    if (request.method() == http::verb::post && request.target() == "/echo") {
        Response response{http::status::created, 11};
        response.body() = std::string{request["X-Custom"].data(), request["X-Custom"].size()};
        response.body() += ":";
        response.body() += request.body();
        return response;
    }
    if (request.method() == http::verb::get && request.target() == "/slow") {
        std::this_thread::sleep_for(std::chrono::milliseconds(150));
        Response response{http::status::ok, 11};
        response.body() = "slow";
        return response;
    }
    Response response{http::status::not_found, 11};
    response.body() = "not found";
    return response;
}

const std::string* find_header(const HttpResponse& response, const std::string& name) {
    for (const auto& header : response.headers) {
        if (header.first == name) {
            return &header.second;
        }
    }
    return nullptr;
}

} // namespace

int main() {
    asio::io_context io;
    HttpServerOptions options;
    options.host = "127.0.0.1";
    options.port = 0;
    HttpServer server(io, options, handler);
    server.start();
    const std::string base = "http://127.0.0.1:" + std::to_string(server.port());
    std::thread io_thread([&io] { io.run(); });

    HttpRequest get;
    get.url = base + "/hello";
    const HttpResponse hello = HttpClient::send(get);
    if (!hello.ok || hello.status != 200 || hello.body != "hello") {
        fail("GET /hello failed: " + hello.error);
    }
    const std::string* test_header = find_header(hello, "X-Test");
    if (test_header == nullptr || *test_header != "hello-header") {
        fail("response header was not returned");
    }

    HttpRequest query;
    query.url = base + "/query?wait=1";
    const HttpResponse query_response = HttpClient::send(query);
    if (!query_response.ok || query_response.body != "/query?wait=1") {
        fail("query string was not preserved");
    }

    HttpRequest post;
    post.method = http::verb::post;
    post.url = base + "/echo";
    post.headers.emplace_back("X-Custom", "custom-value");
    post.body = "payload";
    const HttpResponse echo = HttpClient::send(post);
    if (!echo.ok || echo.status != 201 || echo.body != "custom-value:payload") {
        fail("POST /echo failed: " + echo.error);
    }

    HttpRequest missing;
    missing.url = base + "/missing";
    const HttpResponse not_found = HttpClient::send(missing);
    if (!not_found.ok || not_found.status != 404) {
        fail("404 was not surfaced as a parsed HTTP response");
    }

    HttpRequest unsupported;
    unsupported.url = "https://127.0.0.1:1/";
    if (HttpClient::send(unsupported).ok) {
        fail("https URL unexpectedly succeeded");
    }

    HttpRequest invalid;
    invalid.url = "not-a-url";
    if (HttpClient::send(invalid).error.empty()) {
        fail("invalid URL did not report an error");
    }

    HttpRequest head;
    head.method = http::verb::head;
    head.url = base + "/head";
    const HttpResponse head_response = HttpClient::send(head);
    if (!head_response.ok || head_response.status != 200 ||
        !head_response.body.empty()) {
        fail("HEAD response was not parsed without a body");
    }
    const std::string* head_length = find_header(head_response, "Content-Length");
    if (head_length == nullptr || *head_length != "9") {
        fail("HEAD response lost its content length");
    }

    HttpRequest slow;
    slow.url = base + "/slow";
    slow.timeout = std::chrono::milliseconds(20);
    const HttpResponse timed_out = HttpClient::send(slow);
    if (timed_out.ok || timed_out.error.find("timed out") == std::string::npos) {
        fail("slow response did not hit the configured timeout: " + timed_out.error);
    }

    server.stop();
    io.stop();
    io_thread.join();

    std::cout << "PASS: HTTP client request/response/timeout/error\n";
    return 0;
}
