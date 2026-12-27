#include "ol/adapters/sdworker/sdworker_adapter.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

#include <cstdint>
#include <cstdlib>
#include <iostream>
#include <memory>
#include <string>
#include <thread>
#include <utility>
#include <vector>

namespace asio = boost::asio;
namespace beast = boost::beast;
namespace http = beast::http;
using tcp = asio::ip::tcp;

namespace {

using json = nlohmann::json;

using ol::adapters::sdworker::kStateNotLoaded;
using ol::adapters::sdworker::SdWorkerAdapter;
using ol::adapters::sdworker::SdWorkerConfig;
using ol::worker_runtime::ApiAuth;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::WorkerRuntime;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

void check(bool condition, const std::string& why) {
    if (!condition) {
        fail(why);
    }
}

json parse_json(const Response& response, const std::string& what) {
    try {
        return json::parse(response.body());
    } catch (const std::exception& error) {
        fail(what + ": response body is not valid JSON: " + error.what());
    }
}

Response client_request(
    std::uint16_t port,
    http::verb method,
    const std::string& target,
    const std::vector<std::pair<std::string, std::string>>& headers = {}) {
    asio::io_context io;
    tcp::resolver resolver(io);
    tcp::socket socket(io);
    auto endpoints = resolver.resolve("127.0.0.1", std::to_string(port));
    asio::connect(socket, endpoints);

    http::request<http::string_body> request{method, target, 11};
    request.set(http::field::host, "127.0.0.1");
    for (const auto& header : headers) {
        request.set(header.first, header.second);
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

void check_health(const json& body) {
    check(body.at("status") == "ok", "health.status must be 'ok'");
    check(body.at("version") == "test-version", "health.version must use config.version");
    check(body.at("uptime_seconds").is_number_integer(),
          "health.uptime_seconds must be an integer");
    check(body.at("uptime_seconds").get<std::int64_t>() >= 0,
          "health.uptime_seconds must not be negative");
    check(body.at("state") == kStateNotLoaded, "health.state must be 'not_loaded'");
    check(body.at("model_loaded") == false, "health.model_loaded must be false");
    check(body.at("model") == "", "health.model must be empty");
    check(body.at("sd_server_pid") == 0, "health.sd_server_pid must be 0");
    check(body.at("queue_in_flight") == 0, "health.queue_in_flight must be 0");
    check(body.at("queue_size") == 0, "health.queue_size must be 0");
    check(body.at("models_known") == 0, "health.models_known must be 0");
    check(!body.contains("engine_error"), "health must omit engine_error when empty");
}

void check_limits(const json& limits) {
    check(limits.at("min_width") == 64, "limits.min_width must be 64");
    check(limits.at("max_width") == 4096, "limits.max_width must be 4096");
    check(limits.at("min_height") == 64, "limits.min_height must be 64");
    check(limits.at("max_height") == 4096, "limits.max_height must be 4096");
    check(limits.at("size_multiple") == 64, "limits.size_multiple must be 64");
    check(limits.at("max_batch_count") == 8, "limits.max_batch_count must be 8");
    check(limits.at("min_steps") == 1, "limits.min_steps must be 1");
    check(limits.at("max_steps") == 100, "limits.max_steps must be 100");
    check(limits.at("max_cfg_scale").is_number() &&
              limits.at("max_cfg_scale").get<double>() == 30.0,
          "limits.max_cfg_scale must be 30.0");
    check(limits.at("queue_size") == 0, "limits.queue_size must be 0 in the skeleton");
    check(limits.at("queue_in_flight") == 0, "limits.queue_in_flight must be 0");
    check(limits.at("queue_waiting") == 0, "limits.queue_waiting must be 0");
    check(limits.at("completed_job_ttl_seconds") == 0,
          "limits.completed_job_ttl_seconds must be 0 in the skeleton");
    check(limits.at("generation_timeout_seconds") == 0,
          "limits.generation_timeout_seconds must be 0");
    check(limits.at("seed_always_positive") == true,
          "limits.seed_always_positive must be true");
    check(limits.at("supports_response_format_url") == false,
          "limits.supports_response_format_url must be false");
    check(limits.at("cancel_queued_only") == true,
          "limits.cancel_queued_only must be true");
}

} // namespace

int main() {
    SdWorkerConfig config;
    config.version = "test-version";
    config.pinned_sd_server_revision = "test-revision";

    auto adapter = std::make_unique<SdWorkerAdapter>(config);
    check(adapter->name() == "sdworker", "adapter name must be 'sdworker'");

    const auto initial = adapter->snapshot();
    check(initial.state == kStateNotLoaded, "initial state must be 'not_loaded'");
    check(initial.model_loaded == false, "initial model_loaded must be false");
    check(initial.model.empty(), "initial model must be empty");
    check(initial.queue_in_flight == 0 && initial.queue_size == 0,
          "initial queue counters must be 0");
    check(initial.sd_server_pid == 0, "initial sd_server_pid must be 0");

    asio::io_context io;
    HttpServerOptions options;
    options.host = "127.0.0.1";
    options.port = 0;

    // A non-empty runtime token is configured deliberately: the Go sdworker
    // does not protect /health or /api/image/capabilities, so neither route
    // may start requiring it.
    WorkerRuntime runtime(io, options, ApiAuth{"secret-token"}, std::move(adapter));
    runtime.start();

    const std::uint16_t port = runtime.port();
    check(port != 0, "runtime did not bind an ephemeral port");

    std::thread io_thread([&io] { io.run(); });

    const Response health = client_request(port, http::verb::get, "/health");
    check(health.result() == http::status::ok, "GET /health must return 200");
    check(std::string(health[http::field::content_type]) == "application/json",
          "GET /health must return application/json");
    check_health(parse_json(health, "GET /health"));

    // Public route behavior: neither a wrong token nor a configured runtime
    // token changes the result.
    const Response health_with_wrong_token = client_request(
        port, http::verb::get, "/health", {{"Authorization", "Bearer wrong-token"}});
    check(health_with_wrong_token.result() == http::status::ok,
          "GET /health must stay public with an arbitrary Authorization header");
    check_health(parse_json(health_with_wrong_token, "GET /health (wrong token)"));

    const Response capabilities =
        client_request(port, http::verb::get, "/api/image/capabilities");
    check(capabilities.result() == http::status::ok,
          "GET /api/image/capabilities must return 200");
    check(std::string(capabilities[http::field::content_type]) == "application/json",
          "GET /api/image/capabilities must return application/json");
    const json caps = parse_json(capabilities, "GET /api/image/capabilities");
    check(caps.at("ready") == false, "capabilities.ready must be false");
    check(caps.at("state") == kStateNotLoaded, "capabilities.state must be 'not_loaded'");
    check(caps.at("models").is_array() && caps.at("models").empty(),
          "capabilities.models must be an empty array");
    check(!caps.contains("model"), "capabilities must omit an empty model");
    check(!caps.contains("pid"), "capabilities must omit pid when there is no engine");
    check(!caps.contains("engine"), "capabilities must omit engine without an engine client");
    check(!caps.contains("vram"), "capabilities must omit vram without a GPU probe");
    check(!caps.contains("warnings"), "capabilities must omit empty warnings");
    check(caps.at("pinned_sd_server_revision") == "test-revision",
          "capabilities must expose the configured pinned revision");
    check_limits(caps.at("limits"));

    // Query strings are ignored by the common router, matching Go's mux.
    const Response capabilities_with_query =
        client_request(port, http::verb::get, "/api/image/capabilities?refresh=1");
    check(capabilities_with_query.result() == http::status::ok,
          "GET /api/image/capabilities with a query must return 200");

    // A valid token is not required for these public routes either.
    const Response capabilities_with_token = client_request(
        port, http::verb::get, "/api/image/capabilities",
        {{"X-API-Token", "secret-token"}});
    check(capabilities_with_token.result() == http::status::ok,
          "GET /api/image/capabilities must stay public with a valid token");

    const Response health_wrong_method =
        client_request(port, http::verb::post, "/health");
    check(health_wrong_method.result() == http::status::method_not_allowed,
          "POST /health must return 405");
    check(std::string(health_wrong_method[http::field::allow]) == "GET",
          "POST /health must advertise Allow: GET");

    const Response unknown = client_request(port, http::verb::get, "/unknown");
    check(unknown.result() == http::status::not_found,
          "GET /unknown must return 404");

    runtime.stop();
    io.stop();
    io_thread.join();

    std::cout << "PASS: sdworker adapter health/capabilities/public-auth\n";
    return 0;
}
