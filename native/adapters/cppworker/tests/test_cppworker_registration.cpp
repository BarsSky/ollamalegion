#include "ol/adapters/cppworker/cppworker_adapter.hpp"
#include "ol/worker_runtime/http_server.hpp"
#include "ol/worker_runtime/worker_runtime.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/connect.hpp>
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
namespace http = beast::http;
using tcp = asio::ip::tcp;

namespace {

using json = nlohmann::json;

using ol::adapters::cppworker::CppWorkerAdapter;
using ol::adapters::cppworker::CppWorkerBuildIdentity;
using ol::adapters::cppworker::CppWorkerConfig;
using ol::adapters::cppworker::make_api_auth;
using ol::worker_runtime::HttpServer;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::WorkerRuntime;

constexpr const char* kInboundToken = "inbound-cppworker-token";
constexpr const char* kOutboundToken = "outbound-balancer-token";
constexpr const char* kCppWorkerToken = "cppworker-admin-token";
constexpr std::uint16_t kAdvertisePort = 18095;

constexpr const char* kIdentityVersion = "r261225-identity";
constexpr const char* kIdentityCommit = "abc1234";
constexpr const char* kIdentityBuildDate = "2026-12-25T01:00:00Z";
constexpr const char* kIdentityRpcProto = "6.0.0";
constexpr const char* kIdentityLlamaCommit = "d5c9f2a";
constexpr const char* kIdentityDigest =
    "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";

constexpr const char* kRegistrationBuildInfo = "llama-registration-explicit";
constexpr const char* kRegistrationVersion = "worker-version-registration";
constexpr const char* kRegistrationCommit = "worker-commit-registration";
constexpr const char* kRegistrationBuildDate = "2026-12-25T02:00:00Z";
constexpr const char* kRegistrationRpcProto = "6.1.0";
constexpr const char* kRegistrationIdentityDigest =
    "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210";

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

std::string to_string(beast::string_view value) {
    return std::string{value.data(), value.size()};
}

bool starts_with(const std::string& text, const std::string& prefix) {
    return text.size() >= prefix.size() &&
           text.compare(0, prefix.size(), prefix) == 0;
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

bool response_contains(const Response& response, const std::string& needle) {
    if (response.body().find(needle) != std::string::npos) {
        return true;
    }
    for (const auto& field : response) {
        if (field.name_string().find(needle) != std::string::npos ||
            field.value().find(needle) != std::string::npos) {
            return true;
        }
    }
    return false;
}

CppWorkerBuildIdentity full_identity() {
    CppWorkerBuildIdentity identity;
    identity.service = "cppworker";
    identity.version = kIdentityVersion;
    identity.image_tag = "r261225-0100";
    identity.commit = kIdentityCommit;
    identity.commit_full = "abc1234def5678abc1234def5678abc1234def56";
    identity.commit_date = "2026-12-25T00:00:00Z";
    identity.build_date = kIdentityBuildDate;
    identity.author = "Build Bot <build@example.com>";
    identity.llama_commit = kIdentityLlamaCommit;
    identity.llama_date = "2026-12-01";
    identity.rpc_proto = kIdentityRpcProto;
    identity.identity_digest = kIdentityDigest;
    return identity;
}

// Fake balancer implementing the registration routes used by the common
// RegistrationSession. All requests must carry the outbound X-API-Token.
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
            return make_response(http::status::ok, R"({"id":"cppworker-test"})");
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

// WorkerRuntime on 127.0.0.1:0 with the adapter mounted. The listener gets an
// ephemeral port; registration advertises its own explicit cppWorkerPort.
class TestRuntime {
public:
    explicit TestRuntime(const CppWorkerConfig& config)
        : runtime_(io_,
                   HttpServerOptions{"127.0.0.1", 0, 8 * 1024 * 1024},
                   make_api_auth(config),
                   std::make_unique<CppWorkerAdapter>(config)) {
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

CppWorkerConfig make_config(std::uint16_t balancer_port) {
    CppWorkerConfig config;
    config.build_identity = full_identity();
    config.api_token = kInboundToken;

    auto& reg = config.registration;
    reg.enabled = true;
    // Trailing slash exercises the common session's URL normalization.
    reg.balancer_url =
        "http://127.0.0.1:" + std::to_string(balancer_port) + "/";
    reg.api_token = kOutboundToken;
    reg.timeout = std::chrono::milliseconds{1000};
    reg.backend_id = "cppworker-test";
    reg.advertise_host = "worker.test";
    reg.advertise_port = kAdvertisePort;
    reg.max_concurrent_requests = 3;
    reg.build_info = kRegistrationBuildInfo;
    reg.worker_version = kRegistrationVersion;
    reg.worker_commit = kRegistrationCommit;
    reg.worker_build_date = kRegistrationBuildDate;
    reg.worker_rpc_proto = kRegistrationRpcProto;
    reg.worker_identity_digest = kRegistrationIdentityDigest;
    reg.cppworker_api_token = kCppWorkerToken;
    reg.retry_interval = std::chrono::milliseconds{10};
    reg.heartbeat_interval = std::chrono::milliseconds{0};
    reg.max_attempts = 0;
    return config;
}

void test_registration_defaults() {
    const CppWorkerConfig defaults;
    const auto& reg = defaults.registration;

    check(!reg.enabled, "registration must be disabled by default");
    check(reg.balancer_url.empty(),
          "registration must have no balancer URL default");
    check(reg.api_token.empty(),
          "registration must have no outbound token default");
    check(reg.timeout == std::chrono::milliseconds{10000},
          "registration timeout must default to the Go 10 s client timeout");
    check(reg.backend_id.empty(),
          "registration must have no backend id default");
    check(reg.advertise_host.empty(),
          "registration must have no advertise host default");
    check(reg.advertise_port == 0,
          "registration must have no advertise port default");
    check(reg.gpu_mode == "auto",
          "registration gpuMode must default to Go's auto");
    check(reg.weight == 100, "registration weight must default to Go's 100");
    check(reg.max_concurrent_requests == 1,
          "registration maxConcurrentRequests must default to the Go "
          "effectiveNParallel fallback, not a host/GPU/model value");
    check(reg.max_models == 4,
          "registration maxModels must default to the Go cppworker 4");
    check(reg.labels ==
              std::vector<std::string>{"cppworker", "auto-registered"},
          "registration labels must default to the Go cppworker labels");
    check(reg.build_info.empty(),
          "registration buildInfo must default to undefined and fall back to "
          "build_identity.llama_commit");
    check(reg.worker_version.empty() && reg.worker_commit.empty() &&
              reg.worker_build_date.empty() && reg.worker_rpc_proto.empty() &&
              reg.worker_identity_digest.empty(),
          "registration worker identity overrides must default to empty and "
          "fall back to build_identity");
    check(reg.cppworker_api_token.empty(),
          "registration cppWorkerApiToken override must default to empty and "
          "fall back to config.api_token");
    check(reg.retry_interval == std::chrono::milliseconds{30000},
          "registration retry interval must default to Go's 30 s");
    check(reg.max_attempts == 0,
          "registration max attempts must default to Go's unlimited (0)");
    check(reg.heartbeat_interval == std::chrono::milliseconds{0},
          "registration heartbeat must be disabled by default: Go uses a local "
          "/health probe, not a balancer GET");

    check(defaults.api_token.empty(),
          "existing inbound api_token default must stay empty");
    check(defaults.build_identity.version.empty(),
          "existing build identity default must stay empty");
}

void test_registration_payload_retry_with_heartbeat_disabled() {
    FakeBalancer balancer;
    balancer.fail_next_posts(2);

    CppWorkerConfig config = make_config(balancer.port());
    TestRuntime runtime(config);
    check(runtime.port() != 0, "WorkerRuntime did not bind an ephemeral port");

    check(wait_until([&] { return balancer.post_count() >= 3; }),
          "registration did not retry after two transient failures");
    std::this_thread::sleep_for(std::chrono::milliseconds{100});
    check(balancer.post_count() == 3,
          "registration must stop after the first successful POST");
    check(balancer.get_count() == 0,
          "default-disabled heartbeat must not GET the backend");
    check(balancer.delete_count() == 0,
          "registered worker must not DELETE its backend while running");

    check(balancer.last_post_target() == "/api/v1/backends",
          "registration must POST /api/v1/backends");
    check(balancer.last_post_content_type() == "application/json",
          "registration must send Content-Type: application/json");
    check(balancer.last_post_token() == kOutboundToken,
          "registration must send the outbound X-API-Token");

    const json payload = balancer.last_post_body();
    check(payload.size() == 17,
          "payload must contain exactly the 17 Go cppworker fields");
    check(payload.at("id") == "cppworker-test", "payload id");
    check(payload.at("name") == "cppworker-test",
          "payload name must equal the backend id");
    check(payload.at("host") == "worker.test", "payload host");
    check(payload.at("cppWorkerPort") == static_cast<int>(kAdvertisePort),
          "payload cppWorkerPort must use the explicit advertised port");
    check(payload.at("backendType") == "llama_cpp",
          "payload backendType must be llama_cpp");
    check(payload.at("gpuMode") == "auto", "payload gpuMode");
    check(payload.at("weight") == 100, "payload weight");
    check(payload.at("maxConcurrentRequests") == 3,
          "payload maxConcurrentRequests must be configurable");
    check(payload.at("maxModels") == 4, "payload maxModels");
    check(payload.at("labels") ==
              json::array({"cppworker", "auto-registered"}),
          "payload labels must default to the Go cppworker labels");
    check(payload.at("cppWorkerApiToken") == kCppWorkerToken,
          "payload cppWorkerApiToken must use the worker's API token");
    check(payload.at("buildInfo") == kRegistrationBuildInfo,
          "payload buildInfo must use the explicit registration value");
    check(payload.at("workerVersion") == kRegistrationVersion,
          "payload workerVersion must use the explicit registration value");
    check(payload.at("workerCommit") == kRegistrationCommit,
          "payload workerCommit must use the explicit registration value");
    check(payload.at("workerBuildDate") == kRegistrationBuildDate,
          "payload workerBuildDate must use the explicit registration value");
    check(payload.at("workerRpcProto") == kRegistrationRpcProto,
          "payload workerRpcProto must use the explicit registration value");
    check(payload.at("workerIdentityDigest") == kRegistrationIdentityDigest,
          "payload workerIdentityDigest must use the explicit registration value");
    check(!payload.contains("apiStyle"),
          "Go cppworker registration payload has no apiStyle field");
    // DELETE-on-stop is asserted by the heartbeat-synchronized tests below and
    // by the clean lifecycle test; this test keeps the default heartbeat at 0.
}

void test_registration_identity_fallbacks() {
    FakeBalancer balancer;
    CppWorkerConfig config = make_config(balancer.port());
    auto& reg = config.registration;
    reg.build_info.clear();
    reg.worker_version.clear();
    reg.worker_commit.clear();
    reg.worker_build_date.clear();
    reg.worker_rpc_proto.clear();
    reg.worker_identity_digest.clear();
    reg.cppworker_api_token.clear();
    // Heartbeat is opt-in; waiting for its first GET proves the common session
    // marked the backend registered before the stop/DELETE assertion.
    reg.heartbeat_interval = std::chrono::milliseconds{20};

    TestRuntime runtime(config);
    check(wait_until([&] { return balancer.get_count() >= 1; }),
          "fallback registration did not register and heartbeat");

    const json payload = balancer.last_post_body();
    check(payload.at("buildInfo") == kIdentityLlamaCommit,
          "buildInfo must fall back to build_identity.llama_commit");
    check(payload.at("workerVersion") == kIdentityVersion,
          "workerVersion must fall back to build_identity.version");
    check(payload.at("workerCommit") == kIdentityCommit,
          "workerCommit must fall back to build_identity.commit");
    check(payload.at("workerBuildDate") == kIdentityBuildDate,
          "workerBuildDate must fall back to build_identity.build_date");
    check(payload.at("workerRpcProto") == kIdentityRpcProto,
          "workerRpcProto must fall back to build_identity.rpc_proto");
    check(payload.at("workerIdentityDigest") == kIdentityDigest,
          "workerIdentityDigest must fall back to build_identity.identity_digest");
    check(payload.at("cppWorkerApiToken") == kInboundToken,
          "cppWorkerApiToken must fall back to the inbound API token, like "
          "Go's resolveAPIToken()");

    runtime.stop();
    check(balancer.delete_count() == 1, "fallback registration must DELETE on stop");
}

void test_registration_omits_empty_optional_fields() {
    FakeBalancer balancer;
    CppWorkerConfig config = make_config(balancer.port());
    config.build_identity = CppWorkerBuildIdentity{};
    config.api_token.clear();
    auto& reg = config.registration;
    reg.build_info = "   ";
    reg.worker_version = "unknown";
    reg.worker_commit.clear();
    reg.worker_build_date.clear();
    reg.worker_rpc_proto.clear();
    reg.worker_identity_digest.clear();
    reg.cppworker_api_token.clear();
    reg.heartbeat_interval = std::chrono::milliseconds{20};

    TestRuntime runtime(config);
    check(wait_until([&] { return balancer.get_count() >= 1; }),
          "minimal registration did not register and heartbeat");

    const json payload = balancer.last_post_body();
    check(payload.size() == 10,
          "unconfigured optional identity/token fields must be omitted");
    for (const char* key : {"cppWorkerApiToken", "buildInfo", "workerVersion",
                            "workerCommit", "workerBuildDate",
                            "workerRpcProto", "workerIdentityDigest"}) {
        check(!payload.contains(key),
              std::string("payload must omit unconfigured field '") + key + "'");
    }
    check(payload.at("maxConcurrentRequests") == 3,
          "required capacity fields must still be present");
    check(payload.at("labels") ==
              json::array({"cppworker", "auto-registered"}),
          "labels must still be present");

    runtime.stop();
    check(balancer.delete_count() == 1,
          "minimal registration must still DELETE on stop");
}

void test_registration_conflict_is_success() {
    FakeBalancer balancer;
    balancer.force_conflict(true);

    CppWorkerConfig config = make_config(balancer.port());
    // Opt-in heartbeat: a GET after the conflict response proves 409 was
    // treated as a successful registration and gives a deterministic point at
    // which stop() must DELETE.
    config.registration.heartbeat_interval = std::chrono::milliseconds{20};
    TestRuntime runtime(config);

    check(wait_until([&] { return balancer.get_count() >= 1; }),
          "409 did not mark the backend registered and start the heartbeat");
    check(balancer.post_count() == 1, "409 must not be retried");
    check(balancer.delete_count() == 0,
          "conflict session must not DELETE while running");

    // A 409 is an idempotent success in Go cppworker; the session marks the
    // backend registered, so the cppworker policy DELETEs it on shutdown.
    runtime.stop();
    check(balancer.delete_count() == 1,
          "409 must be treated as success and DELETE on stop");
    check(balancer.last_delete_target() == "/api/v1/backends/cppworker-test",
          "409 unregister must target the backend id");
}

void test_registration_disabled_or_incomplete() {
    FakeBalancer balancer;

    const auto starts_nothing = [&](CppWorkerConfig config,
                                    const std::string& what) {
        TestRuntime runtime(config);
        std::this_thread::sleep_for(std::chrono::milliseconds{80});
        check(balancer.post_count() == 0 && balancer.get_count() == 0 &&
                  balancer.delete_count() == 0,
              what + " must not contact the balancer");
        runtime.stop();
        check(balancer.delete_count() == 0,
              what + " must not DELETE on stop");
    };

    CppWorkerConfig disabled = make_config(balancer.port());
    disabled.registration.enabled = false;
    starts_nothing(std::move(disabled), "disabled registration");

    CppWorkerConfig no_url = make_config(balancer.port());
    no_url.registration.balancer_url.clear();
    starts_nothing(std::move(no_url), "registration without a balancer URL");

    CppWorkerConfig blank_url = make_config(balancer.port());
    blank_url.registration.balancer_url = "   ";
    starts_nothing(std::move(blank_url), "registration with a blank balancer URL");

    CppWorkerConfig no_id = make_config(balancer.port());
    no_id.registration.backend_id.clear();
    starts_nothing(std::move(no_id), "registration without a backend id");

    CppWorkerConfig blank_id = make_config(balancer.port());
    blank_id.registration.backend_id = "   ";
    starts_nothing(std::move(blank_id), "registration with a blank backend id");

    CppWorkerConfig no_host = make_config(balancer.port());
    no_host.registration.advertise_host.clear();
    starts_nothing(std::move(no_host), "registration without an advertise host");

    CppWorkerConfig no_port = make_config(balancer.port());
    no_port.registration.advertise_port = 0;
    starts_nothing(std::move(no_port), "registration without an advertise port");
}

void test_registration_heartbeat_is_opt_in() {
    FakeBalancer balancer;
    CppWorkerConfig config = make_config(balancer.port());
    config.registration.heartbeat_interval = std::chrono::milliseconds{20};

    TestRuntime runtime(config);
    check(wait_until([&] { return balancer.get_count() >= 1; }),
          "opt-in balancer heartbeat did not GET the backend");
    check(balancer.post_count() == 1,
          "heartbeat must start only after a successful registration");
    check(balancer.last_get_target() == "/api/v1/backends/cppworker-test",
          "heartbeat must GET /api/v1/backends/{id}");
    check(balancer.last_get_token() == kOutboundToken,
          "heartbeat must send the outbound X-API-Token");

    runtime.stop();
    check(balancer.delete_count() == 1,
          "heartbeat-enabled worker must still DELETE on stop");
}

void test_registration_tokens_absent_from_http_responses() {
    FakeBalancer balancer;
    CppWorkerConfig config = make_config(balancer.port());
    config.registration.heartbeat_interval = std::chrono::milliseconds{20};
    TestRuntime runtime(config);

    check(wait_until([&] { return balancer.get_count() >= 1; }),
          "registration did not register and heartbeat before the response checks");
    // Sanity: both secrets really are sent outbound in their intended places.
    check(balancer.last_post_token() == kOutboundToken,
          "outbound X-API-Token must be the balancer token");
    check(balancer.last_post_body().at("cppWorkerApiToken") == kCppWorkerToken,
          "cppWorkerApiToken must be the worker API token");

    for (const char* path : {"/health", "/api/health",
                             "/api/v1/cppworker/health"}) {
        const Response health =
            client_request(runtime.port(), http::verb::get, path);
        check(health.result() == http::status::ok,
              std::string("GET ") + path + " must stay 200 while registration runs");
        for (const char* token : {kInboundToken, kOutboundToken, kCppWorkerToken}) {
            check(!response_contains(health, token),
                  std::string("token '") + token +
                      "' must not appear in the response or headers of " + path);
        }
    }

    const Response version =
        client_request(runtime.port(), http::verb::get, "/api/version");
    check(version.result() == http::status::ok,
          "GET /api/version must stay 200 while registration runs");
    for (const char* token : {kInboundToken, kOutboundToken, kCppWorkerToken}) {
        check(!response_contains(version, token),
              std::string("token '") + token +
                  "' must not appear in /api/version or its headers");
    }
    const json version_json = parse_json(version, "GET /api/version");
    check(version_json.at("version") == "initializing",
          "the bridge version must stay the existing default");
    check(version_json.at("build_version") == kIdentityVersion,
          "the version identity must still come from build_identity");
    check(!version_json.contains("workerVersion"),
          "registration identity must not leak into /api/version");

    runtime.stop();
    check(balancer.delete_count() == 1,
          "token test must DELETE its registered backend on stop");
}

void test_clean_lifecycle_ephemeral_listener_explicit_advertise_port() {
    FakeBalancer balancer;
    CppWorkerConfig config = make_config(balancer.port());
    config.registration.backend_id = "cppworker-lifecycle";
    config.registration.labels = {"cppworker", "auto-registered", "custom"};
    config.registration.heartbeat_interval = std::chrono::milliseconds{20};

    {
        TestRuntime runtime(config);
        const std::uint16_t listener_port = runtime.port();
        check(listener_port != 0,
              "WorkerRuntime with port 0 did not bind an ephemeral port");
        check(wait_until([&] { return balancer.get_count() >= 1; }),
              "registration did not complete with the listener running");

        const json payload = balancer.last_post_body();
        check(payload.at("id") == "cppworker-lifecycle", "payload id");
        check(payload.at("name") == "cppworker-lifecycle", "payload name");
        check(payload.at("cppWorkerPort") == static_cast<int>(kAdvertisePort),
              "payload must advertise the explicit cppWorkerPort, not the "
              "runtime's ephemeral listener port");
        check(payload.at("labels") ==
                  json::array({"cppworker", "auto-registered", "custom"}),
              "configured labels must be sent as-is");

        const Response health =
            client_request(listener_port, http::verb::get, "/health");
        check(health.result() == http::status::ok,
              "worker must serve /health while registration is active");
        const Response version =
            client_request(listener_port, http::verb::get, "/api/version");
        check(version.result() == http::status::ok,
              "worker must serve /api/version while registration is active");

        const auto stop_started = std::chrono::steady_clock::now();
        runtime.stop();
        const auto stopped_after = std::chrono::steady_clock::now();
        check(stopped_after - stop_started < std::chrono::seconds{5},
              "worker with registration must stop cleanly");
        check(balancer.delete_count() == 1,
              "clean stop must DELETE the cppworker backend exactly once");
        check(balancer.last_delete_target() ==
                  "/api/v1/backends/cppworker-lifecycle",
              "clean stop must DELETE the configured backend id");
    }
    std::this_thread::sleep_for(std::chrono::milliseconds{50});
    check(balancer.delete_count() == 1,
          "destroying an already-stopped worker must not DELETE again");
}

} // namespace

int main() {
    test_registration_defaults();
    test_registration_payload_retry_with_heartbeat_disabled();
    test_registration_identity_fallbacks();
    test_registration_omits_empty_optional_fields();
    test_registration_conflict_is_success();
    test_registration_disabled_or_incomplete();
    test_registration_heartbeat_is_opt_in();
    test_registration_tokens_absent_from_http_responses();
    test_clean_lifecycle_ephemeral_listener_explicit_advertise_port();

    std::cout << "PASS: cppworker registration payload/retry/409/delete/token "
                 "isolation\n";
    return 0;
}
