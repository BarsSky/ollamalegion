#include "ol/worker_runtime/http_server.hpp"
#include "ol/worker_runtime/registration.hpp"

#include <boost/asio/io_context.hpp>
#include <boost/beast/http.hpp>

#include <cstdlib>
#include <iostream>
#include <string>
#include <thread>

namespace asio = boost::asio;
namespace http = boost::beast::http;

namespace {

using ol::worker_runtime::BackendRegistration;
using ol::worker_runtime::HttpServer;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::RegistrationEndpoint;
using ol::worker_runtime::RegistrationResult;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

Response mock_balancer(const Request& request) {
    if (request.method() != http::verb::post || request.target() != "/api/v1/backends") {
        Response response{http::status::not_found, 11};
        return response;
    }
    if (request[http::field::authorization] != "" ||
        request["X-API-Token"] != "secret-token") {
        Response response{http::status::unauthorized, 11};
        response.body() = "unauthorized";
        return response;
    }

    const auto body = nlohmann::json::parse(request.body(), nullptr, false);
    if (body.is_discarded()) {
        Response response{http::status::bad_request, 11};
        return response;
    }

    const std::string id = body.value("id", "");
    http::status status = http::status::created;
    if (id == "conflict") {
        status = http::status::conflict;
    } else if (id == "bad") {
        status = http::status::bad_request;
    } else if (id == "server") {
        status = http::status::internal_server_error;
    }

    Response response{status, 11};
    response.set(http::field::content_type, "application/json");
    response.body() = R"({"ok":true})";
    return response;
}

RegistrationResult call_registration(std::uint16_t port,
                                     const std::string& id,
                                     const std::string& token = "secret-token") {
    BackendRegistration registration;
    registration.id = id;
    registration.name = "test-worker";
    registration.host = "127.0.0.1";
    registration.port = 18123;
    registration.port_field = "mediaPort";
    registration.backend_type = "media_gen";
    registration.labels = {"auto-registered"};
    registration.extra = nlohmann::json{{"maxConcurrentRequests", 8}};

    RegistrationEndpoint endpoint;
    endpoint.base_url = "http://127.0.0.1:" + std::to_string(port);
    endpoint.api_token = token;
    endpoint.timeout = std::chrono::milliseconds(2000);
    return ol::worker_runtime::register_backend(endpoint, registration);
}

void check_payload() {
    BackendRegistration registration;
    registration.id = "media-1";
    registration.name = "media-worker";
    registration.host = "127.0.0.1";
    registration.port = 18096;
    registration.port_field = "mediaPort";
    registration.backend_type = "media_gen";
    registration.extra = nlohmann::json{{"maxConcurrentRequests", 8}};
    const nlohmann::json payload =
        ol::worker_runtime::build_registration_payload(registration);

    if (payload.at("id") != "media-1" ||
        payload.at("name") != "media-worker" ||
        payload.at("mediaPort") != 18096 ||
        payload.at("backendType") != "media_gen" ||
        payload.at("maxConcurrentRequests") != 8 ||
        payload.at("labels").at(0) != "auto-registered") {
        fail("registration payload shape is wrong");
    }
}

} // namespace

int main() {
    check_payload();

    asio::io_context io;
    HttpServerOptions options;
    options.host = "127.0.0.1";
    options.port = 0;
    HttpServer server(io, options, mock_balancer);
    server.start();
    const std::uint16_t port = server.port();
    std::thread io_thread([&io] { io.run(); });

    const RegistrationResult created = call_registration(port, "ok");
    if (!created.done || created.http_status != 201) {
        fail("registration 201 was not treated as success: " + created.error);
    }

    const RegistrationResult conflict = call_registration(port, "conflict");
    if (!conflict.done || conflict.http_status != 409) {
        fail("registration 409 was not treated as already-done");
    }

    const RegistrationResult bad = call_registration(port, "bad");
    if (bad.done || bad.http_status != 400) {
        fail("registration 400 was treated as success");
    }

    const RegistrationResult server_error = call_registration(port, "server");
    if (server_error.done || server_error.http_status != 500) {
        fail("registration 500 was treated as success");
    }

    const RegistrationResult unauthorized = call_registration(port, "ok", "wrong");
    if (unauthorized.done || unauthorized.http_status != 401) {
        fail("registration 401 was treated as success");
    }

    // Repeated sync clients exercise local io_context teardown; this caught a
    // Win IOCP timer-thread hang when the client used beast::tcp_stream.
    for (int i = 0; i < 20; ++i) {
        const RegistrationResult repeated = call_registration(port, "ok");
        if (!repeated.done || repeated.http_status != 201) {
            fail("repeated registration failed: " + repeated.error);
        }
    }

    RegistrationEndpoint https_endpoint;
    https_endpoint.base_url = "https://127.0.0.1:" + std::to_string(port);
    BackendRegistration https_registration;
    https_registration.id = "https";
    if (ol::worker_runtime::register_backend(https_endpoint, https_registration).done) {
        fail("https registration unexpectedly succeeded");
    }

    server.stop();
    io.stop();
    io_thread.join();

    std::cout << "PASS: registration payload/status handling\n";
    return 0;
}
