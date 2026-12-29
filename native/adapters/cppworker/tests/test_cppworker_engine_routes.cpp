#include "ol/adapters/cppworker/cppworker_adapter.hpp"
#include "native_kv_plan_test.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

#include <filesystem>

#include <chrono>
#include <fstream>
#include <condition_variable>
#include <cstdint>
#include <cstdlib>
#include <iostream>
#include <mutex>
#include <string>
#include <thread>
#include <utility>
#include <variant>
#include <vector>

namespace {

using json = nlohmann::json;
using ol::adapters::cppworker::CppWorkerAdapter;
using ol::adapters::cppworker::CppWorkerConfig;
using ol::adapters::cppworker::CppWorkerState;
using ol::adapters::cppworker::make_api_auth;
using ol::worker_runtime::ApiAuth;
using ol::worker_runtime::AsyncResponse;
using ol::worker_runtime::DispatchResult;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::Router;
namespace http = boost::beast::http;
namespace beast = boost::beast;
namespace asio = boost::asio;

constexpr char kToken[] = "engine-route-secret";
constexpr char kBridgeVersion[] = "test-bridge-version";

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

void check(bool condition, const std::string& why) {
    if (!condition) {
        fail(why);
    }
}

using HeaderList = std::vector<std::pair<std::string, std::string>>;

HeaderList bearer_headers() {
    return {{"Authorization", std::string("Bearer ") + kToken}};
}

HeaderList x_api_token_headers() {
    return {{"X-API-Token", kToken}};
}

Request make_request(http::verb method, const std::string& target,
                     const std::string& body = {},
                     const HeaderList& headers = {}) {
    Request request{method, target, 11};
    request.set(http::field::host, "127.0.0.1");
    for (const auto& header : headers) {
        request.set(header.first, header.second);
    }
    if (!body.empty()) {
        request.set(http::field::content_type, "application/json");
        request.body() = body;
        request.prepare_payload();
    }
    return request;
}

Response call(Router& router, http::verb method, const std::string& target,
              const std::string& body = {},
              const HeaderList& headers = {}) {
    Request request = make_request(method, target, body, headers);
    DispatchResult result = router.dispatch(request);
    if (auto* response = std::get_if<Response>(&result)) {
        return std::move(*response);
    }
    if (auto* async = std::get_if<AsyncResponse>(&result)) {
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
        if (!cv.wait_for(lock, std::chrono::seconds(10),
                         [&] { return done; })) {
            fail("timed out waiting for an async route response");
        }
        return std::move(response);
    }
    fail("unexpected non-Response dispatch result");
}

Response post_json(Router& router, const std::string& target, const json& body,
                   const HeaderList& headers = {}) {
    return call(router, http::verb::post, target, body.dump(), headers);
}

json parse_json(const Response& response, const std::string& what) {
    try {
        return json::parse(response.body());
    } catch (const std::exception& error) {
        fail(what + ": response body is not valid JSON: " + error.what());
    }
}

void expect_status(const Response& response, http::status expected,
                   const std::string& what) {
    check(response.result() == expected,
          what + ": expected HTTP " + std::to_string(static_cast<int>(expected)) +
              ", got " + std::to_string(static_cast<int>(response.result())));
    const std::string content_type(response[http::field::content_type]);
    check(content_type.rfind("application/json", 0) == 0,
          what + ": expected application/json");
}

void expect_error(const Response& response, http::status expected,
                  const std::string& what, const std::string& contains = {}) {
    expect_status(response, expected, what);
    const json body = parse_json(response, what);
    check(body.contains("error") && body.at("error").is_string(),
          what + ": error body must carry an error string");
    if (!contains.empty()) {
        check(body.at("error").get<std::string>().find(contains) !=
                  std::string::npos,
              what + ": error should contain '" + contains + "', got: " +
                  body.at("error").get<std::string>());
    }
}

void check_no_token_leak(const Response& response, const std::string& what) {
    check(response.body().find(kToken) == std::string::npos,
          what + ": response body leaked the API token");
    for (const auto& field : response) {
        check(field.name_string().find(kToken) == std::string::npos &&
                  field.value().find(kToken) == std::string::npos,
              what + ": response header leaked the API token");
    }
}

void check_health(const Response& response, bool loaded,
                  const std::string& loaded_model,
                  const std::string& engine_version, const std::string& what) {
    expect_status(response, http::status::ok, what);
    const json body = parse_json(response, what);
    check(body.size() == 3, what + ": health must have status, version, engine");
    check(body.at("status") == "ok", what + ": status must be ok");
    check(body.at("version") == engine_version,
          what + ": health version must be the real engine version");
    const json& engine = body.at("engine");
    check(engine.at("available") == true,
          what + ": enabled engine must be available");
    check(engine.at("loaded") == loaded, what + ": loaded state mismatch");
    check(engine.at("state") == (loaded ? "loaded" : "unloaded"),
          what + ": state mismatch");
    check(engine.at("loaded_model") == loaded_model,
          what + ": loaded_model mismatch");
}

void check_version_identity(Router& router) {
    const Response version =
        call(router, http::verb::get, "/api/version");
    expect_status(version, http::status::ok, "GET /api/version");
    const json body = parse_json(version, "GET /api/version");
    check(body.at("version") == kBridgeVersion,
          "/api/version must keep the bridge/build version");
}

CppWorkerConfig engine_config(const std::string& model_path,
                              const std::string& eos_path) {
    CppWorkerConfig config;
    config.build_identity.service = "cppworker";
    config.build_identity.version = "r261225-test";
    config.build_identity.commit = "abc1234";
    config.api_token = kToken;

    config.engine.enabled = true;
    config.engine.models = {
        {"tiny", model_path},
        {"tiny-eos", eos_path},
        {"broken", model_path + ".missing"},
    };
    config.engine.models_dir =
        std::filesystem::path(model_path).parent_path().string();
    config.engine.default_model = "tiny";
    config.engine.n_ctx = 256;
    config.engine.n_batch = 16;
    config.engine.n_ubatch = 8;
    config.engine.n_seq_max = 1;
    config.engine.n_threads = 1;
    config.engine.n_threads_batch = 1;
    config.engine.default_max_tokens = 8;
    return config;
}

class ProfileFakeServer {
public:
    explicit ProfileFakeServer(std::string body) : body_(std::move(body)) {
        const asio::ip::tcp::endpoint endpoint(
            asio::ip::make_address("127.0.0.1"), 0);
        acceptor_.open(endpoint.protocol());
        acceptor_.set_option(asio::ip::tcp::acceptor::reuse_address(true));
        acceptor_.bind(endpoint);
        acceptor_.listen();
        port_ = acceptor_.local_endpoint().port();
        thread_ = std::thread([this] { serve_once(); });
    }

    ~ProfileFakeServer() {
        boost::system::error_code error;
        acceptor_.close(error);
        if (thread_.joinable()) thread_.join();
    }

    ProfileFakeServer(const ProfileFakeServer&) = delete;
    ProfileFakeServer& operator=(const ProfileFakeServer&) = delete;

    std::uint16_t port() const noexcept { return port_; }

private:
    void serve_once() {
        asio::ip::tcp::socket socket(io_);
        boost::system::error_code error;
        acceptor_.accept(socket, error);
        if (error) return;
        beast::flat_buffer buffer;
        http::request<http::string_body> request;
        http::read(socket, buffer, request, error);
        if (error) return;
        http::response<http::string_body> response{http::status::ok, 11};
        response.set(http::field::content_type, "application/json");
        response.body() = body_;
        response.prepare_payload();
        http::write(socket, response, error);
        socket.shutdown(asio::ip::tcp::socket::shutdown_both, error);
    }

    asio::io_context io_;
    asio::ip::tcp::acceptor acceptor_{io_};
    std::thread thread_;
    std::string body_;
    std::uint16_t port_ = 0;
};

void test_profile_disabled(const std::string& model_path,
                           const std::string& eos_path) {
    ProfileFakeServer balancer(
        R"({"models":{"tiny_llama":{"disabled":true}},"total":1})");
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.registration.api_token = "profile-token";
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer.port());
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/models/load",
                                  json{{"name", "tiny"}}, bearer_headers());
    expect_error(response, http::status::forbidden,
                 "profile disabled load", "disabled by profile");
    adapter.stop();
}

void test_profile_ignore_defaults(const std::string& model_path,
                                  const std::string& eos_path) {
    ProfileFakeServer balancer(
        R"({"models":{"tiny_llama":{"contextLength":128,"batchSize":32,)"
        R"("ignoreDefaults":true}},"total":1})");
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.registration.api_token = "profile-token";
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer.port());
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/models/load",
                                  json{{"name", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok,
                  "profile ignoreDefaults load");
    check(!parse_json(response, "profile ignoreDefaults load")
                  .at("applied")
                  .contains("contextSize"),
          "ignoreDefaults profile must not inject load defaults");
    adapter.stop();
}

void test_profile_slot_plan(const std::string& model_path,
                            const std::string& eos_path) {
    ProfileFakeServer balancer(
        R"({"models":{"tiny_llama":{"batchSize":32,)"
        R"("slotPlan":{"version":1,"total_ctx":256,)"
        R"("classes":[{"name":"default","count":1,"ctx":256}]}}},)"
        R"("total":1})");
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.registration.api_token = "profile-token";
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer.port());
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/models/load",
                                  json{{"name", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok,
                  "profile single-slot slotPlan load");
    const json loaded = parse_json(response, "profile single-slot slotPlan load");
    check(loaded.at("applied").at("contextSize") == 256 &&
              loaded.at("applied").at("parallel") == 1 &&
              loaded.at("applied").at("batchSize") == 32,
          "profile single-slot slotPlan must map to contextSize=256/parallel=1");
    adapter.stop();
}

void test_profile_multi_slot_plan(const std::string& model_path,
                                  const std::string& eos_path) {
    ProfileFakeServer balancer(
        R"({"models":{"tiny_llama":{"batchSize":32,"ignoreDefaults":true,)"
        R"("slotPlan":{"version":1,"total_ctx":512,)"
        R"("classes":[{"name":"agent","count":1,"ctx":256},)"
        R"({"name":"chat","count":1,"ctx":256}]}}},)"
        R"("total":1})");
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.registration.api_token = "profile-token";
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer.port());
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/models/load",
                                  json{{"name", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok, "profile multi-class slotPlan load");
    const json loaded = parse_json(response, "profile multi-class slotPlan load");
    check(loaded.at("applied").at("contextSize") == 256 &&
              loaded.at("applied").at("parallel") == 1,
          "multi-class slotPlan primary context must use the max class ctx");
    response = call(router, http::verb::get, "/api/models");
    expect_status(response, http::status::ok, "models after multi-class slotPlan");
    const json models = parse_json(response, "models after multi-class slotPlan");
    check(models.at("models").at(0).contains("slot_plan") &&
              models.at("models").at(0).at("slot_classes").size() == 2 &&
              models.at("models").at(0).at("slot_plan_active_slots") == 2 &&
              models.at("models").at(0).at("max_slots") == 2 &&
              models.at("models").at(0).at("batched_parallel") == true,
          "model card must expose two real slotPlan slots and max_slots=2");
    response = call(router, http::verb::get, "/api/v1/cppworker/config");
    expect_status(response, http::status::ok, "config after multi-class slotPlan");
    const json runtime = parse_json(response, "config after multi-class slotPlan");
    check(runtime.contains("loaded_models") &&
              runtime.at("loaded_models").at(0).at("slot_classes").size() == 2,
          "runtime config loaded_models must expose slotPlan classes");
    check(runtime.contains("outputBudget") &&
              runtime.at("outputBudget").at("reasoningDefault") == 8192 &&
              runtime.at("outputBudget").at("ceiling") == 16384 &&
              runtime.at("loaded_models").at(0).at("default_num_predict") > 0,
          "runtime config must expose outputBudget and per-model budget");
    response = call(router, http::verb::get, "/api/info");
    expect_status(response, http::status::ok, "info after multi-class slotPlan");
    const json info = parse_json(response, "info after multi-class slotPlan");
    check(info.contains("slot_plans") &&
              info.at("slot_plans").at("tiny").at("classes").size() == 2 &&
              info.contains("max_n_ctx") &&
              info.at("scheduler_slots") == 2 &&
              info.contains("in_flight_requests") &&
              info.contains("queue_depth"),
          "info must expose slotPlans, max_n_ctx, scheduler_slots=2 and occupancy");
    response = call(router, http::verb::get, "/health");
    expect_status(response, http::status::ok, "health after multi-class slotPlan");
    const json health =
        parse_json(response, "health after multi-class slotPlan");
    check(health.contains("slot_plans") &&
              health.at("slot_plans").at("tiny").at("classes").size() == 2,
          "health must expose loaded slotPlan classes");
    adapter.stop();
}

void test_profile_lazy_load(const std::string& model_path,
                            const std::string& eos_path) {
    ProfileFakeServer balancer(
        R"({"models":{"tiny_llama":{"contextLength":128,"batchSize":32,)"
        R"("numGpuLayers":0,"flashAttn":true,"useMmap":true,"numa":false,)"
        R"("enableReasoning":true,"kvCacheType":"f16",)"
        R"("operatorLoad":{"nCpuMoe":0,"moeCacheMib":0,"mtp":false}}},)"
        R"("total":1})");
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.registration.api_token = "profile-token";
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer.port());
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(
        router, "/api/generate",
        json{{"model", "tiny"},
             {"prompt", "a"},
             {"stream", false},
             {"max_tokens", 1}});
    expect_status(response, http::status::ok,
                  "profile lazy auto-load generate");
    response = call(router, http::verb::get, "/api/show?name=tiny");
    expect_status(response, http::status::ok, "profile lazy auto-load show");
    check(parse_json(response, "profile lazy auto-load show")
                  .at("metadata")
                  .at("n_batch") == 32,
          "lazy auto-load must apply profile defaults");
    adapter.stop();
}

void test_profile_lazy_operator_validation(const std::string& model_path,
                                            const std::string& eos_path) {
    ProfileFakeServer balancer(
        R"({"models":{"tiny_llama":{"operatorLoad":{"nCpuMoe":1}}},"total":1})");
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.registration.api_token = "profile-token";
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer.port());
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    const Response response = post_json(
        router, "/api/generate",
        json{{"model", "tiny"},
             {"prompt", "a"},
             {"stream", false},
             {"max_tokens", 1}});
    expect_status(response, http::status::bad_request,
                  "lazy profile invalid operatorLoad must be rejected");
    check(parse_json(response, "lazy profile invalid operatorLoad")
                  .at("error")
                  .get<std::string>()
                  .find("requires a MoE model") != std::string::npos,
          "lazy profile invalid operatorLoad must report capability mismatch");
    adapter.stop();
}

void test_profile_lazy_shadow(const std::string& model_path,
                              const std::string& eos_path) {
    ProfileFakeServer balancer(
        R"({"models":{"tiny_llama":{"operatorLoad":{"mtp":false}}},"total":1})");
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.registration.api_token = "profile-token";
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer.port());
#if defined(_WIN32)
    _putenv_s("CPPWORKER_OPERATOR_LOAD_SHADOW", "1");
#else
    setenv("CPPWORKER_OPERATOR_LOAD_SHADOW", "1", 1);
#endif
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(
        router, "/api/generate",
        json{{"model", "tiny"},
             {"prompt", "a"},
             {"stream", false},
             {"max_tokens", 1}});
    expect_status(response, http::status::ok,
                  "lazy shadow profile auto-load generate");
    response = call(router, http::verb::get, "/api/model?name=tiny");
    expect_status(response, http::status::ok, "lazy shadow model card");
    check(!parse_json(response, "lazy shadow model card").contains(
              "operator_load"),
          "lazy shadow must drop profile operatorLoad from loaded options");
    adapter.stop();
#if defined(_WIN32)
    _putenv_s("CPPWORKER_OPERATOR_LOAD_SHADOW", "");
#else
    unsetenv("CPPWORKER_OPERATOR_LOAD_SHADOW");
#endif
}

void test_profile_sync(const std::string& model_path,
                       const std::string& eos_path) {
    ProfileFakeServer balancer(
        R"({"models":{"tiny_llama":{"contextLength":128,"batchSize":32,)"
        R"("numGpuLayers":0,"flashAttn":true,"useMmap":true,"numa":false,)"
        R"("enableReasoning":true,"kvCacheType":"f16",)"
        R"("operatorLoad":{"nCpuMoe":0,"moeCacheMib":0,"mtp":false}}},)"
        R"("total":1})");
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.registration.api_token = "profile-token";
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer.port());
    config.engine.n_ctx = 256;
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/models/load",
                                  json{{"name", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok, "profile sync load");
    const json loaded = parse_json(response, "profile sync load");
    check(loaded.at("applied").contains("contextSize") &&
              loaded.at("applied").at("contextSize") == 128 &&
              loaded.at("applied").at("batchSize") == 32 &&
              loaded.at("applied").at("numa") == false &&
              loaded.at("applied").at("enableReasoning") == true &&
              loaded.at("applied").at("operatorLoad").at("nCpuMoe") == 0 &&
              loaded.at("applied").at("operatorLoad").at("mtp") == false,
          "profile defaults must be applied to load options");
    response = call(router, http::verb::get, "/api/show?name=tiny");
    expect_status(response, http::status::ok, "profile sync show");
    const json profile_show = parse_json(response, "profile sync show");
    check(profile_show.at("metadata").at("n_batch") == 32 &&
              profile_show.at("metadata").at("n_ctx") >= 128,
          "profile batch/context must reach loaded model metadata");
    response = call(router, http::verb::get,
                    "/api/models/effective?model=tiny");
    expect_status(response, http::status::ok, "profile sync effective");
    check(parse_json(response, "profile sync effective")
                  .at("profile")
                  .at("contextLength") == 128,
          "effective endpoint must expose the cached profile");
    adapter.stop();
}

void test_available_engine(const std::string& model_path,
                           const std::string& eos_path) {
    const CppWorkerConfig config = engine_config(model_path, eos_path);
    CppWorkerState state;
    state.bridge_version = kBridgeVersion;

    CppWorkerAdapter adapter(config, state);
    const ApiAuth auth = make_api_auth(config);
    Router router;
    adapter.register_routes(router, auth);
    adapter.start();

    const Response initial_health = call(router, http::verb::get, "/health");
    expect_status(initial_health, http::status::ok, "initial GET /health");
    const json initial_health_json =
        parse_json(initial_health, "initial GET /health");
    check(initial_health_json.size() == 3,
          "initial health must have status, version, engine");
    const std::string engine_version =
        initial_health_json.at("version").get<std::string>();
    check(!engine_version.empty() && engine_version != "initializing" &&
              engine_version != kBridgeVersion,
          "health must report the real engine version, not the state fallback");
    check_health(initial_health, false, "", engine_version,
                 "initial GET /health");
    check_no_token_leak(initial_health, "initial GET /health");
    check_version_identity(router);

    Response response = call(router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok, "GET /api/tags before load");
    json tags = parse_json(response, "GET /api/tags before load");
    check(tags.at("models").size() == 3,
          "/api/tags must list all configured models");
    bool found_tiny = false;
    bool found_eos = false;
    bool found_broken = false;
    for (const auto& model : tags.at("models")) {
        const std::string name = model.at("name").get<std::string>();
        check(model.at("model") == name, "/api/tags model alias must match name");
        check(model.at("loaded") == false,
              "/api/tags must report all models unloaded initially");
        check(model.at("state") == "unloaded",
              "/api/tags must report explicit unloaded state");
        if (name == "tiny") {
            found_tiny = true;
            check(model.at("default") == true,
                  "default model must be marked in /api/tags");
        } else if (name == "tiny-eos") {
            found_eos = true;
        } else if (name == "broken") {
            found_broken = true;
        }
    }
    check(found_tiny && found_eos && found_broken,
          "/api/tags must include tiny, tiny-eos and broken");
    const json tag_details = parse_json(response, "/api/tags details");
    for (const auto& model : tag_details.at("models")) {
        if (model.at("name") != "tiny") continue;
        check(model.at("digest").get<std::string>().rfind("sha256:", 0) == 0 &&
                  model.contains("modified_at") &&
                  model.at("details").at("format") == "gguf" &&
                  model.at("details").at("quantization_level").is_string() &&
                  model.at("details").at("parameter_size").is_string(),
              "/api/tags must expose digest and GGUF details");
    }
    check(response.body().find(model_path) == std::string::npos,
          "/api/tags must not expose the local model path");
    check_no_token_leak(response, "GET /api/tags before load");

    response = call(router, http::verb::get, "/api/show?name=tiny");
    expect_status(response, http::status::ok, "GET /api/show unloaded");
    json show = parse_json(response, "GET /api/show unloaded");
    check(show.at("name") == "tiny", "/api/show name");
    check(show.at("loaded") == false, "/api/show unloaded flag");
    check(show.at("state") == "unloaded", "/api/show unloaded state");
    check(show.at("default") == true, "/api/show default flag");
    check(show.at("digest").get<std::string>().rfind("sha256:", 0) == 0 &&
              show.contains("modified_at") &&
              show.at("details").at("format") == "gguf",
          "/api/show must expose digest/modified_at/details");
    check(!show.contains("metadata"),
          "/api/show must not invent runtime metadata for an unloaded model");
    check_no_token_leak(response, "GET /api/show unloaded");

    response = call(router, http::verb::get, "/api/show?model=tiny-eos");
    expect_status(response, http::status::ok, "GET /api/show model alias");
    check(parse_json(response, "GET /api/show model alias").at("name") ==
              "tiny-eos",
          "/api/show must accept the model query alias");

    response = call(router, http::verb::get, "/api/show");
    expect_status(response, http::status::ok, "GET /api/show default");
    check(parse_json(response, "GET /api/show default").at("name") == "tiny",
          "/api/show must use the configured default model when no name is sent");

    expect_error(call(router, http::verb::get, "/api/show?name=nope"),
                 http::status::not_found, "GET /api/show unknown",
                 "model not found");

    expect_status(post_json(router, "/api/models/load", json{{"name", "tiny"}}),
                  http::status::unauthorized,
                  "POST /api/models/load without auth");
    expect_status(post_json(router, "/api/models/load", json{{"name", "tiny"}},
                            {{"Authorization", "Bearer wrong"}}),
                  http::status::unauthorized,
                  "POST /api/models/load with wrong auth");

    response = post_json(router, "/api/models/load", json{{"model", "tiny"}},
                         bearer_headers());
    expect_status(response, http::status::ok, "POST /api/models/load");
    json loaded = parse_json(response, "POST /api/models/load");
    check(loaded.at("status") == "loaded", "load status must be loaded");
    check(loaded.at("name") == "tiny" && loaded.at("model") == "tiny",
          "load response must identify the model");
    check_no_token_leak(response, "POST /api/models/load");

    response = post_json(router, "/api/models/load", json{{"name", "tiny"}},
                         bearer_headers());
    expect_status(response, http::status::ok, "POST /api/models/load again");
    check(parse_json(response, "POST /api/models/load again").at("status") ==
              "already_loaded",
          "loading the loaded model must be idempotent");

    expect_error(post_json(router, "/api/models/load",
                           json{{"name", "tiny-eos"}}, bearer_headers()),
                 http::status::conflict, "load second model", "already loaded");

    check_health(call(router, http::verb::get, "/health"), true, "tiny",
                 engine_version, "GET /health loaded");

    response = call(router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok, "GET /api/tags loaded");
    tags = parse_json(response, "GET /api/tags loaded");
    for (const auto& model : tags.at("models")) {
        const bool is_tiny = model.at("name") == "tiny";
        check(model.at("loaded") == is_tiny,
              "/api/tags must show only tiny as loaded");
    }

    response = call(router, http::verb::get, "/api/models");
    expect_status(response, http::status::ok, "GET /api/models loaded");
    const json native_models = parse_json(response, "GET /api/models loaded");
    check(native_models.at("count") == 1,
          "/api/models must list only loaded models");
    check(native_models.at("models").at(0).at("name") == "tiny",
          "/api/models must identify the loaded model");
    check(native_models.at("models").at(0).at("state") == "loaded",
          "/api/models must report loaded state");
    check(native_models.at("models").at(0).at("architecture") == "llama" &&
              native_models.at("models").at(0).at("n_layers") == 1 &&
              native_models.at("models").at(0).at("context_size") == 256 &&
              native_models.at("models").at(0).at("digest").get<std::string>()
                      .rfind("sha256:", 0) == 0 &&
              native_models.at("models").at(0).at("details").at("format") ==
                  "gguf",
          "/api/models must expose loaded GGUF geometry and details");
    response = call(router, http::verb::get, "/api/model?name=tiny");
    expect_status(response, http::status::ok, "GET /api/model loaded");
    const json one_model = parse_json(response, "GET /api/model loaded");
    check(one_model.at("name") == "tiny" && one_model.at("loaded") == true &&
              one_model.at("architecture") == "llama" &&
              one_model.at("digest").get<std::string>().rfind("sha256:", 0) ==
                  0 &&
              one_model.at("details").at("format") == "gguf" &&
              one_model.at("capabilities").at("nLayers") == 1 &&
              one_model.at("loadCapabilities").at("moe") == false &&
              one_model.at("loadCapabilities").at("mtpFeature") == false &&
              one_model.at("loadCapabilities").at("mode") == "off",
          "/api/model must return the loaded model card and load capabilities");
    expect_status(call(router, http::verb::get, "/api/model"),
                  http::status::bad_request, "GET /api/model missing name");
    expect_status(call(router, http::verb::get, "/api/model?name=missing"),
                  http::status::not_found, "GET /api/model missing model");

    response = call(router, http::verb::get, "/v1/models");
    expect_status(response, http::status::ok, "GET /v1/models loaded");
    const json openai_models = parse_json(response, "GET /v1/models loaded");
    check(openai_models.at("object") == "list" &&
              openai_models.at("data").size() == 1 &&
              openai_models.at("data").at(0).at("id") == "tiny",
          "/v1/models must expose the loaded model list");

    response = call(router, http::verb::get,
                    "/api/models/effective?model=tiny&ctx=128&"
                    "kvCacheType=q8_0&useMmap=false");
    expect_status(response, http::status::ok, "GET /api/models/effective");
    const json effective = parse_json(response, "GET /api/models/effective");
    check(effective.at("effective").at("ctx") == 128 &&
              effective.at("effective").at("kv_cache_type") == "q8_0" &&
              effective.at("effective").at("use_mmap") == false &&
              effective.at("effective").at("sources").at("ctx") ==
                  "request" &&
              effective.at("loaded").at("ctx") == 256 &&
              effective.at("loaded").at("differs_from_effective") == true &&
              effective.at("memory").at("estimated") == true &&
              effective.at("memory").at("kvBytes").get<std::uint64_t>() > 0 &&
              effective.at("memory").contains("note"),
          "/api/models/effective must resolve fields and flat memory estimate");
    check(effective.contains("kvPlan") &&
              effective.at("kvPlan").at("estimated") == true &&
              effective.at("kvPlan").at("source") == "flat" &&
              effective.at("kvPlan").at("layers") == 1 &&
              effective.at("kvPlan").at("cacheType") == "q8_0" &&
              effective.at("kvPlan").at("contextSize") == 128 &&
              effective.at("kvPlan").at("totalBytes").get<double>() > 0.0,
          "/api/models/effective must include a flat KV plan estimate");
    expect_status(call(router, http::verb::get, "/api/models/effective"),
                  http::status::bad_request,
                  "GET /api/models/effective missing model");

    response = post_json(router, "/api/v1/cppworker/capacity/plan",
                         json{{"model", "tiny"}, {"lease", false}},
                         bearer_headers());
    expect_status(response, http::status::ok,
                  "POST /api/v1/cppworker/capacity/plan");
    const json capacity =
        parse_json(response, "POST /api/v1/cppworker/capacity/plan");
    check(capacity.at("fresh") == true &&
              capacity.at("rpc_ready") == false &&
              capacity.at("rpc_enabled") == false &&
              capacity.at("models").is_array(),
          "capacity plan must truthfully report native probe/RPC state");

    response = call(router, http::verb::get,
                    "/api/v1/cppworker/rpc-peers");
    expect_status(response, http::status::ok,
                  "GET /api/v1/cppworker/rpc-peers");
    const json rpc_peers =
        parse_json(response, "GET /api/v1/cppworker/rpc-peers");
    check(rpc_peers.at("rpcEnabled") == false &&
              rpc_peers.at("total") == 0 &&
              rpc_peers.at("servers").is_array(),
          "RPC peers must truthfully report disabled RPC");
    response = call(router, http::verb::get,
                    "/api/v1/cppworker/link-bench");
    expect_status(response, http::status::ok,
                  "GET /api/v1/cppworker/link-bench");
    const json link_bench =
        parse_json(response, "GET /api/v1/cppworker/link-bench");
    check(link_bench.at("maxMb") == 64,
          "link-bench must describe maxMb");
    response = call(router, http::verb::post,
                    "/api/v1/cppworker/link-bench",
                    std::string(65536, 'x'));
    expect_status(response, http::status::ok,
                  "POST /api/v1/cppworker/link-bench");
    const json link_bench_result =
        parse_json(response, "POST /api/v1/cppworker/link-bench");
    check(link_bench_result.at("bytes") == 65536 &&
              link_bench_result.at("mbps").is_number(),
          "link-bench must report bytes and throughput");

    response = call(router, http::verb::get,
                    "/api/v1/cppworker/rpc-devices");
    expect_status(response, http::status::ok,
                  "GET /api/v1/cppworker/rpc-devices");
    const json rpc_devices =
        parse_json(response, "GET /api/v1/cppworker/rpc-devices");
    check(rpc_devices.at("devices").is_array() &&
              rpc_devices.at("enabled") == false &&
              rpc_devices.at("running") == false,
          "RPC devices must truthfully report no devices");
    response = post_json(router, "/api/pull", json{{"name", "x"}});
    expect_status(response, http::status::not_implemented,
                  "POST /api/pull unsupported");
    response = post_json(router, "/api/push", json{{"name", "x"}});
    expect_status(response, http::status::not_implemented,
                  "POST /api/push unsupported");
    response = call(router, http::verb::get,
                    "/api/v1/cppworker/rpc-server/log",
                    "", bearer_headers());
    expect_status(response, http::status::ok,
                  "GET /api/v1/cppworker/rpc-server/log");
    const json rpc_log =
        parse_json(response, "GET /api/v1/cppworker/rpc-server/log");
    check(rpc_log.at("enabled") == false &&
              rpc_log.at("state") == "disabled" &&
              rpc_log.at("lines").is_array(),
          "RPC server log must truthfully report disabled server");

    response = call(router, http::verb::get, "/api/v1/cppworker/config");
    expect_status(response, http::status::ok,
                  "GET /api/v1/cppworker/config");
    check(parse_json(response, "GET /api/v1/cppworker/config")
                  .at("config").at("modelsDir")
                  .get<std::string>() == config.engine.models_dir,
          "config endpoint must expose model directory");
    response = call(router, http::verb::get,
                    "/api/v1/cppworker/config/runtime");
    expect_status(response, http::status::ok,
                  "GET /api/v1/cppworker/config/runtime");
    const json runtime =
        parse_json(response, "GET /api/v1/cppworker/config/runtime");
    check(runtime.at("count") == 1 &&
              runtime.at("loaded_models").at(0).at("name") == "tiny" &&
              runtime.at("loaded_models").at(0).at("context_size") == 256 &&
              runtime.at("loaded_models").at(0).at("architecture") ==
                  "llama" &&
              runtime.at("loaded_models").at(0).at("n_heads") == 4 &&
              runtime.at("loaded_models").at(0).contains("kvPlan"),
          "runtime config must report loaded model facts including geometry/KV");

    response = call(router, http::verb::get, "/api/info");
    expect_status(response, http::status::ok, "GET /api/info loaded");
    const json info_body = parse_json(response, "GET /api/info loaded");
    check(info_body.at("loadedModels") == 1 &&
              info_body.at("models").at(0).at("name") == "tiny" &&
              info_body.at("cancel_supported") == true,
          "/api/info must expose loaded model state and cancel capability");

    response = call(router, http::verb::get, "/api/ps");
    expect_status(response, http::status::ok, "GET /api/ps loaded");
    const json ps_models = parse_json(response, "GET /api/ps loaded");
    check(ps_models.at("models").size() == 1 &&
              ps_models.at("models").at(0).at("name") == "tiny",
          "/api/ps must list loaded models");
    check(ps_models.at("models").at(0).at("size") == 52864,
          "/api/ps must report file size");
    check(ps_models.at("models").at(0).at("digest").is_string() &&
              ps_models.at("models").at(0).at("digest").get<std::string>().rfind(
                  "sha256:", 0) == 0,
          "/api/ps digest must use sha256");
    check(ps_models.at("models").at(0).at("details").at("family") == "llama",
          "/api/ps must report GGUF architecture");

    response = call(router, http::verb::get, "/api/show?name=tiny");
    expect_status(response, http::status::ok, "GET /api/show loaded");
    show = parse_json(response, "GET /api/show loaded");
    check(show.at("loaded") == true, "/api/show loaded flag");
    check(show.at("state") == "loaded", "/api/show loaded state");
    const json& metadata = show.at("metadata");
    check(metadata.at("n_vocab") == 35 && metadata.at("n_layer") == 1 &&
              metadata.at("n_embd") == 32 &&
              metadata.at("n_ctx_train") == 256 && metadata.at("n_ctx") == 256,
          "/api/show must expose the loaded engine metadata");
    check(response.body().find(model_path) == std::string::npos,
          "/api/show must not expose the local model path");

    response = post_json(router, "/api/show", json{{"name", "tiny"}});
    expect_status(response, http::status::ok, "POST /api/show loaded");
    check(parse_json(response, "POST /api/show loaded").at("name") == "tiny",
          "POST /api/show must accept the Go request body");
    check(parse_json(response, "POST /api/show loaded")
                  .at("n_heads") == 4 &&
              parse_json(response, "POST /api/show loaded")
                  .at("capabilities").at("nLayers") == 1 &&
              parse_json(response, "POST /api/show loaded")
                  .contains("kvPlan"),
          "/api/show must expose capabilities, geometry and flat KV plan");

    response = call(router, http::verb::get,
                    "/api/models/load/progress?model=tiny");
    expect_status(response, http::status::ok,
                  "GET /api/models/load/progress loaded");
    const json load_progress =
        parse_json(response, "GET /api/models/load/progress loaded");
    check(load_progress.at("state") == "loaded" &&
              load_progress.at("loadingProgressPct") == 100 &&
              load_progress.at("loadingSizeBytes").get<std::uint64_t>() > 0 &&
              load_progress.at("elapsedMs").get<std::uint64_t>() >= 0,
          "load progress must report loaded/100 with size/elapsed");

    response = post_json(router, "/api/cancel",
                         json{{"model", "tiny"}, {"cancel_load", true}},
                         bearer_headers());
    expect_status(response, http::status::ok,
                  "POST /api/cancel cancel_load without active load");
    const json cancel_load_body =
        parse_json(response, "POST /api/cancel cancel_load");
    check(cancel_load_body.at("by") == "load" &&
              cancel_load_body.at("status") == "no_active_load" &&
              cancel_load_body.at("cancel_load") == true,
          "cancel_load without a load must report no_active_load");

    response = call(router, http::verb::get, "/api/models/files");
    expect_status(response, http::status::ok, "GET /api/models/files");
    const json files_body = parse_json(response, "GET /api/models/files");
    check(files_body.at("dir") == config.engine.models_dir &&
              files_body.at("count").get<std::size_t>() >= 2,
          "/api/models/files must list the configured models directory");
    bool saw_tiny = false;
    for (const auto& item : files_body.at("files")) {
        if (item.at("name") ==
            std::filesystem::path(model_path).filename().string()) {
            saw_tiny = item.at("size").is_number_unsigned() ||
                       item.at("size").is_number_integer();
            check(item.contains("capabilities") &&
                      item.at("capabilities").at("nLayers") == 1 &&
                      item.at("capabilities").at("maxContext") == 256 &&
                      item.at("capabilities").at("architecture") == "llama" &&
                      item.at("capabilities").at("moe") == false &&
                      item.at("capabilities").at("mtpModel") == false &&
                      item.at("n_heads") == 4 &&
                      item.contains("kvPlan") &&
                      item.at("kvPlan").at("contextSize") == 256,
                  "/api/models/files must include GGUF capability/geometry/KV metadata");
        }
    }
    check(saw_tiny, "/api/models/files must include the tiny GGUF");
    response = post_json(router, "/api/models/refresh", json::object());
    expect_status(response, http::status::ok, "POST /api/models/refresh");
    check(parse_json(response, "POST /api/models/refresh").at("count") ==
              files_body.at("count"),
          "/api/models/refresh must return the same file inventory");

    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"stream", false},
                              {"max_tokens", 2},
                              {"options",
                               json{{"repeat_penalty", 2.0},
                                    {"repeat_last_n", 2}}},
                              {"logit_bias", json{{"0", 1.0}, {"1", 0.75}}}});
    expect_status(response, http::status::ok,
                  "POST /api/generate repeat_penalty");
    check(parse_json(response, "POST /api/generate repeat_penalty")
                  .at("response") == "ab",
          "repeat_penalty must affect repeated generated token");

    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"stream", false},
                              {"max_tokens", 2},
                              {"options", json{{"min_p", 0.5},
                                               {"typical_p", 0.9}}}});
    expect_status(response, http::status::ok,
                  "POST /api/generate min_p/typical_p");
    expect_error(
        post_json(router, "/api/generate",
                  json{{"model", "tiny"},
                       {"prompt", "a"},
                       {"options", json{{"min_p", 2.0}}}}),
        http::status::bad_request, "POST /api/generate invalid min_p");
    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"stream", false},
                              {"max_tokens", 2},
                              {"options", json{{"temperature", 0.7},
                                               {"seed", 7},
                                               {"mirostat", 2},
                                               {"mirostat_tau", 5.0},
                                               {"mirostat_eta", 0.1},
                                               {"min_keep", 2}}}});
    expect_status(response, http::status::ok,
                  "POST /api/generate mirostat/min_keep");
    expect_error(
        post_json(router, "/api/generate",
                  json{{"model", "tiny"},
                       {"prompt", "a"},
                       {"options", json{{"mirostat", 3}}}}),
        http::status::bad_request, "POST /api/generate invalid mirostat");
    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"stream", false},
                              {"max_tokens", 2},
                              {"options", json{{"temperature", 0.7},
                                               {"seed", 7},
                                               {"top_n_sigma", 1.5},
                                               {"xtc_probability", 0.5},
                                               {"xtc_threshold", 0.1},
                                               {"min_keep", 2}}}});
    expect_status(response, http::status::ok,
                  "POST /api/generate top_n_sigma/xtc");
    expect_error(
        post_json(router, "/api/generate",
                  json{{"model", "tiny"},
                       {"prompt", "a"},
                       {"options", json{{"xtc_probability", 2.0}}}}),
        http::status::bad_request,
        "POST /api/generate invalid xtc_probability");
    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"stream", false},
                              {"max_tokens", 2},
                              {"options", json{{"temperature", 0.7},
                                               {"seed", 7},
                                               {"dry_multiplier", 0.8},
                                               {"dry_base", 1.75},
                                               {"dry_allowed_length", 2},
                                               {"dry_penalty_last_n", 32},
                                               {"dry_sequence_breakers",
                                                json::array({"\n", ":"})}}}});
    expect_status(response, http::status::ok,
                  "POST /api/generate dry sampling");
    expect_error(
        post_json(router, "/api/generate",
                  json{{"model", "tiny"},
                       {"prompt", "a"},
                       {"options", json{{"dry_multiplier", -1.0}}}}),
        http::status::bad_request,
        "POST /api/generate invalid dry_multiplier");
    response = call(router, http::verb::get, "/api/ollama/tags");
    expect_status(response, http::status::ok, "GET /api/ollama/tags");
    response = post_json(router, "/api/ollama/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"stream", false},
                              {"max_tokens", 1}});
    expect_status(response, http::status::ok,
                  "POST /api/ollama/generate");
    response = call(router, http::verb::get,
                    "/api/v1/cppworker/debug/last-prompt",
                    "", bearer_headers());
    expect_status(response, http::status::ok, "GET debug last-prompt");
    const json last_prompt =
        parse_json(response, "GET debug last-prompt");
    check(last_prompt.at("model") == "tiny" &&
              last_prompt.at("endpoint") == "/api/generate" &&
              last_prompt.at("status") == "ok" &&
              last_prompt.at("prompt_tokens").is_number(),
          "last-prompt must expose the latest inference snapshot");

    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"stream", false},
                              {"max_tokens", 1},
                              {"logit_bias",
                               json{{"0", -100}, {"1", 100}}}});
    expect_status(response, http::status::ok,
                  "POST /api/generate logit_bias");
    check(parse_json(response, "POST /api/generate logit_bias")
                  .at("response") == "b",
          "logit_bias must redirect greedy token selection");

    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"stream", false},
                              {"max_tokens", 6},
                              {"format", json{{"const", true}}}});
    expect_status(response, http::status::ok,
                  "POST /api/generate format schema");
    check(parse_json(response, "POST /api/generate format schema")
                  .at("response") == "true",
          "generate format schema must constrain output");
    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"system", "sys"},
                              {"stream", false},
                              {"max_tokens", 1}});
    expect_status(response, http::status::ok,
                  "POST /api/generate system");
    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"raw", true},
                              {"stream", false},
                              {"max_tokens", 1}});
    expect_status(response, http::status::ok,
                  "POST /api/generate raw");
    response = post_json(
        router, "/api/generate",
        json{{"model", "tiny"},
             {"prompt", "a"},
             {"template",
              "{% for m in messages %}{{ m['content'] }}{% endfor %}"},
             {"stream", false},
             {"max_tokens", 1}});
    expect_status(response, http::status::ok,
                  "POST /api/generate template");
    check(parse_json(response, "POST /api/generate template")
                  .at("response") == "a",
          "/api/generate must accept an explicit chat template");

    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"stream", false},
                              {"max_tokens", 6},
                              {"grammar", "root ::= \"true\""}});
    expect_status(response, http::status::ok,
                  "POST /api/generate grammar");
    check(parse_json(response, "POST /api/generate grammar")
                  .at("response") == "true",
          "generate grammar must constrain output");
    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"stream", false},
                              {"max_tokens", 6}});
    expect_status(response, http::status::ok, "POST /api/generate");
    json generated = parse_json(response, "POST /api/generate");
    check(generated.at("model") == "tiny", "generate model");
    check(generated.at("response") == "aaaaaa", "generate response");
    check(generated.at("done") == true, "generate done must be true");
    check(generated.at("done_reason") == "length", "generate done_reason");
    check(generated.at("prompt_eval_count") == 2,
          "generate prompt_eval_count must include the evaluated BOS token");
    check(generated.at("eval_count") == 6, "generate eval_count");
    check(generated.contains("created_at") &&
              generated.at("created_at").is_string() &&
              !generated.at("created_at").get<std::string>().empty(),
          "generate must include an RFC3339-style created_at");
    check_no_token_leak(response, "POST /api/generate");

    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"}, {"prompt", "a"},
                              {"max_tokens", 4},
                              {"options", json{{"stop", json::array({"a"})}}}});
    expect_status(response, http::status::ok,
                  "POST /api/generate options.stop");
    const json stopped = parse_json(response, "POST /api/generate options.stop");
    check(stopped.at("response") == "" &&
              stopped.at("done_reason") == "stop",
          "/api/generate options.stop must stop before emitting the stop token");
    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"}, {"prompt", "a"},
                              {"max_tokens", 4},
                              {"options", json{{"stop", "b"}}}});
    expect_status(response, http::status::ok,
                  "POST /api/generate non-matching stop");
    check(parse_json(response, "POST /api/generate non-matching stop")
                  .at("response") == "aaaa",
          "a non-matching stop string must not truncate generation");

    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"}, {"prompt", "a"},
                              {"stream", false},
                              {"options",
                               json{{"top_k", 1},
                                    {"top_p", 0.9},
                                    {"temperature", 0.8},
                                    {"seed", 42},
                                    {"num_predict", 3}}}});
    expect_status(response, http::status::ok,
                  "POST /api/generate sampling options");
    check(parse_json(response, "POST /api/generate sampling options")
                  .at("response") == "aaa",
          "top_k=1 sampling must remain deterministic");
    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"}, {"prompt", "a"},
                              {"options", json{{"temperature", -1}}}});
    expect_status(response, http::status::bad_request,
                  "POST /api/generate invalid temperature");
    response = post_json(router, "/api/chat",
                         json{{"model", "tiny"},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"stream", false}, {"reasoning_budget", "nope"}});
    expect_status(response, http::status::bad_request,
                  "POST /api/chat invalid reasoning_budget");
    response = post_json(router, "/api/chat",
                         json{{"model", "tiny"},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"stream", false}, {"max_tokens", 3},
                              {"options", json{{"top_k", 1},
                                               {"temperature", 0.8},
                                               {"seed", 7}}}});
    expect_status(response, http::status::ok, "POST /api/chat sampling options");
    check(parse_json(response, "POST /api/chat sampling options")
                  .at("message").at("content") == "aaa",
          "chat top_k=1 sampling must remain deterministic");
    response = post_json(router, "/api/chat",
                         json{{"model", "tiny"},
                              {"messages", json::array({json{{"role", "user"},
                                                             {"content", "a"}}})},
                              {"stream", false},
                              {"max_tokens", 6},
                              {"format", json{{"const", true}}}});
    expect_status(response, http::status::ok,
                  "POST /api/chat format schema");
    check(parse_json(response, "POST /api/chat format schema")
                  .at("message").at("content") == "true",
          "chat format schema must constrain output");
    response = post_json(router, "/api/chat",
                         json{{"model", "tiny"},
                              {"messages", json::array({json{{"role", "user"},
                                                             {"content", "a"}}})},
                              {"stream", false},
                              {"max_tokens", 6},
                              {"grammar", "root ::= \"true\""}});
    expect_status(response, http::status::ok,
                  "POST /api/chat grammar");
    check(parse_json(response, "POST /api/chat grammar")
                  .at("message").at("content") == "true",
          "chat grammar must constrain output");

    response = post_json(router, "/v1/chat/completions",
                         json{{"model", "tiny"},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"max_tokens", 3}, {"temperature", 0.8},
                              {"top_k", 1}, {"top_p", 0.9}, {"seed", 11}});
    expect_status(response, http::status::ok,
                  "POST /v1/chat/completions sampling options");
    check(parse_json(response, "POST /v1/chat/completions sampling options")
                  .at("choices").at(0).at("message").at("content") == "aaa",
          "OpenAI top_k/sampling must remain deterministic");

    response = post_json(router, "/api/embed",
                         json{{"model", "tiny"}, {"input", "a"}});
    expect_status(response, http::status::ok, "POST /api/embed");
    const json embedded = parse_json(response, "POST /api/embed");
    check(embedded.at("embeddings").size() == 1 &&
              embedded.at("embeddings").at(0).size() == 32 &&
              embedded.at("prompt_eval_count").get<std::uint32_t>() > 0,
          "/api/embed must return one 32-float embedding and token count");
    response = post_json(router, "/api/embeddings",
                         json{{"model", "tiny"}, {"prompt", "a"}});
    expect_status(response, http::status::ok, "POST /api/embeddings");
    check(parse_json(response, "POST /api/embeddings")
                  .at("embedding").size() == 32,
          "/api/embeddings must return the legacy embedding array");
    response = post_json(router, "/v1/embeddings",
                         json{{"model", "tiny"}, {"input", {"a", "b"}}});
    expect_status(response, http::status::ok, "POST /v1/embeddings");
    const json openai_embeddings = parse_json(response, "POST /v1/embeddings");
    check(openai_embeddings.at("object") == "list" &&
              openai_embeddings.at("data").size() == 2 &&
              openai_embeddings.at("data").at(0).at("object") ==
                  "embedding" &&
              openai_embeddings.at("data").at(0).at("embedding").size() == 32 &&
              openai_embeddings.at("usage").at("total_tokens").get<std::uint32_t>() >
                  0,
          "/v1/embeddings must return OpenAI list/data/usage shape");

    response = post_json(router, "/api/chat",
                         json{{"model", "tiny"},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"stream", false},
                              {"max_tokens", 4}});
    expect_status(response, http::status::ok, "POST /api/chat");
    json chat = parse_json(response, "POST /api/chat");
    check(chat.at("model") == "tiny" &&
              chat.at("message").at("role") == "assistant" &&
              chat.at("message").at("content") == "aaaa",
          "/api/chat must return an assistant message from the template/fallback");
    check(chat.at("done") == true && chat.at("done_reason") == "length" &&
              chat.at("eval_count") == 4,
          "/api/chat must report completion and usage");
    response = post_json(
        router, "/api/chat",
        json{{"model", "tiny"},
             {"messages",
              json::array({json{{"role", "user"}, {"content", "a"}}})},
             {"template",
              "{% for m in messages %}{{ m['content'] }}{% endfor %}"},
             {"stream", false},
             {"max_tokens", 1}});
    expect_status(response, http::status::ok, "POST /api/chat template");
    check(parse_json(response, "POST /api/chat template")
                  .at("message").at("role") == "assistant",
          "/api/chat must accept an explicit chat template");
    check_no_token_leak(response, "POST /api/chat");
    response = post_json(router, "/api/chat",
                         json{{"model", "tiny"},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"max_tokens", 4},
                              {"options", json{{"stop", "a"}}}});
    expect_status(response, http::status::ok, "POST /api/chat options.stop");
    check(parse_json(response, "POST /api/chat options.stop")
                  .at("message").at("content") == "" ,
          "/api/chat options.stop must stop before emitting the stop token");

    response = post_json(router, "/v1/chat/completions",
                         json{{"model", "tiny"},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"max_tokens", 4}});
    expect_status(response, http::status::ok,
                  "POST /v1/chat/completions");
    const json oai_chat = parse_json(response, "POST /v1/chat/completions");
    check(oai_chat.at("object") == "chat.completion" &&
              oai_chat.at("choices").at(0).at("message").at("content") ==
                  "aaaa" &&
              oai_chat.at("usage").at("total_tokens") == 37,
          "/v1/chat/completions must return OpenAI chat content and usage");
    response = post_json(router, "/v1/chat/completions",
                         json{{"model", "tiny"},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"max_tokens", 4},
                              {"stop", json::array({"a"})}});
    expect_status(response, http::status::ok,
                  "POST /v1/chat/completions stop");
    check(parse_json(response, "POST /v1/chat/completions stop")
                  .at("choices").at(0).at("message").at("content") == "" &&
              parse_json(response, "POST /v1/chat/completions stop")
                  .at("choices").at(0).at("finish_reason") == "stop",
          "OpenAI chat stop must stop before emitting the stop string");
    response = post_json(router, "/v1/chat/completions",
                         json{{"model", "tiny"},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"tools",
                               json::array({json{{"type", "function"},
                                                {"function", json{{"name", "x"}}}}})}});
    expect_status(response, http::status::bad_request,
                  "POST /v1/chat/completions tools require an embedded template");
    response = post_json(router, "/v1/chat/completions",
                         json{{"model", "tiny"}, {"stream", true},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"tools",
                               json::array({json{{"type", "function"},
                                                {"function", json{{"name", "x"}}}}})}});
    expect_status(response, http::status::bad_request,
                  "POST /v1/chat/completions streaming tools require an embedded template");
    response = post_json(router, "/v1/chat/completions",
                         json{{"model", "tiny"},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"max_tokens", 4},
                              {"reasoning_effort", "none"}});
    expect_status(response, http::status::ok,
                  "POST /v1/chat/completions reasoning_effort");
    check(parse_json(response, "POST /v1/chat/completions reasoning_effort")
                  .at("choices").at(0).at("message").at("content") == "aaaa",
          "reasoning_effort must be accepted without breaking content");

    response = post_json(
        router, "/v1/chat/completions",
        json{{"model", "tiny"},
             {"messages",
              json::array({json{{"role", "user"}, {"content", "a"}}})},
             {"max_tokens", 6},
             {"response_format",
              json{{"type", "json_schema"},
                   {"json_schema",
                    json{{"name", "bool"},
                         {"schema", json{{"const", true}}}}}}}});
    expect_status(response, http::status::ok,
                  "POST /v1/chat/completions response_format");
    const json structured =
        parse_json(response, "POST /v1/chat/completions response_format");
    check(structured.at("choices").at(0).at("message").at("content") ==
              "true",
          "response_format grammar must constrain generated content");
    response = post_json(
        router, "/v1/chat/completions",
        json{{"model", "tiny"},
             {"messages",
              json::array({json{{"role", "user"}, {"content", "a"}}})},
             {"response_format", json{{"type", "bogus"}}}});
    expect_status(response, http::status::bad_request,
                  "POST /v1/chat/completions invalid response_format");

    response = post_json(router, "/api/tokenize",
                         json{{"model", "tiny"}, {"text", "a"}},
                         bearer_headers());
    expect_status(response, http::status::ok, "POST /api/tokenize loaded");
    const json tokenized = parse_json(response, "POST /api/tokenize loaded");
    check(tokenized.at("source") == "tokenizer" &&
              tokenized.at("model_loaded") == true &&
              tokenized.at("tokens") == 2 && tokenized.at("chars") == 1,
          "/api/tokenize must use the loaded model tokenizer");

    response = post_json(
        router, "/v1/completions",
        json{{"model", "tiny"},
             {"prompt", "a"},
             {"max_tokens", 6},
             {"response_format",
              json{{"type", "json_schema"},
                   {"json_schema",
                    json{{"name", "bool"},
                         {"schema", json{{"const", true}}}}}}}});
    expect_status(response, http::status::ok,
                  "POST /v1/completions response_format");
    const json structured_completion =
        parse_json(response, "POST /v1/completions response_format");
    check(structured_completion.at("choices").at(0).at("text") == "true",
          "completions response_format grammar must constrain text");

    response = post_json(router, "/v1/completions",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"max_tokens", 4}});
    expect_status(response, http::status::ok,
                  "POST /v1/completions");
    const json oai_completion =
        parse_json(response, "POST /v1/completions");
    check(oai_completion.at("object") == "text_completion" &&
              oai_completion.at("choices").at(0).at("text") == "aaaa" &&
              oai_completion.at("usage").at("total_tokens") == 6,
          "/v1/completions must return completion text and usage");
    response = post_json(router, "/v1/completions",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"max_tokens", 4},
                              {"stop", json::array({"a"})}});
    expect_status(response, http::status::ok,
                  "POST /v1/completions stop");
    check(parse_json(response, "POST /v1/completions stop")
                  .at("choices").at(0).at("text") == "" &&
              parse_json(response, "POST /v1/completions stop")
                  .at("choices").at(0).at("finish_reason") == "stop",
          "/v1/completions stop must stop before emitting the stop string");
    response = post_json(router, "/v1/completions",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"echo", true},
                              {"max_tokens", 2}});
    expect_status(response, http::status::ok,
                  "POST /v1/completions echo");
    const std::string echoed =
        parse_json(response, "POST /v1/completions echo")
            .at("choices").at(0).at("text").get<std::string>();
    check(echoed.size() > 1 && echoed.front() == 'a',
          "/v1/completions echo must prepend the prompt to generated text");
    response = post_json(router, "/v1/completions",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"echo", "yes"}});
    expect_status(response, http::status::bad_request,
                  "POST /v1/completions invalid echo");
    response = post_json(router, "/v1/completions",
                         json{{"model", "tiny"},
                              {"prompt", "a"},
                              {"max_tokens", 2},
                              {"logprobs", 2}});
    expect_status(response, http::status::ok,
                  "POST /v1/completions logprobs");
    const json completion_logprobs =
        parse_json(response, "POST /v1/completions logprobs");
    const json& logprobs_choice =
        completion_logprobs.at("choices").at(0);
    check(logprobs_choice.contains("logprobs") &&
              logprobs_choice.at("logprobs").at("tokens").size() == 2 &&
              logprobs_choice.at("logprobs").at("token_logprobs").size() == 2 &&
              logprobs_choice.at("logprobs").at("top_logprobs").size() == 2 &&
              logprobs_choice.at("logprobs").at("top_logprobs").at(0).is_object(),
          "completions logprobs must contain token and top alternatives");

    response = post_json(router, "/api/chat",
                         json{{"model", "tiny"},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"tools",
                               json::array({json{{"type", "function"},
                                                {"function", json{{"name", "x"}}}}})}});
    expect_status(response, http::status::bad_request,
                  "POST /api/chat tools require an embedded template");
    response = post_json(router, "/api/chat",
                         json{{"model", "tiny"}, {"stream", true},
                              {"messages",
                               json::array({json{{"role", "user"},
                                                   {"content", "a"}}})},
                              {"tools",
                               json::array({json{{"type", "function"},
                                                {"function", json{{"name", "x"}}}}})}});
    expect_status(response, http::status::bad_request,
                  "POST /api/chat streaming tools require an embedded template");
    for (const json think_value : {json(true), json(false), json("low")}) {
        response = post_json(router, "/api/chat",
                             json{{"model", "tiny"},
                                  {"messages",
                                   json::array({json{{"role", "user"},
                                                       {"content", "a"}}})},
                                  {"max_tokens", 4},
                                  {"think", think_value}});
        expect_status(response, http::status::ok,
                      "POST /api/chat think");
        check(parse_json(response, "POST /api/chat think")
                      .at("message").at("content") == "aaaa",
              "/api/chat think must not break plain generation");
    }

    response = post_json(router, "/api/generate",
                         json{{"prompt", "a"},
                              {"options", json{{"num_predict", 3}}}});
    expect_status(response, http::status::ok,
                  "POST /api/generate default model options");
    generated = parse_json(response,
                           "POST /api/generate default model options");
    check(generated.at("model") == "tiny" &&
              generated.at("response") == "aaa" &&
              generated.at("eval_count") == 3,
          "generate must honor default_model and options.num_predict");

    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"}, {"prompt", "a"},
                              {"maxTokens", 2}});
    expect_status(response, http::status::ok,
                  "POST /api/generate maxTokens alias");
    check(parse_json(response, "POST /api/generate maxTokens alias")
                  .at("response") == "aa",
          "generate must honor the Go maxTokens alias");

    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"}, {"prompt", "a"},
                              {"stream", "yes"}});
    expect_error(response, http::status::bad_request,
                 "POST /api/generate invalid stream type", "stream");

    expect_error(call(router, http::verb::post, "/api/generate", "{not json"),
                 http::status::bad_request, "generate malformed JSON");
    expect_error(post_json(router, "/api/generate", json{{"model", "tiny"}}),
                 http::status::bad_request, "generate missing prompt");
    expect_error(post_json(router, "/api/generate",
                           json{{"model", "tiny"}, {"prompt", ""}}),
                 http::status::bad_request, "generate empty prompt");
    expect_error(post_json(router, "/api/generate",
                           json{{"model", ""}, {"prompt", "a"}}),
                 http::status::bad_request, "generate empty model",
                 "model");
    expect_error(post_json(router, "/api/generate",
                           json{{"model", "tiny"}, {"prompt", "a"},
                                {"max_tokens", 0}}),
                 http::status::bad_request, "generate zero max tokens",
                 "max_tokens");
    expect_error(post_json(router, "/api/generate",
                           json{{"model", "tiny"}, {"prompt", "a"},
                                {"options", json{{"num_predict", -1}}}}),
                 http::status::bad_request, "generate negative num_predict",
                 "num_predict");
    expect_error(post_json(router, "/api/generate",
                           json{{"model", "tiny"}, {"prompt", "a"},
                                {"max_tokens", 2}, {"maxTokens", 3}}),
                 http::status::bad_request, "generate conflicting max tokens",
                 "conflicting");
    expect_error(post_json(router, "/api/generate",
                           json{{"model", "tiny-eos"}, {"prompt", "a"}}),
                 http::status::conflict, "generate wrong loaded model",
                 "not loaded");
    expect_error(post_json(router, "/api/generate",
                           json{{"model", "nope"}, {"prompt", "a"}}),
                 http::status::not_found, "generate unknown model");

    expect_status(call(router, http::verb::post, "/api/models/unload?name=tiny"),
                  http::status::unauthorized,
                  "POST /api/models/unload without auth");
    expect_status(call(router, http::verb::post, "/api/models/unload?name=tiny",
                       "", {{"Authorization", "Bearer wrong"}}),
                  http::status::unauthorized,
                  "POST /api/models/unload with wrong auth");
    response = call(router, http::verb::post,
                    "/api/models/unload?name=tiny", "", x_api_token_headers());
    expect_status(response, http::status::ok, "POST /api/models/unload");
    json unloaded = parse_json(response, "POST /api/models/unload");
    check(unloaded.at("status") == "unloaded" &&
              unloaded.at("name") == "tiny",
          "unload response shape");

    check_health(call(router, http::verb::get, "/health"), false, "",
                 engine_version, "GET /health after unload");
    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"}, {"prompt", "a"},
                              {"max_tokens", 2}});
    expect_status(response, http::status::ok,
                  "generate auto-loads the configured model");
    check(parse_json(response, "generate auto-loads the configured model")
                  .at("response") == "aa",
          "lazy auto-load must generate the requested model");
    check_health(call(router, http::verb::get, "/health"), true, "tiny",
                 engine_version, "GET /health after lazy auto-load");
    response = call(router, http::verb::get, "/api/infer/metrics");
    expect_status(response, http::status::ok, "GET /api/infer/metrics");
    const json metrics = parse_json(response, "GET /api/infer/metrics");
    check(metrics.at("totals").at("requests").get<std::uint64_t>() > 0 &&
              metrics.at("totals").at("tokens").get<std::uint64_t>() > 0 &&
              metrics.at("totals").at("active_models") == 1 &&
              metrics.at("models").contains("tiny") &&
              metrics.at("models").at("tiny").at("requests")
                      .get<std::uint64_t>() > 0,
          "/api/infer/metrics must report totals and per-model counters");

    response = call(
        router, http::verb::get,
        "/api/v1/cppworker/operator-load/advice?model=tiny&contextSize=128&"
        "gpuLayers=0&kvCacheType=q8_0");
    expect_status(response, http::status::ok,
                  "GET operator-load advice");
    const json advice =
        parse_json(response, "GET operator-load advice");
    check(advice.at("model") == "tiny" &&
              advice.at("estimated") == true &&
              advice.at("estimatedFit") == true &&
              advice.at("moe") == false &&
              advice.at("contextSize") == 128 &&
              advice.at("kvCacheType") == "q8_0" &&
              advice.at("reason").get<std::string>().find("MoE") !=
                  std::string::npos,
          "operator-load advice must report dense model facts");
    expect_error(call(router, http::verb::get,
                      "/api/v1/cppworker/operator-load/advice"),
                 http::status::bad_request,
                 "operator-load advice missing model");

    response = call(router, http::verb::get,
                    "/api/rpc-link-probe?bytes=65536");
    check(response.result() == http::status::ok &&
              std::string(response[http::field::content_type]) ==
                  "application/octet-stream" &&
              response.body().size() == 65536 &&
              std::string(response[http::field::cache_control]) == "no-store",
          "GET /api/rpc-link-probe must return deterministic binary payload");
    expect_error(call(router, http::verb::get,
                      "/api/rpc-link-probe?bytes=nope"),
                 http::status::bad_request, "GET /api/rpc-link-probe invalid");

    response = call(router, http::verb::get, "/metrics");
    check(response.result() == http::status::ok &&
              std::string(response[http::field::content_type]).rfind(
                  "text/plain", 0) == 0,
          "GET /metrics must return Prometheus text content type");
    check(response.body().find("cppworker_requests_total") !=
                  std::string::npos &&
              response.body().find("cppworker_request_duration_ms") !=
                  std::string::npos &&
              response.body().find("model=\"tiny\"") != std::string::npos,
          "/metrics must expose Prometheus text series and per-model labels");
    response = call(router, http::verb::get, "/api/v1/cppworker/metrics");
    expect_status(response, http::status::ok, "GET /api/v1/cppworker/metrics");

    response = post_json(router, "/api/models/unload", json{{"name", "tiny"}},
                         bearer_headers());
    expect_status(response, http::status::ok, "unload after lazy auto-load");

    response = post_json(router, "/api/models/load",
                         json{{"name", "tiny"},
                              {"contextSize", 256},
                              {"batchSize", 8},
                              {"kvCacheType", "f16"}},
                         x_api_token_headers());
    expect_status(response, http::status::ok, "reload by name");
    const json legacy_loaded = parse_json(response, "reload by name");
    check(legacy_loaded.at("status") == "loaded" &&
              legacy_loaded.at("applied").at("batchSize") == 8 &&
              legacy_loaded.at("applied").at("kvCacheType") == "f16",
          "legacy load must accept and report extended options");

    response = post_json(router, "/api/models/unload", json{{"model", "tiny"}},
                         bearer_headers());
    expect_status(response, http::status::ok, "unload via model body");
    check(parse_json(response, "unload via model body").at("status") ==
              "unloaded",
          "unload via JSON model alias must succeed");
    expect_error(post_json(router, "/api/models/unload", json{{"name", "tiny"}},
                           bearer_headers()),
                 http::status::not_found, "unload already unloaded",
                 "not loaded");

    response = post_json(router, "/api/models/load-with-params",
                         json{{"name", "tiny"},
                              {"contextSize", 256},
                              {"batchSize", 8},
                              {"nThreads", 1},
                              {"flashAttn", 0},
                              {"useMmap", true},
                              {"kvCacheType", "f16"},
                              {"splitMode", 0},
                              {"tensorSplit", json::array({1.0})},
                              {"operatorLoad", json{{"nCpuMoe", 0},
                                                     {"moeCacheMib", 0},
                                                     {"mtp", false}}}},
                         bearer_headers());
    expect_status(response, http::status::ok,
                  "POST /api/models/load-with-params");
    const json loaded_params =
        parse_json(response, "POST /api/models/load-with-params");
    check(loaded_params.at("status") == "loaded" &&
              loaded_params.at("name") == "tiny",
          "load-with-params must load the model");
    const json applied_params = loaded_params.at("applied");
    check(applied_params.at("flashAttn") == 0 &&
              applied_params.at("useMmap") == true &&
              applied_params.at("kvCacheType") == "f16" &&
              applied_params.at("splitMode") == 0 &&
              applied_params.at("tensorSplit").at(0) == 1.0,
          "load-with-params must apply flashAttn/useMmap/kvCacheType/split fields");
    response = call(router, http::verb::get, "/api/show?name=tiny");
    expect_status(response, http::status::ok,
                  "GET /api/show after load-with-params");
    const json shown_params =
        parse_json(response, "GET /api/show after load-with-params");
    check(shown_params.at("metadata").at("n_batch") == 8 &&
              shown_params.at("operator_load").at("nCpuMoe") == 0 &&
              shown_params.at("split_mode") == 0,
          "show must include loaded operator/split facts after load-with-params");
    response = post_json(router, "/api/models/reload",
                         json{{"name", "tiny"}, {"batchSize", 16}},
                         bearer_headers());
    expect_status(response, http::status::ok, "POST /api/models/reload");
    response = call(router, http::verb::get, "/api/show?name=tiny");
    expect_status(response, http::status::ok,
                  "GET /api/show after reload");
    check(parse_json(response, "GET /api/show after reload")
                  .at("metadata").at("n_batch") == 16,
          "reload must apply batchSize while keeping the model");
    response = post_json(
        router, "/api/models/load-with-params",
        json{{"name", "tiny"},
             {"operatorLoad", json{{"nCpuMoe", 0},
                                    {"moeCacheMib", 0},
                                    {"mtp", false}}}},
        bearer_headers());
    expect_status(response, http::status::ok,
                  "load-with-params operatorLoad zeros");
    const json operator_loaded =
        parse_json(response, "load-with-params operatorLoad zeros");
    check(operator_loaded.at("applied").at("operatorLoad").at("nCpuMoe") ==
                  0 &&
              operator_loaded.at("applied").at("operatorLoad").at("mtp") ==
                  false,
          "operatorLoad zeros must be accepted and reported as applied");
    response = call(router, http::verb::get, "/api/models");
    expect_status(response, http::status::ok,
                  "GET /api/models after operatorLoad");
    const json operator_models =
        parse_json(response, "GET /api/models after operatorLoad");
    check(operator_models.at("models").at(0).at("n_heads") == 4 &&
              operator_models.at("models").at(0).at("n_kv_heads") == 4 &&
              operator_models.at("models").at(0).contains("kvPlan") &&
              operator_models.at("models").at(0).at("kvPlan").at(
                  "estimated") == true &&
              operator_models.at("models").at(0).at("kvPlan").at(
                  "contextSize") == 256 &&
              operator_models.at("models").at(0).at("split_mode") == 0 &&
              operator_models.at("models").at(0).at("tensor_split").at(0) ==
                  1.0,
          "model card must expose GGUF geometry, KV plan and split fields");
    response = call(router, http::verb::get, "/api/model?name=tiny");
    expect_status(response, http::status::ok,
                  "GET /api/model after operatorLoad");
    const json single_model = parse_json(response, "GET /api/model");
    check(single_model.at("n_heads") == 4 &&
              single_model.contains("kvPlan") &&
              single_model.at("operator_load").at("nCpuMoe") == 0,
          "/api/model must mirror geometry/KV-plan/operator fields");
    expect_error(
        post_json(router, "/api/models/load-with-params",
                  json{{"name", "tiny"},
                       {"operatorLoad", json{{"nCpuMoe", 1}}}},
                  bearer_headers()),
        http::status::bad_request, "operatorLoad nCpuMoe dense",
        "requires a MoE model");
    expect_error(
        post_json(router, "/api/models/load-with-params",
                  json{{"name", "tiny"},
                       {"operatorLoad", json{{"moeCacheMib", 1}}}},
                  bearer_headers()),
        http::status::bad_request, "operatorLoad moeCache dense",
        "requires a MoE model");
    expect_error(
        post_json(router, "/api/models/load-with-params",
                  json{{"name", "tiny"},
                       {"operatorLoad", json{{"moeCacheCpuShare", 0.5}}}},
                  bearer_headers()),
        http::status::bad_request, "operatorLoad share without cache",
        "moeCacheCpuShare");
    expect_error(
        post_json(router, "/api/models/load-with-params",
                  json{{"name", "tiny"},
                       {"operatorLoad", json{{"mtp", true}}}},
                  bearer_headers()),
        http::status::bad_request, "operatorLoad mtp", "mtp");
    expect_error(
        post_json(router, "/api/models/load-with-params",
                  json{{"name", "tiny"},
                       {"operatorLoad", json{{"mtpMaxDraft", 3}}}},
                  bearer_headers()),
        http::status::bad_request, "operatorLoad mtpMaxDraft without mtp",
        "requires mtp=true");
    expect_error(
        post_json(router, "/api/models/load-with-params",
                  json{{"name", "tiny"},
                       {"operatorLoad",
                        json{{"mtp", true}, {"mtpMaxDraft", 17}}}},
                  bearer_headers()),
        http::status::bad_request, "operatorLoad mtpMaxDraft range",
        "must be in [1,16]");
    expect_error(
        post_json(router, "/api/models/load-with-params",
                  json{{"name", "tiny"},
                       {"operatorLoad",
                        json{{"mtp", true}, {"mtpMaxDraft", 3}}}},
                  bearer_headers()),
        http::status::bad_request, "operatorLoad mtp draft", "mtp");
    const Response mtp_code = post_json(
        router, "/api/models/load-with-params",
        json{{"name", "tiny"}, {"operatorLoad", json{{"mtp", true}}}},
        bearer_headers());
    expect_error(mtp_code, http::status::bad_request, "operatorLoad mtp code",
                 "mtp");
    check(parse_json(mtp_code, "operatorLoad mtp code").at("code") ==
              "operator_gate_disabled",
          "operatorLoad mtp must carry operator_gate_disabled");
    const Response draft_code = post_json(
        router, "/api/models/load-with-params",
        json{{"name", "tiny"},
             {"operatorLoad", json{{"mtpMaxDraft", 3}}}},
        bearer_headers());
    expect_error(draft_code, http::status::bad_request,
                 "operatorLoad mtpMaxDraft code", "requires mtp=true");
    check(parse_json(draft_code, "operatorLoad mtpMaxDraft code").at("code") ==
              "operator_load_invalid",
          "operatorLoad validation must carry operator_load_invalid");
    const Response dense_code = post_json(
        router, "/api/models/load-with-params",
        json{{"name", "tiny"},
             {"operatorLoad", json{{"nCpuMoe", 1}}}},
        bearer_headers());
    expect_error(dense_code, http::status::bad_request,
                 "operatorLoad dense code", "requires a MoE model");
    check(parse_json(dense_code, "operatorLoad dense code").at("code") ==
              "operator_load_invalid",
          "operatorLoad capability errors must carry operator_load_invalid");

    response = post_json(router, "/api/models/load-with-params",
                         json{{"name", "tiny"}, {"slotPlan", json::object()}},
                         bearer_headers());
    expect_error(response, http::status::bad_request,
                 "slotPlan validation", "slotPlan");
    response = post_json(router, "/api/models/unload", json{{"name", "tiny"}},
                         bearer_headers());
    expect_status(response, http::status::ok,
                  "unload after load-with-params");

    expect_error(post_json(router, "/api/models/load",
                           json{{"name", "broken"}}, bearer_headers()),
                 http::status::internal_server_error, "load broken model",
                 "failed to load model");
    expect_error(post_json(router, "/api/models/load",
                           json{{"name", "nope"}}, bearer_headers()),
                 http::status::not_found, "load unknown model",
                 "model not found");
    expect_error(post_json(router, "/api/models/load",
                           json{{"name", "tiny"},
                                {"path", model_path + ".wrong"}},
                           bearer_headers()),
                 http::status::bad_request, "load path mismatch",
                 "path");
    check_health(call(router, http::verb::get, "/health"), false, "",
                 engine_version, "GET /health after failed loads");

    response = post_json(router, "/api/models/load", json::object(),
                         bearer_headers());
    expect_status(response, http::status::ok, "load default model");
    check(parse_json(response, "load default model").at("name") == "tiny",
          "empty load body/object must load default_model");

    check_health(call(router, http::verb::get, "/health"), true, "tiny",
                 engine_version, "GET /health before stop");
    adapter.stop();
    check_health(call(router, http::verb::get, "/health"), false, "",
                 engine_version, "GET /health after adapter.stop()");
    expect_error(post_json(router, "/api/generate",
                           json{{"model", "tiny"}, {"prompt", "a"}}),
                 http::status::service_unavailable,
                 "generate after adapter.stop()", "stopping");
}

void test_no_default_model(const std::string& model_path) {
    CppWorkerConfig config;
    config.engine.enabled = true;
    config.engine.models = {{"tiny", model_path}};
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));

    expect_error(post_json(router, "/api/generate", json{{"prompt", "a"}}),
                 http::status::bad_request, "generate missing model",
                 "model");
    expect_error(post_json(router, "/api/models/load", json::object()),
                 http::status::bad_request, "load missing model",
                 "model");
}

void test_engine_unavailable() {
    CppWorkerConfig config;
    config.build_identity.service = "cppworker";
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));

    Response response = call(router, http::verb::get, "/health");
    expect_status(response, http::status::ok, "unavailable GET /health");
    const json health = parse_json(response, "unavailable GET /health");
    check(health.at("version") == "initializing",
          "unavailable health must use the state fallback");
    check(health.at("engine").at("available") == false &&
              health.at("engine").at("loaded") == false &&
              health.at("engine").at("state") == "unavailable",
          "unavailable health must report explicit engine state");

    expect_error(call(router, http::verb::get, "/api/tags"),
                 http::status::service_unavailable, "unavailable /api/tags",
                 "engine");
    expect_error(call(router, http::verb::get, "/api/show?name=tiny"),
                 http::status::service_unavailable, "unavailable /api/show",
                 "engine");
    expect_error(post_json(router, "/api/generate",
                           json{{"model", "tiny"}, {"prompt", "a"}}),
                 http::status::service_unavailable, "unavailable /api/generate",
                 "engine");
    expect_error(post_json(router, "/api/generate",
                           json{{"model", "tiny"},
                                {"prompt", "a"},
                                {"stream", true}}),
                 http::status::service_unavailable,
                 "unavailable streaming /api/generate", "engine");
    expect_error(post_json(router, "/api/models/load", json{{"name", "tiny"}}),
                 http::status::service_unavailable, "unavailable load",
                 "engine");
    expect_error(call(router, http::verb::post,
                      "/api/models/unload?name=tiny"),
                 http::status::service_unavailable, "unavailable unload",
                 "engine");
}

void test_split_path_normalization(const std::string& model_path) {
    const std::filesystem::path temp_dir =
        std::filesystem::temp_directory_path() /
        ("ol-cppworker-split-" +
         std::to_string(std::chrono::steady_clock::now()
                            .time_since_epoch()
                            .count()));
    std::filesystem::create_directories(temp_dir);
    const std::filesystem::path first =
        temp_dir / "split-00001-of-00002.gguf";
    const std::filesystem::path second =
        temp_dir / "split-00002-of-00002.gguf";
    std::filesystem::copy_file(model_path, first);
    {
        std::ofstream second_part(second, std::ios::binary);
        const std::string filler(128, 'x');
        second_part.write(filler.data(),
                          static_cast<std::streamsize>(filler.size()));
    }
    CppWorkerConfig config = engine_config(model_path, model_path);
    config.engine.models = {{"tiny-split", second.string()}};
    config.engine.default_model = "tiny-split";
    config.engine.models_dir = temp_dir.string();
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/models/load",
                                  json{{"name", "tiny-split"}},
                                  bearer_headers());
    expect_status(response, http::status::ok,
                  "load second split shard through first-part normalization");
    response = call(router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok,
                  "GET /api/tags for split model");
    const json split_tags = parse_json(response, "GET /api/tags for split model");
    bool saw_split_tag = false;
    for (const auto& item : split_tags.at("models")) {
        if (item.at("name") == "tiny-split") {
            saw_split_tag = true;
            check(item.at("size") ==
                      std::filesystem::file_size(model_path) + 128,
                  "/api/tags must sum split GGUF part sizes");
        }
    }
    check(saw_split_tag, "/api/tags must list split model");
    response = call(router, http::verb::get, "/api/models/files");
    expect_status(response, http::status::ok,
                  "GET /api/models/files for split model");
    const json split_files = parse_json(response, "GET /api/models/files for split model");
    check(split_files.at("count") == 1 && split_files.at("files").at(0).at("name") ==
              "split.gguf" &&
              split_files.at("files").at(0).at("splitParts") == 2 &&
              split_files.at("files").at(0).at("splitPartsPresent") == 2 &&
              split_files.at("files").at(0).at("splitComplete") == true &&
              split_files.at("files").at(0).at("size") ==
                  std::filesystem::file_size(model_path) + 128,
          "split GGUF files must be grouped into one inventory card");
    adapter.stop();
    std::error_code error;
    std::filesystem::remove_all(temp_dir, error);
}

void test_generation_timeout(const std::string& model_path,
                             const std::string& eos_path) {
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.engine.generation_timeout_ms = 1;
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/models/load",
                                  json{{"model", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok, "timeout load");
    response = post_json(router, "/api/generate",
                         json{{"model", "tiny"}, {"prompt", "a"},
                              {"stream", false}, {"max_tokens", 250}});
    expect_status(response, http::status::ok, "timeout generate");
    const json timed = parse_json(response, "timeout generate");
    check(timed.at("done_reason") == "timeout",
          "generation must stop at the configured engine timeout");
    adapter.stop();
}

void test_ram_fit_rejection(const std::string& model_path,
                            const std::string& eos_path) {
    const char* previous_ram =
        std::getenv("CPPWORKER_AVAILABLE_RAM_BYTES");
    const std::string saved = previous_ram != nullptr ? previous_ram : "";
#if defined(_WIN32)
    _putenv_s("CPPWORKER_AVAILABLE_RAM_BYTES", "4294967296");
#else
    setenv("CPPWORKER_AVAILABLE_RAM_BYTES", "4294967296", 1);
#endif
    CppWorkerConfig config = engine_config(model_path, eos_path);
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(
        router, "/api/models/load",
        json{{"name", "tiny"}, {"useMmap", false}}, bearer_headers());
    expect_status(response, http::status::service_unavailable,
                  "RAM fit must reject a non-mmap load when usable RAM is zero");
    const json error = parse_json(response, "RAM fit rejection");
    check(error.at("error").get<std::string>().find("not enough RAM") !=
              std::string::npos,
          "RAM fit rejection must name the RAM deficit");
    adapter.stop();
#if defined(_WIN32)
    _putenv_s("CPPWORKER_AVAILABLE_RAM_BYTES", saved.c_str());
#else
    if (saved.empty()) {
        unsetenv("CPPWORKER_AVAILABLE_RAM_BYTES");
    } else {
        setenv("CPPWORKER_AVAILABLE_RAM_BYTES", saved.c_str(), 1);
    }
#endif
}

void test_capacity_plan_lease(const std::string& model_path,
                              const std::string& eos_path) {
    CppWorkerConfig config = engine_config(model_path, eos_path);
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(
        router, "/api/v1/cppworker/capacity/plan",
        json{{"model", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok, "capacity lease plan");
    const json plan = parse_json(response, "capacity lease plan");
    const std::string plan_id = plan.at("plan_id").get<std::string>();
    check(plan.contains("expires_at") && !plan_id.empty(),
          "leased plan must include expires_at and plan_id");
    check(plan.contains("available_ram_mb") &&
              plan.contains("ram_usable_mb") &&
              plan.at("ram_usable_mb").get<std::uint64_t>() <=
                  plan.at("available_ram_mb").get<std::uint64_t>(),
          "capacity plan must expose RAM reserve-adjusted usable RAM");
    response = post_json(
        router, "/api/models/load",
        json{{"name", "tiny"}, {"plan_id", plan_id}}, bearer_headers());
    expect_status(response, http::status::ok, "capacity lease load");
    response = post_json(router, "/api/models/unload",
                         json{{"name", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok, "capacity lease unload");
    response = post_json(
        router, "/api/models/load",
        json{{"name", "tiny"}, {"plan_id", plan_id}}, bearer_headers());
    expect_error(response, http::status::conflict,
                 "capacity lease reuse must conflict");
    response = post_json(router, "/api/models/load",
                         json{{"name", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok, "load without plan");
    adapter.stop();
}

void test_async_load_accepted(const std::string& model_path,
                              const std::string& eos_path) {
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.engine.default_model = "";
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/models/load?wait=false",
                                  json{{"name", "tiny"}}, bearer_headers());
    expect_status(response, http::status::accepted,
                  "POST /api/models/load?wait=false");
    const json accepted =
        parse_json(response, "POST /api/models/load?wait=false");
    check(accepted.at("status") == "loading" &&
              accepted.at("progressUrl") ==
                  "/api/models/load/progress?model=tiny" &&
              accepted.at("estimatedLoadTimeMs").get<std::uint64_t>() >= 1000,
          "async load must return progress metadata");
    bool loaded = false;
    const auto deadline =
        std::chrono::steady_clock::now() + std::chrono::seconds(10);
    while (std::chrono::steady_clock::now() < deadline) {
        response = call(router, http::verb::get,
                        "/api/models/load/progress?model=tiny");
        if (response.result() == http::status::ok) {
            const json progress =
                parse_json(response, "async load progress");
            if (progress.at("state") == "loaded") {
                loaded = true;
                break;
            }
        }
        std::this_thread::sleep_for(std::chrono::milliseconds(20));
    }
    check(loaded, "async load must eventually report loaded");

    response = post_json(router, "/api/models/load?wait=false",
                         json{{"name", "nope"}}, bearer_headers());
    expect_status(response, http::status::accepted,
                  "POST /api/models/load?wait=false unknown");
    bool failed = false;
    const auto failed_deadline =
        std::chrono::steady_clock::now() + std::chrono::seconds(5);
    while (std::chrono::steady_clock::now() < failed_deadline) {
        response = call(router, http::verb::get,
                        "/api/models/load/progress?model=nope");
        if (response.result() == http::status::ok) {
            const json progress =
                parse_json(response, "async failed load progress");
            if (progress.at("state") == "failed") {
                check(progress.at("error").get<std::string>().find(
                          "model not found") != std::string::npos,
                      "async validation failure must reach progress");
                failed = true;
                break;
            }
        }
        std::this_thread::sleep_for(std::chrono::milliseconds(20));
    }
    check(failed, "async validation failure must be visible in progress");
}

void test_load_progress_failure(const std::string& model_path,
                                 const std::string& eos_path) {
    CppWorkerConfig config = engine_config(model_path, eos_path);
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/models/load",
                                  json{{"name", "broken"}}, bearer_headers());
    expect_status(response, http::status::internal_server_error,
                  "POST /api/models/load broken");
    response = call(router, http::verb::get,
                    "/api/models/load/progress?model=broken");
    expect_status(response, http::status::ok,
                  "GET /api/models/load/progress failed");
    const json failed =
        parse_json(response, "GET /api/models/load/progress failed");
    check(failed.at("state") == "failed" &&
              failed.at("error").get<std::string>().find("failed to load") !=
                  std::string::npos,
          "failed load progress must keep state and error");
    response = call(router, http::verb::get, "/api/models");
    expect_status(response, http::status::ok, "models after failed load");
    bool failed_model = false;
    const json failed_models =
        parse_json(response, "models after failed load");
    for (const auto& model : failed_models.at("models")) {
        if (model.at("name") == "broken" &&
            model.at("state") == "failed" &&
            model.at("loaded") == false) {
            failed_model = true;
        }
    }
    check(failed_model, "/api/models must expose failed load state");
}

void test_copy_split_model(const std::string& model_path,
                            const std::string& eos_path) {
    const std::filesystem::path temp_dir =
        std::filesystem::temp_directory_path() /
        ("cppworker-split-copy-" + std::to_string(std::time(nullptr)));
    std::filesystem::create_directories(temp_dir, std::error_code{});
    const std::filesystem::path first =
        temp_dir / "splitcopy-00001-of-00002.gguf";
    const std::filesystem::path second =
        temp_dir / "splitcopy-00002-of-00002.gguf";
    std::filesystem::copy_file(
        model_path, first, std::filesystem::copy_options::overwrite_existing);
    {
        std::ofstream second_part(second, std::ios::binary);
        const std::string filler(128, 'x');
        second_part.write(filler.data(),
                          static_cast<std::streamsize>(filler.size()));
    }
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.engine.models_dir = temp_dir.string();
    config.engine.models = {{"splitcopy", first.string()}};
    config.engine.default_model.clear();
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(
        router, "/api/copy",
        json{{"source", "splitcopy"}, {"destination", "splitcopy2"}},
        bearer_headers());
    expect_status(response, http::status::ok, "copy split model");
    const json copied = parse_json(response, "copy split model");
    check(copied.at("split") == true && copied.at("filesCopied") == 2 &&
              std::filesystem::exists(
                  temp_dir / "splitcopy2-00001-of-00002.gguf") &&
              std::filesystem::exists(
                  temp_dir / "splitcopy2-00002-of-00002.gguf") &&
              std::filesystem::exists(temp_dir / "splitcopy2.gguf.json"),
          "split copy must duplicate every part and write a sidecar");
    response = call(router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok, "tags after split copy");
    const json tags = parse_json(response, "tags after split copy");
    bool alias_present = false;
    for (const auto& model : tags.at("models")) {
        if (model.at("name") == "splitcopy2") alias_present = true;
    }
    check(alias_present, "split copy alias must appear in tags");
    adapter.stop();
    std::filesystem::remove_all(temp_dir, std::error_code{});
}

void test_delete_configured_model(const std::string& model_path,
                                    const std::string& eos_path) {
    const std::filesystem::path temp_dir =
        std::filesystem::temp_directory_path() /
        ("cppworker-delete-" + std::to_string(std::time(nullptr)));
    std::filesystem::create_directories(temp_dir, std::error_code{});
    const std::filesystem::path source = temp_dir / "deletable.gguf";
    std::filesystem::copy_file(model_path, source,
                               std::filesystem::copy_options::overwrite_existing);
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.engine.models_dir = temp_dir.string();
    config.engine.models.push_back(
        {"deletable", source.string()});
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = call(router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok, "tags before configured delete");
    const json before = parse_json(response, "tags before configured delete");
    bool present = false;
    for (const auto& model : before.at("models")) {
        if (model.at("name") == "deletable") present = true;
    }
    check(present, "configured deletable model must be listed before delete");
    response = post_json(router, "/api/create",
                         json{{"name", "deletable-alias"},
                              {"from", "deletable"}},
                         bearer_headers());
    expect_status(response, http::status::ok, "create deletable alias");
    response = post_json(router, "/api/models/load",
                         json{{"name", "deletable-alias"}},
                         bearer_headers());
    expect_status(response, http::status::ok, "load deletable alias");
    response = post_json(router, "/api/delete",
                         json{{"name", "deletable"}}, bearer_headers());
    expect_error(response, http::status::conflict,
                 "delete configured model with loaded alias",
                 "alias of this model is loaded");
    response = post_json(router, "/api/models/unload",
                         json{{"name", "deletable-alias"}},
                         bearer_headers());
    expect_status(response, http::status::ok, "unload deletable alias");
    response = post_json(router, "/api/delete",
                         json{{"name", "deletable"}}, bearer_headers());
    expect_status(response, http::status::ok, "delete configured model");
    const json deleted = parse_json(response, "delete configured model");
    check(deleted.at("alias") == false && deleted.at("deletedFile") == true &&
              !std::filesystem::exists(source) &&
              std::filesystem::exists(temp_dir / "deletable.deleted.json"),
          "configured delete must remove the file and persist a marker");
    response = call(router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok, "tags after configured delete");
    const json after = parse_json(response, "tags after configured delete");
    bool still_present = false;
    bool alias_present = false;
    for (const auto& model : after.at("models")) {
        if (model.at("name") == "deletable") still_present = true;
        if (model.at("name") == "deletable-alias") alias_present = true;
    }
    check(!still_present && !alias_present,
          "configured delete must remove the model and its aliases");
    adapter.stop();
    CppWorkerAdapter restarted(config, CppWorkerState{});
    Router restart_router;
    restarted.register_routes(restart_router, make_api_auth(config));
    response = call(restart_router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok, "tags after restart");
    const json restarted_tags = parse_json(response, "tags after restart");
    bool reappeared = false;
    for (const auto& model : restarted_tags.at("models")) {
        if (model.at("name") == "deletable" ||
            model.at("name") == "deletable-alias") {
            reappeared = true;
        }
    }
    check(!reappeared,
          "deletion marker must keep the configured model and alias deleted after restart");
    restarted.stop();
    std::filesystem::remove_all(temp_dir, std::error_code{});
}

void test_delete_configured_split_model(const std::string& model_path,
                                          const std::string& eos_path) {
    const std::filesystem::path temp_dir =
        std::filesystem::temp_directory_path() /
        ("cppworker-split-delete-" + std::to_string(std::time(nullptr)));
    std::filesystem::create_directories(temp_dir, std::error_code{});
    const std::filesystem::path first =
        temp_dir / "splitdel-00001-of-00002.gguf";
    const std::filesystem::path second =
        temp_dir / "splitdel-00002-of-00002.gguf";
    std::filesystem::copy_file(
        model_path, first, std::filesystem::copy_options::overwrite_existing);
    {
        std::ofstream second_part(second, std::ios::binary);
        const std::string filler(128, 'x');
        second_part.write(filler.data(),
                          static_cast<std::streamsize>(filler.size()));
    }
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.engine.models_dir = temp_dir.string();
    config.engine.models = {{"splitdel", first.string()}};
    config.engine.default_model.clear();
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/delete",
                                  json{{"name", "splitdel"}},
                                  bearer_headers());
    expect_status(response, http::status::ok, "delete split configured model");
    const json deleted = parse_json(response, "delete split configured model");
    check(deleted.at("split") == true &&
              deleted.at("filesDeleted") == 2 &&
              !std::filesystem::exists(first) &&
              !std::filesystem::exists(second) &&
              std::filesystem::exists(temp_dir / "splitdel.deleted.json"),
          "split delete must remove every part and persist a marker");
    response = call(router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok, "tags after split delete");
    const json split_tags = parse_json(response, "tags after split delete");
    check(split_tags.at("models").empty(),
          "split model must disappear from tags after delete");
    adapter.stop();
    CppWorkerAdapter restarted(config, CppWorkerState{});
    Router restart_router;
    restarted.register_routes(restart_router, make_api_auth(config));
    response = call(restart_router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok, "tags after split restart");
    check(parse_json(response, "tags after split restart")
                  .at("models")
                  .empty(),
          "split deletion marker must survive restart");
    restarted.stop();
    std::filesystem::remove_all(temp_dir, std::error_code{});
}

void test_create_alias(const std::string& model_path) {
    const std::filesystem::path temp_dir =
        std::filesystem::temp_directory_path() /
        ("ol-cppworker-create-" +
         std::to_string(std::chrono::steady_clock::now()
                            .time_since_epoch()
                            .count()));
    std::filesystem::create_directories(temp_dir);
    const std::filesystem::path source_path = temp_dir / "tiny_llama.gguf";
    std::filesystem::copy_file(model_path, source_path);
    CppWorkerConfig config;
    config.build_identity.service = "cppworker";
    config.build_identity.version = "r261225-test";
    config.build_identity.commit = "abc1234";
    config.api_token = kToken;
    config.engine.enabled = true;
    config.engine.models = {{"tiny", source_path.string()}};
    config.engine.models_dir = temp_dir.string();
    config.engine.default_model = "tiny";
    config.engine.n_ctx = 256;
    config.engine.n_batch = 16;
    config.engine.n_ubatch = 8;
    config.engine.n_seq_max = 1;
    config.engine.n_threads = 1;
    config.engine.n_threads_batch = 1;
    config.engine.default_max_tokens = 8;
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));

    Response response = post_json(
        router, "/api/create",
        json{{"name", "tiny-created"}, {"from", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok, "POST /api/create alias");
    const json created = parse_json(response, "POST /api/create alias");
    check(created.at("status") == "created" &&
              created.at("name") == "tiny-created",
          "create must report the alias name");
    check(std::filesystem::exists(temp_dir / "tiny-created.gguf.json"),
          "create must write the alias sidecar");

    response = call(router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok, "GET /api/tags after create");
    const json created_tags =
        parse_json(response, "GET /api/tags after create");
    bool saw_alias = false;
    for (const auto& model : created_tags.at("models")) {
        if (model.at("name") == "tiny-created") saw_alias = true;
    }
    check(saw_alias, "created alias must appear in /api/tags immediately");
    for (const auto& model : created_tags.at("models")) {
        if (model.at("name") != "tiny-created") continue;
        check(model.at("details").at("parent_model") == "tiny",
              "alias tags must identify the parent model");
    }

    response = call(router, http::verb::get, "/api/models/files");
    expect_status(response, http::status::ok, "GET /api/models/files after create");
    check(parse_json(response, "GET /api/models/files after create")
                  .at("aliasCount") == 1,
          "created alias must appear in /api/models/files");

    response = post_json(router, "/api/models/load",
                         json{{"name", "tiny-created"}}, bearer_headers());
    expect_status(response, http::status::ok, "load created alias");
    response = call(router, http::verb::get, "/api/show?name=tiny-created");
    expect_status(response, http::status::ok, "show created alias");
    check(parse_json(response, "show created alias").at("loaded") == true,
          "created alias must load and show as loaded");
    response = call(router, http::verb::get, "/api/ps");
    expect_status(response, http::status::ok, "ps created alias");
    for (const auto& model :
         parse_json(response, "ps created alias").at("models")) {
        if (model.at("name") != "tiny-created") continue;
        check(model.at("details").at("parent_model") == "tiny",
              "alias ps must identify the parent model");
    }
    response = post_json(router, "/api/models/unload",
                         json{{"name", "tiny-created"}}, bearer_headers());
    expect_status(response, http::status::ok, "unload created alias");
    response = post_json(router, "/api/delete",
                         json{{"name", "tiny-created"}}, bearer_headers());
    expect_status(response, http::status::ok, "delete alias");
    const json deleted =
        parse_json(response, "delete alias");
    check(deleted.at("status") == "deleted" &&
              deleted.at("alias") == true &&
              !std::filesystem::exists(temp_dir /
                                       "tiny-created.gguf.json") &&
              std::filesystem::exists(temp_dir / "tiny_llama.gguf"),
          "delete alias must remove only the sidecar");
    response = call(router, http::verb::get, "/api/tags");
    bool still_present = false;
    const json tags_after_delete =
        parse_json(response, "tags after alias delete");
    for (const auto& model : tags_after_delete.at("models")) {
        if (model.at("name") == "tiny-created") still_present = true;
    }
    check(!still_present, "deleted alias must vanish from tags");
    response = post_json(router, "/api/create",
                         json{{"name", "tiny-stale"},
                              {"from", "tiny"}},
                         bearer_headers());
    expect_status(response, http::status::ok, "create stale alias");
    std::filesystem::remove(temp_dir / "tiny-stale.gguf.json");
    response = call(router, http::verb::post, "/api/models/refresh",
                    "{}", bearer_headers());
    expect_status(response, http::status::ok, "refresh stale alias");
    response = call(router, http::verb::get, "/api/tags");
    bool stale_present = false;
    const json stale_tags =
        parse_json(response, "tags after stale alias refresh");
    for (const auto& model : stale_tags.at("models")) {
        if (model.at("name") == "tiny-stale") stale_present = true;
    }
    check(!stale_present,
          "missing alias sidecar must be pruned by refresh");
    response = post_json(router, "/api/copy",
                         json{{"source", "tiny"},
                              {"destination", "tiny-copy"}},
                         bearer_headers());
    expect_status(response, http::status::ok, "copy model");
    const json copied = parse_json(response, "copy model");
    check(copied.at("status") == "copied" &&
              copied.at("destination") == "tiny-copy" &&
              std::filesystem::exists(temp_dir / "tiny-copy.gguf") &&
              std::filesystem::exists(temp_dir / "tiny-copy.gguf.json") &&
              std::filesystem::file_size(temp_dir / "tiny-copy.gguf") ==
                  std::filesystem::file_size(temp_dir / "tiny_llama.gguf"),
          "copy must create an independent file and sidecar");
    response = call(router, http::verb::get, "/api/tags");
    const json copy_tags = parse_json(response, "tags after copy");
    bool copy_present = false;
    for (const auto& model : copy_tags.at("models")) {
        if (model.at("name") == "tiny-copy") copy_present = true;
    }
    check(copy_present, "copied model must appear in tags: " + copy_tags.dump());
    response = post_json(router, "/api/create",
                         json{{"name", "tiny-delete-method"},
                              {"from", "tiny"}},
                         bearer_headers());
    expect_status(response, http::status::ok, "create delete-method alias");
    response = call(router, http::verb::delete_,
                    "/api/delete?name=tiny-delete-method",
                    "", bearer_headers());
    expect_status(response, http::status::ok, "DELETE /api/delete alias");
    check(!std::filesystem::exists(temp_dir /
                                   "tiny-delete-method.gguf.json"),
          "DELETE method must remove the alias sidecar");
    adapter.stop();
    std::error_code error;
    std::filesystem::remove_all(temp_dir, error);
}

void test_model_alias(const std::string& model_path) {
    const std::filesystem::path temp_dir =
        std::filesystem::temp_directory_path() /
        ("ol-cppworker-alias-" +
         std::to_string(std::chrono::steady_clock::now()
                            .time_since_epoch()
                            .count()));
    std::filesystem::create_directories(temp_dir);
    const std::filesystem::path source_path =
        temp_dir / "tiny_llama.gguf";
    std::filesystem::copy_file(model_path, source_path);
    {
        std::ofstream sidecar(temp_dir / "tiny-alias.gguf.json");
        sidecar << R"({"name":"tiny-alias","source":"tiny_llama.gguf"})";
    }
    CppWorkerConfig config;
    config.build_identity.service = "cppworker";
    config.build_identity.version = "r261225-test";
    config.build_identity.commit = "abc1234";
    config.api_token = kToken;
    config.engine.enabled = true;
    config.engine.models = {{"tiny", source_path.string()}};
    config.engine.models_dir = temp_dir.string();
    config.engine.default_model = "tiny";
    config.engine.n_ctx = 256;
    config.engine.n_batch = 16;
    config.engine.n_ubatch = 8;
    config.engine.n_seq_max = 1;
    config.engine.n_threads = 1;
    config.engine.n_threads_batch = 1;
    config.engine.default_max_tokens = 8;
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = call(router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok, "GET /api/tags with alias");
    bool saw_alias = false;
    const json alias_tags = parse_json(response, "GET /api/tags with alias");
    for (const auto& model : alias_tags.at("models")) {
        if (model.at("name") == "tiny-alias") saw_alias = true;
    }
    check(saw_alias, "alias sidecar must be visible in /api/tags");
    response = post_json(router, "/api/models/load",
                         json{{"name", "tiny-alias"}}, bearer_headers());
    expect_status(response, http::status::ok, "load model alias");
    response = call(router, http::verb::get, "/api/show?name=tiny-alias");
    expect_status(response, http::status::ok, "GET /api/show alias");
    check(parse_json(response, "GET /api/show alias").at("loaded") == true,
          "alias model must load through the discovered source");
    response = call(router, http::verb::get, "/api/models/files");
    expect_status(response, http::status::ok,
                  "GET /api/models/files with alias");
    const json files = parse_json(response, "GET /api/models/files with alias");
    check(files.at("aliasCount") == 1 &&
              files.at("aliases").at(0).at("name") == "tiny-alias" &&
              files.at("aliases").at(0).at("sourceExists") == true,
          "/api/models/files must expose the discovered alias");
    adapter.stop();
    std::error_code error;
    std::filesystem::remove_all(temp_dir, error);
}

void test_imported_model_can_load(const std::string& model_path,
                                  const std::string& eos_path) {
    const auto temp_dir =
        std::filesystem::temp_directory_path() / "ol-cppworker-import-load-test";
    std::error_code cleanup_error;
    std::filesystem::remove_all(temp_dir, cleanup_error);
    std::filesystem::create_directories(temp_dir);
    std::ifstream input(model_path, std::ios::binary);
    const std::string bytes((std::istreambuf_iterator<char>(input)),
                            std::istreambuf_iterator<char>());
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.engine.models_dir = temp_dir.string();
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    adapter.start();
    std::string invalid_gguf(24, '\0');
    invalid_gguf.replace(0, 4, "GGUF");
    invalid_gguf[4] = 3;
    invalid_gguf[8] = static_cast<char>(0xff);
    invalid_gguf[9] = static_cast<char>(0xff);
    invalid_gguf[10] = static_cast<char>(0xff);
    invalid_gguf[11] = static_cast<char>(0xff);
    Response response = call(
        router, http::verb::post,
        "/api/models/import?filename=invalid.gguf", invalid_gguf,
        bearer_headers());
    expect_status(response, http::status::bad_request,
                  "import structurally invalid GGUF");
    check(parse_json(response, "invalid GGUF import").at("code") ==
              "invalid_gguf",
          "invalid GGUF import must use invalid_gguf code");

    response = call(
        router, http::verb::post,
        "/api/models/import?filename=imported.gguf", bytes,
        bearer_headers());
    expect_status(response, http::status::ok, "import tiny model");
    response = post_json(router, "/api/models/load",
                         json{{"name", "imported"}}, bearer_headers());
    expect_status(response, http::status::ok, "load imported model");
    response = post_json(
        router, "/api/generate",
        json{{"model", "imported"}, {"prompt", "a"}, {"stream", false},
             {"options", json{{"num_predict", 1}}}},
        bearer_headers());
    expect_status(response, http::status::ok, "generate imported model");
    adapter.stop();
    std::filesystem::remove_all(temp_dir, cleanup_error);
}

void test_model_refresh_scan(const std::string& model_path,
                             const std::string& eos_path) {
    const auto temp_dir =
        std::filesystem::temp_directory_path() / "ol-cppworker-refresh-test";
    std::error_code cleanup_error;
    std::filesystem::remove_all(temp_dir, cleanup_error);
    std::filesystem::create_directories(temp_dir);
    std::filesystem::copy_file(model_path, temp_dir / "extra.gguf",
                               std::filesystem::copy_options::overwrite_existing,
                               cleanup_error);
    check(!cleanup_error, "refresh test must copy the tiny model");
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.engine.models_dir = temp_dir.string();
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    adapter.start();
    Response response = call(router, http::verb::post, "/api/models/refresh");
    expect_status(response, http::status::ok, "POST /api/models/refresh");
    response = call(router, http::verb::get, "/api/tags");
    expect_status(response, http::status::ok, "GET /api/tags after refresh");
    const json tags = parse_json(response, "GET /api/tags after refresh");
    bool found_extra = false;
    for (const auto& model : tags.at("models")) {
        if (model.at("name") == "extra" && model.at("loaded") == false) {
            found_extra = true;
        }
    }
    check(found_extra,
          "models_dir refresh must add a new GGUF to the live catalog");
    adapter.stop();
    std::filesystem::remove_all(temp_dir, cleanup_error);
}

void test_generate_context(const std::string& model_path,
                           const std::string& eos_path) {
    const CppWorkerConfig config = engine_config(model_path, eos_path);
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    adapter.start();
    Response response = post_json(router, "/api/models/load",
                                  json{{"name", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok, "load tiny for context");
    response = post_json(
        router, "/api/generate",
        json{{"model", "tiny"}, {"prompt", "hi"}, {"stream", false},
             {"options", json{{"num_predict", 1}}}},
        bearer_headers());
    expect_status(response, http::status::ok, "generate first context");
    check(std::string(response["X-Request-Id"]).rfind("gen-", 0) == 0,
          "generate response must echo the generated request id");
    const json first = parse_json(response, "generate first context");
    check(first.contains("context") && first.at("context").is_array() &&
              !first.at("context").empty(),
          "/api/generate must return its token context");
    response = post_json(
        router, "/api/generate",
        json{{"model", "tiny"}, {"prompt", "hi"}, {"stream", false},
             {"context", first.at("context")},
             {"options", json{{"num_predict", 1}}}},
        bearer_headers());
    expect_status(response, http::status::ok, "generate with context");
    const json second = parse_json(response, "generate with context");
    check(second.at("prompt_eval_count").get<std::size_t>() >=
              first.at("prompt_eval_count").get<std::size_t>(),
          "context continuation must include prefix tokens");
    const Response last_prompt = call(
        router, http::verb::get, "/api/v1/cppworker/debug/last-prompt", {},
        bearer_headers());
    expect_status(last_prompt, http::status::ok, "last prompt after context");
    const json last_prompt_json =
        parse_json(last_prompt, "last prompt after context");
    check(last_prompt_json.at("prompt_tokens_reused").get<std::size_t>() > 0,
          "last-prompt must expose reused prefix tokens");
    check(last_prompt_json.at("request_id").get<std::string>().rfind("gen-", 0) ==
              0,
          "last-prompt must expose the generated request id");
    const Response metrics = call(router, http::verb::get,
                                  "/api/infer/metrics");
    expect_status(metrics, http::status::ok, "metrics after context");
    check(parse_json(metrics, "metrics after context")
                  .at("totals")
                  .at("prompt_tokens_reused")
                  .get<std::size_t>() > 0,
          "metrics must include reused prefix token totals");
    response = post_json(
        router, "/api/generate",
        json{{"model", "tiny"}, {"prompt", "hi"}, {"stream", false},
             {"context", "not-an-array"}},
        bearer_headers());
    expect_status(response, http::status::bad_request,
                  "generate with invalid context");
    adapter.stop();
}

}  // namespace

void test_size_vram_estimate(const std::string& model_path,
                             const std::string& eos_path) {
    CppWorkerConfig config = engine_config(model_path, eos_path);
    config.engine.n_gpu_layers = 1;
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/models/load",
                                  json{{"name", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok, "size_vram fixture load");
    response = call(router, http::verb::get, "/api/models");
    expect_status(response, http::status::ok, "size_vram models");
    const json models = parse_json(response, "size_vram models");
    const json& item = models.at("models").at(0);
    check(item.contains("size_vram") &&
              item.at("size_vram").get<std::uint64_t>() > 0,
          "loaded model card must include a non-zero size_vram estimate");
    adapter.stop();
}

void test_kv_plan_geometry_probes() {
    ol::adapters::cppworker::NativeKvPlanTestProbe loop;
    loop.architecture = "inkling2_loop";
    loop.n_layers = 24;
    loop.n_heads = 8;
    loop.n_kv_heads = 2;
    loop.key_length = 64;
    loop.value_length = 64;
    loop.loop_count = 4;
    loop.loop_core_start = 4;
    loop.loop_core_end = 20;
    const json loop_plan = ol::adapters::cppworker::native_kv_plan_test_probe(
        loop, 128, "f16");
    check(loop_plan.at("source") == "plan" &&
              loop_plan.at("exact") == true &&
              loop_plan.at("slots") == 72 &&
              loop_plan.at("kvLayers") == 72 &&
              loop_plan.at("loopVisits") == 72 &&
              loop_plan.at("bytesPerToken").get<double>() == 36864.0,
          "loop KV plan must count loop visitation slots");

    ol::adapters::cppworker::NativeKvPlanTestProbe loop_swa;
    loop_swa.architecture = "inkling2_loop";
    loop_swa.n_layers = 4;
    loop_swa.n_heads = 8;
    loop_swa.n_kv_heads = 2;
    loop_swa.key_length = 8;
    loop_swa.value_length = 8;
    loop_swa.loop_count = 2;
    loop_swa.loop_core_start = 1;
    loop_swa.loop_core_end = 3;
    loop_swa.sliding_window = 128;
    loop_swa.swa_pattern = "1010";
    const json loop_swa_plan =
        ol::adapters::cppworker::native_kv_plan_test_probe(loop_swa, 256, "f16");
    check(loop_swa_plan.at("slots") == 6 &&
              loop_swa_plan.at("swaLayers") == 3 &&
              loop_swa_plan.at("globalLayers") == 3,
          "loop+SWA probe must map visit slots back to physical layers");

    ol::adapters::cppworker::NativeKvPlanTestProbe swa;
    swa.architecture = "gemma4";
    swa.n_layers = 2;
    swa.n_heads = 8;
    swa.n_kv_heads = 4;
    swa.key_length = 8;
    swa.value_length = 8;
    swa.sliding_window = 128;
    swa.swa_pattern = "10";
    const json swa_plan = ol::adapters::cppworker::native_kv_plan_test_probe(
        swa, 256, "f16");
    check(swa_plan.at("swaLayers") == 1 &&
              swa_plan.at("globalLayers") == 1 &&
              swa_plan.at("source") == "plan" &&
              swa_plan.at("totalBytes").get<double>() == 49152.0,
          "SWA probe must mix global and window-capped layers");
}

void test_swa_kv_plan(const std::string& swa_path,
                      const std::string& eos_path) {
    CppWorkerConfig config = engine_config(swa_path, eos_path);
    config.engine.models[0] = {"tiny", swa_path};
    CppWorkerAdapter adapter(config, CppWorkerState{});
    Router router;
    adapter.register_routes(router, make_api_auth(config));
    Response response = post_json(router, "/api/models/load",
                                  json{{"name", "tiny"}}, bearer_headers());
    expect_status(response, http::status::ok, "SWA fixture load");
    response = call(router, http::verb::get, "/api/models");
    expect_status(response, http::status::ok, "SWA models");
    const json models = parse_json(response, "SWA models");
    const json& plan = models.at("models").at(0).at("kvPlan");
    check(plan.at("source") == "plan" && plan.at("exact") == true &&
              plan.at("swaLayers") == 1 && plan.at("globalLayers") == 0 &&
              plan.at("swaWindow") == 128 &&
              plan.at("bytesPerToken").get<double>() == 128.0 &&
              plan.at("totalBytes").get<double>() == 16384.0,
          "SWA KV plan must cap windowed layers at the sliding window");
    adapter.stop();
}

int main(int argc, char** argv) {
    if (argc != 4) {
        std::cerr << "usage: " << (argc > 0 ? argv[0] : "test")
                  << " <tiny-gguf-path> <tiny-eos-gguf-path> <tiny-swa-gguf-path>\n";
        return 2;
    }

    const std::string model_path = argv[1];
    const std::string eos_path = argv[2];
    const std::string swa_path = argv[3];
    test_available_engine(model_path, eos_path);
    test_no_default_model(model_path);
    test_engine_unavailable();
    test_generation_timeout(model_path, eos_path);
    test_split_path_normalization(model_path);
    test_model_alias(model_path);
    test_create_alias(model_path);
    test_copy_split_model(model_path, eos_path);
    test_delete_configured_model(model_path, eos_path);
    test_delete_configured_split_model(model_path, eos_path);
    test_capacity_plan_lease(model_path, eos_path);
    test_profile_sync(model_path, eos_path);
    test_profile_slot_plan(model_path, eos_path);
    test_profile_multi_slot_plan(model_path, eos_path);
    test_profile_lazy_load(model_path, eos_path);
    test_profile_lazy_operator_validation(model_path, eos_path);
    test_profile_lazy_shadow(model_path, eos_path);
    test_profile_disabled(model_path, eos_path);
    test_profile_ignore_defaults(model_path, eos_path);
    test_async_load_accepted(model_path, eos_path);
    test_load_progress_failure(model_path, eos_path);
    test_imported_model_can_load(model_path, eos_path);
    test_model_refresh_scan(model_path, eos_path);
    test_generate_context(model_path, eos_path);
    test_kv_plan_geometry_probes();
    test_swa_kv_plan(swa_path, eos_path);
    test_size_vram_estimate(model_path, eos_path);
    test_ram_fit_rejection(model_path, eos_path);
    std::cout << "cppworker engine route tests passed\n";
    return 0;
}
