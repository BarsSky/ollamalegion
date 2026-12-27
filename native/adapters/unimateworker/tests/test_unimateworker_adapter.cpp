#include "ol/adapters/unimateworker/unimateworker_adapter.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

#include <chrono>
#include <cstdint>
#include <cstdlib>
#include <filesystem>
#include <iostream>
#include <memory>
#include <random>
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

using ol::adapters::unimateworker::UnimateWorkerAdapter;
using ol::adapters::unimateworker::UnimateWorkerConfig;
using ol::adapters::unimateworker::UnimateWorkerState;
using ol::adapters::unimateworker::UnimateWorkerVersion;
using ol::adapters::unimateworker::make_api_auth;
using ol::worker_runtime::ApiAuth;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::WorkerRuntime;

constexpr char kToken[] = "secret-token";
constexpr char kExpectedBuild[] = "test-version (commit abc123, 2026-12-24)";

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

void check(bool condition, const std::string& why) {
    if (!condition) {
        fail(why);
    }
}

class TempDir {
public:
    TempDir() {
        std::error_code ec;
        auto base = std::filesystem::temp_directory_path(ec);
        if (ec) {
            base = std::filesystem::current_path();
        }
        const auto stamp =
            std::chrono::steady_clock::now().time_since_epoch().count();
        path_ = base / ("ol_unimateworker_test_" +
                        std::to_string(std::random_device{}()) + "_" +
                        std::to_string(stamp));
    }

    ~TempDir() {
        std::error_code ignored;
        std::filesystem::remove_all(path_, ignored);
    }

    TempDir(const TempDir&) = delete;
    TempDir& operator=(const TempDir&) = delete;

    const std::filesystem::path& path() const noexcept {
        return path_;
    }

private:
    std::filesystem::path path_;
};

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

UnimateWorkerConfig test_config() {
    UnimateWorkerConfig config;
    config.version.version = "test-version";
    config.version.service = "unimateworker-test";
    config.version.commit = "abc123";
    config.version.build_date = "2026-12-24";
    config.version.commit_full = "abc1234567890";
    config.version.commit_date = "2026-12-23";
    config.version.image_tag = "test-image";
    config.version.author = "test-author";
    config.version.llama_commit = "llama123";
    config.version.llama_date = "2026-12-20";
    config.version.rpc_proto = "1.2.3";
    return config;
}

void check_defaults_and_version_data() {
    const UnimateWorkerConfig defaults;
    check(defaults.surface == "/api/unimate", "default surface must be /api/unimate");
    check(defaults.kind == "unimate", "default kind must be unimate");

    const UnimateWorkerVersion version;
    check(version.build() == "0.1.0-native-skeleton",
          "default build string must use the skeleton version");
    const json fields = version.fields();
    check(fields.size() == 4, "default /api/version must have four Go fields");
    check(fields.at("build") == "0.1.0-native-skeleton",
          "default build field must use the skeleton version");
    check(fields.at("build_version") == "0.1.0-native-skeleton",
          "default build_version must use the skeleton version");
    check(fields.at("build_service") == "unimateworker",
          "default build_service must be unimateworker");
    check(fields.at("service") == "unimateworker",
          "default service must be unimateworker");
    check(!fields.contains("build_commit"), "default version must omit commit");
    check(!fields.contains("build_date"), "default version must omit build_date");

    UnimateWorkerAdapter adapter;
    check(adapter.name() == "unimateworker", "adapter name must be 'unimateworker'");
    check(adapter.snapshot().active_jobs == 0, "default active count must be 0");
    check(adapter.config().surface == "/api/unimate", "adapter must expose its surface config");
    const auto caps = adapter.capabilities();
    check(caps.surface == "/api/unimate", "capabilities.surface must be /api/unimate");
    check(caps.kind == "unimate", "capabilities.kind must be unimate");
    check(caps.version == "0.1.0-native-skeleton",
          "capabilities.version must derive from the version config");
    check(caps.assets_count == 0,
          "default capabilities.assets_count must be 0");
    check(caps.max_assets == 32,
          "default capabilities.max_assets must match Go DefaultAssetCountLimit");
    check(caps.max_asset_mb == 150,
          "default capabilities.max_asset_mb must match Go DefaultMaxAssetMB");
    check(caps.source == "builtin",
          "default capabilities.source must be the built-in registry");
    check(caps.cancel == "queued+running",
          "default capabilities.cancel must mirror Go unimate");
    check(caps.max_active == 4,
          "default capabilities.max_active must match Go DefaultMaxActiveJobs");
    check(caps.vram_estimate_mb == 256,
          "default capabilities.vram_estimate_mb must come from mock-walk");
    check(caps.max_prompt_chars == 300,
          "default capabilities.max_prompt_chars must match Go DefaultMaxPromptChars");
    check(caps.max_repetitions == 4,
          "default capabilities.max_repetitions must match Go DefaultMaxRepetitions");
    check(caps.max_joint_count == 70,
          "default capabilities.max_joint_count must match Go DefaultMaxJointCount");
    check(caps.engines.is_array() && caps.engines.size() == 1,
          "default capabilities.engines must expose the built-in engine");
    check(caps.formats.is_object() &&
              caps.formats.at("motion") == json::array({"glb", "fbx", "png"}),
          "default capabilities.formats must expose the built-in formats");

    // Go cleanStampR486 trims and treats "unknown" as absent.
    UnimateWorkerVersion sparse;
    sparse.commit = " unknown ";
    sparse.build_date = "\t";
    const json sparse_fields = sparse.fields();
    check(!sparse_fields.contains("build_commit"),
          "a commit of 'unknown' must be omitted from /api/version");
    check(!sparse_fields.contains("build_date"),
          "a whitespace build_date must be omitted from /api/version");
    check(sparse_fields.at("build") == "0.1.0-native-skeleton",
          "omitted identity parts must not leak into the build string");
}

void check_version_fields(const json& fields) {
    check(fields.size() == 13, "/api/version must contain exactly the Go fields");
    check(fields.at("service") == "unimateworker-test",
          "/api/version service must use the configured service");
    check(fields.at("build_service") == "unimateworker-test",
          "/api/version build_service must use the configured service");
    check(fields.at("build_version") == "test-version",
          "/api/version build_version must use the configured version");
    check(fields.at("build") == kExpectedBuild,
          "/api/version build must mirror Go About.String()");
    check(fields.at("build_commit") == "abc123",
          "/api/version build_commit must use the configured commit");
    check(fields.at("build_date") == "2026-12-24",
          "/api/version build_date must use the configured build date");
    check(fields.at("build_commit_full") == "abc1234567890",
          "/api/version build_commit_full must use the configured value");
    check(fields.at("build_commit_date") == "2026-12-23",
          "/api/version build_commit_date must use the configured value");
    check(fields.at("build_author") == "test-author",
          "/api/version build_author must use the configured value");
    check(fields.at("build_image_tag") == "test-image",
          "/api/version build_image_tag must use the configured value");
    check(fields.at("llama_commit") == "llama123",
          "/api/version llama_commit must use the configured value");
    check(fields.at("llama_date") == "2026-12-20",
          "/api/version llama_date must use the configured value");
    check(fields.at("rpc_proto") == "1.2.3",
          "/api/version rpc_proto must use the configured value");
}

void check_health_body(const Response& response, std::int64_t expected_active,
                       const std::string& what) {
    check(response.result() == http::status::ok, what + " must return 200");
    check(std::string(response[http::field::content_type]) ==
              "application/json; charset=utf-8",
          what + " must return application/json; charset=utf-8");
    const json body = parse_json(response, what);
    check(body.size() == 2, what + " must expose only status and active");
    check(body.at("status") == "ok", what + ".status must be 'ok'");
    check(body.at("active") == expected_active,
          what + ".active must reflect the configured active count");
    check(!body.contains("version"), what + " must not invent fields absent from Go health");
}

void check_unauthorized(const Response& response, const std::string& what) {
    check(response.result() == http::status::unauthorized, what + " must return 401");
    check(std::string(response[http::field::content_type]) ==
              "application/json; charset=utf-8",
          what + " must return application/json; charset=utf-8");
    const json body = parse_json(response, what);
    check(body.at("error").at("code") == "unauthorized",
          what + " must use the genapi ApiAuth 401 envelope");
}

void check_capabilities_body(const json& body) {
    check(body.size() == 9,
          "capabilities must expose surface/kind/version/source/cancel/"
          "engines/formats/assets/limits");
    check(body.at("surface") == "/api/unimate", "capabilities.surface must be /api/unimate");
    check(body.at("kind") == "unimate", "capabilities.kind must be unimate");
    check(body.at("version") == kExpectedBuild,
          "capabilities.version must mirror Go version.Get().String()");
    check(body.at("source") == "builtin",
          "capabilities.source must be the built-in registry");
    check(body.at("cancel") == "queued+running", "capabilities.cancel");
    check(!body.contains("models"),
          "capabilities exposes models under engines, not at top level");

    const json& engines = body.at("engines");
    check(engines.is_array() && engines.size() == 1,
          "capabilities.engines must contain the built-in engine");
    const json& engine = engines.at(0);
    check(engine.at("id") == "mock-unimate", "built-in engine id");
    check(engine.at("kind") == "motion", "built-in engine kind");
    check(engine.at("protocol") == "builtin_mock", "built-in engine protocol");
    check(engine.at("status") == "ready", "built-in engine status");
    check(engine.at("cancelGenerating") == true,
          "built-in engine cancelGenerating");
    check(engine.at("lifecycle") == false, "built-in engine lifecycle");
    check(engine.at("models").size() == 1, "built-in engine model count");
    const json& model = engine.at("models").at(0);
    check(model.at("id") == "mock-walk", "built-in model id");
    check(model.at("formats") == json::array({"glb", "fbx", "png"}),
          "built-in model formats");
    check(model.at("vramEstimateMb") == 256, "built-in model vramEstimateMb");
    check(model.at("default") == true, "built-in model default");
    check(model.at("maxFrames") == 60 && model.at("frames") == 60,
          "built-in model frames");
    check(model.at("fps") == 30, "built-in model fps");
    check(model.at("license") == "MIT (mock)", "built-in model license");
    check(model.at("install").at("ready") == true,
          "built-in mock model install must be ready");
    check(body.at("formats").at("motion") ==
              json::array({"glb", "fbx", "png"}),
          "capabilities.formats.motion must list the built-in formats");

    check(body.at("assets").is_object() && body.at("assets").size() == 1,
          "capabilities.assets must expose only the real asset count");
    check(body.at("assets").at("count") == 0,
          "capabilities.assets.count must be 0 for an empty store");
    const json& limits = body.at("limits");
    check(limits.is_object() && limits.size() == 7,
          "capabilities.limits must expose the seven Go limits");
    check(limits.at("maxActive") == 4, "capabilities.limits.maxActive");
    check(limits.at("vramEstimateMb") == 256,
          "capabilities.limits.vramEstimateMb");
    check(limits.at("maxPromptChars") == 300,
          "capabilities.limits.maxPromptChars");
    check(limits.at("maxAssetMb") == 150,
          "capabilities.limits.maxAssetMb must match DefaultMaxAssetMB");
    check(limits.at("maxAssets") == 32,
          "capabilities.limits.maxAssets must match DefaultAssetCountLimit");
    check(limits.at("maxRepetitions") == 4,
          "capabilities.limits.maxRepetitions");
    check(limits.at("maxJointCount") == 70,
          "capabilities.limits.maxJointCount");
}

} // namespace

int main() {
    check_defaults_and_version_data();

    TempDir temp_root;
    UnimateWorkerConfig config = test_config();
    config.assets.assets_dir = (temp_root.path() / "main").string();
    const json expected_version_fields = config.version.fields();
    check_version_fields(expected_version_fields);

    auto adapter = std::make_unique<UnimateWorkerAdapter>(config);
    check(adapter->name() == "unimateworker",
          "configured adapter name must stay unimateworker");
    const auto caps = adapter->capabilities();
    check(caps.version == kExpectedBuild,
          "configured capabilities.version must mirror the build string");

    asio::io_context io;
    HttpServerOptions options;
    options.host = "127.0.0.1";
    options.port = 0;

    // Non-empty token: the two API routes must reject requests without valid
    // credentials, while /health stays public.
    WorkerRuntime runtime(io, options, make_api_auth(kToken), std::move(adapter));
    runtime.start();

    const std::uint16_t port = runtime.port();
    check(port != 0, "runtime did not bind an ephemeral port");

    std::thread io_thread([&io] { io.run(); });

    check_health_body(client_request(port, http::verb::get, "/health"), 0,
                      "GET /health");

    // /health is public even with arbitrary credentials and a query string.
    check_health_body(client_request(
                          port, http::verb::get, "/health",
                          {{"Authorization", "Bearer wrong-token"},
                           {"X-API-Token", "wrong-token"}}),
                      0, "GET /health with wrong credentials");
    check_health_body(client_request(port, http::verb::get, "/health?probe=1"), 0,
                      "GET /health?probe=1");

    const std::vector<std::string> protected_paths = {
        "/api/version",
        "/api/unimate/capabilities",
    };
    for (const auto& path : protected_paths) {
        check_unauthorized(client_request(port, http::verb::get, path),
                           "GET " + path + " without a token");
        check_unauthorized(client_request(port, http::verb::get, path + "?probe=1"),
                           "GET " + path + "?probe=1 without a token");
    }
    check_unauthorized(
        client_request(port, http::verb::get, "/api/version", {{"X-API-Token", "wrong-token"}}),
        "GET /api/version with a wrong X-API-Token");
    check_unauthorized(
        client_request(port, http::verb::get, "/api/unimate/capabilities",
                       {{"Authorization", "Bearer wrong-token"}}),
        "GET /api/unimate/capabilities with a wrong Bearer token");

    // genapi checks X-API-Token first: a wrong X header must not fall back to
    // an otherwise valid Bearer token.
    const Response version_x_priority = client_request(
        port, http::verb::get, "/api/version",
        {{"X-API-Token", "wrong-token"},
         {"Authorization", "Bearer secret-token"}});
    check_unauthorized(version_x_priority,
                       "GET /api/version with wrong X and valid Bearer");

    // Correct X-API-Token and Authorization: Bearer are both accepted.
    const Response version_with_x_api_token = client_request(
        port, http::verb::get, "/api/version", {{"X-API-Token", kToken}});
    check(version_with_x_api_token.result() == http::status::ok,
          "GET /api/version with X-API-Token must return 200");
    check(std::string(version_with_x_api_token[http::field::content_type]) ==
              "application/json; charset=utf-8",
          "GET /api/version must return application/json; charset=utf-8");
    check_version_fields(parse_json(version_with_x_api_token, "GET /api/version"));

    const Response version_with_bearer = client_request(
        port, http::verb::get, "/api/version", {{"Authorization", "Bearer secret-token"}});
    check(version_with_bearer.result() == http::status::ok,
          "GET /api/version with Authorization: Bearer must return 200");
    check_version_fields(parse_json(version_with_bearer, "GET /api/version (Bearer)"));

    const Response version_with_query = client_request(
        port, http::verb::get, "/api/version?probe=1", {{"X-API-Token", kToken}});
    check(version_with_query.result() == http::status::ok,
          "GET /api/version?probe=1 must return 200 (query ignored for matching)");
    check_version_fields(parse_json(version_with_query, "GET /api/version?probe=1"));

    const Response caps_with_x_api_token = client_request(
        port, http::verb::get, "/api/unimate/capabilities", {{"X-API-Token", kToken}});
    check(caps_with_x_api_token.result() == http::status::ok,
          "GET /api/unimate/capabilities with X-API-Token must return 200");
    check(std::string(caps_with_x_api_token[http::field::content_type]) ==
              "application/json; charset=utf-8",
          "GET /api/unimate/capabilities must return application/json; charset=utf-8");
    check_capabilities_body(parse_json(caps_with_x_api_token, "GET /api/unimate/capabilities"));

    const Response caps_with_bearer = client_request(
        port, http::verb::get, "/api/unimate/capabilities",
        {{"Authorization", "Bearer secret-token"}});
    check(caps_with_bearer.result() == http::status::ok,
          "GET /api/unimate/capabilities with Bearer must return 200");
    check_capabilities_body(parse_json(caps_with_bearer, "GET /api/unimate/capabilities (Bearer)"));

    const Response caps_with_query = client_request(
        port, http::verb::get, "/api/unimate/capabilities?refresh=1",
        {{"X-API-Token", kToken}});
    check(caps_with_query.result() == http::status::ok,
          "GET /api/unimate/capabilities?refresh=1 must return 200");
    check_capabilities_body(
        parse_json(caps_with_query, "GET /api/unimate/capabilities?refresh=1"));

    // Header lookup is case-insensitive in the common ApiAuth.
    const Response caps_with_lowercase_header = client_request(
        port, http::verb::get, "/api/unimate/capabilities",
        {{"x-api-token", kToken}});
    check(caps_with_lowercase_header.result() == http::status::ok,
          "GET /api/unimate/capabilities with lowercase x-api-token must return 200");

    // Genapi health/version/capabilities handlers accept any method.
    const Response version_post = client_request(
        port, http::verb::post, "/api/version", {{"X-API-Token", kToken}});
    check(version_post.result() == http::status::ok,
          "POST /api/version must return 200 like genapi");
    check_version_fields(parse_json(version_post, "POST /api/version"));

    const Response caps_post = client_request(
        port, http::verb::post, "/api/unimate/capabilities", {{"X-API-Token", kToken}});
    check(caps_post.result() == http::status::ok,
          "POST /api/unimate/capabilities must return 200 like genapi");
    check_capabilities_body(
        parse_json(caps_post, "POST /api/unimate/capabilities"));

    check_health_body(client_request(port, http::verb::post, "/health"), 0,
                      "POST /health");

    const Response unknown_api = client_request(
        port, http::verb::get, "/api/unimate/unknown", {{"X-API-Token", kToken}});
    check(unknown_api.result() == http::status::not_found,
          "GET /api/unimate/unknown must return 404");
    const Response version_trailing_slash = client_request(
        port, http::verb::get, "/api/version/", {{"X-API-Token", kToken}});
    check(version_trailing_slash.result() == http::status::not_found,
          "GET /api/version/ must return 404 (exact path)");
    const Response caps_trailing_slash = client_request(
        port, http::verb::get, "/api/unimate/capabilities/", {{"X-API-Token", kToken}});
    check(caps_trailing_slash.result() == http::status::not_found,
          "GET /api/unimate/capabilities/ must return 404 (exact path)");

    // genapi authenticates before routing, so an unauthenticated unknown path
    // returns 401 instead of leaking the route table through 404.
    const Response unknown_without_token =
        client_request(port, http::verb::get, "/unknown");
    check(unknown_without_token.result() == http::status::unauthorized,
          "GET /unknown without a token must return 401");

    runtime.stop();
    io.stop();
    io_thread.join();

    // Empty ApiAuth token is Go genapi's dev mode: protected routes allow
    // requests without credentials. /health active now comes from JobStore
    // (no jobs in this runtime => 0).
    asio::io_context dev_io;
    HttpServerOptions dev_options;
    dev_options.host = "127.0.0.1";
    dev_options.port = 0;

    UnimateWorkerConfig dev_config;
    dev_config.assets.assets_dir = (temp_root.path() / "dev").string();
    auto dev_adapter = std::make_unique<UnimateWorkerAdapter>(dev_config);
    WorkerRuntime dev_runtime(dev_io, dev_options, make_api_auth(""), std::move(dev_adapter));
    dev_runtime.start();

    const std::uint16_t dev_port = dev_runtime.port();
    check(dev_port != 0, "dev runtime did not bind an ephemeral port");

    std::thread dev_io_thread([&dev_io] { dev_io.run(); });

    check_health_body(client_request(dev_port, http::verb::get, "/health"), 0,
                      "dev-mode GET /health");

    const Response dev_version = client_request(dev_port, http::verb::get, "/api/version");
    check(dev_version.result() == http::status::ok,
          "dev-mode GET /api/version without a token must return 200");
    const json dev_version_body = parse_json(dev_version, "dev-mode GET /api/version");
    check(dev_version_body.at("service") == "unimateworker",
          "dev-mode /api/version must use the default service");
    check(dev_version_body.at("build_version") == "0.1.0-native-skeleton",
          "dev-mode /api/version must use the default version");
    check(dev_version_body.at("build") == "0.1.0-native-skeleton",
          "dev-mode /api/version build must use the default version");

    const Response dev_caps =
        client_request(dev_port, http::verb::get, "/api/unimate/capabilities");
    check(dev_caps.result() == http::status::ok,
          "dev-mode GET /api/unimate/capabilities without a token must return 200");
    const json dev_caps_body = parse_json(dev_caps, "dev-mode GET /api/unimate/capabilities");
    check(dev_caps_body.at("surface") == "/api/unimate",
          "dev-mode capabilities.surface must be /api/unimate");
    check(dev_caps_body.at("kind") == "unimate",
          "dev-mode capabilities.kind must be unimate");
    check(dev_caps_body.at("version") == "0.1.0-native-skeleton",
          "dev-mode capabilities.version must use the default version");

    // The empty token means "no auth", not "accept only an empty header": any
    // arbitrary credentials are ignored while dev mode is active.
    const Response dev_version_with_credentials = client_request(
        dev_port, http::verb::get, "/api/version",
        {{"X-API-Token", "anything"}, {"Authorization", "Bearer anything"}});
    check(dev_version_with_credentials.result() == http::status::ok,
          "dev-mode /api/version must allow arbitrary credentials while token is empty");

    dev_runtime.stop();
    dev_io.stop();
    dev_io_thread.join();

    std::cout << "PASS: unimateworker adapter health/version/capabilities/auth\n";
    return 0;
}
