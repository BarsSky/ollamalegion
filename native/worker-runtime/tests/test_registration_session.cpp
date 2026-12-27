#include "ol/worker_runtime/http_server.hpp"
#include "ol/worker_runtime/registration_session.hpp"

#include <boost/asio/io_context.hpp>
#include <boost/beast/http.hpp>

#include <atomic>
#include <chrono>
#include <cstdlib>
#include <functional>
#include <iostream>
#include <mutex>
#include <string>
#include <thread>

namespace asio = boost::asio;
namespace http = boost::beast::http;

namespace {

using ol::worker_runtime::BackendRegistration;
using ol::worker_runtime::HttpServer;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::RegistrationEndpoint;
using ol::worker_runtime::RegistrationSession;
using ol::worker_runtime::RegistrationSessionConfig;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

bool wait_until(const std::function<bool()>& condition,
                std::chrono::milliseconds timeout = std::chrono::milliseconds{3000}) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    while (std::chrono::steady_clock::now() < deadline) {
        if (condition()) {
            return true;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{5});
    }
    return condition();
}

class FakeBalancer {
public:
    FakeBalancer() : server_(io_, options(), [this](const Request& request) {
                        return handle(request);
                    }) {
        server_.start();
        port_ = server_.port();
        thread_ = std::thread([this] { io_.run(); });
    }

    ~FakeBalancer() {
        server_.stop();
        io_.stop();
        if (thread_.joinable()) {
            thread_.join();
        }
    }

    std::uint16_t port() const noexcept {
        return port_;
    }

    void fail_next_posts(int count) {
        std::lock_guard<std::mutex> lock(mutex_);
        failures_remaining_ = count;
    }

    void force_conflict(bool value) {
        std::lock_guard<std::mutex> lock(mutex_);
        conflict_ = value;
    }

    void force_heartbeat_failure(bool value) {
        std::lock_guard<std::mutex> lock(mutex_);
        heartbeat_failure_ = value;
    }

    int post_count() const noexcept {
        return post_count_.load();
    }
    int get_count() const noexcept {
        return get_count_.load();
    }
    int delete_count() const noexcept {
        return delete_count_.load();
    }

private:
    static HttpServerOptions options() {
        HttpServerOptions result;
        result.host = "127.0.0.1";
        result.port = 0;
        return result;
    }

    Response handle(const Request& request) {
        if (request["X-API-Token"] != "secret-token") {
            Response response{http::status::unauthorized, 11};
            return response;
        }
        const std::string target(request.target().data(), request.target().size());
        if (request.method() == http::verb::post && target == "/api/v1/backends") {
            ++post_count_;
            std::lock_guard<std::mutex> lock(mutex_);
            if (failures_remaining_ > 0) {
                --failures_remaining_;
                Response response{http::status::internal_server_error, 11};
                response.body() = "temporary failure";
                return response;
            }
            Response response{conflict_ ? http::status::conflict
                                        : http::status::created,
                              11};
            response.body() = R"({"ok":true})";
            return response;
        }
        if (request.method() == http::verb::get &&
            target.rfind("/api/v1/backends/", 0) == 0) {
            ++get_count_;
            std::lock_guard<std::mutex> lock(mutex_);
            Response response{heartbeat_failure_ ? http::status::internal_server_error
                                                 : http::status::ok,
                              11};
            response.body() = R"({"id":"test"})";
            return response;
        }
        if (request.method() == http::verb::delete_ &&
            target.rfind("/api/v1/backends/", 0) == 0) {
            ++delete_count_;
            Response response{http::status::no_content, 11};
            return response;
        }
        Response response{http::status::not_found, 11};
        return response;
    }

    asio::io_context io_;
    HttpServer server_;
    std::thread thread_;
    std::uint16_t port_ = 0;
    std::mutex mutex_;
    int failures_remaining_ = 0;
    bool conflict_ = false;
    bool heartbeat_failure_ = false;
    std::atomic<int> post_count_{0};
    std::atomic<int> get_count_{0};
    std::atomic<int> delete_count_{0};
};

RegistrationSessionConfig make_config(std::uint16_t port,
                                      std::chrono::milliseconds retry,
                                      std::chrono::milliseconds heartbeat,
                                      std::size_t max_attempts,
                                      bool treat_conflict_as_done) {
    RegistrationSessionConfig config;
    config.endpoint.base_url = "http://127.0.0.1:" + std::to_string(port);
    config.endpoint.api_token = "secret-token";
    config.endpoint.timeout = std::chrono::milliseconds{2000};
    config.registration.id = "test-backend";
    config.registration.name = "test-worker";
    config.registration.host = "127.0.0.1";
    config.registration.port = 18094;
    config.registration.port_field = "imagePort";
    config.registration.backend_type = "image_cpp";
    config.registration.labels = {"auto-registered"};
    config.schedule.retry_interval = retry;
    config.schedule.heartbeat_interval = heartbeat;
    config.schedule.max_attempts = max_attempts;
    config.treat_conflict_as_done = treat_conflict_as_done;
    return config;
}

void test_retry_heartbeat_and_unregister() {
    FakeBalancer balancer;
    balancer.fail_next_posts(2);
    RegistrationSession session(make_config(
        balancer.port(), std::chrono::milliseconds{20},
        std::chrono::milliseconds{30}, 0, true));
    session.start();

    if (!wait_until([&] { return session.registered(); })) {
        fail("session did not register after retries: " + session.last_error());
    }
    if (session.attempts() != 3 || balancer.post_count() != 3) {
        fail("expected exactly two failures and one success");
    }
    if (!wait_until([&] { return balancer.get_count() >= 1; })) {
        fail("heartbeat GET was not sent");
    }

    session.stop();
    if (session.registered()) {
        fail("session must be unregistered after stop");
    }
    if (balancer.delete_count() != 1) {
        fail("stop must DELETE the registered backend exactly once");
    }
}

void test_conflict_does_not_retry_or_delete() {
    FakeBalancer balancer;
    balancer.force_conflict(true);
    RegistrationSession session(make_config(
        balancer.port(), std::chrono::milliseconds{20},
        std::chrono::milliseconds{30}, 0, false));
    session.start();

    if (!wait_until([&] { return session.attempts() >= 1; })) {
        fail("conflict session did not attempt registration");
    }
    std::this_thread::sleep_for(std::chrono::milliseconds{100});
    if (session.attempts() != 1 || session.registered()) {
        fail("non-auto-registered conflict must stop without retries");
    }
    if (session.last_error().find("non-auto-registered") == std::string::npos) {
        fail("conflict error was not surfaced");
    }
    session.stop();
    if (balancer.delete_count() != 0) {
        fail("conflict must not DELETE an operator-owned record");
    }
}

void test_max_attempts_and_stop_while_retrying() {
    FakeBalancer balancer;
    balancer.fail_next_posts(100);
    RegistrationSession limited(make_config(
        balancer.port(), std::chrono::milliseconds{10},
        std::chrono::milliseconds{0}, 2, true));
    limited.start();
    if (!wait_until([&] { return limited.attempts() >= 2; })) {
        fail("limited session did not reach max attempts");
    }
    std::this_thread::sleep_for(std::chrono::milliseconds{80});
    if (limited.attempts() != 2 || limited.registered()) {
        fail("max_attempts was not enforced");
    }
    limited.stop();
    if (balancer.delete_count() != 0) {
        fail("never-registered session must not DELETE");
    }

    RegistrationSession infinite(make_config(
        balancer.port(), std::chrono::milliseconds{50},
        std::chrono::milliseconds{0}, 0, true));
    infinite.start();
    if (!wait_until([&] { return infinite.attempts() >= 2; })) {
        fail("infinite session did not retry");
    }
    infinite.stop();
    if (infinite.registered()) {
        fail("never-registered session must not report registered");
    }
}

void test_heartbeat_error_is_reported() {
    FakeBalancer balancer;
    RegistrationSessionConfig config = make_config(
        balancer.port(), std::chrono::milliseconds{20},
        std::chrono::milliseconds{30}, 0, true);
    config.unregister_on_stop = false;
    RegistrationSession session(config);
    session.start();
    if (!wait_until([&] { return session.registered(); })) {
        fail("session did not register");
    }
    balancer.force_heartbeat_failure(true);
    if (!wait_until([&] {
            return session.last_error().find("heartbeat returned HTTP 500") !=
                   std::string::npos;
        })) {
        fail("heartbeat failure was not surfaced");
    }
    session.stop();
    if (balancer.delete_count() != 0) {
        fail("unregister_on_stop=false must not DELETE the backend");
    }
}

} // namespace

int main() {
    test_retry_heartbeat_and_unregister();
    test_conflict_does_not_retry_or_delete();
    test_max_attempts_and_stop_while_retrying();
    test_heartbeat_error_is_reported();
    std::cout << "PASS: registration retry/heartbeat/unregister\n";
    return 0;
}
