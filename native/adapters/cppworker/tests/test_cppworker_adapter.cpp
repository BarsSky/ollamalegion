#include "ol/adapters/cppworker/cppworker_adapter.hpp"
#include "operator_load_advisor.hpp"

#include "special_token_filter.hpp"
#include "tool_call_parser.hpp"
#include "tool_args_coercion.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/connect.hpp>
#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

#include <chrono>
#include <condition_variable>
#include <cstdint>
#include <cstdlib>
#include <filesystem>
#include <fstream>
#include <iostream>
#include <mutex>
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

using ol::adapters::cppworker::CppWorkerAdapter;
using ol::adapters::cppworker::CppWorkerBuildIdentity;
using ol::adapters::cppworker::CppWorkerConfig;
using ol::adapters::cppworker::CppWorkerState;
using ol::adapters::cppworker::kInitializingVersion;
using ol::adapters::cppworker::make_api_auth;
using ol::adapters::cppworker::SpecialMarkerFilter;
using ol::adapters::cppworker::parse_fallback_tool_calls;
using ol::worker_runtime::ApiAuth;
using ol::worker_runtime::ApiAuthOrder;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::Router;
using ol::worker_runtime::WorkerRuntime;

constexpr const char* kTestToken = "test-token-cppworker";
// Representative of the Go bridge.Version() value, not a real engine claim.
constexpr const char* kTestBridgeVersion = "0.2.0-test-backend";
constexpr const char* kTestIdentityVersion = "r261224-test";
constexpr const char* kTestIdentityDigest =
    "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

Response dispatch_wait(Router& router, const Request& request) {
    ol::worker_runtime::DispatchResult result = router.dispatch(request);
    if (auto* response = std::get_if<Response>(&result)) {
        return std::move(*response);
    }
    if (auto* async =
            std::get_if<ol::worker_runtime::AsyncResponse>(&result)) {
        std::mutex mutex;
        std::condition_variable cv;
        bool done = false;
        Response response;
        async->start([&](Response completion) {
            std::lock_guard<std::mutex> lock(mutex);
            response = std::move(completion);
            done = true;
            cv.notify_one();
        });
        std::unique_lock<std::mutex> lock(mutex);
        if (!cv.wait_for(lock, std::chrono::seconds(10), [&] { return done; })) {
            fail("timed out waiting for an async route response");
        }
        return std::move(response);
    }
    fail("unexpected non-Response dispatch result");
    return Response{};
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
    // The Go cppworker writeJSON helper sets exactly "application/json" (no
    // charset); the adapter must keep that contract.
    return std::string(response[http::field::content_type]) == "application/json";
}

CppWorkerBuildIdentity full_identity() {
    CppWorkerBuildIdentity identity;
    identity.service = "cppworker";
    identity.version = kTestIdentityVersion;
    identity.image_tag = "r261224-0100";
    identity.commit = "abc1234";
    identity.commit_full = "abc1234def5678abc1234def5678abc1234def56";
    identity.commit_date = "2026-12-24T00:00:00Z";
    identity.build_date = "2026-12-24T01:00:00Z";
    identity.author = "Build Bot <build@example.com>";
    identity.llama_commit = "d5c9f2a";
    identity.llama_date = "2026-12-01";
    identity.rpc_proto = "6.0.0";
    identity.identity_digest = kTestIdentityDigest;
    return identity;
}

void check_health(const Response& response,
                  const std::string& bridge_version,
                  const std::string& what) {
    check(response.result() == http::status::ok, what + ": expected 200");
    check(is_json_content_type(response),
          what + ": expected Content-Type application/json");
    const json body = parse_json(response, what);
    check(body.size() == 3,
          what + ": health must contain status, version and engine");
    check(body.at("status") == "ok", what + ": status must be 'ok'");
    check(body.at("version") == bridge_version,
          what + ": unavailable engine must use the reported state version");
    const json& engine = body.at("engine");
    check(engine.at("available") == false,
          what + ": default/disabled engine must report available=false");
    check(engine.at("loaded") == false,
          what + ": unavailable engine must report loaded=false");
    check(engine.at("state") == "unavailable",
          what + ": unavailable engine must report state=unavailable");
    check(engine.at("loaded_model") == "",
          what + ": unavailable engine must have no loaded model");
}

void check_identity_fields(const json& body,
                           const CppWorkerBuildIdentity& identity,
                           const std::string& bridge_version,
                           const std::string& what) {
    check(body.at("version") == bridge_version,
          what + ": version must be the bridge version");
    check(body.at("build") ==
              identity.version + " (commit " + identity.commit + ", " +
                  identity.build_date + ")",
          what + ": build must mirror About.String()");
    check(body.at("build_commit") == identity.commit,
          what + ": build_commit");
    check(body.at("build_commit_full") == identity.commit_full,
          what + ": build_commit_full");
    check(body.at("build_commit_date") == identity.commit_date,
          what + ": build_commit_date");
    check(body.at("build_date") == identity.build_date, what + ": build_date");
    check(body.at("build_version") == identity.version, what + ": build_version");
    check(body.at("build_author") == identity.author, what + ": build_author");
    check(body.at("build_image_tag") == identity.image_tag,
          what + ": build_image_tag");
    check(body.at("build_service") == identity.service,
          what + ": build_service");
    check(body.at("llama_commit") == identity.llama_commit, what + ": llama_commit");
    check(body.at("llama_date") == identity.llama_date, what + ": llama_date");
    check(body.at("rpc_proto") == identity.rpc_proto, what + ": rpc_proto");
    check(body.at("build_identity_digest") == identity.identity_digest,
          what + ": build_identity_digest");
    check(body.size() == 14,
          what + ": /api/version must contain version plus the 13 configured "
                  "About.Fields() keys");
}

void check_no_token_leak(const Response& response,
                         const std::string& token,
                         const std::string& what) {
    check(response.body().find(token) == std::string::npos,
          what + ": response body must not contain the API token");
    for (const auto& field : response) {
        check(field.name_string().find(token) == std::string::npos,
              what + ": response header name must not contain the API token");
        check(field.value().find(token) == std::string::npos,
              what + ": response header value must not contain the API token");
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

Request authenticated_request(http::verb method, const std::string& target) {
    Request request{method, target, 11};
    request.set(http::field::host, "127.0.0.1");
    request.set(http::field::authorization,
                std::string("Bearer ") + kTestToken);
    return request;
}

// Starts a WorkerRuntime on 127.0.0.1:0 and serves it on one thread. Teardown
// is deterministic so one test executable can run several runtimes.
class RunningRuntime {
public:
    RunningRuntime(const CppWorkerConfig& config, CppWorkerState state)
        : adapter_(std::make_unique<CppWorkerAdapter>(config, state)),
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
    std::unique_ptr<CppWorkerAdapter> adapter_;
    WorkerRuntime runtime_;
    std::thread thread_;
    std::uint16_t port_ = 0;
};

void test_config_state_and_direct_routes() {
    const CppWorkerConfig defaults;
    check(defaults.build_identity.service.empty(),
          "default build identity must not invent a build service");
    check(defaults.build_identity.version.empty(),
          "default build identity must not invent a build version");
    check(defaults.api_token.empty(), "default api_token must be empty");
    check(defaults.engine.enabled == false,
          "engine must be disabled by default");
    check(defaults.engine.models.empty(),
          "default engine config must not invent a model catalog");
    check(defaults.engine.default_model.empty(),
          "default engine config must not invent a default model");
    check(defaults.engine.n_gpu_layers == 0,
          "default engine config must not assume GPU offload");
    check(defaults.engine.generation_queue_limit == 0,
          "default engine config must not invent a waiting queue");
    const CppWorkerState default_state;
    check(default_state.bridge_version == kInitializingVersion,
          "default bridge version must be 'initializing'");

    CppWorkerConfig config;
    config.build_identity = full_identity();
    config.api_token = kTestToken;
    CppWorkerState state;
    state.bridge_version = kTestBridgeVersion;

    CppWorkerAdapter adapter(config, state);
    check(adapter.name() == "cppworker", "adapter name must be 'cppworker'");
    check(adapter.config().build_identity.commit == "abc1234",
          "config() must expose the build identity");
    check(adapter.config().build_identity.service == "cppworker",
          "config() must expose the build service");
    check(adapter.snapshot().bridge_version == kTestBridgeVersion,
          "snapshot() must expose the state object");
    check(kInitializingVersion == std::string("initializing"),
          "the initializing version constant must match the Go handleHealth fallback");

    // The configured ApiAuth really is non-empty, while cppworker's per-route
    // policy (not before-routing) leaves public paths to the router.
    const ApiAuth auth = make_api_auth(config);
    check(auth.order() == ApiAuthOrder::bearer_first,
          "cppworker policy must check Bearer before X-API-Token");
    check(!auth.before_routing(),
          "cppworker policy must authenticate per route, not before routing");
    check(!auth.allows(Request{http::verb::get, "/api/version", 11}),
          "the configured non-empty token must reject a tokenless request");

    Router router;
    adapter.register_routes(router, auth);
    check(router.route_count() == 79,
          "cppworker must keep the documented 79 method/path routes");

    for (const char* path : {"/health", "/api/health", "/api/v1/cppworker/health"}) {
        const std::string what = std::string("direct GET ") + path;
        const Response health = router.handle(Request{http::verb::get, path, 11});
        check_health(health, kTestBridgeVersion, what);
        check_no_token_leak(health, kTestToken, what);

        const Response queried = router.handle(
            Request{http::verb::get, std::string(path) + "?probe=1", 11});
        check_health(queried, kTestBridgeVersion, what + " with query");
        check_no_token_leak(queried, kTestToken, what + " with query");
    }

    const Response version = router.handle(
        Request{http::verb::get, "/api/version", 11});
    check(version.result() == http::status::ok,
          "direct GET /api/version must return 200 without a token");
    check(is_json_content_type(version),
          "direct GET /api/version must return application/json");
    check_identity_fields(parse_json(version, "direct GET /api/version"),
                          config.build_identity, kTestBridgeVersion,
                          "direct GET /api/version");
    check_no_token_leak(version, kTestToken, "direct GET /api/version");

    // /api/info is available without an engine and reports the native identity;
    // it is a documented subset of Go's diagnostics status, not a 404.
    const Response info = router.handle(Request{http::verb::get, "/api/info", 11});
    check(info.result() == http::status::ok,
          "GET /api/info must return 200");
    const json info_body = parse_json(info, "direct GET /api/info");
    check(info_body.at("loadedModels") == 0 && info_body.at("totalModels") == 0 &&
              info_body.at("cancel_supported") == false,
          "/api/info without an engine must report an empty engine state");
    check(info_body.at("build_identity_digest") == kTestIdentityDigest,
          "/api/info must publish the R1234 build identity digest");

#if defined(_WIN32)
    _putenv_s("CPPWORKER_TEST_SECRET", "secret-value");
#else
    setenv("CPPWORKER_TEST_SECRET", "secret-value", 1);
#endif

    const Response flags = router.handle(
        authenticated_request(http::verb::get, "/api/v1/cppworker/flags"));
    check(flags.result() == http::status::ok,
          "GET /api/v1/cppworker/flags must return 200");
    const json flags_body = parse_json(flags, "direct GET /api/v1/cppworker/flags");
    check(flags_body.contains("version") && flags_body.contains("env") &&
              flags_body.contains("env_count") &&
              flags_body.contains("effective") &&
              flags_body.contains("models"),
          "/api/v1/cppworker/flags must return the R1218 snapshot fields");
    check(flags_body.at("effective").at("enable_mtp") == false &&
              flags_body.at("effective").at("rpc_enabled") == false,
          "flags effective must report default MTP/RPC feature gates off");
    check(flags_body.at("env").is_object(),
          "flags env must be an object");
    check(flags_body.at("env").contains("CPPWORKER_TEST_SECRET") &&
              flags_body.at("env").at("CPPWORKER_TEST_SECRET") ==
                  "<redacted len=12>",
          "flags env must redact secret-like CPPWORKER variables");
#if defined(_WIN32)
    _putenv_s("CPPWORKER_TEST_SECRET", "");
#else
    unsetenv("CPPWORKER_TEST_SECRET");
#endif
    const Response gpu = router.handle(authenticated_request(
        http::verb::get, "/api/gpu"));
    check(gpu.result() == http::status::ok,
          "GET /api/gpu must return 200");
    const json gpu_body = parse_json(gpu, "GET /api/gpu");
    check(gpu_body.contains("gpuCount") && gpu_body.contains("devices") &&
              gpu_body.at("devices").is_array() &&
              gpu_body.at("gpuCount") == gpu_body.at("devices").size(),
          "/api/gpu must expose a consistent device list");
    const Response bundle = router.handle(authenticated_request(
        http::verb::get, "/api/v1/cppworker/debug/bundle"));
    check(bundle.result() == http::status::ok,
          "GET debug/bundle must return 200");
    check(std::string(bundle[http::field::content_type]) ==
              "application/zip",
          "debug/bundle must be application/zip");
    check(bundle.body().rfind("PK\x03\x04", 0) == 0,
          "debug/bundle must start with a ZIP local header");
    check(bundle.body().find("README.txt") != std::string::npos &&
              bundle.body().find("info.json") != std::string::npos &&
              bundle.body().find("identity.json") != std::string::npos &&
              bundle.body().find("flags.json") != std::string::npos &&
              bundle.body().find("env.json") != std::string::npos &&
              bundle.body().find("gpu.json") != std::string::npos &&
              bundle.body().find("rpc-server-log.json") != std::string::npos &&
              bundle.body().find("mtp.json") != std::string::npos &&
              bundle.body().find("config.json") != std::string::npos &&
              bundle.body().find("last-prompt.json") != std::string::npos &&
              bundle.body().find("logs.txt") != std::string::npos &&
              bundle.body().find("worker initialized") != std::string::npos,
          "debug/bundle must contain the native diagnostic files");
    {
        Request update = authenticated_request(
            http::verb::put, "/api/v1/cppworker/config/update");
        update.set(http::field::content_type, "application/json");
        update.body() = R"({"enableMoECache":false,"enableNCPUMoe":false,"toolsThinking":"on","toolsStreamContent":false,"historyCompact":"on","defaultNPredictReasoning":12000,"reasoningMinNPredict":2048,"toolLoopLimit":7,"reasoningFallbackWithoutThinking":false,"rpcServerEnabled":false,"rpcServerPort":50055,"rpcRequireVersion":true,"rpcExpectBuild":"abc","rpcNodeHttpPort":18092,"hfEndpoint":"https://hf.example.test","reasoningBudget":64,"operatorLoadShadow":true,"chatParseEnabled":false,"unknownField":1})";
        update.prepare_payload();
        const Response updated = router.handle(update);
        check(updated.result() == http::status::ok,
              "PUT config/update must return 200");
        const json updated_body =
            parse_json(updated, "PUT config/update");
        check(updated_body.at("applied").size() == 18 &&
                  updated_body.contains("validation_errors") &&
                  updated_body.at("validation_errors").size() == 1,
              "config/update must apply MoE/toolsThinking/RPC gates and report unknown fields");
        const json updated_flags = parse_json(
            router.handle(authenticated_request(
                http::verb::get, "/api/v1/cppworker/flags")),
            "flags after config/update");
        check(updated_flags.at("effective").at("enable_moe_cache") == false &&
                  updated_flags.at("effective").at("enable_n_cpu_moe") == false &&
                  updated_flags.at("effective").at("env_effective").at(
                      "CPPWORKER_TOOLS_THINKING") == "on" &&
                  updated_flags.at("effective").at("env_effective").at(
                      "CPPWORKER_RPC_REQUIRE_VERSION") == "1" &&
                  updated_flags.at("effective").at("env_effective").at(
                      "CPPWORKER_RPC_EXPECT_BUILD") == "abc" &&
                  updated_flags.at("effective").at("env_effective").at(
                      "CPPWORKER_RPC_NODE_HTTP_PORT") == "18092" &&
                  updated_flags.at("effective").at("env_effective").at(
                      "CPPWORKER_HF_ENDPOINT") == "https://hf.example.test" &&
                  updated_flags.at("effective").at("env_effective").at(
                      "CPPWORKER_REASONING_BUDGET") == "64" &&
                  updated_flags.at("effective").at("env_effective").at(
                      "CPPWORKER_OPERATOR_LOAD_SHADOW") == "1" &&
                  updated_flags.at("effective").at("operator_load_shadow") == true &&
                  updated_flags.at("effective").at("env_effective").at(
                      "CPPWORKER_CHAT_PARSE") == "0" &&
                  updated_flags.at("effective").at("chat_parse_enabled") == false &&
                  updated_flags.at("effective").at("env_effective").at(
                      "CPPWORKER_TOOLS_STREAM_CONTENT") == "0" &&
                  updated_flags.at("effective").at("tools_stream_content") == false &&
                  updated_flags.at("effective").at("history_compact") == "on" &&
                  updated_flags.at("effective").at("default_n_predict_reasoning") ==
                      12000 &&
                  updated_flags.at("effective").at("reasoning_min_n_predict") ==
                      2048 &&
                  updated_flags.at("effective").at("tool_loop_limit") == 7 &&
                  updated_flags.at("effective")
                          .at("reasoning_fallback_without_thinking") == false &&
                  updated_flags.at("effective").at("rpc_server_enabled") ==
                      false &&
                  updated_flags.at("effective").at("rpc_server_port") == 50055,
              "config/update must update effective MoE/toolsThinking/RPC/HF/reasoning/shadow/chat-parse/tools-stream/history-compact/reasoning-budget/tool-loop/reasoning-fallback/rpc-child gates");
    }
#if defined(_WIN32)
    _putenv_s("CPPWORKER_ENABLE_MOE_CACHE", "");
    _putenv_s("CPPWORKER_ENABLE_N_CPU_MOE", "");
    _putenv_s("CPPWORKER_TOOLS_THINKING", "");
    _putenv_s("CPPWORKER_RPC_REQUIRE_VERSION", "");
    _putenv_s("CPPWORKER_RPC_EXPECT_BUILD", "");
    _putenv_s("CPPWORKER_RPC_NODE_HTTP_PORT", "");
    _putenv_s("CPPWORKER_HF_ENDPOINT", "");
    _putenv_s("CPPWORKER_REASONING_BUDGET", "");
    _putenv_s("CPPWORKER_OPERATOR_LOAD_SHADOW", "");
    _putenv_s("CPPWORKER_CHAT_PARSE", "");
    _putenv_s("CPPWORKER_TOOLS_STREAM_CONTENT", "");
    _putenv_s("CPPWORKER_HISTORY_COMPACT", "");
    _putenv_s("CPPWORKER_DEFAULT_N_PREDICT_REASONING", "");
    _putenv_s("CPPWORKER_REASONING_MIN_N_PREDICT", "");
    _putenv_s("CPPWORKER_TOOL_LOOP_LIMIT", "");
    _putenv_s("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING", "");
#else
    unsetenv("CPPWORKER_ENABLE_MOE_CACHE");
    unsetenv("CPPWORKER_ENABLE_N_CPU_MOE");
    unsetenv("CPPWORKER_TOOLS_THINKING");
    unsetenv("CPPWORKER_RPC_REQUIRE_VERSION");
    unsetenv("CPPWORKER_RPC_EXPECT_BUILD");
    unsetenv("CPPWORKER_RPC_NODE_HTTP_PORT");
    unsetenv("CPPWORKER_HF_ENDPOINT");
    unsetenv("CPPWORKER_REASONING_BUDGET");
    unsetenv("CPPWORKER_OPERATOR_LOAD_SHADOW");
    unsetenv("CPPWORKER_CHAT_PARSE");
    unsetenv("CPPWORKER_TOOLS_STREAM_CONTENT");
    unsetenv("CPPWORKER_HISTORY_COMPACT");
    unsetenv("CPPWORKER_DEFAULT_N_PREDICT_REASONING");
    unsetenv("CPPWORKER_REASONING_MIN_N_PREDICT");
    unsetenv("CPPWORKER_TOOL_LOOP_LIMIT");
    unsetenv("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING");
#endif
    const Response flags_unauth = router.handle(
        Request{http::verb::get, "/api/v1/cppworker/flags", 11});
    check(flags_unauth.result() == http::status::unauthorized,
          "flags must be auth-wrapped like Go authMiddleware");

    // The engine routes are always registered, but with the default disabled
    // engine config (and in the default LLAMA-OFF build) they must report 503.
    const auto expect_engine_unavailable =
        [&](const Request& request, const std::string& what) {
            const Response engine_response = dispatch_wait(router, request);
            check(engine_response.result() ==
                      http::status::service_unavailable,
                  what + ": expected 503");
            const json engine_error = parse_json(engine_response, what);
            check(engine_error.contains("error") &&
                      engine_error.at("error").is_string() &&
                      engine_error.at("error").get<std::string>().find(
                          "engine") != std::string::npos,
                  what + ": expected an explicit engine error");
            check_no_token_leak(engine_response, kTestToken, what);
        };
    expect_engine_unavailable(Request{http::verb::get, "/api/tags", 11},
                               "default GET /api/tags");
    expect_engine_unavailable(Request{http::verb::get, "/api/models", 11},
                               "default GET /api/models");
    expect_engine_unavailable(Request{http::verb::get, "/v1/models", 11},
                               "default GET /v1/models");
    expect_engine_unavailable(Request{http::verb::get, "/api/ps", 11},
                               "default GET /api/ps");
    expect_engine_unavailable(Request{http::verb::get, "/api/show", 11},
                               "default GET /api/show");
    expect_engine_unavailable(Request{http::verb::post, "/api/generate", 11},
                               "default POST /api/generate");
    expect_engine_unavailable(Request{http::verb::post, "/api/chat", 11},
                               "default POST /api/chat");
    expect_engine_unavailable(
        Request{http::verb::post, "/v1/chat/completions", 11},
        "default POST /v1/chat/completions");
    expect_engine_unavailable(
        Request{http::verb::post, "/v1/completions", 11},
        "default POST /v1/completions");
    Request streaming_generate{http::verb::post, "/api/generate", 11};
    streaming_generate.set(http::field::content_type, "application/json");
    streaming_generate.body() =
        R"({"model":"tiny","prompt":"a","stream":true})";
    streaming_generate.prepare_payload();
    expect_engine_unavailable(streaming_generate,
                              "default streaming POST /api/generate");
    expect_engine_unavailable(
        authenticated_request(http::verb::post, "/api/models/load"),
        "default POST /api/models/load");
    expect_engine_unavailable(
        authenticated_request(http::verb::post,
                              "/api/models/load-with-params"),
        "default POST /api/models/load-with-params");
    expect_engine_unavailable(
        authenticated_request(http::verb::post, "/api/models/reload"),
        "default POST /api/models/reload");
    {
        const Response cancel = router.handle(
            authenticated_request(http::verb::post, "/api/cancel"));
        check(cancel.result() == http::status::service_unavailable,
              "default POST /api/cancel must report unavailable worker");
        const json cancel_body = parse_json(cancel, "default POST /api/cancel");
        check(cancel_body.contains("error") &&
                  cancel_body.at("error").is_string(),
              "default cancel must use the common error body");
    }
    expect_engine_unavailable(
        authenticated_request(http::verb::post, "/api/models/unload"),
        "default POST /api/models/unload");
    Request tokenize_request{
        http::verb::post, "/api/tokenize", 11};
    tokenize_request.set(http::field::authorization,
                         std::string("Bearer ") + kTestToken);
    tokenize_request.set(http::field::content_type, "application/json");
    tokenize_request.body() = R"({"model":"tiny","text":"hello world"})";
    tokenize_request.prepare_payload();
    const Response tokenized = router.handle(tokenize_request);
    check(tokenized.result() == http::status::ok,
          "default POST /api/tokenize must succeed with an estimate");
    const json tokenized_body = parse_json(tokenized, "default tokenize");
    check(tokenized_body.at("source") == "estimate" &&
              tokenized_body.at("model_loaded") == false &&
              tokenized_body.at("tokens").get<std::uint64_t>() > 0,
          "tokenize without an engine must label its heuristic estimate");
    check(tokenized_body.at("notice").get<std::string>().find("template") !=
              std::string::npos,
          "tokenize notice must mention the template caveat");

    check(dispatch_wait(router,
                        Request{http::verb::post, "/api/models/load", 11})
                  .result() == http::status::unauthorized,
          "POST /api/models/load must reject a tokenless request");
    check(router.handle(Request{http::verb::post, "/api/models/unload", 11})
                  .result() == http::status::unauthorized,
          "POST /api/models/unload must reject a tokenless request");

    for (const auto& method_path :
         {std::pair<http::verb, std::string>{http::verb::post, "/api/tags"},
          std::pair<http::verb, std::string>{http::verb::get, "/api/models/load"},
          std::pair<http::verb, std::string>{http::verb::get, "/api/generate"}}) {
        const Response wrong_method =
            router.handle(Request{method_path.first, method_path.second, 11});
        check(wrong_method.result() == http::status::method_not_allowed,
              std::string(method_path.second) + " must reject the wrong method");
        const std::string allow = method_path.second == "/api/generate" ||
                                          method_path.second == "/api/models/load"
                                      ? "POST"
                                      : "GET";
        check(std::string(wrong_method[http::field::allow]) == allow,
              std::string(method_path.second) + " must advertise Allow");
    }

    const Response post_health =
        router.handle(Request{http::verb::post, "/health", 11});
    check(post_health.result() == http::status::method_not_allowed,
          "POST /health must return 405 from the common router");
    check(std::string(post_health[http::field::allow]) == "GET",
          "POST /health must advertise Allow: GET");

    // Default state + empty build identity: health reports "initializing" and
    // the version endpoint publishes only its "version" key.
    CppWorkerConfig blank_config;
    CppWorkerAdapter blank_adapter(blank_config, default_state);
    Router blank_router;
    blank_adapter.register_routes(blank_router, make_api_auth(blank_config));

    const Response default_health =
        blank_router.handle(Request{http::verb::get, "/health", 11});
    check_health(default_health, kInitializingVersion, "default GET /health");

    const Response default_version =
        blank_router.handle(Request{http::verb::get, "/api/version", 11});
    check(default_version.result() == http::status::ok,
          "default GET /api/version must return 200");
    const json default_version_json =
        parse_json(default_version, "default GET /api/version");
    check(default_version_json.size() == 1,
          "empty build identity must omit every build field");
    check(default_version_json.at("version") == kInitializingVersion,
          "empty state must report 'initializing' in /api/version");

    // Explicitly clearing the state value must still produce the Go
    // nil-backend fallback, never an empty version string.
    CppWorkerState cleared_state;
    cleared_state.bridge_version.clear();
    CppWorkerAdapter fallback_adapter(CppWorkerConfig{}, cleared_state);
    Router fallback_router;
    fallback_adapter.register_routes(fallback_router, make_api_auth(CppWorkerConfig{}));
    check_health(fallback_router.handle(Request{http::verb::get, "/health", 11}),
                 kInitializingVersion, "cleared-state GET /health");
    check(parse_json(fallback_router.handle(
                         Request{http::verb::get, "/api/version", 11}),
                     "cleared-state GET /api/version")
                  .at("version") == kInitializingVersion,
          "cleared state must report 'initializing' in /api/version");

    // About.Fields() cleaning: trim, drop "unknown"/whitespace values, and use
    // the Go summary format. With build_version absent but other identity data
    // present, About.String() renders "unknown (commit ..., <date>)".
    CppWorkerConfig cleaned_config;
    cleaned_config.build_identity.service = "cppworker";
    cleaned_config.build_identity.version = "Unknown";
    cleaned_config.build_identity.commit = "  abc1234  ";
    cleaned_config.build_identity.build_date = "2026-12-24T01:00:00Z";
    cleaned_config.build_identity.author = "unknown";
    cleaned_config.build_identity.image_tag = "   ";
    cleaned_config.build_identity.commit_full = "\t";
    CppWorkerAdapter cleaned_adapter(cleaned_config, CppWorkerState{});
    Router cleaned_router;
    cleaned_adapter.register_routes(cleaned_router, make_api_auth(cleaned_config));

    const json cleaned = parse_json(
        cleaned_router.handle(Request{http::verb::get, "/api/version", 11}),
        "cleaned GET /api/version");
    check(cleaned.at("version") == kInitializingVersion,
          "cleaned identity must keep the bridge version");
    check(cleaned.at("build_commit") == "abc1234",
          "configured commit must be trimmed");
    check(cleaned.at("build_date") == "2026-12-24T01:00:00Z",
          "configured build date must be kept");
    check(cleaned.at("build_service") == "cppworker",
          "configured build service must be kept");
    check(cleaned.at("build") ==
              "unknown (commit abc1234, 2026-12-24T01:00:00Z)",
          "build must mirror the Go About.String() summary");
    check(!cleaned.contains("build_version"),
          "the literal 'unknown' must not be published as build_version");
    check(!cleaned.contains("build_author"),
          "'unknown' author must be omitted");
    check(!cleaned.contains("build_image_tag"),
          "whitespace-only image tag must be omitted");
    check(!cleaned.contains("build_commit_full"),
          "whitespace-only commit_full must be omitted");
    check(cleaned.size() == 5,
          "cleaned identity must contain version, build, build_commit, "
          "build_date and build_service only");
}

void test_config_reload() {
    const std::filesystem::path env_file =
        std::filesystem::temp_directory_path() /
        ("cppworker-reload-test-" + std::to_string(std::time(nullptr)) + ".env");
    {
        std::ofstream output(env_file, std::ios::binary | std::ios::trunc);
        output << "\xEF\xBB\xBF" "CPPWORKER_MAX_N_CTX=128\n";
        output << "CPPWORKER_TOOLS_THINKING=off\n";
        output << "CPPWORKER_RPC_REQUIRE_VERSION=1\n";
        output << "CPPWORKER_REASONING_BUDGET=64\n";
        output << "CPPWORKER_HF_ENDPOINT=https://hf.example.test\n";
        output << "CPPWORKER_OPERATOR_LOAD_SHADOW=1\n";
        output << "CPPWORKER_CHAT_PARSE=0\n";
        output << "CPPWORKER_TOOLS_STREAM_CONTENT=0\n";
        output << "CPPWORKER_HISTORY_COMPACT=on\n";
        output << "CPPWORKER_DEFAULT_N_PREDICT_REASONING=12000\n";
        output << "CPPWORKER_REASONING_MIN_N_PREDICT=2048\n";
        output << "CPPWORKER_TOOL_LOOP_LIMIT=7\n";
        output << "CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING=false\n";
    }
    CppWorkerConfig config;
    config.api_token = kTestToken;
    config.env_file = env_file.string();
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Request request = authenticated_request(http::verb::post,
                                            "/api/v1/cppworker/config/reload");
    const Response response = router.handle(request);
    check(response.result() == http::status::ok,
          "POST config/reload must return 200");
    const json body = parse_json(response, "POST config/reload");
    check(body.at("applied").size() == 13,
          "config/reload must apply all supported env keys (BOM-safe)");
    const json flags = parse_json(
        router.handle(authenticated_request(http::verb::get,
                                            "/api/v1/cppworker/flags")),
        "flags after config/reload");
    check(flags.at("effective").at("max_n_ctx") == 128 &&
              flags.at("effective").at("env_effective").at(
                  "CPPWORKER_TOOLS_THINKING") == "off" &&
              flags.at("effective").at("env_effective").at(
                  "CPPWORKER_RPC_REQUIRE_VERSION") == "1" &&
              flags.at("effective").at("env_effective").at(
                  "CPPWORKER_REASONING_BUDGET") == "64" &&
              flags.at("effective").at("env_effective").at(
                  "CPPWORKER_HF_ENDPOINT") == "https://hf.example.test" &&
              flags.at("effective").at("env_effective").at(
                  "CPPWORKER_OPERATOR_LOAD_SHADOW") == "1" &&
              flags.at("effective").at("operator_load_shadow") == true &&
              flags.at("effective").at("env_effective").at(
                  "CPPWORKER_CHAT_PARSE") == "0" &&
              flags.at("effective").at("chat_parse_enabled") == false &&
              flags.at("effective").at("env_effective").at(
                  "CPPWORKER_TOOLS_STREAM_CONTENT") == "0" &&
              flags.at("effective").at("tools_stream_content") == false &&
              flags.at("effective").at("history_compact") == "on" &&
              flags.at("effective").at("default_n_predict_reasoning") == 12000 &&
              flags.at("effective").at("reasoning_min_n_predict") == 2048 &&
              flags.at("effective").at("tool_loop_limit") == 7 &&
              flags.at("effective")
                      .at("reasoning_fallback_without_thinking") == false,
          "config/reload must update effective runtime/RPC/reasoning/HF/shadow/chat-parse/tools-stream/history-compact/budget/tool-loop/reasoning-fallback gates");
#if defined(_WIN32)
    _putenv_s("CPPWORKER_MAX_N_CTX", "");
    _putenv_s("CPPWORKER_TOOLS_THINKING", "");
    _putenv_s("CPPWORKER_RPC_REQUIRE_VERSION", "");
    _putenv_s("CPPWORKER_REASONING_BUDGET", "");
    _putenv_s("CPPWORKER_HF_ENDPOINT", "");
    _putenv_s("CPPWORKER_OPERATOR_LOAD_SHADOW", "");
    _putenv_s("CPPWORKER_CHAT_PARSE", "");
    _putenv_s("CPPWORKER_TOOLS_STREAM_CONTENT", "");
    _putenv_s("CPPWORKER_HISTORY_COMPACT", "");
    _putenv_s("CPPWORKER_DEFAULT_N_PREDICT_REASONING", "");
    _putenv_s("CPPWORKER_REASONING_MIN_N_PREDICT", "");
    _putenv_s("CPPWORKER_TOOL_LOOP_LIMIT", "");
    _putenv_s("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING", "");
#else
    unsetenv("CPPWORKER_MAX_N_CTX");
    unsetenv("CPPWORKER_TOOLS_THINKING");
    unsetenv("CPPWORKER_RPC_REQUIRE_VERSION");
    unsetenv("CPPWORKER_REASONING_BUDGET");
    unsetenv("CPPWORKER_HF_ENDPOINT");
    unsetenv("CPPWORKER_OPERATOR_LOAD_SHADOW");
    unsetenv("CPPWORKER_CHAT_PARSE");
    unsetenv("CPPWORKER_TOOLS_STREAM_CONTENT");
    unsetenv("CPPWORKER_HISTORY_COMPACT");
    unsetenv("CPPWORKER_DEFAULT_N_PREDICT_REASONING");
    unsetenv("CPPWORKER_REASONING_MIN_N_PREDICT");
    unsetenv("CPPWORKER_TOOL_LOOP_LIMIT");
    unsetenv("CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING");
#endif
    std::error_code remove_error;
    std::filesystem::remove(env_file, remove_error);
}

void test_runtime_http() {
    CppWorkerConfig config;
    config.build_identity = full_identity();
    config.api_token = kTestToken;
    CppWorkerState state;
    state.bridge_version = kTestBridgeVersion;

    RunningRuntime server(config, state);
    const std::uint16_t port = server.port();
    check(port != 0, "runtime did not bind an ephemeral port");

    const std::vector<std::string> health_paths{
        "/health", "/api/health", "/api/v1/cppworker/health"};
    // All four routes are public in Go: no token, a wrong Bearer token and a
    // wrong X-API-Token must all get the normal 200 response.
    const std::vector<std::vector<std::pair<std::string, std::string>>>
        credential_variants{
            {},
            {{"Authorization", "Bearer wrong-token"}},
            {{"X-API-Token", "wrong-token"}},
        };

    for (const auto& path : health_paths) {
        for (const auto& headers : credential_variants) {
            const std::string what = "public GET " + path;
            const Response health = client_request(port, http::verb::get, path, headers);
            check_health(health, kTestBridgeVersion, what);
            check_no_token_leak(health, kTestToken, what);
        }

        const Response queried =
            client_request(port, http::verb::get, path + "?probe=1");
        check_health(queried, kTestBridgeVersion, "public GET " + path + "?probe=1");
        check_no_token_leak(queried, kTestToken, "public GET " + path + "?probe=1");

        const Response post = client_request(port, http::verb::post, path);
        check(post.result() == http::status::method_not_allowed,
              "POST " + path + " must return 405");
        check(std::string(post[http::field::allow]) == "GET",
              "POST " + path + " must advertise Allow: GET");
        check_no_token_leak(post, kTestToken, "POST " + path);
    }

    const Response preflight =
        client_request(port, http::verb::options, "/api/chat", {});
    check(preflight.result() == http::status::no_content,
          "OPTIONS preflight must return 204 without auth");
    check(std::string(preflight["Access-Control-Allow-Origin"]) == "*" &&
              std::string(preflight["Access-Control-Allow-Headers"])
                      .find("X-API-Token") != std::string::npos,
          "OPTIONS preflight must expose CORS headers");
    const Response cors_get =
        client_request(port, http::verb::get, "/health", {});
    check(std::string(cors_get["Access-Control-Allow-Origin"]) == "*",
          "normal responses must include CORS headers");
    check(std::string(cors_get["X-Request-Id"]).rfind("req-", 0) == 0,
          "normal responses must echo a generated request id");

    const Response hf_search_missing =
        client_request(port, http::verb::get, "/api/hf/search", {});
    check(hf_search_missing.result() == http::status::bad_request,
          "HF search without query must return 400");
    const Response hf_files_missing =
        client_request(port, http::verb::get, "/api/hf/files", {});
    check(hf_files_missing.result() == http::status::bad_request,
          "HF files without modelId must return 400");
    const Response hf_download_missing =
        client_request(port, http::verb::post, "/api/hf/download");
    check(hf_download_missing.result() == http::status::bad_request,
          "HF download without modelId must return 400");
    const Response hf_progress_missing =
        client_request(port, http::verb::get, "/api/hf/progress", {});
    check(hf_progress_missing.result() == http::status::bad_request,
          "HF progress without modelId must return 400");
    const Response hf_cancel_missing =
        client_request(port, http::verb::post, "/api/hf/cancel");
    check(hf_cancel_missing.result() == http::status::bad_request,
          "HF cancel without modelId must return 400");
    const Response hf_downloads =
        client_request(port, http::verb::get, "/api/hf/downloads", {});
    check(hf_downloads.result() == http::status::ok,
          "HF downloads list must return 200");

    const Response crash_evidence = client_request(
        port, http::verb::get, "/api/v1/cppworker/crash-evidence",
        {{"Authorization", std::string("Bearer ") + kTestToken}});
    check(crash_evidence.result() == http::status::ok &&
              parse_json(crash_evidence, "GET crash-evidence").at("enabled") ==
                  false,
          "crash-evidence must truthfully report disabled");
    const Response reset_reload = client_request(
        port, http::verb::post, "/api/v1/cppworker/reset-reload-counter",
        {{"Authorization", std::string("Bearer ") + kTestToken}});
    check(reset_reload.result() == http::status::ok,
          "reset-reload-counter must be available with auth");
    const Response hf_cleanup_missing =
        client_request(port, http::verb::get, "/api/hf/cleanup", {});
    check(hf_cleanup_missing.result() == http::status::method_not_allowed,
          "HF cleanup must reject GET");

    // /api/version is public too, and carries the complete identity plus the
    // bridge version. Query strings are ignored for matching.
    for (const auto& headers : credential_variants) {
        const Response version =
            client_request(port, http::verb::get, "/api/version", headers);
        check(version.result() == http::status::ok,
              "public GET /api/version must return 200 without valid auth");
        check(is_json_content_type(version),
              "public GET /api/version must return application/json");
        check_identity_fields(parse_json(version, "GET /api/version"),
                              config.build_identity, kTestBridgeVersion,
                              "GET /api/version");
        check_no_token_leak(version, kTestToken, "GET /api/version");
    }

    const Response version_query =
        client_request(port, http::verb::get, "/api/version?detail=1");
    check(version_query.result() == http::status::ok,
          "GET /api/version?detail=1 must match /api/version");
    check_identity_fields(parse_json(version_query, "GET /api/version?detail=1"),
                          config.build_identity, kTestBridgeVersion,
                          "GET /api/version?detail=1");
    check_no_token_leak(version_query, kTestToken, "GET /api/version?detail=1");

    const Response version_post =
        client_request(port, http::verb::post, "/api/version");
    check(version_post.result() == http::status::method_not_allowed,
          "POST /api/version must return 405");
    check(std::string(version_post[http::field::allow]) == "GET",
          "POST /api/version must advertise Allow: GET");
    check_no_token_leak(version_post, kTestToken, "POST /api/version");

    // Engine routes are registered even with the default disabled engine:
    // public routes report 503, protected load/unload accept only a valid
    // token and then report 503, and the wrong method is a 405.
    const std::vector<std::pair<std::string, std::string>> engine_auth_headers{
        {"Authorization", std::string("Bearer ") + kTestToken}};
    const auto expect_network_engine_unavailable =
        [&](const Response& response, const std::string& what) {
            check(response.result() == http::status::service_unavailable,
                  what + ": expected 503");
            check(is_json_content_type(response),
                  what + ": expected application/json");
            const json body = parse_json(response, what);
            check(body.contains("error") && body.at("error").is_string() &&
                      body.at("error").get<std::string>().find("engine") !=
                          std::string::npos,
                  what + ": expected an explicit engine error");
            check_no_token_leak(response, kTestToken, what);
        };
    expect_network_engine_unavailable(
        client_request(port, http::verb::get, "/api/tags"),
        "GET /api/tags with disabled engine");
    expect_network_engine_unavailable(
        client_request(port, http::verb::get, "/api/show?name=tiny"),
        "GET /api/show with disabled engine");
    expect_network_engine_unavailable(
        client_request(port, http::verb::post, "/api/generate"),
        "POST /api/generate with disabled engine");
    expect_network_engine_unavailable(
        client_request(port, http::verb::post, "/api/models/load",
                       engine_auth_headers),
        "POST /api/models/load with disabled engine");
    expect_network_engine_unavailable(
        client_request(port, http::verb::post, "/api/models/unload",
                       engine_auth_headers),
        "POST /api/models/unload with disabled engine");

    check(client_request(port, http::verb::post, "/api/models/load").result() ==
              http::status::unauthorized,
          "POST /api/models/load must reject a tokenless request");
    check(client_request(port, http::verb::post, "/api/models/unload").result() ==
              http::status::unauthorized,
          "POST /api/models/unload must reject a tokenless request");

    const Response tags_wrong_method =
        client_request(port, http::verb::post, "/api/tags");
    check(tags_wrong_method.result() == http::status::method_not_allowed &&
              std::string(tags_wrong_method[http::field::allow]) == "GET",
          "POST /api/tags must return 405 with Allow: GET");
    const Response load_wrong_method =
        client_request(port, http::verb::get, "/api/models/load");
    check(load_wrong_method.result() == http::status::method_not_allowed &&
              std::string(load_wrong_method[http::field::allow]) == "POST",
          "GET /api/models/load must return 405 with Allow: POST");
    const Response generate_wrong_method =
        client_request(port, http::verb::get, "/api/generate");
    check(generate_wrong_method.result() == http::status::method_not_allowed &&
              std::string(generate_wrong_method[http::field::allow]) == "POST",
          "GET /api/generate must return 405 with Allow: POST");

    // Remaining Go surfaces stay absent in this increment. All are exact-path
    // 404s (the engine routes above are the only added surfaces).
    const std::vector<std::string> absent_paths{
        "/api/v1/cppworker/health/",
        "/api/version/",
        "/health/",
    };
    const std::vector<std::pair<std::string, std::string>> auth_headers{
        {"Authorization", std::string("Bearer ") + kTestToken}};
    for (const auto& path : absent_paths) {
        const Response absent =
            client_request(port, http::verb::get, path, auth_headers);
        check(absent.result() == http::status::not_found,
              "GET " + path + " must return 404 in this increment");
        check(parse_json(absent, "GET " + path).at("error") == "not_found",
              "GET " + path + " must use the common router 404 body");
        check_no_token_leak(absent, kTestToken, "GET " + path);
    }

    // The cppworker ApiAuth policy is per-route, not before-routing: an
    // unknown path without a token must still reach the router's 404 rather
    // than being turned into a 401.
    const Response unknown_without_token =
        client_request(port, http::verb::get, "/api/model-unknown-r1118");
    check(unknown_without_token.result() == http::status::not_found,
          "unknown paths must return 404, not 401, with cppworker auth policy");
    check_no_token_leak(unknown_without_token, kTestToken,
                        "unknown path without a token");

    const Response unknown_post =
        client_request(port, http::verb::post, "/api/version/", auth_headers);
    check(unknown_post.result() == http::status::not_found,
          "POST on an unknown path must return 404");
    check_no_token_leak(unknown_post, kTestToken, "POST on an unknown path");
}

void test_special_token_filter() {
    {
        SpecialMarkerFilter filter("{{ '<SPECIAL_10>' }}", {});
        const std::string got =
            filter.feed("<SPECIAL_10>ok<SPECIAL_30>!") + filter.flush();
        check(got == "<SPECIAL_10>ok!",
              "special filter must keep template markers and drop others");
    }
    {
        SpecialMarkerFilter filter("template without markers", {});
        std::string got;
        for (const std::string_view chunk :
             {"before <SPEC", "IAL_30", "> after"}) {
            got += filter.feed(chunk);
        }
        got += filter.flush();
        check(got == "before  after",
              "special filter must hold split placeholder chunks");
    }
    {
        SpecialMarkerFilter filter("<SPECIAL_10>", {});
        std::string got = filter.feed("<SPECIAL_");
        got += filter.feed("10>ok");
        got += filter.flush();
        check(got == "<SPECIAL_10>ok",
              "special filter must allow split template placeholder");
    }
    {
        SpecialMarkerFilter filter("template", {});
        check(filter.feed("done <") == "done " &&
                  filter.flush() == "<",
              "special filter must flush ordinary partial tail");
        SpecialMarkerFilter markup("template", {});
        check(markup.feed("<b>bold</b> <SPECIAL_x> <SPECIAL_7>") +
                      markup.flush() ==
                  "<b>bold</b> <SPECIAL_x> ",
              "special filter must leave ordinary markup intact");
    }
    {
        SpecialMarkerFilter filter(
            "{{ '<|im_start|>' }}",
            {"<|im_end|>", "<|endoftext|>"});
        const std::string got =
            filter.feed("a<|im_start|>b<|im_end|>c<|endoftext|>") +
            filter.flush();
        check(got == "a<|im_start|>bc",
              "special filter must drop unreferenced named control tokens");
    }
    {
        SpecialMarkerFilter filter("template", {"<|im_end|>"});
        std::string got = filter.feed("before <|im_");
        got += filter.feed("end|> after");
        got += filter.flush();
        check(got == "before  after",
              "special filter must hold split named control tokens");
    }
    {
        SpecialMarkerFilter filter("{{ '<|im_start|>' }}",
                                   {"<|", "<|im_start|>"});
        const std::string got =
            filter.feed("x<|im_start|>y") + filter.flush();
        check(got == "x<|im_start|>y",
              "special filter must not split an allowed protocol token");
    }
}

void test_fallback_tool_calls() {
    const auto json_call = parse_fallback_tool_calls(
        "<|im_start|>assistant\n<tool_call>\n"
        "{\"name\": \"get_weather\", \"arguments\": {\"city\": \"Paris\"}}\n"
        "</tool_call>");
    check(json_call.parsed && json_call.tool_calls.size() == 1 &&
              json_call.tool_calls[0].name == "get_weather" &&
              json_call.text.empty(),
          "fallback JSON tool_call must parse and strip service markup");
    if (!json_call.tool_calls.empty()) {
        const json arguments =
            json::parse(json_call.tool_calls[0].arguments, nullptr, false);
        check(!arguments.is_discarded() &&
                  arguments.value("city", "") == "Paris",
              "fallback JSON tool_call arguments");
    }

    const auto xml_call = parse_fallback_tool_calls(
        "<think>\n\n</think>\n\n<tool_call>\n<function=get_weather>\n"
        "<parameter=city>\nParis\n</parameter>\n</function>\n</tool_call>");
    check(xml_call.parsed && xml_call.tool_calls.size() == 1 &&
              xml_call.tool_calls[0].name == "get_weather" &&
              xml_call.text.find("<think>") != std::string::npos,
          "fallback XML tool_call must parse and preserve reasoning tags");
    if (!xml_call.tool_calls.empty()) {
        const json arguments =
            json::parse(xml_call.tool_calls[0].arguments, nullptr, false);
        check(!arguments.is_discarded() &&
                  arguments.value("city", "") == "Paris",
              "fallback XML tool_call arguments");
    }

    const auto plain = parse_fallback_tool_calls("plain answer");
    check(!plain.parsed && plain.tool_calls.empty() &&
              plain.text == "plain answer",
          "plain text must not be treated as a tool call");
}

} // namespace

void test_operator_load_advisor() {
    using ol::adapters::cppworker::OperatorAdvisorBudget;
    using ol::adapters::cppworker::OperatorAdvisorModel;
    using ol::adapters::cppworker::recommend_operator_load;

    OperatorAdvisorModel dense;
    dense.moe = false;
    dense.size_bytes = 1024ull * 1024ull * 1024ull;
    dense.n_layers = 4;
    OperatorAdvisorBudget budget{16ull * 1024ull * 1024ull * 1024ull,
                                 32ull * 1024ull * 1024ull * 1024ull};
    const auto dense_result =
        recommend_operator_load(dense, budget, 2048, "f16", 0);
    check(dense_result.estimated && dense_result.local_fit &&
              !dense_result.n_cpu_moe.has_value() &&
              dense_result.reason.find("MoE") != std::string::npos,
          "advisor must mark dense models as not requiring operatorLoad");

    OperatorAdvisorModel moe;
    moe.moe = true;
    moe.size_bytes = 4ull * 1024ull * 1024ull * 1024ull;
    moe.n_layers = 10;
    moe.n_heads = 32;
    moe.n_kv_heads = 8;
    moe.key_length = 64;
    moe.value_length = 64;
    const auto roomy =
        recommend_operator_load(moe, budget, 2048, "f16", 0);
    check(roomy.estimated && roomy.local_fit && roomy.n_cpu_moe &&
              *roomy.n_cpu_moe == 0 && roomy.recommended_load_mode == "auto",
          "advisor must choose GPU residency when the budget is ample");

    OperatorAdvisorBudget tight{3500ull * 1024ull * 1024ull,
                                8ull * 1024ull * 1024ull * 1024ull};
    const auto tight_result =
        recommend_operator_load(moe, tight, 2048, "f16", 0);
    check(tight_result.estimated && tight_result.n_cpu_moe &&
              *tight_result.n_cpu_moe > 0 &&
              tight_result.recommended_load_mode == "none",
          "advisor must recommend nCpuMoe when VRAM is tight");

    const auto no_budget = recommend_operator_load(
        moe, OperatorAdvisorBudget{}, 2048, "f16", 0);
    check(!no_budget.estimated && !no_budget.local_fit &&
              no_budget.warnings.size() == 1,
          "advisor must stay degraded without a VRAM/RAM budget");

    OperatorAdvisorModel mtp = moe;
    mtp.nextn_layers = 1;
#if defined(_WIN32)
    _putenv_s("CPPWORKER_ENABLE_MTP", "1");
#else
    setenv("CPPWORKER_ENABLE_MTP", "1", 1);
#endif
    const auto mtp_result =
        recommend_operator_load(mtp, budget, 2048, "f16", 0);
    check(mtp_result.estimated && mtp_result.local_fit &&
              mtp_result.budget.count("mtpReserveMb") == 1 &&
              mtp_result.budget.at("mtpReserveMb") == 256,
          "advisor MTP reserve must add 256 MiB to the fit estimate");
#if defined(_WIN32)
    _putenv_s("CPPWORKER_ENABLE_MTP", "");
#else
    unsetenv("CPPWORKER_ENABLE_MTP");
#endif
}

void test_model_import() {
    const auto temp_dir =
        std::filesystem::temp_directory_path() / "ol-cppworker-import-test";
    std::error_code cleanup_error;
    std::filesystem::remove_all(temp_dir, cleanup_error);
    std::filesystem::create_directories(temp_dir);
    CppWorkerConfig config;
    config.api_token = kTestToken;
    config.engine.models_dir = temp_dir.string();
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    const auto post = [&](const std::string& target,
                          const std::string& body) {
        Request request{http::verb::post, target, 11};
        request.set(http::field::host, "127.0.0.1");
        request.set(http::field::authorization,
                    std::string("Bearer ") + kTestToken);
        request.body() = body;
        return request;
    };
    std::string body = "GGUF";
    body.append(4, '\0');
    body[4] = 3;  // version 3
    body.append(16, '\0');
    const std::string sha =
        "a4e5e156ddec27e286f75328784d7106b60a4eb1d246e950a001a3f944fbda99";
    Response response = router.handle(post(
        "/api/models/import?filename=tiny-import.gguf&size=24&sha256=" + sha,
        body));
    check(response.result() == http::status::ok,
          "POST /api/models/import must return 200");
    const json imported = parse_json(response, "POST /api/models/import");
    check(imported.at("filename") == "tiny-import.gguf" &&
              imported.at("sizeBytes") == body.size() &&
              imported.at("sha256") == sha,
          "import response must report filename/size/sha256");
    std::ifstream input(temp_dir / "tiny-import.gguf", std::ios::binary);
    const std::string stored((std::istreambuf_iterator<char>(input)),
                             std::istreambuf_iterator<char>());
    check(stored == body, "imported file bytes must match the request body");
    response = router.handle(post(
        "/api/models/import?filename=tiny-import.gguf", body));
    check(response.result() == http::status::conflict &&
              parse_json(response, "duplicate import").at("code") ==
                  "model_exists",
          "duplicate import without overwrite must return 409 model_exists");
    std::string body2 = body;
    body2[4] = 2;  // version 2 is also a valid header
    response = router.handle(post(
        "/api/models/import?filename=bad.gguf", body2));
    check(response.result() == http::status::ok &&
              std::filesystem::exists(temp_dir / "bad.gguf"),
          "second import must create its own file");
    response = router.handle(post(
        "/api/models/import?filename=..%2Fevil.gguf", body));
    check(response.result() == http::status::bad_request &&
              parse_json(response, "traversal import").at("code") ==
                  "invalid_filename",
          "path traversal import must be rejected");
    response = router.handle(post(
        "/api/models/import?filename=size.gguf&size=2", body));
    check(response.result() == http::status::bad_request &&
              parse_json(response, "size mismatch import").at("code") ==
                  "size_mismatch" &&
              !std::filesystem::exists(temp_dir / "size.gguf") &&
              !std::filesystem::exists(temp_dir / "size.gguf.importing"),
          "size mismatch import must remove the temp file");
    response = router.handle(post(
        "/api/models/import?filename=sha.gguf&sha256=deadbeef", body));
    check(response.result() == http::status::bad_request &&
              parse_json(response, "sha mismatch import").at("code") ==
                  "sha256_mismatch" &&
              !std::filesystem::exists(temp_dir / "sha.gguf") &&
              !std::filesystem::exists(temp_dir / "sha.gguf.importing"),
          "sha mismatch import must remove the temp file");
    response = router.handle(post(
        "/api/models/import?filename=not-gguf.gguf", "not-a-gguf-file"));
    check(response.result() == http::status::bad_request &&
              parse_json(response, "invalid gguf import").at("code") ==
                  "invalid_gguf" &&
              !std::filesystem::exists(temp_dir / "not-gguf.gguf"),
          "non-GGUF upload must be rejected before creating a file");
    response = router.handle(post(
        "/api/models/import?filename=bad.gguf&overwrite=1", body));
    check(response.result() == http::status::ok,
          "overwrite import must return 200");
    std::ifstream replaced(temp_dir / "bad.gguf", std::ios::binary);
    const std::string replaced_body(
        (std::istreambuf_iterator<char>(replaced)),
        std::istreambuf_iterator<char>());
    check(replaced_body == body,
          "overwrite import must replace the existing file");
    std::filesystem::remove_all(temp_dir, cleanup_error);
}

void test_identity_file_loader() {
    using ol::adapters::cppworker::load_build_identity_file;
    const std::string payload =
        R"({"service":"cppworker","version":"r1252-test","image_tag":"gpu-r1252","commit":"abc1234","commit_full":"abc1234def5678abc1234def5678abc1234def56","commit_date":"2026-12-28T00:00:00Z","build_date":"2026-12-28T01:00:00Z","author":"Build Bot","llama_commit":"cd2112da81","llama_date":"2026-12-19","rpc_proto":"12.0.0"})";
    const auto path = std::filesystem::temp_directory_path() /
                      "cppworker-identity-loader-test.json";
    {
        std::ofstream out(path, std::ios::binary | std::ios::trunc);
        out << payload;
    }
    CppWorkerBuildIdentity identity;
    std::string error;
    check(load_build_identity_file(path.string(), identity, &error),
          "identity loader must accept the Go manifest: " + error);
    check(identity.service == "cppworker" &&
              identity.version == "r1252-test" &&
              identity.image_tag == "gpu-r1252" &&
              identity.commit == "abc1234" &&
              identity.commit_full ==
                  "abc1234def5678abc1234def5678abc1234def56" &&
              identity.author == "Build Bot" &&
              identity.llama_commit == "cd2112da81" &&
              identity.llama_date == "2026-12-19" &&
              identity.rpc_proto == "12.0.0",
          "identity loader must copy every manifest field");
    check(identity.identity_digest ==
              "sha256:1daec90833e66d0c50c94cc2ea4fd4e243ce81f6dff6636ae23b46fe99be05ad",
          "identity digest must be SHA-256 of the raw manifest bytes");
    {
        std::string dirty_payload = payload;
        dirty_payload.replace(dirty_payload.find("\"commit\":\"abc1234\""),
                              std::string("\"commit\":\"abc1234\"").size(),
                              "\"commit\":\"abc1234-dirty\"");
        std::ofstream out(path, std::ios::binary | std::ios::trunc);
        out << dirty_payload;
    }
    CppWorkerBuildIdentity dirty;
    check(load_build_identity_file(path.string(), dirty, &error),
          "identity loader must accept a dirty commit stamp");
    check(dirty.commit == "abc1234-dirty",
          "R1238 dirty commit suffix must be preserved");
    {
        std::ofstream out(path, std::ios::binary | std::ios::trunc);
        out << "{not json";
    }
    CppWorkerBuildIdentity invalid;
    check(!load_build_identity_file(path.string(), invalid, &error),
          "identity loader must reject invalid JSON");
    check(!error.empty(), "identity loader must report an error");
    std::error_code ignored;
    std::filesystem::remove(path, ignored);
}

void test_nested_tool_argument_coercion() {
    const std::string schema =
        R"({"type":"object","properties":{"files":{"type":"array","items":{"type":"object","properties":{"path":{"type":"string"},"start_line":{"anyOf":[{"type":"integer"},{"type":"null"}]},"enabled":{"type":"boolean"}}}}}})";
    const std::string raw =
        R"({"files":[{"path":"x","start_line":"3","enabled":"true"}]})";
    const nlohmann::json coerced = nlohmann::json::parse(
        ol::adapters::cppworker::coerce_nested_tool_arguments_r1253(raw,
                                                                     schema));
    check(coerced.at("files").at(0).at("start_line") == 3,
          "R1253 numeric string below top level must become an integer");
    check(coerced.at("files").at(0).at("enabled") == true,
          "R1253 boolean string below top level must become boolean");
    check(coerced.at("files").at(0).at("path") == "x",
          "R1253 string field must stay untouched");

    const std::string ambiguous_schema =
        R"({"type":"object","properties":{"value":{"anyOf":[{"type":"string"},{"type":"integer"}]}}})";
    const nlohmann::json ambiguous = nlohmann::json::parse(
        ol::adapters::cppworker::coerce_nested_tool_arguments_r1253(
            R"({"value":"1"})", ambiguous_schema));
    check(ambiguous.at("value").is_string() &&
              ambiguous.at("value") == "1",
          "R1253 anyOf string+integer must preserve an already-valid string");

    const nlohmann::json invalid = nlohmann::json::parse(
        ol::adapters::cppworker::coerce_nested_tool_arguments_r1253(
            R"({"value":"abc"})", ambiguous_schema));
    check(invalid.at("value").is_string() &&
              invalid.at("value") == "abc",
          "R1253 non-numeric value must remain for the explicit validator");
}

int main() {
    test_config_state_and_direct_routes();
    test_config_reload();
    test_runtime_http();
    test_special_token_filter();
    test_fallback_tool_calls();
    test_model_import();
    test_identity_file_loader();
    test_nested_tool_argument_coercion();
    std::cout << "PASS: cppworker health aliases, version identity and public routes\n";
    return 0;
}
