#include "ol/adapters/mediaworker/mediaworker_adapter.hpp"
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

using ol::adapters::mediaworker::make_api_auth;
using ol::adapters::mediaworker::MediaWorkerAdapter;
using ol::adapters::mediaworker::MediaWorkerConfig;
using ol::worker_runtime::HttpServer;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::WorkerRuntime;

constexpr const char* kInboundToken = "inbound-token";
constexpr const char* kRegistrationToken = "registration-secret-token";
constexpr const char* kTestVersion = "test-version";
constexpr std::uint16_t kAdvertisedPort = 18096;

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

Response client_request(
    std::uint16_t port,
    http::verb method,
    const std::string& target,
    const std::vector<std::pair<std::string, std::string>>& headers = {}) {
    asio::io_context io;
    tcp::resolver resolver(io);
    tcp::socket socket(io);
    const auto endpoints = resolver.resolve("127.0.0.1", std::to_string(port));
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

json parse_json(const Response& response, const std::string& what) {
    try {
        return json::parse(response.body());
    } catch (const std::exception& error) {
        fail(what + ": invalid JSON: " + error.what());
    }
}

// Fake balancer with the registration, heartbeat and unregister routes used by
// the common RegistrationSession.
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
        if (token != kRegistrationToken) {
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
            return make_response(http::status::ok,
                                 R"({"id":"mediaworker-test"})");
        }
        if (request.method() == http::verb::delete_ &&
            starts_with(target, "/api/v1/backends/")) {
            ++delete_count_;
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
};

// WorkerRuntime on 127.0.0.1:0 (ephemeral listener port) with the adapter
// mounted. The registration config advertises its own explicit mediaPort.
class TestRuntime {
public:
    explicit TestRuntime(MediaWorkerConfig config)
        : runtime_(io_,
                   HttpServerOptions{"127.0.0.1", 0, 8 * 1024 * 1024},
                   make_api_auth(config),
                   std::make_unique<MediaWorkerAdapter>(config)) {
        runtime_.start();
        port_ = runtime_.port();
        thread_ = std::thread([this] { io_.run(); });
    }

    ~TestRuntime() {
        stop();
    }

    TestRuntime(const TestRuntime&) = delete;
    TestRuntime& operator=(const TestRuntime&) = delete;

    std::uint16_t port() const noexcept {
        return port_;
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
    std::uint16_t port_ = 0;
    bool stopped_ = false;
};

MediaWorkerConfig make_config(std::uint16_t balancer_port) {
    MediaWorkerConfig config;
    config.version = kTestVersion;
    config.api_token = kInboundToken;

    config.registration.enabled = true;
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer_port);
    config.registration.api_token = kRegistrationToken;
    config.registration.timeout = std::chrono::milliseconds{1000};
    config.registration.backend_id = "mediaworker-test";
    config.registration.advertise_host = "worker.test";
    // Explicit advertised port; it must not be replaced by the runtime's
    // ephemeral listener port.
    config.registration.advertise_port = kAdvertisedPort;
    config.registration.extra = json{{"customField", "custom-value"}};
    config.registration.retry_interval = std::chrono::milliseconds{10};
    config.registration.heartbeat_interval = std::chrono::milliseconds{20};
    // Unlimited for the retry/conflict tests; max_attempts is tested separately.
    config.registration.max_attempts = 0;
    return config;
}

void test_registration_defaults() {
    const MediaWorkerConfig defaults;
    check(!defaults.registration.enabled,
          "registration must be disabled by default");
    check(defaults.registration.balancer_url.empty(),
          "registration must have no balancer URL default");
    check(defaults.registration.api_token.empty(),
          "registration must have no API token default");
    check(defaults.registration.backend_id.empty(),
          "registration must have no backend id default");
    check(defaults.registration.advertise_host.empty(),
          "registration must have no advertise host default");
    check(defaults.registration.advertise_port == 0,
          "registration must advertise no port by default");
    check(defaults.registration.timeout == std::chrono::milliseconds{5000},
          "registration timeout must default to the Go 5 s client timeout");
    check(defaults.registration.retry_interval ==
              std::chrono::milliseconds{5000},
          "registration retry interval must default to 5 s");
    check(defaults.registration.max_attempts == 12,
          "registration max_attempts must default to the Go mediaworker 12");
    check(defaults.registration.heartbeat_interval ==
              std::chrono::milliseconds{0},
          "registration heartbeat must be disabled by default");
    check(defaults.registration.labels ==
              std::vector<std::string>{"auto-registered"},
          "registration labels must default to the Go mediaworker labels");
    check(defaults.registration.extra.is_object() &&
              defaults.registration.extra.empty(),
          "registration extra metadata must default to an empty object");
}

void test_registration_payload_retry_with_heartbeat_disabled() {
    FakeBalancer balancer;
    balancer.fail_next_posts(2);
    MediaWorkerConfig config = make_config(balancer.port());
    // Heartbeat is optional (disabled by default): success must not start GETs.
    config.registration.heartbeat_interval = std::chrono::milliseconds{0};

    TestRuntime runtime(config);
    check(wait_until([&] { return balancer.post_count() >= 3; }),
          "registration did not retry after transient failures");
    std::this_thread::sleep_for(std::chrono::milliseconds{100});
    check(balancer.post_count() == 3,
          "registration must stop after the first successful POST");
    check(balancer.get_count() == 0,
          "disabled heartbeat must not GET the backend");
    check(balancer.delete_count() == 0,
          "mediaworker must not DELETE its backend while running");

    check(balancer.last_post_target() == "/api/v1/backends",
          "registration must POST /api/v1/backends");
    check(balancer.last_post_content_type() == "application/json",
          "registration must send JSON");
    check(balancer.last_post_token() == kRegistrationToken,
          "registration must send the outbound X-API-Token");

    const json payload = balancer.last_post_body();
    check(payload.at("id") == "mediaworker-test", "payload id");
    check(payload.at("name") == "mediaworker",
          "payload name must be the fixed Go mediaworker name");
    check(payload.at("host") == "worker.test", "payload host");
    check(payload.at("mediaPort") ==
              static_cast<int>(kAdvertisedPort),
          "payload mediaPort must use the configured advertise port");
    check(payload.at("backendType") == "media_gen", "payload backendType");
    check(payload.at("apiStyle") == "openai-compatible",
          "payload apiStyle must match Go mediaworker");
    check(payload.at("labels") == json::array({"auto-registered"}),
          "payload labels must default to the Go mediaworker labels");
    check(payload.at("customField") == "custom-value",
          "payload extra metadata must pass through");
    check(!payload.contains("imagePort"),
          "mediaworker payload must use mediaPort, not imagePort");

    runtime.stop();
    check(balancer.delete_count() == 0,
          "mediaworker stop must not DELETE the backend");
    std::this_thread::sleep_for(std::chrono::milliseconds{50});
    check(balancer.delete_count() == 0,
          "mediaworker stop must never DELETE the backend");
}

void test_registration_heartbeat_enabled() {
    FakeBalancer balancer;
    MediaWorkerConfig config = make_config(balancer.port());
    TestRuntime runtime(config);

    check(wait_until([&] { return balancer.get_count() >= 1; }),
          "optional heartbeat did not GET the registered backend");
    check(balancer.post_count() == 1,
          "registration must POST exactly once before heartbeating");
    check(balancer.last_get_target() ==
              "/api/v1/backends/mediaworker-test",
          "heartbeat must GET the backend by id");
    check(balancer.last_get_token() == kRegistrationToken,
          "heartbeat must send the outbound X-API-Token");

    runtime.stop();
    check(balancer.delete_count() == 0,
          "heartbeat-enabled stop must not DELETE the backend");
}

void test_registration_conflict_is_idempotent_success() {
    FakeBalancer balancer;
    balancer.force_conflict(true);
    MediaWorkerConfig config = make_config(balancer.port());
    TestRuntime runtime(config);

    // Go mediaworker treats 409 as "the record already exists": the common
    // session marks itself registered (so the optional heartbeat starts) and
    // does not retry or delete.
    check(wait_until([&] { return balancer.get_count() >= 1; }),
          "409 must be treated as success and start the heartbeat");
    check(balancer.post_count() == 1,
          "409 must not be retried");
    std::this_thread::sleep_for(std::chrono::milliseconds{120});
    check(balancer.post_count() == 1,
          "409 must remain a single POST attempt");
    check(balancer.delete_count() == 0,
          "409 session must not DELETE while running");

    runtime.stop();
    check(balancer.delete_count() == 0,
          "409 session must not DELETE on stop");
}

void test_registration_disabled_or_incomplete() {
    FakeBalancer balancer;

    const auto starts_nothing = [&](MediaWorkerConfig config) {
        TestRuntime runtime(config);
        std::this_thread::sleep_for(std::chrono::milliseconds{80});
        check(balancer.post_count() == 0 && balancer.get_count() == 0 &&
                  balancer.delete_count() == 0,
              "disabled/incomplete registration must not contact the balancer");
        runtime.stop();
        check(balancer.delete_count() == 0,
              "disabled registration must not DELETE on stop");
    };

    MediaWorkerConfig disabled = make_config(balancer.port());
    disabled.registration.enabled = false;
    starts_nothing(std::move(disabled));

    MediaWorkerConfig no_id = make_config(balancer.port());
    no_id.registration.backend_id.clear();
    starts_nothing(std::move(no_id));

    MediaWorkerConfig no_host = make_config(balancer.port());
    no_host.registration.advertise_host.clear();
    starts_nothing(std::move(no_host));

    MediaWorkerConfig no_url = make_config(balancer.port());
    no_url.registration.balancer_url.clear();
    starts_nothing(std::move(no_url));

    MediaWorkerConfig no_port = make_config(balancer.port());
    no_port.registration.advertise_port = 0;
    starts_nothing(std::move(no_port));

    MediaWorkerConfig whitespace = make_config(balancer.port());
    whitespace.registration.balancer_url = "   ";
    starts_nothing(std::move(whitespace));
}

void test_registration_max_attempts() {
    FakeBalancer balancer;
    balancer.fail_next_posts(100);
    MediaWorkerConfig config = make_config(balancer.port());
    config.registration.heartbeat_interval = std::chrono::milliseconds{0};
    config.registration.retry_interval = std::chrono::milliseconds{10};
    config.registration.max_attempts = 3;

    TestRuntime runtime(config);
    check(wait_until([&] { return balancer.post_count() >= 3; }),
          "registration did not reach the configured max_attempts");
    std::this_thread::sleep_for(std::chrono::milliseconds{100});
    check(balancer.post_count() == 3,
          "registration must stop at max_attempts");
    check(balancer.get_count() == 0,
          "failed registration must not heartbeat");
    runtime.stop();
    check(balancer.delete_count() == 0,
          "failed registration must not DELETE");
}

void test_registration_token_absent_from_responses() {
    FakeBalancer balancer;
    MediaWorkerConfig config = make_config(balancer.port());
    TestRuntime runtime(config);
    check(wait_until([&] { return balancer.post_count() >= 1; }),
          "registration did not POST before the response checks");

    const Response health =
        client_request(runtime.port(), http::verb::get, "/health");
    check(health.result() == http::status::ok,
          "GET /health must stay 200 while registration runs");
    check(health.body().find(kRegistrationToken) == std::string::npos,
          "registration token must not appear in /health");
    check(health.body().find(kInboundToken) == std::string::npos,
          "inbound API token must not appear in /health");

    const Response version = client_request(
        runtime.port(), http::verb::get, "/api/version",
        {{"X-API-Token", kInboundToken}});
    check(version.result() == http::status::ok,
          "GET /api/version must stay 200 while registration runs");
    check(version.body().find(kRegistrationToken) == std::string::npos,
          "registration token must not appear in /api/version");
    check(version.body().find(kInboundToken) == std::string::npos,
          "inbound API token must not appear in /api/version");
    check(parse_json(version, "GET /api/version").at("build_version") ==
              kTestVersion,
          "version response must remain the Go-shaped identity");

    const Response caps = client_request(
        runtime.port(), http::verb::get, "/api/media/capabilities",
        {{"X-API-Token", kInboundToken}});
    check(caps.result() == http::status::ok,
          "GET /api/media/capabilities must stay 200 while registration runs");
    check(caps.body().find(kRegistrationToken) == std::string::npos,
          "registration token must not appear in /api/media/capabilities");
    check(caps.body().find(kInboundToken) == std::string::npos,
          "inbound API token must not appear in /api/media/capabilities");
    check(parse_json(caps, "GET /api/media/capabilities").at("surface") ==
              "/api/media",
          "capabilities response must remain complete");

    const Response unauth =
        client_request(runtime.port(), http::verb::get, "/api/version");
    check(unauth.result() == http::status::unauthorized,
          "auth policy must stay unchanged after registration starts");
    check(unauth.body().find(kRegistrationToken) == std::string::npos,
          "registration token must not appear in 401 responses");

    runtime.stop();
    check(balancer.delete_count() == 0,
          "token test stop must not DELETE the backend");
}

void test_clean_lifecycle_ephemeral_listener_explicit_advertised_port() {
    FakeBalancer balancer;
    MediaWorkerConfig config = make_config(balancer.port());
    config.registration.backend_id = "mediaworker-lifecycle";
    config.registration.labels = {"auto-registered", "media"};
    TestRuntime runtime(config);

    const std::uint16_t listener_port = runtime.port();
    check(listener_port != 0,
          "WorkerRuntime with port 0 did not bind an ephemeral port");
    check(wait_until([&] { return balancer.get_count() >= 1; }),
          "registration did not complete with the runtime listener running");

    const json payload = balancer.last_post_body();
    check(payload.at("id") == "mediaworker-lifecycle", "payload id");
    check(payload.at("mediaPort") == static_cast<int>(kAdvertisedPort),
          "payload must advertise the explicit mediaPort");
    check(payload.at("labels") ==
              json::array({"auto-registered", "media"}),
          "configured labels must be sent as-is");

    const Response health =
        client_request(listener_port, http::verb::get, "/health");
    check(health.result() == http::status::ok,
          "worker must serve /health while registration is active");

    const auto stop_started = std::chrono::steady_clock::now();
    runtime.stop();
    const auto stopped_after = std::chrono::steady_clock::now();
    check(stopped_after - stop_started < std::chrono::seconds{5},
          "worker with registration must stop cleanly");
    check(balancer.delete_count() == 0,
          "clean stop must not DELETE the mediaworker backend");
}

} // namespace

int main() {
    test_registration_defaults();
    test_registration_payload_retry_with_heartbeat_disabled();
    test_registration_heartbeat_enabled();
    test_registration_conflict_is_idempotent_success();
    test_registration_disabled_or_incomplete();
    test_registration_max_attempts();
    test_registration_token_absent_from_responses();
    test_clean_lifecycle_ephemeral_listener_explicit_advertised_port();

    std::cout << "PASS: mediaworker registration payload/retry/heartbeat/"
                 "conflict/stop\n";
    return 0;
}
