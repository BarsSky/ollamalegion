#include "ol/adapters/unimateworker/unimateworker_adapter.hpp"
#include "ol/worker_runtime/http_server.hpp"
#include "ol/worker_runtime/worker_runtime.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/core/string_type.hpp>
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
#include <random>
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

using ol::adapters::unimateworker::UnimateWorkerAdapter;
using ol::adapters::unimateworker::UnimateWorkerConfig;
using ol::adapters::unimateworker::make_api_auth;
using ol::worker_runtime::HttpServer;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::WorkerRuntime;

constexpr char kOutboundToken[] = "outbound-secret";
constexpr char kInboundToken[] = "inbound-token";
constexpr std::uint16_t kAdvertisePort = 18100;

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

std::string to_string(beast::string_view value) {
    return value.empty() ? std::string{}
                         : std::string(value.data(), value.size());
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

bool response_contains(const Response& response, const std::string& needle) {
    if (response.body().find(needle) != std::string::npos) {
        return true;
    }
    for (const auto& field : response) {
        if (to_string(field.value()).find(needle) != std::string::npos) {
            return true;
        }
    }
    return false;
}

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
        const std::string token = to_string(request["X-API-Token"]);
        if (token != kOutboundToken) {
            return make_response(http::status::unauthorized,
                                 R"({"error":"unauthorized"})");
        }
        const std::string target = to_string(request.target());

        if (request.method() == http::verb::post &&
            target == "/api/v1/backends") {
            ++post_count_;
            last_post_target_ = target;
            last_post_token_ = token;
            last_post_content_type_ =
                to_string(request[http::field::content_type]);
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
                                 R"({"id":"unimate-gpu"})");
        }
        if (request.method() == http::verb::delete_ &&
            starts_with(target, "/api/v1/backends/")) {
            ++delete_count_;
            last_delete_target_ = target;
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
};

std::string make_temp_assets_dir() {
    std::error_code ec;
    auto base = std::filesystem::temp_directory_path(ec);
    if (ec) {
        base = std::filesystem::current_path();
    }
    const auto stamp =
        std::chrono::steady_clock::now().time_since_epoch().count();
    return (base / ("ol_unimateworker_registration_" +
                    std::to_string(std::random_device{}()) + "_" +
                    std::to_string(stamp)))
        .string();
}

UnimateWorkerConfig with_temp_assets_dir(UnimateWorkerConfig config,
                                         const std::string& assets_dir) {
    config.assets.assets_dir = assets_dir;
    return config;
}

class TestRuntime {
public:
    explicit TestRuntime(UnimateWorkerConfig config)
        : assets_dir_(make_temp_assets_dir()),
          runtime_(io_, HttpServerOptions{}, make_api_auth(kInboundToken),
                   std::make_unique<UnimateWorkerAdapter>(
                       with_temp_assets_dir(std::move(config), assets_dir_))) {
        runtime_.start();
        thread_ = std::thread([this] { io_.run(); });
    }

    ~TestRuntime() {
        stop();
        std::error_code ignored;
        std::filesystem::remove_all(assets_dir_, ignored);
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
    std::string assets_dir_;
    WorkerRuntime runtime_;
    std::thread thread_;
    bool stopped_ = false;
};

UnimateWorkerConfig make_config(std::uint16_t balancer_port) {
    UnimateWorkerConfig config;
    config.version.version = "test-version";
    config.registration.enabled = true;
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer_port);
    config.registration.api_token = kOutboundToken;
    config.registration.timeout = std::chrono::milliseconds{1000};
    config.registration.backend_id = "unimate-gpu";
    config.registration.advertise_host = "worker.test";
    config.registration.advertise_port = kAdvertisePort;
    config.registration.retry_interval = std::chrono::milliseconds{10};
    config.registration.max_attempts = 12;
    config.registration.heartbeat_interval = std::chrono::milliseconds{20};
    return config;
}

void check_no_outbound_token_in_responses(std::uint16_t port) {
    const Response health =
        client_request(port, http::verb::get, "/health");
    check(health.result() == http::status::ok,
          "GET /health must stay available with registration");
    check(!response_contains(health, kOutboundToken),
          "outbound registration token must not appear in /health");

    const Response version = client_request(
        port, http::verb::get, "/api/version",
        {{"X-API-Token", kInboundToken}});
    check(version.result() == http::status::ok,
          "GET /api/version must stay available with registration");
    check(!response_contains(version, kOutboundToken),
          "outbound registration token must not appear in /api/version");

    const Response capabilities = client_request(
        port, http::verb::get, "/api/unimate/capabilities",
        {{"X-API-Token", kInboundToken}});
    check(capabilities.result() == http::status::ok,
          "GET /api/unimate/capabilities must stay available with registration");
    check(!response_contains(capabilities, kOutboundToken),
          "outbound registration token must not appear in capabilities");

    const Response assets = client_request(
        port, http::verb::get, "/api/unimate/assets",
        {{"X-API-Token", kInboundToken}});
    check(assets.result() == http::status::ok,
          "GET /api/unimate/assets must stay available with registration");
    check(!response_contains(assets, kOutboundToken),
          "outbound registration token must not appear in asset responses");

    const Response jobs = client_request(
        port, http::verb::get, "/api/unimate/jobs",
        {{"X-API-Token", kInboundToken}});
    check(jobs.result() == http::status::ok,
          "GET /api/unimate/jobs must stay available with registration");
    check(!response_contains(jobs, kOutboundToken),
          "outbound registration token must not appear in job responses");

    // The outbound token is not an inbound credential.
    const Response outbound_as_inbound = client_request(
        port, http::verb::get, "/api/version",
        {{"X-API-Token", kOutboundToken}});
    check(outbound_as_inbound.result() == http::status::unauthorized,
          "outbound registration token must not authenticate inbound routes");
}

void test_registration_config_defaults() {
    const UnimateWorkerConfig defaults;
    const auto& reg = defaults.registration;

    check(!reg.enabled, "registration must be disabled by default");
    check(reg.balancer_url.empty(), "registration must have no balancer URL default");
    check(reg.api_token.empty(), "registration must have no API token default");
    check(reg.backend_id.empty(), "registration must have no backend id default");
    check(reg.advertise_host.empty(),
          "registration must have no advertise host default");
    check(reg.advertise_port == 0,
          "registration must have no advertise port default");
    check(reg.timeout == std::chrono::milliseconds{5000},
          "registration timeout must default to the Go 5 s client timeout");
    check(reg.labels == std::vector<std::string>{"auto-registered"},
          "registration labels must default to Go unimateworker labels");
    check(reg.extra.is_object() && reg.extra.empty(),
          "registration extra must default to an empty JSON object");
    check(reg.retry_interval == std::chrono::milliseconds{5000},
          "registration retry interval must default to 5 s");
    check(reg.max_attempts == 12,
          "registration max attempts must default to the Go unimateworker 12");
    check(reg.heartbeat_interval == std::chrono::milliseconds{0},
          "registration heartbeat must be disabled by default");
    check(defaults.surface == "/api/unimate",
          "registration config must not change the default surface");
    check(defaults.kind == "unimate",
          "registration config must not change the default kind");
}

void test_registration_payload_retry_heartbeat_and_no_delete() {
    FakeBalancer balancer;
    balancer.fail_next_posts(2);

    UnimateWorkerConfig config = make_config(balancer.port());
    config.registration.extra = json{{"customField", "custom-value"}};

    TestRuntime runtime(std::move(config));
    check(runtime.port() != 0, "WorkerRuntime did not bind an ephemeral port");

    check(wait_until([&] {
              return balancer.post_count() >= 3 && balancer.get_count() >= 1;
          }),
          "registration did not retry, succeed and heartbeat");

    check(balancer.post_count() == 3,
          "registration must stop after the first successful POST");
    check(balancer.last_post_target() == "/api/v1/backends",
          "registration must POST /api/v1/backends");
    check(balancer.last_post_content_type() == "application/json",
          "registration must send Content-Type: application/json");
    check(balancer.last_post_token() == kOutboundToken,
          "registration must send X-API-Token");

    const json payload = balancer.last_post_body();
    check(payload.size() == 8,
          "unimateworker payload must contain the Go fields plus extra");
    check(payload.at("id") == "unimate-gpu", "payload id");
    check(payload.at("name") == "unimateworker",
          "payload name must be the fixed Go service name");
    check(payload.at("host") == "worker.test", "payload host");
    check(payload.at("unimatePort") == kAdvertisePort,
          "payload unimatePort must use the advertised port");
    check(payload.at("backendType") == "unimate",
          "payload backendType must be unimate");
    check(payload.at("apiStyle") == "openai-compatible",
          "payload apiStyle must be openai-compatible");
    check(payload.at("labels") == json::array({"auto-registered"}),
          "payload labels must match the Go unimateworker defaults");
    check(payload.at("customField") == "custom-value",
          "payload extra metadata must pass through");
    check(!payload.contains("port") && !payload.contains("imagePort"),
          "unimateworker must advertise only unimatePort");
    check(!payload.contains("api_token") && !payload.contains("token"),
          "payload must never include the outbound API token");

    check(balancer.last_get_target() == "/api/v1/backends/unimate-gpu",
          "heartbeat must GET the backend path");
    check(balancer.last_get_token() == kOutboundToken,
          "heartbeat must send X-API-Token");

    check_no_outbound_token_in_responses(runtime.port());

    const auto stop_started = std::chrono::steady_clock::now();
    runtime.stop();
    check(std::chrono::steady_clock::now() - stop_started <
              std::chrono::seconds{5},
          "registration session must stop without hanging");
    check(balancer.delete_count() == 0,
          "unimateworker must not DELETE its backend on stop");
    check(balancer.last_delete_target().empty(),
          "stop must not send any DELETE request");

    const int gets_at_stop = balancer.get_count();
    std::this_thread::sleep_for(std::chrono::milliseconds{60});
    check(balancer.get_count() == gets_at_stop,
          "registration heartbeat must stop with the adapter");
}

void test_registration_conflict_is_idempotent_success() {
    FakeBalancer balancer;
    balancer.force_conflict(true);

    TestRuntime runtime(make_config(balancer.port()));
    check(wait_until([&] { return balancer.post_count() >= 1; }),
          "conflict session did not attempt registration");
    check(wait_until([&] { return balancer.get_count() >= 1; }),
          "409 must count as success and start heartbeats");
    std::this_thread::sleep_for(std::chrono::milliseconds{40});
    check(balancer.post_count() == 1,
          "409 must count as idempotent success and must not be retried");
    check(balancer.get_count() >= 1,
          "registered conflict session must keep heartbeating");

    runtime.stop();
    check(balancer.delete_count() == 0,
          "conflict/unimateworker must not DELETE its backend on stop");
}

void test_registration_heartbeat_is_optional() {
    FakeBalancer balancer;

    UnimateWorkerConfig config = make_config(balancer.port());
    config.registration.heartbeat_interval = std::chrono::milliseconds{0};

    TestRuntime runtime(std::move(config));
    check(wait_until([&] { return balancer.post_count() >= 1; }),
          "registration did not POST");
    std::this_thread::sleep_for(std::chrono::milliseconds{100});
    check(balancer.post_count() == 1,
          "successful registration must not retry");
    check(balancer.get_count() == 0,
          "heartbeat must stay disabled when heartbeat_interval is 0");

    runtime.stop();
    check(balancer.delete_count() == 0,
          "disabled heartbeat must not change the no-DELETE-on-stop policy");
}

void test_registration_max_attempts() {
    FakeBalancer balancer;
    balancer.fail_next_posts(100);

    UnimateWorkerConfig config = make_config(balancer.port());
    config.registration.max_attempts = 2;
    config.registration.heartbeat_interval = std::chrono::milliseconds{0};

    TestRuntime runtime(std::move(config));
    check(wait_until([&] { return balancer.post_count() >= 2; }),
          "registration did not retry across max_attempts");
    std::this_thread::sleep_for(std::chrono::milliseconds{80});
    check(balancer.post_count() == 2,
          "registration must stop after max_attempts failed POSTs");
    check(balancer.get_count() == 0,
          "failed registration must not start heartbeats");

    runtime.stop();
    check(balancer.delete_count() == 0,
          "failed registration must not DELETE on stop");
}

void test_registration_disabled_or_incomplete() {
    FakeBalancer balancer;

    const auto starts_nothing = [&](UnimateWorkerConfig config,
                                    const std::string& what) {
        TestRuntime runtime(std::move(config));
        std::this_thread::sleep_for(std::chrono::milliseconds{80});
        check(balancer.post_count() == 0 && balancer.get_count() == 0 &&
                  balancer.delete_count() == 0,
              what + " must not contact the balancer");
        runtime.stop();
        check(balancer.delete_count() == 0,
              what + " must not DELETE on stop");
    };

    UnimateWorkerConfig disabled = make_config(balancer.port());
    disabled.registration.enabled = false;
    starts_nothing(std::move(disabled), "disabled registration");

    UnimateWorkerConfig no_id = make_config(balancer.port());
    no_id.registration.backend_id.clear();
    starts_nothing(std::move(no_id), "registration without a backend id");

    UnimateWorkerConfig no_host = make_config(balancer.port());
    no_host.registration.advertise_host.clear();
    starts_nothing(std::move(no_host), "registration without an advertise host");

    UnimateWorkerConfig no_url = make_config(balancer.port());
    no_url.registration.balancer_url.clear();
    starts_nothing(std::move(no_url), "registration without a balancer URL");

    UnimateWorkerConfig blank_url = make_config(balancer.port());
    blank_url.registration.balancer_url = "   ";
    starts_nothing(std::move(blank_url), "registration with a blank balancer URL");

    UnimateWorkerConfig no_port = make_config(balancer.port());
    no_port.registration.advertise_port = 0;
    starts_nothing(std::move(no_port), "registration without an advertise port");
}

void test_clean_lifecycle_with_ephemeral_listener_and_explicit_port() {
    FakeBalancer balancer;

    UnimateWorkerConfig config = make_config(balancer.port());
    config.registration.heartbeat_interval = std::chrono::milliseconds{0};
    config.registration.advertise_port = 18101;
    config.registration.labels = {"custom-label", "auto-registered"};
    config.registration.extra = json{{"note", "custom"}};

    TestRuntime runtime(std::move(config));
    check(runtime.port() != 0,
          "WorkerRuntime must bind an ephemeral listener port");
    check(wait_until([&] { return balancer.post_count() >= 1; }),
          "registration did not POST on an ephemeral listener port");

    const json payload = balancer.last_post_body();
    check(payload.at("unimatePort") == 18101,
          "payload must use the explicit advertised port, not the listener port");
    check(payload.at("labels") ==
              json::array({"custom-label", "auto-registered"}),
          "payload labels must be configurable");
    check(payload.at("note") == "custom",
          "payload extra metadata must be configurable");

    const Response health =
        client_request(runtime.port(), http::verb::get, "/health");
    check(health.result() == http::status::ok,
          "listener must serve /health after registration");
    check(!response_contains(health, kOutboundToken),
          "listener must not expose the outbound token");

    const auto stop_started = std::chrono::steady_clock::now();
    runtime.stop();
    check(std::chrono::steady_clock::now() - stop_started <
              std::chrono::seconds{5},
          "clean stop with registration must not hang");
    check(balancer.delete_count() == 0,
          "clean stop must not DELETE the unimateworker backend");
}

} // namespace

int main() {
    test_registration_config_defaults();
    test_registration_payload_retry_heartbeat_and_no_delete();
    test_registration_conflict_is_idempotent_success();
    test_registration_heartbeat_is_optional();
    test_registration_max_attempts();
    test_registration_disabled_or_incomplete();
    test_clean_lifecycle_with_ephemeral_listener_and_explicit_port();

    std::cout << "PASS: unimateworker registration payload/retry/heartbeat/409/"
                 "no-delete/lifecycle\n";
    return 0;
}
