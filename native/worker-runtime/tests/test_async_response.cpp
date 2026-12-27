#include "ol/worker_runtime/api_auth.hpp"
#include "ol/worker_runtime/http_client.hpp"
#include "ol/worker_runtime/http_server.hpp"

#include <boost/asio/io_context.hpp>

#include <atomic>
#include <chrono>
#include <cstdlib>
#include <functional>
#include <iostream>
#include <memory>
#include <string>
#include <thread>

namespace asio = boost::asio;
namespace http = boost::beast::http;

namespace {

using ol::worker_runtime::ApiAuth;
using ol::worker_runtime::AsyncHandler;
using ol::worker_runtime::AsyncResponse;
using ol::worker_runtime::DispatcherTag;
using ol::worker_runtime::DispatchResult;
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

} // namespace

void test_async_auth_wrapper() {
    ApiAuth auth("async-secret");
    const AsyncHandler inner = [](const Request&) {
        return AsyncResponse{[](ol::worker_runtime::ResponseCompletion done) {
            Response response{http::status::ok, 11};
            response.body() = "allowed";
            done(std::move(response));
        }};
    };
    const AsyncHandler wrapped = auth.wrap_async(inner);

    Request denied_request{http::verb::get, "/async", 11};
    Response denied;
    bool denied_called = false;
    wrapped(denied_request).start([&](Response response) {
        denied = std::move(response);
        denied_called = true;
    });
    if (!denied_called || denied.result() != http::status::unauthorized ||
        denied.body() != R"({"error":"unauthorized"})") {
        fail("async auth wrapper did not produce a 401 response");
    }

    Request allowed_request{http::verb::get, "/async", 11};
    allowed_request.set(http::field::authorization, "Bearer async-secret");
    Response allowed;
    bool allowed_called = false;
    wrapped(allowed_request).start([&](Response response) {
        allowed = std::move(response);
        allowed_called = true;
    });
    if (!allowed_called || allowed.result() != http::status::ok ||
        allowed.body() != "allowed") {
        fail("async auth wrapper blocked a valid token");
    }
}

int main() {
    test_async_auth_wrapper();

    asio::io_context io;
    HttpServerOptions options;
    options.host = "127.0.0.1";
    options.port = 0;

    std::atomic<bool> async_started{false};
    std::atomic<bool> release_async{false};
    std::shared_ptr<std::thread> async_worker;

    HttpServer server(
        io, options,
        [&](const Request& request) -> DispatchResult {
            if (request.target() == "/async") {
                return AsyncResponse{[&](std::function<void(Response)> done) {
                    async_worker = std::make_shared<std::thread>(
                        [&release_async, done = std::move(done)]() mutable {
                            while (!release_async.load()) {
                                std::this_thread::sleep_for(
                                    std::chrono::milliseconds{1});
                            }
                            Response response{http::status::ok, 11};
                            response.body() = "async-body";
                            done(std::move(response));
                        });
                    async_started.store(true);
                }};
            }
            if (request.target() == "/sync") {
                Response response{http::status::ok, 11};
                response.body() = "sync-body";
                return response;
            }
            Response missing{http::status::not_found, 11};
            missing.body() = "missing";
            return missing;
        },
        DispatcherTag{});
    server.start();
    const auto port = server.port();
    std::thread io_thread([&] { io.run(); });

    HttpResponse async_response;
    std::thread async_client([&] {
        HttpRequest request;
        request.method = http::verb::get;
        request.url = "http://127.0.0.1:" + std::to_string(port) + "/async";
        request.timeout = std::chrono::milliseconds{5000};
        async_response = HttpClient::send(request);
    });

    if (!wait_until([&] { return async_started.load(); },
                    std::chrono::milliseconds{3000})) {
        fail("async handler never started");
    }

    HttpRequest sync_request;
    sync_request.method = http::verb::get;
    sync_request.url = "http://127.0.0.1:" + std::to_string(port) + "/sync";
    sync_request.timeout = std::chrono::milliseconds{1000};
    const HttpResponse sync_response = HttpClient::send(sync_request);
    if (!sync_response.ok || sync_response.status != 200 ||
        sync_response.body != "sync-body") {
        fail("synchronous request was blocked by an async request: " +
             sync_response.error);
    }

    release_async.store(true);
    async_client.join();
    if (async_worker && async_worker->joinable()) {
        async_worker->join();
    }
    if (!async_response.ok || async_response.status != 200 ||
        async_response.body != "async-body") {
        fail("async response was not delivered: " + async_response.error);
    }

    server.stop();
    io.stop();
    io_thread.join();
    std::cout << "PASS: async response\n";
    return 0;
}
