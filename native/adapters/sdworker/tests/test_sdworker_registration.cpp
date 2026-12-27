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
#include <vector>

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

bool starts_with(const std::string& text, const std::string& prefix) {
    return text.size() >= prefix.size() &&
           text.compare(0, prefix.size(), prefix) == 0;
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
                        const std::string& target,
                        const std::string& body = {}) {
    asio::io_context io;
    tcp::resolver resolver(io);
    tcp::socket socket(io);
    const auto endpoints = resolver.resolve("127.0.0.1", std::to_string(port));
    asio::connect(socket, endpoints);

    http::request<http::string_body> request{method, target, 11};
    request.set(http::field::host, "127.0.0.1");
    if (!body.empty()) {
        request.set(http::field::content_type, "application/json");
        request.body() = body;
    }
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
               ("ol_sdworker_reg_" + std::to_string(stamp) + "_" +
                std::to_string(counter.fetch_add(1)));
    }

    std::filesystem::path path_;
};

// Fake balancer with the registration, heartbeat and unregister routes used by
// RegistrationSession.
class FakeBalancer {
public:
    FakeBalancer()
        : server_(io_, options(), [this](const Request& request) {
              return handle(request);
          }) {
        server_.start();
        port_ = server_.port();
        thread_ = std::thread([this] { io_.run(); });
    }

    ~FakeBalancer() {
        stop();
    }

    FakeBalancer(const FakeBalancer&) = delete;
    FakeBalancer& operator=(const FakeBalancer&) = delete;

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

    void fail_next_posts(int count) {
        std::lock_guard<std::mutex> lock(mutex_);
        failures_remaining_ = count;
    }

    void force_conflict(bool value) {
        std::lock_guard<std::mutex> lock(mutex_);
        conflict_ = value;
    }

    int post_count() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return post_count_;
    }

    int get_count() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return get_count_;
    }

    int delete_count() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return delete_count_;
    }

    std::string last_post_target() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_post_target_;
    }

    std::string last_post_token() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_post_token_;
    }

    std::string last_post_content_type() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_post_content_type_;
    }

    json last_post_body() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_post_body_;
    }

    std::string last_get_target() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_get_target_;
    }

    std::string last_get_token() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_get_token_;
    }

    std::string last_delete_target() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_delete_target_;
    }

    std::string last_delete_token() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_delete_token_;
    }

private:
    static HttpServerOptions options() {
        HttpServerOptions result;
        result.host = "127.0.0.1";
        result.port = 0;
        return result;
    }

    static Response make_response(http::status status,
                                  const std::string& body = {}) {
        Response response{status, 11};
        response.set(http::field::content_type, "application/json");
        response.body() = body;
        return response;
    }

    Response handle(const Request& request) {
        std::lock_guard<std::mutex> lock(mutex_);
        const auto token_view = request["X-API-Token"];
        const std::string token(token_view.data(), token_view.size());
        if (token != "secret-token") {
            return make_response(http::status::unauthorized,
                                 R"({"error":"unauthorized"})");
        }
        const auto target_view = request.target();
        const std::string target(target_view.data(), target_view.size());

        if (request.method() == http::verb::post &&
            target == "/api/v1/backends") {
            ++post_count_;
            last_post_target_ = target;
            last_post_token_ = token;
            const auto content_type_view = request[http::field::content_type];
            last_post_content_type_.assign(content_type_view.data(),
                                           content_type_view.size());
            try {
                last_post_body_ = json::parse(request.body());
            } catch (const std::exception&) {
                last_post_body_ = json::object();
            }
            if (failures_remaining_ > 0) {
                --failures_remaining_;
                return make_response(http::status::internal_server_error,
                                     "temporary failure");
            }
            if (conflict_) {
                return make_response(http::status::conflict,
                                     R"({"error":"id conflict"})");
            }
            return make_response(http::status::created, R"({"ok":true})");
        }
        if (request.method() == http::verb::get &&
            starts_with(target, "/api/v1/backends/")) {
            ++get_count_;
            last_get_target_ = target;
            last_get_token_ = token;
            return make_response(http::status::ok, R"({"id":"sdworker-test"})");
        }
        if (request.method() == http::verb::delete_ &&
            starts_with(target, "/api/v1/backends/")) {
            ++delete_count_;
            last_delete_target_ = target;
            last_delete_token_ = token;
            return make_response(http::status::no_content);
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
    int post_count_ = 0;
    int get_count_ = 0;
    int delete_count_ = 0;
    int failures_remaining_ = 0;
    bool conflict_ = false;
    std::string last_post_target_;
    std::string last_post_token_;
    std::string last_post_content_type_;
    json last_post_body_ = json::object();
    std::string last_get_target_;
    std::string last_get_token_;
    std::string last_delete_target_;
    std::string last_delete_token_;
};

// Minimal fake sd-server that accepts img_gen and keeps the job generating.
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

    int submit_count() const {
        return submit_count_.load();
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
        const auto target_view = request.target();
        const std::string target(target_view.data(), target_view.size());
        if (request.method() == http::verb::post &&
            target == "/sdcpp/v1/img_gen") {
            ++submit_count_;
            json body{
                {"id", "engine_job_1"},
                {"kind", "img_gen"},
                {"status", "queued"},
                {"created", 1700000000},
                {"poll_url", "/sdcpp/v1/jobs/engine_job_1"},
            };
            return make_response(http::status::accepted, body.dump());
        }
        if (request.method() == http::verb::get &&
            starts_with(target, "/sdcpp/v1/jobs/")) {
            json body{
                {"id", "engine_job_1"},
                {"kind", "img_gen"},
                {"status", "generating"},
                {"created", 1700000000},
                {"queue_position", 0},
            };
            return make_response(http::status::ok, body.dump());
        }
        if (request.method() == http::verb::post &&
            target.rfind("/sdcpp/v1/jobs/", 0) == 0) {
            return make_response(
                http::status::conflict,
                R"({"error":"job is currently generating and cannot be interrupted yet"})");
        }
        return make_response(http::status::not_found,
                             R"({"error":"not found"})");
    }

    asio::io_context io_;
    HttpServer server_;
    std::thread thread_;
    std::uint16_t port_ = 0;
    std::atomic<bool> stopped_{false};
    std::atomic<int> submit_count_{0};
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

SdWorkerConfig make_config(std::uint16_t balancer_port,
                           std::uint16_t engine_port,
                           const std::filesystem::path& artifacts_dir) {
    SdWorkerConfig config;
    config.version = "test-version";
    config.jobs.engine.base_url =
        "http://127.0.0.1:" + std::to_string(engine_port);
    config.jobs.engine.timeout = std::chrono::milliseconds{500};
    config.jobs.artifacts_dir = artifacts_dir.string();
    config.jobs.poll_interval = std::chrono::milliseconds{5};
    config.jobs.max_active_jobs = 9;

    config.registration.enabled = true;
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer_port);
    config.registration.api_token = "secret-token";
    config.registration.timeout = std::chrono::milliseconds{1000};
    config.registration.backend_id = "sdworker-test";
    config.registration.advertise_host = "worker.test";
    // Explicit advertised port; it must not be replaced by the runtime's
    // ephemeral listener port.
    config.registration.advertise_port = 18093;
    config.registration.extra = json{{"customField", "custom-value"}};
    config.registration.worker_commit = "abc123";
    config.registration.worker_build_date = "2026-12-25";
    config.registration.worker_rpc_proto = "rpc-1";
    config.registration.worker_identity_source = "test_source";
    config.registration.retry_interval = std::chrono::milliseconds{10};
    config.registration.heartbeat_interval = std::chrono::milliseconds{20};
    config.registration.max_attempts = 0;
    return config;
}

json wait_for_job_engine_id(std::uint16_t port,
                            const std::string& id,
                            std::chrono::milliseconds timeout =
                                std::chrono::milliseconds{4000}) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    json last = json::object();
    while (std::chrono::steady_clock::now() < deadline) {
        const Response response =
            client_request(port, http::verb::get, "/api/image/jobs/" + id);
        if (response.result() == http::status::ok) {
            const json body = parse_json(response, "GET job");
            last = body.at("job");
            if (last.contains("engine_job_id") &&
                last.at("engine_job_id").is_string() &&
                !last.at("engine_job_id").get<std::string>().empty()) {
                return last;
            }
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{5});
    }
    fail("job " + id + " did not reach the engine (last: " + last.dump() + ")");
}

void test_registration_payload_retry_heartbeat_and_delete() {
    TempDir temp_dir;
    FakeBalancer balancer;
    FakeEngine engine;
    balancer.fail_next_posts(2);

    TestRuntime runtime(make_config(balancer.port(), engine.port(), temp_dir.path()));

    check(wait_until([&] {
              return balancer.post_count() >= 3 && balancer.get_count() >= 1;
          }),
          "registration did not retry, succeed and heartbeat");
    check(balancer.post_count() == 3,
          "registration must stop after the first successful POST");
    check(balancer.last_post_target() == "/api/v1/backends",
          "registration must POST /api/v1/backends");
    check(balancer.last_post_content_type() == "application/json",
          "registration must send JSON");
    check(balancer.last_post_token() == "secret-token",
          "registration must send X-API-Token");

    const json payload = balancer.last_post_body();
    check(payload.at("id") == "sdworker-test", "payload id");
    check(payload.at("name") == "sdworker-test", "payload name");
    check(payload.at("host") == "worker.test", "payload host");
    check(payload.at("imagePort") == 18093,
          "payload imagePort must use the configured advertise port");
    check(payload.at("backendType") == "image_cpp", "payload backendType");
    check(payload.at("gpuMode") == "auto", "payload gpuMode");
    check(payload.at("weight") == 100, "payload weight");
    check(payload.at("maxConcurrentRequests") == 9,
          "payload maxConcurrentRequests must derive from the job queue limit");
    check(payload.at("maxModels") == 1, "payload maxModels");
    check(payload.at("labels") ==
              json::array({"sdworker", "auto-registered", "image"}),
          "payload labels must match the Go sdworker defaults");
    check(payload.at("workerVersion") == "test-version",
          "payload workerVersion must fall back to the worker version");
    check(payload.at("workerCommit") == "abc123", "payload workerCommit");
    check(payload.at("workerBuildDate") == "2026-12-25",
          "payload workerBuildDate");
    check(payload.at("workerRpcProto") == "rpc-1", "payload workerRpcProto");
    check(payload.at("workerIdentitySource") == "test_source",
          "payload workerIdentitySource");
    check(payload.at("customField") == "custom-value",
          "payload extra metadata must pass through");
    check(!payload.contains("apiStyle"),
          "sdworker registration must not add apiStyle");

    check(balancer.last_get_target() == "/api/v1/backends/sdworker-test",
          "heartbeat must GET the backend");
    check(balancer.last_get_token() == "secret-token",
          "heartbeat must send X-API-Token");

    const Response health =
        client_request(runtime.port(), http::verb::get, "/health");
    check(health.result() == http::status::ok, "health must stay available");
    check(health.body().find("secret-token") == std::string::npos,
          "registration token must not appear in health");
    const Response caps = client_request(
        runtime.port(), http::verb::get, "/api/image/capabilities");
    check(caps.result() == http::status::ok, "capabilities must stay available");
    check(caps.body().find("secret-token") == std::string::npos,
          "registration token must not appear in capabilities");
    const Response jobs = client_request(
        runtime.port(), http::verb::get, "/api/image/jobs");
    check(jobs.result() == http::status::ok, "jobs must stay available");
    check(jobs.body().find("secret-token") == std::string::npos,
          "registration token must not appear in job responses");

    runtime.stop();
    check(balancer.delete_count() == 1,
          "adapter stop must DELETE the registered backend");
    check(balancer.last_delete_target() == "/api/v1/backends/sdworker-test",
          "unregister must DELETE the backend path");
    check(balancer.last_delete_token() == "secret-token",
          "unregister must send X-API-Token");
}

void test_registration_conflict_does_not_retry_or_delete() {
    TempDir temp_dir;
    FakeBalancer balancer;
    FakeEngine engine;
    balancer.force_conflict(true);

    TestRuntime runtime(make_config(balancer.port(), engine.port(), temp_dir.path()));
    check(wait_until([&] { return balancer.post_count() >= 1; }),
          "conflict session did not attempt registration");
    std::this_thread::sleep_for(std::chrono::milliseconds{100});
    check(balancer.post_count() == 1,
          "non-auto-registered conflict must not be retried");
    check(balancer.get_count() == 0,
          "conflict must not start heartbeats");
    runtime.stop();
    check(balancer.delete_count() == 0,
          "conflict must not DELETE an operator-owned backend");
}

void test_registration_disabled_or_incomplete() {
    TempDir temp_dir;
    FakeBalancer balancer;
    FakeEngine engine;

    const SdWorkerConfig defaults;
    check(!defaults.registration.enabled,
          "registration must be disabled by default");
    check(defaults.registration.balancer_url.empty() &&
              defaults.registration.backend_id.empty() &&
              defaults.registration.advertise_host.empty() &&
              defaults.registration.advertise_port == 0,
          "registration must have no host/id defaults");

    const auto starts_nothing = [&](SdWorkerConfig config) {
        TestRuntime runtime(
            std::move(config));
        std::this_thread::sleep_for(std::chrono::milliseconds{80});
        check(balancer.post_count() == 0 && balancer.get_count() == 0 &&
                  balancer.delete_count() == 0,
              "disabled/incomplete registration must not contact the balancer");
        runtime.stop();
        check(balancer.delete_count() == 0,
              "disabled registration must not DELETE on stop");
    };

    SdWorkerConfig disabled =
        make_config(balancer.port(), engine.port(), temp_dir.path());
    disabled.registration.enabled = false;
    starts_nothing(std::move(disabled));

    SdWorkerConfig no_id =
        make_config(balancer.port(), engine.port(), temp_dir.path());
    no_id.registration.backend_id.clear();
    starts_nothing(std::move(no_id));

    SdWorkerConfig no_host =
        make_config(balancer.port(), engine.port(), temp_dir.path());
    no_host.registration.advertise_host.clear();
    starts_nothing(std::move(no_host));

    SdWorkerConfig no_url =
        make_config(balancer.port(), engine.port(), temp_dir.path());
    no_url.registration.balancer_url.clear();
    starts_nothing(std::move(no_url));

    SdWorkerConfig no_port =
        make_config(balancer.port(), engine.port(), temp_dir.path());
    no_port.registration.advertise_port = 0;
    starts_nothing(std::move(no_port));
}

void test_clean_stop_with_registration_and_running_job() {
    TempDir temp_dir;
    FakeBalancer balancer;
    FakeEngine engine;
    TestRuntime runtime(make_config(balancer.port(), engine.port(), temp_dir.path()));

    check(wait_until([&] { return balancer.get_count() >= 1; }),
          "registration did not complete before the job test");

    const Response generated = client_request(
        runtime.port(), http::verb::post, "/api/image/generate",
        json{{"prompt", "x"}, {"seed", 1}}.dump());
    check(generated.result() == http::status::accepted,
          "generate must return 202");
    check(generated.body().find("secret-token") == std::string::npos,
          "registration token must not appear in generate responses");
    const json generated_body = parse_json(generated, "POST generate");
    const std::string job_id = generated_body.at("id").get<std::string>();
    const json running = wait_for_job_engine_id(runtime.port(), job_id);
    check(running.at("state") == "running",
          "the job must be running when stop is requested");

    const auto stop_started = std::chrono::steady_clock::now();
    runtime.stop();
    const auto stopped_after = std::chrono::steady_clock::now();
    check(stopped_after - stop_started < std::chrono::seconds{5},
          "registration and job service must stop without leaking or hanging");
    check(balancer.delete_count() == 1,
          "stopping adapter with registration and job service must DELETE");
    check(engine.submit_count() == 1,
          "the active job must have reached the fake engine");
}

} // namespace

int main() {
    test_registration_payload_retry_heartbeat_and_delete();
    test_registration_conflict_does_not_retry_or_delete();
    test_registration_disabled_or_incomplete();
    test_clean_stop_with_registration_and_running_job();

    std::cout << "PASS: sdworker registration payload/retry/heartbeat/stop\n";
    return 0;
}
