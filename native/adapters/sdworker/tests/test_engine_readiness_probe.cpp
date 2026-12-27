#include "ol/adapters/sdworker/sdworker_adapter.hpp"
#include "ol/worker_runtime/http_server.hpp"
#include "ol/worker_runtime/worker_runtime.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

#include <atomic>
#include <chrono>
#include <cstdint>
#include <cstdlib>
#include <filesystem>
#include <functional>
#include <iostream>
#include <memory>
#include <mutex>
#include <string>
#include <thread>
#include <utility>

namespace asio = boost::asio;
namespace beast = boost::beast;
namespace http = boost::beast::http;
using tcp = asio::ip::tcp;

namespace {

using json = nlohmann::json;

using ol::adapters::sdworker::SdWorkerAdapter;
using ol::adapters::sdworker::SdWorkerConfig;
using ol::worker_runtime::ApiAuth;
using ol::worker_runtime::HttpServer;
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

bool wait_until(const std::function<bool()>& condition,
                std::chrono::milliseconds timeout =
                    std::chrono::milliseconds{4000}) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    while (std::chrono::steady_clock::now() < deadline) {
        if (condition()) {
            return true;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{5});
    }
    return condition();
}

Response client_request(std::uint16_t port,
                        http::verb method,
                        const std::string& target) {
    asio::io_context io;
    tcp::resolver resolver(io);
    tcp::socket socket(io);
    const auto endpoints = resolver.resolve("127.0.0.1", std::to_string(port));
    asio::connect(socket, endpoints);

    http::request<http::string_body> request{method, target, 11};
    request.set(http::field::host, "127.0.0.1");
    request.prepare_payload();
    request.keep_alive(false);
    http::write(socket, request);

    beast::flat_buffer buffer;
    http::response<http::string_body> response;
    http::read(socket, buffer, response);
    boost::system::error_code ignored;
    socket.shutdown(tcp::socket::shutdown_both, ignored);
    return response;
}

json parse_json(const Response& response, const std::string& what) {
    try {
        return json::parse(response.body());
    } catch (const std::exception& error) {
        fail(what + ": invalid JSON: " + error.what());
    }
}

class TempDir {
public:
    TempDir() : path_(make_path()) {}

    ~TempDir() {
        std::error_code ignored;
        std::filesystem::remove_all(path_, ignored);
    }

    TempDir(const TempDir&) = delete;
    TempDir& operator=(const TempDir&) = delete;

    const std::filesystem::path& path() const {
        return path_;
    }

private:
    static std::filesystem::path make_path() {
        static std::atomic<std::uint64_t> counter{0};
        const auto stamp = static_cast<std::uint64_t>(
            std::chrono::steady_clock::now().time_since_epoch().count());
        return std::filesystem::temp_directory_path() /
               ("ol_sd_probe_" + std::to_string(stamp) + "_" +
                std::to_string(counter.fetch_add(1)));
    }

    std::filesystem::path path_;
};

// Fake engine exposing only GET /sdcpp/v1/capabilities. The response can be
// swapped by tests and every probe is counted.
class FakeEngine {
public:
    FakeEngine()
        : server_(io_, options(), [this](const Request& request) {
              return handle(request);
          }) {
        server_.start();
        port_ = server_.port();
        thread_ = std::thread([this] { io_.run(); });
    }

    ~FakeEngine() {
        stop();
    }

    FakeEngine(const FakeEngine&) = delete;
    FakeEngine& operator=(const FakeEngine&) = delete;

    std::uint16_t port() const noexcept {
        return port_;
    }

    void stop() noexcept {
        bool expected = false;
        if (!stopped_.compare_exchange_strong(expected, true)) {
            return;
        }
        server_.stop();
        io_.stop();
        if (thread_.joinable()) {
            thread_.join();
        }
    }

    void set_capabilities_response(http::status status, std::string body) {
        std::lock_guard<std::mutex> lock(mutex_);
        status_ = status;
        body_ = std::move(body);
    }

    int capabilities_count() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return capabilities_count_;
    }

private:
    static HttpServerOptions options() {
        HttpServerOptions result;
        result.host = "127.0.0.1";
        result.port = 0;
        return result;
    }

    static Response make_response(http::status status, const std::string& body) {
        Response response{status, 11};
        response.set(http::field::content_type, "application/json");
        response.body() = body;
        return response;
    }

    Response handle(const Request& request) {
        std::lock_guard<std::mutex> lock(mutex_);
        const auto target_view = request.target();
        const std::string target(target_view.data(), target_view.size());
        if (request.method() == http::verb::get &&
            target == "/sdcpp/v1/capabilities") {
            ++capabilities_count_;
            return make_response(status_, body_);
        }
        return make_response(http::status::not_found,
                             R"({"error":"not found"})");
    }

    asio::io_context io_;
    HttpServer server_;
    std::thread thread_;
    std::uint16_t port_ = 0;
    std::atomic<bool> stopped_{false};
    mutable std::mutex mutex_;
    http::status status_ = http::status::ok;
    std::string body_ = "{}";
    int capabilities_count_ = 0;
};

class TestRuntime {
public:
    explicit TestRuntime(SdWorkerConfig config)
        : runtime_(io_, HttpServerOptions{}, ApiAuth{"secret-token"},
                   std::make_unique<SdWorkerAdapter>(std::move(config))) {
        runtime_.start();
        thread_ = std::thread([this] { io_.run(); });
    }

    ~TestRuntime() {
        stop();
    }

    TestRuntime(const TestRuntime&) = delete;
    TestRuntime& operator=(const TestRuntime&) = delete;

    std::uint16_t port() const noexcept {
        return runtime_.port();
    }

    void stop() {
        if (stopped_) {
            return;
        }
        stopped_ = true;
        runtime_.stop();
        io_.stop();
        if (thread_.joinable()) {
            thread_.join();
        }
    }

private:
    asio::io_context io_;
    WorkerRuntime runtime_;
    std::thread thread_;
    bool stopped_ = false;
};

SdWorkerConfig make_config(const std::filesystem::path& artifacts_dir,
                           std::uint16_t engine_port,
                           bool probe_enabled) {
    SdWorkerConfig config;
    config.version = "probe-test";
    config.pinned_sd_server_revision = "pinned-probe-test";
    config.jobs.engine.base_url =
        "http://127.0.0.1:" + std::to_string(engine_port);
    config.jobs.engine.timeout = std::chrono::milliseconds{500};
    config.jobs.artifacts_dir = artifacts_dir.string();
    config.jobs.poll_interval = std::chrono::milliseconds{500};
    config.jobs.max_active_jobs = 4;
    config.engine_probe.enabled = probe_enabled;
    config.engine_probe.interval = std::chrono::milliseconds{10};
    return config;
}

json get_health(std::uint16_t port) {
    const Response response =
        client_request(port, http::verb::get, "/health");
    check(response.result() == http::status::ok, "GET /health must return 200");
    return parse_json(response, "GET /health");
}

json get_capabilities(std::uint16_t port) {
    const Response response = client_request(
        port, http::verb::get, "/api/image/capabilities");
    check(response.result() == http::status::ok,
          "GET /api/image/capabilities must return 200");
    return parse_json(response, "GET capabilities");
}

json wait_for_health_state(std::uint16_t port,
                           const std::string& wanted,
                           std::chrono::milliseconds timeout =
                               std::chrono::milliseconds{4000}) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    json last = json::object();
    while (std::chrono::steady_clock::now() < deadline) {
        last = get_health(port);
        if (last.at("state") == wanted) {
            return last;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{5});
    }
    fail("health did not reach state '" + wanted + "' (last: " + last.dump() +
         ")");
}

json wait_for_capabilities_engine(std::uint16_t port,
                                  std::chrono::milliseconds timeout =
                                      std::chrono::milliseconds{4000}) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    json last = json::object();
    while (std::chrono::steady_clock::now() < deadline) {
        last = get_capabilities(port);
        if (last.contains("engine")) {
            return last;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{5});
    }
    fail("capabilities did not expose engine data (last: " + last.dump() + ")");
}

const char* kLoadedCapabilities = R"JSON({
  "model": {"name": "probe-model", "stem": "probe-model", "path": "/probe.gguf"},
  "current_mode": "img_gen",
  "supported_modes": ["img_gen"],
  "samplers": ["euler"],
  "limits": {
    "min_width": 128, "max_width": 2048,
    "min_height": 128, "max_height": 2048,
    "max_batch_count": 4, "max_queue_size": 32,
    "max_upscale_width": 8192, "max_upscale_height": 8192
  },
  "future_probe_field": {"preserved": true}
})JSON";

void test_probe_disabled_by_default() {
    const SdWorkerConfig defaults;
    check(!defaults.engine_probe.enabled,
          "engine probe must be disabled by default");
    check(defaults.engine_probe.interval == std::chrono::milliseconds{5000},
          "engine probe interval default must be 5000 ms");

    TempDir temp_dir;
    FakeEngine engine;
    engine.set_capabilities_response(http::status::ok, kLoadedCapabilities);

    TestRuntime runtime(make_config(temp_dir.path(), engine.port(), false));
    std::this_thread::sleep_for(std::chrono::milliseconds{60});
    check(engine.capabilities_count() == 0,
          "disabled probe must not contact the engine");

    const json health = get_health(runtime.port());
    check(health.at("state") == "not_loaded" &&
              health.at("model_loaded") == false &&
              health.at("model") == "",
          "disabled probe must preserve the unloaded health contract");
    check(!health.contains("engine_error"),
          "disabled probe must not add engine_error");

    const json caps = get_capabilities(runtime.port());
    check(caps.at("ready") == false && caps.at("state") == "not_loaded",
          "disabled probe must keep capabilities unloaded");
    check(!caps.contains("engine") && !caps.contains("model") &&
              !caps.contains("engine_error"),
          "disabled probe must not add engine/model fields");
    check(caps.at("limits").at("max_width") == 4096,
          "disabled probe must keep static worker limits");
    check(caps.at("pinned_sd_server_revision") == "pinned-probe-test",
          "pinned revision must stay configured");
}

void test_probe_loaded_then_transport_failure() {
    TempDir temp_dir;
    FakeEngine engine;
    engine.set_capabilities_response(http::status::ok, kLoadedCapabilities);

    TestRuntime runtime(make_config(temp_dir.path(), engine.port(), true));
    const json health = wait_for_health_state(runtime.port(), "loaded");
    check(health.at("model_loaded") == true &&
              health.at("model") == "probe-model",
          "probe success must report the engine model as loaded");
    check(health.at("state") == "loaded", "health state must be loaded");
    check(health.at("sd_server_pid") == 0,
          "probe must not invent an engine PID");
    check(health.at("queue_in_flight") == 0 && health.at("queue_size") == 0,
          "queue counters must stay JobStore-backed");
    check(!health.contains("engine_error"),
          "successful probe must clear engine_error");
    check(wait_until([&] { return engine.capabilities_count() >= 2; }),
          "probe must repeat on the configured interval");

    const json caps = get_capabilities(runtime.port());
    check(caps.at("ready") == true && caps.at("state") == "loaded",
          "capabilities must be ready only when the model is loaded");
    check(caps.at("model") == "probe-model",
          "capabilities must expose the probe model");
    check(caps.contains("engine") && caps.at("engine").is_object() &&
              caps.at("engine").at("future_probe_field").at("preserved") == true,
          "capabilities must expose the raw engine object");
    const json& limits = caps.at("limits");
    check(limits.at("min_width") == 128 && limits.at("max_width") == 2048 &&
              limits.at("min_height") == 128 &&
              limits.at("max_height") == 2048 &&
              limits.at("max_batch_count") == 4,
          "safe engine limits must be merged into worker limits");
    check(limits.at("queue_size") == 0 && limits.at("queue_in_flight") == 0 &&
              limits.at("queue_waiting") == 0,
          "engine max_queue_size must not replace native queue counters");
    check(caps.at("pinned_sd_server_revision") == "pinned-probe-test",
          "pinned revision semantics must stay unchanged");
    check(!caps.contains("pid"),
          "probe must not invent a pid in capabilities");

    engine.stop();
    const json failed = wait_for_health_state(
        runtime.port(), "error", std::chrono::milliseconds{6000});
    check(failed.at("model_loaded") == false && failed.at("model") == "",
          "failed probe must not keep a stale loaded model");
    check(failed.at("sd_server_pid") == 0,
          "failed probe must not invent a PID");
    check(failed.contains("engine_error") &&
              !failed.at("engine_error").get<std::string>().empty(),
          "failed probe must expose engine_error");
    check(failed.at("queue_in_flight") == 0 &&
              failed.at("queue_size") == 0,
          "failed probe must keep JobStore queue counters");

    const json failed_caps = get_capabilities(runtime.port());
    check(failed_caps.at("ready") == false &&
              failed_caps.at("state") == "error",
          "failed probe must not claim readiness");
    check(!failed_caps.contains("model") && !failed_caps.contains("engine"),
          "failed probe must clear stale engine/model data");
    check(failed_caps.contains("engine_error"),
          "failed probe may expose engine_error in capabilities");
    check(failed_caps.at("limits").at("max_width") == 4096 &&
              failed_caps.at("limits").at("min_width") == 64,
          "failed probe must revert to static worker limits");
}

void test_probe_no_model_is_not_loaded() {
    TempDir temp_dir;
    FakeEngine engine;
    engine.set_capabilities_response(
        http::status::ok,
        R"JSON({
          "model": {"name": "", "stem": "", "path": ""},
          "limits": {"min_width": 128, "max_width": 2048,
                     "min_height": 128, "max_height": 2048,
                     "max_batch_count": 4}
        })JSON");

    TestRuntime runtime(make_config(temp_dir.path(), engine.port(), true));
    const json caps = wait_for_capabilities_engine(runtime.port());
    check(caps.at("state") == "not_loaded" && caps.at("ready") == false,
          "probe success without a model must stay not_loaded");
    check(!caps.contains("model"),
          "probe success without a model must omit model");
    check(caps.contains("engine"),
          "reachable engine without a model may expose raw capabilities");
    check(caps.at("limits").at("min_width") == 128 &&
              caps.at("limits").at("max_width") == 2048,
          "engine limits may be exposed even without a loaded model");

    const json health = get_health(runtime.port());
    check(health.at("state") == "not_loaded" &&
              health.at("model_loaded") == false && health.at("model") == "",
          "health must report not_loaded when the engine has no model");
    check(!health.contains("engine_error"),
          "reachable engine without a model is not a probe error");
}

void test_probe_parse_error() {
    TempDir temp_dir;
    FakeEngine engine;
    engine.set_capabilities_response(http::status::ok, "{not-json");

    TestRuntime runtime(make_config(temp_dir.path(), engine.port(), true));
    const json health = wait_for_health_state(runtime.port(), "error");
    check(health.at("model_loaded") == false && health.at("model") == "",
          "parse error must not claim a loaded model");
    check(health.contains("engine_error") &&
              health.at("engine_error").get<std::string>().find(
                  "parse capabilities") != std::string::npos,
          "parse error must be surfaced in engine_error");

    const json caps = get_capabilities(runtime.port());
    check(caps.at("ready") == false && caps.at("state") == "error",
          "parse error must keep capabilities not ready");
    check(!caps.contains("engine") && !caps.contains("model"),
          "parse error must not expose stale engine data");
}

void test_probe_inconsistent_limits_ignored() {
    TempDir temp_dir;
    FakeEngine engine;
    engine.set_capabilities_response(
        http::status::ok,
        R"JSON({
          "model": {"name": "probe-model", "stem": "probe-model", "path": "/probe.gguf"},
          "limits": {"min_width": 8192, "max_width": 8192,
                     "min_height": 8192, "max_height": 8192,
                     "max_batch_count": 0}
        })JSON");

    TestRuntime runtime(make_config(temp_dir.path(), engine.port(), true));
    wait_for_health_state(runtime.port(), "loaded");
    const json caps = get_capabilities(runtime.port());
    check(caps.at("ready") == true, "loaded model must be ready");
    check(caps.at("limits").at("min_width") == 64 &&
              caps.at("limits").at("max_width") == 4096 &&
              caps.at("limits").at("min_height") == 64 &&
              caps.at("limits").at("max_height") == 4096 &&
              caps.at("limits").at("max_batch_count") == 8,
          "inconsistent engine limits must not produce invalid worker limits");
}

void test_probe_clean_stop() {
    TempDir temp_dir;
    FakeEngine engine;
    engine.set_capabilities_response(http::status::ok, kLoadedCapabilities);

    TestRuntime runtime(make_config(temp_dir.path(), engine.port(), true));
    wait_for_health_state(runtime.port(), "loaded");
    check(wait_until([&] { return engine.capabilities_count() >= 2; }),
          "probe must be running before clean-stop test");

    const auto stop_started = std::chrono::steady_clock::now();
    runtime.stop();
    const auto stopped_after = std::chrono::steady_clock::now();
    const int count_at_stop = engine.capabilities_count();
    std::this_thread::sleep_for(std::chrono::milliseconds{40});
    check(engine.capabilities_count() == count_at_stop,
          "probe thread must not continue after stop");
    check(stopped_after - stop_started < std::chrono::seconds{5},
          "probe stop must join without hanging");
}

} // namespace

int main() {
    test_probe_disabled_by_default();
    test_probe_loaded_then_transport_failure();
    test_probe_no_model_is_not_loaded();
    test_probe_parse_error();
    test_probe_inconsistent_limits_ignored();
    test_probe_clean_stop();

    std::cout << "PASS: sdworker engine readiness probe\n";
    return 0;
}
