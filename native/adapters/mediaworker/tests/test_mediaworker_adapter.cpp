#include "ol/adapters/mediaworker/mediaworker_adapter.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/connect.hpp>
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

using ol::adapters::mediaworker::kKind;
using ol::adapters::mediaworker::make_api_auth;
using ol::adapters::mediaworker::kSurface;
using ol::adapters::mediaworker::MediaWorkerAdapter;
using ol::adapters::mediaworker::MediaWorkerCapabilities;
using ol::adapters::mediaworker::MediaWorkerConfig;
using ol::worker_runtime::ApiAuth;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::Router;
using ol::worker_runtime::WorkerRuntime;

constexpr const char* kTestToken = "test-token";
constexpr const char* kTestVersion = "test-version";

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

bool is_json_content_type(const Response& response) {
    return std::string(response[http::field::content_type])
               .rfind("application/json", 0) == 0;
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

// Starts a WorkerRuntime on 127.0.0.1:0 and serves it on one thread. Teardown
// is deterministic so one test executable can run several runtimes.
class RunningRuntime {
public:
    explicit RunningRuntime(const MediaWorkerConfig& config)
        : adapter_(std::make_unique<MediaWorkerAdapter>(config)),
          runtime_(io_,
                   HttpServerOptions{"127.0.0.1", 0, 8 * 1024 * 1024},
                   make_api_auth(config),
                   std::move(adapter_)) {
        runtime_.start();
        port_ = runtime_.port();
        thread_ = std::thread([this] { io_.run(); });
    }

    ~RunningRuntime() {
        runtime_.stop();
        io_.stop();
        if (thread_.joinable()) {
            thread_.join();
        }
    }

    RunningRuntime(const RunningRuntime&) = delete;
    RunningRuntime& operator=(const RunningRuntime&) = delete;

    std::uint16_t port() const noexcept {
        return port_;
    }

private:
    asio::io_context io_;
    std::unique_ptr<MediaWorkerAdapter> adapter_;
    WorkerRuntime runtime_;
    std::thread thread_;
    std::uint16_t port_ = 0;
};

void test_config_state_and_direct_routes() {
    const MediaWorkerConfig defaults;
    check(defaults.service == "mediaworker", "default service must be 'mediaworker'");
    check(defaults.version == "0.1.0-native-skeleton",
          "default version must be the skeleton version");
    check(defaults.api_token.empty(), "default api_token must be empty");

    MediaWorkerConfig config;
    config.service = "custom-service";
    config.version = "custom-version";
    config.api_token = "custom-token";

    MediaWorkerAdapter adapter(config);
    check(adapter.name() == "mediaworker", "adapter name must be 'mediaworker'");
    check(adapter.config().service == "custom-service",
          "config().service must expose the configured service");
    check(adapter.config().version == "custom-version",
          "config().version must expose the configured version");
    check(adapter.snapshot().active_jobs == 0,
          "snapshot().active_jobs must start at 0 from the empty job store");
    const MediaWorkerCapabilities caps = adapter.capabilities();
    check(caps.surface == kSurface, "capabilities.surface must be '/api/media'");
    check(caps.kind == kKind, "capabilities.kind must be 'media'");
    check(caps.version == "custom-version",
          "capabilities.version must come from config.version");
    check(caps.source == "builtin",
          "capabilities.source must be the built-in synthetic source");

    // Direct router use proves the handlers read config/state instead of
    // hardcoding the response values.
    Router router;
    adapter.register_routes(router, make_api_auth(config));

    const Response health =
        router.handle(Request{http::verb::get, "/health", 11});
    check(health.result() == http::status::ok, "router GET /health must return 200");
    const json health_json = parse_json(health, "router GET /health");
    check(health_json.at("status") == "ok", "health.status must be 'ok'");
    check(health_json.at("active") == 0,
          "health.active must come from the empty JobStore");
    check(health_json.size() == 2, "health must contain only status and active");

    Request version_request{http::verb::get, "/api/version", 11};
    version_request.set("X-API-Token", "custom-token");
    const Response version = router.handle(version_request);
    check(version.result() == http::status::ok,
          "router GET /api/version must return 200 with a valid token");
    const json version_json = parse_json(version, "router GET /api/version");
    check(version_json.at("service") == "custom-service",
          "version.service must come from config.service");
    check(version_json.at("build_service") == "custom-service",
          "version.build_service must come from config.service");
    check(version_json.at("build_version") == "custom-version",
          "version.build_version must come from config.version");
    check(version_json.at("build") == "custom-version",
          "version.build must come from config.version");

    // Go's About.Fields() omits empty identity values; the adapter must not
    // invent an "unknown" value for an empty config.
    MediaWorkerConfig blank;
    blank.service.clear();
    blank.version.clear();
    MediaWorkerAdapter blank_adapter(blank);
    Router blank_router;
    blank_adapter.register_routes(blank_router, ApiAuth{});
    const Response blank_version =
        blank_router.handle(Request{http::verb::get, "/api/version", 11});
    check(blank_version.result() == http::status::ok,
          "router /api/version with empty identity must still return 200");
    const json blank_json = parse_json(blank_version, "router blank /api/version");
    check(blank_json.empty(),
          "empty service/version must omit all identity fields");
}

void test_runtime_http() {
    MediaWorkerConfig config;
    config.version = kTestVersion;
    config.api_token = kTestToken;
    check(config.service == "mediaworker",
          "runtime test must keep the default mediaworker service");

    RunningRuntime server(config);
    const std::uint16_t port = server.port();
    check(port != 0, "runtime did not bind an ephemeral port");

    // /health is public and reports the default active count.
    const Response health = client_request(port, http::verb::get, "/health");
    check(health.result() == http::status::ok, "GET /health must return 200");
    check(is_json_content_type(health), "GET /health must return JSON");
    const json health_json = parse_json(health, "GET /health");
    check(health_json.at("status") == "ok", "health.status must be 'ok'");
    check(health_json.at("active") == 0,
          "health.active must be 0 until the job store is wired");
    check(health_json.size() == 2, "health must contain only status and active");

    const Response health_query =
        client_request(port, http::verb::get, "/health?check=1");
    check(health_query.result() == http::status::ok,
          "GET /health?check=1 must match /health");
    check(parse_json(health_query, "GET /health?check=1").at("status") == "ok",
          "GET /health?check=1 must return the health body");

    const Response health_wrong_bearer = client_request(
        port, http::verb::get, "/health", {{"Authorization", "Bearer wrong-token"}});
    check(health_wrong_bearer.result() == http::status::ok,
          "GET /health must stay public with a wrong Bearer token");
    const Response health_wrong_x = client_request(
        port, http::verb::get, "/health", {{"X-API-Token", "wrong-token"}});
    check(health_wrong_x.result() == http::status::ok,
          "GET /health must stay public with a wrong X-API-Token");

    // Both protected routes reject missing and wrong tokens.
    const Response version_unauth =
        client_request(port, http::verb::get, "/api/version");
    check(version_unauth.result() == http::status::unauthorized,
          "GET /api/version without a token must return 401");
    check(is_json_content_type(version_unauth),
          "GET /api/version 401 must return JSON");
    check(parse_json(version_unauth, "GET /api/version 401")
                  .at("error")
                  .at("code") == "unauthorized",
          "GET /api/version 401 must use the genapi ApiAuth error body");

    const Response caps_unauth =
        client_request(port, http::verb::get, "/api/media/capabilities");
    check(caps_unauth.result() == http::status::unauthorized,
          "GET /api/media/capabilities without a token must return 401");

    const Response version_wrong_x = client_request(
        port, http::verb::get, "/api/version", {{"X-API-Token", "wrong-token"}});
    check(version_wrong_x.result() == http::status::unauthorized,
          "GET /api/version with a wrong X-API-Token must return 401");

    const Response version_wrong_bearer = client_request(
        port, http::verb::get, "/api/version",
        {{"Authorization", "Bearer wrong-token"}});
    check(version_wrong_bearer.result() == http::status::unauthorized,
          "GET /api/version with a wrong Bearer token must return 401");

    // genapi checks X-API-Token first: a wrong X header must not fall back to
    // an otherwise valid Bearer token.
    const Response version_x_priority = client_request(
        port, http::verb::get, "/api/version",
        {{"X-API-Token", "wrong-token"},
         {"Authorization", "Bearer test-token"}});
    check(version_x_priority.result() == http::status::unauthorized,
          "wrong X-API-Token must win over a valid Bearer token");

    const Response caps_wrong_x = client_request(
        port, http::verb::get, "/api/media/capabilities",
        {{"X-API-Token", "wrong-token"}});
    check(caps_wrong_x.result() == http::status::unauthorized,
          "GET /api/media/capabilities with a wrong X-API-Token must return 401");

    // X-API-Token accepts both protected routes.
    const Response version_x = client_request(
        port, http::verb::get, "/api/version", {{"X-API-Token", kTestToken}});
    check(version_x.result() == http::status::ok,
          "GET /api/version with X-API-Token must return 200");
    check(is_json_content_type(version_x), "GET /api/version must return JSON");
    const json version_json = parse_json(version_x, "GET /api/version");
    check(version_json.at("service") == "mediaworker",
          "version.service must be 'mediaworker'");
    check(version_json.at("build_service") == "mediaworker",
          "version.build_service must be 'mediaworker'");
    check(version_json.at("build_version") == kTestVersion,
          "version.build_version must use config.version");
    check(version_json.at("build") == kTestVersion,
          "version.build must use config.version");
    check(version_json.size() == 4,
          "version must contain only the service/version Go identity fields");
    check(version_x.body().find(kTestToken) == std::string::npos,
          "version response must not leak the API token");

    const Response caps_x = client_request(
        port, http::verb::get, "/api/media/capabilities",
        {{"X-API-Token", kTestToken}});
    check(caps_x.result() == http::status::ok,
          "GET /api/media/capabilities with X-API-Token must return 200");
    check(is_json_content_type(caps_x), "GET /api/media/capabilities must return JSON");
    const json caps_json = parse_json(caps_x, "GET /api/media/capabilities");
    check(caps_json.at("surface") == "/api/media",
          "capabilities.surface must be '/api/media'");
    check(caps_json.at("kind") == "media", "capabilities.kind must be 'media'");
    check(caps_json.at("version") == kTestVersion,
          "capabilities.version must use config.version");
    check(caps_json.at("source") == "builtin",
          "capabilities.source must be 'builtin'");
    check(caps_json.at("cancel") == "queued+running",
          "capabilities.cancel must describe queued+running cancellation");
    check(caps_json.at("engines").is_array() &&
              caps_json.at("engines").size() == 2,
          "capabilities.engines must contain the two built-in engines");
    check(caps_json.at("formats").is_object(),
          "capabilities.formats must be the Go kindFormats table");
    check(caps_json.at("limits").at("maxActive") == 8,
          "capabilities.limits.maxActive must use the default max_active");
    check(caps_json.at("limits").at("formats") ==
              json::array({"wav", "glb"}),
          "capabilities.limits.formats must be the built-in formats");
    check(caps_json.at("limits").at("vramEstimateMb") == 512,
          "capabilities.limits.vramEstimateMb must be 512");
    check(caps_json.size() == 8,
          "capabilities must contain the Go-shaped fields");
    check(caps_x.body().find(kTestToken) == std::string::npos,
          "capabilities response must not leak the API token");

    // Authorization: Bearer is accepted as well.
    const Response version_bearer = client_request(
        port, http::verb::get, "/api/version",
        {{"Authorization", "Bearer test-token"}});
    check(version_bearer.result() == http::status::ok,
          "GET /api/version with a Bearer token must return 200");
    check(parse_json(version_bearer, "GET /api/version (Bearer)")
              .at("service") == "mediaworker",
          "Bearer-authenticated version response must be complete");

    const Response caps_bearer = client_request(
        port, http::verb::get, "/api/media/capabilities",
        {{"Authorization", "Bearer test-token"}});
    check(caps_bearer.result() == http::status::ok,
          "GET /api/media/capabilities with a Bearer token must return 200");
    check(parse_json(caps_bearer, "GET /api/media/capabilities (Bearer)")
              .at("surface") == "/api/media",
          "Bearer-authenticated capabilities response must be complete");

    const Response caps_lower = client_request(
        port, http::verb::get, "/api/media/capabilities",
        {{"x-api-token", kTestToken}});
    check(caps_lower.result() == http::status::ok,
          "lower-case x-api-token must be accepted");

    // Query strings are ignored for matching by the common router.
    const Response version_query = client_request(
        port, http::verb::get, "/api/version?detail=1",
        {{"X-API-Token", kTestToken}});
    check(version_query.result() == http::status::ok,
          "GET /api/version?detail=1 must match /api/version");
    check(parse_json(version_query, "GET /api/version?detail=1")
              .at("build_version") == kTestVersion,
          "query version response must be complete");

    const Response caps_query = client_request(
        port, http::verb::get, "/api/media/capabilities?refresh=1",
        {{"X-API-Token", kTestToken}});
    check(caps_query.result() == http::status::ok,
          "GET /api/media/capabilities?refresh=1 must match the route");
    check(parse_json(caps_query, "GET /api/media/capabilities?refresh=1")
              .at("kind") == "media",
          "query capabilities response must be complete");

    // Genapi health/version/capabilities handlers accept any method.
    const Response health_post =
        client_request(port, http::verb::post, "/health");
    check(health_post.result() == http::status::ok,
          "POST /health must return 200 like genapi");
    check(parse_json(health_post, "POST /health").at("status") == "ok",
          "POST /health body is wrong");

    const Response version_post = client_request(
        port, http::verb::post, "/api/version", {{"X-API-Token", kTestToken}});
    check(version_post.result() == http::status::ok,
          "POST /api/version must return 200 like genapi");
    check(parse_json(version_post, "POST /api/version").at("build_version") ==
              kTestVersion,
          "POST /api/version body is wrong");

    const Response caps_post = client_request(
        port, http::verb::post, "/api/media/capabilities",
        {{"X-API-Token", kTestToken}});
    check(caps_post.result() == http::status::ok,
          "POST /api/media/capabilities must return 200 like genapi");
    check(parse_json(caps_post, "POST /api/media/capabilities").at("kind") ==
              "media",
          "POST capabilities body is wrong");

    // The job list route exists now; the admin engine surface is still
    // out of scope and unknown paths remain 404.
    const Response jobs = client_request(
        port, http::verb::get, "/api/media/jobs", {{"X-API-Token", kTestToken}});
    check(jobs.result() == http::status::ok,
          "GET /api/media/jobs must return 200 in this increment");
    const json jobs_json = parse_json(jobs, "GET /api/media/jobs");
    check(jobs_json.at("count") == 0, "job list must start empty");
    check(jobs_json.at("stats").at("total") == 0,
          "job stats must start at zero");

    const Response jobs_unauth =
        client_request(port, http::verb::get, "/api/media/jobs");
    check(jobs_unauth.result() == http::status::unauthorized,
          "GET /api/media/jobs without a token must return 401");

    const Response engines = client_request(
        port, http::verb::get, "/api/media/engines", {{"X-API-Token", kTestToken}});
    check(engines.result() == http::status::not_found,
          "GET /api/media/engines must return 404 in this increment");

    const Response unknown = client_request(
        port, http::verb::get, "/unknown", {{"X-API-Token", kTestToken}});
    check(unknown.result() == http::status::not_found,
          "GET /unknown must return 404");
    check(parse_json(unknown, "GET /unknown").at("error").at("code") ==
              "not_found",
          "GET /unknown must use the genapi router 404 envelope");

    // genapi authenticates before routing: no token means 401 even for an
    // unknown path, while /health remains exempt.
    const Response unknown_unauth = client_request(
        port, http::verb::get, "/unknown");
    check(unknown_unauth.result() == http::status::unauthorized,
          "GET /unknown without a token must return 401");
    const Response version_post_unauth = client_request(
        port, http::verb::post, "/api/version");
    check(version_post_unauth.result() == http::status::unauthorized,
          "POST /api/version without a token must return 401");

    const Response trailing = client_request(
        port, http::verb::get, "/api/media/capabilities/",
        {{"X-API-Token", kTestToken}});
    check(trailing.result() == http::status::not_found,
          "GET /api/media/capabilities/ must return 404 (exact-path router)");
}

void test_dev_mode_with_empty_token() {
    MediaWorkerConfig config;
    config.version = kTestVersion;
    // api_token deliberately left empty: common ApiAuth dev mode.
    check(config.api_token.empty(), "dev-mode test must use an empty token");

    RunningRuntime server(config);
    const std::uint16_t port = server.port();
    check(port != 0, "dev-mode runtime did not bind an ephemeral port");

    const Response version = client_request(port, http::verb::get, "/api/version");
    check(version.result() == http::status::ok,
          "empty token must allow GET /api/version without auth (dev mode)");
    check(parse_json(version, "dev-mode GET /api/version").at("service") ==
              "mediaworker",
          "dev-mode version response must be complete");

    const Response caps =
        client_request(port, http::verb::get, "/api/media/capabilities");
    check(caps.result() == http::status::ok,
          "empty token must allow GET /api/media/capabilities without auth");
    check(parse_json(caps, "dev-mode GET /api/media/capabilities")
              .at("surface") == "/api/media",
          "dev-mode capabilities response must be complete");

    const Response health = client_request(port, http::verb::get, "/health");
    check(health.result() == http::status::ok,
          "empty token must keep GET /health public");

    const Response jobs = client_request(port, http::verb::get, "/api/media/jobs");
    check(jobs.result() == http::status::ok,
          "empty token must allow GET /api/media/jobs without auth (dev mode)");
    check(parse_json(jobs, "dev-mode GET /api/media/jobs").at("count") == 0,
          "dev-mode job list must be complete");
}

} // namespace

int main() {
    test_config_state_and_direct_routes();
    test_runtime_http();
    test_dev_mode_with_empty_token();
    std::cout << "PASS: mediaworker health/version/capabilities/auth\n";
    return 0;
}
