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
#include <string>
#include <thread>
#include <utility>
#include <vector>

#ifdef _WIN32
#include <windows.h>
#else
#include <cerrno>
#include <csignal>
#include <sys/types.h>
#endif

namespace asio = boost::asio;
namespace beast = boost::beast;
namespace http = boost::beast::http;
using tcp = asio::ip::tcp;

namespace {

using json = nlohmann::json;

using ol::adapters::sdworker::SdWorkerAdapter;
using ol::adapters::sdworker::SdWorkerConfig;
using ol::worker_runtime::ApiAuth;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Response;
using ol::worker_runtime::WorkerRuntime;

std::string g_helper_path;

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
        std::this_thread::sleep_for(std::chrono::milliseconds{10});
    }
    return condition();
}

std::uint16_t unused_port() {
    asio::io_context io;
    tcp::acceptor acceptor(
        io, tcp::endpoint(asio::ip::make_address("127.0.0.1"), 0));
    const std::uint16_t port = acceptor.local_endpoint().port();
    acceptor.close();
    return port;
}

bool process_is_alive(std::uint64_t pid) {
    if (pid == 0) {
        return false;
    }
#ifdef _WIN32
    HANDLE handle = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, FALSE,
                                static_cast<DWORD>(pid));
    if (handle == nullptr) {
        return false;
    }
    DWORD code = 0;
    const BOOL ok = GetExitCodeProcess(handle, &code);
    CloseHandle(handle);
    return ok != FALSE && code == STILL_ACTIVE;
#else
    if (::kill(static_cast<pid_t>(pid), 0) == 0) {
        return true;
    }
    return errno == EPERM;
#endif
}

class TempDir {
public:
    TempDir() : path_(make_path()) {
        std::error_code ignored;
        std::filesystem::create_directories(path_, ignored);
    }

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
               ("ol_sd_process_" + std::to_string(stamp) + "_" +
                std::to_string(counter.fetch_add(1)));
    }

    std::filesystem::path path_;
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
                               std::chrono::milliseconds{6000}) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    json last = json::object();
    while (std::chrono::steady_clock::now() < deadline) {
        last = get_health(port);
        if (last.at("state") == wanted) {
            return last;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{10});
    }
    fail("health did not reach state '" + wanted + "' (last: " + last.dump() +
         ")");
}

bool marker_ready(const std::filesystem::path& marker) {
    std::error_code ec;
    return std::filesystem::exists(marker, ec) &&
           std::filesystem::file_size(marker, ec) > 0;
}

SdWorkerConfig base_config(const std::filesystem::path& artifacts_dir,
                           std::uint16_t engine_port) {
    SdWorkerConfig config;
    config.version = "process-test";
    config.jobs.engine.base_url =
        "http://127.0.0.1:" + std::to_string(engine_port);
    config.jobs.engine.timeout = std::chrono::milliseconds{200};
    config.jobs.artifacts_dir = artifacts_dir.string();
    config.jobs.poll_interval = std::chrono::milliseconds{10};
    config.jobs.max_active_jobs = 4;
    return config;
}

void enable_helper_process(SdWorkerConfig& config,
                           const std::filesystem::path& working_dir,
                           std::vector<std::string> arguments) {
    config.engine_process.enabled = true;
    config.engine_process.executable = g_helper_path;
    config.engine_process.arguments = std::move(arguments);
    config.engine_process.working_directory = working_dir.string();
}

void test_process_disabled_by_default() {
    const SdWorkerConfig defaults;
    check(!defaults.engine_process.enabled,
          "engine process must be disabled by default");
    check(defaults.engine_process.executable.empty() &&
              defaults.engine_process.arguments.empty() &&
              defaults.engine_process.working_directory.empty(),
          "process config must have no executable/argument defaults");

    TempDir temp_dir;
    TestRuntime runtime(base_config(temp_dir.path(), unused_port()));
    const json health = get_health(runtime.port());
    check(health.at("state") == "not_loaded" &&
              health.at("model_loaded") == false &&
              health.at("sd_server_pid") == 0,
          "disabled process must preserve the unloaded health contract");
    check(!health.contains("engine_error"),
          "disabled process must not add engine_error");

    const json caps = get_capabilities(runtime.port());
    check(caps.at("ready") == false && !caps.contains("pid") &&
              !caps.contains("engine_error"),
          "disabled process must not add pid/engine_error");
}

void test_process_start_stop_pid_and_no_orphan() {
    TempDir temp_dir;
    SdWorkerConfig config = base_config(temp_dir.path(), unused_port());
    enable_helper_process(config, temp_dir.path(), {"marker.txt"});

    TestRuntime runtime(std::move(config));
    const std::filesystem::path marker = temp_dir.path() / "marker.txt";
    check(wait_until([&] { return marker_ready(marker); }),
          "helper process did not start in the configured working directory");

    const json health = get_health(runtime.port());
    check(health.at("state") == "not_loaded" &&
              health.at("model_loaded") == false,
          "a running process without a probe must not claim readiness");
    check(health.at("sd_server_pid").is_number_integer() &&
              health.at("sd_server_pid").get<std::int64_t>() > 0,
          "health must expose the spawned engine PID");
    check(!health.contains("engine_error"),
          "running process must not report an engine error");
    const std::uint64_t pid =
        static_cast<std::uint64_t>(health.at("sd_server_pid").get<std::int64_t>());
    check(process_is_alive(pid), "reported PID must be a live process");

    const json caps = get_capabilities(runtime.port());
    check(caps.at("pid") == health.at("sd_server_pid"),
          "capabilities must expose the same live PID");
    check(caps.at("ready") == false,
          "process-only readiness must remain not ready");

    runtime.stop();
    check(wait_until([&] { return !process_is_alive(pid); },
                     std::chrono::milliseconds{3000}),
          "helper process must not survive adapter stop");
}

void test_process_start_failure_is_reported() {
    TempDir temp_dir;
    SdWorkerConfig config = base_config(temp_dir.path(), unused_port());
    config.engine_process.enabled = true;
    config.engine_process.executable = g_helper_path + ".definitely-missing";
    config.engine_process.arguments = {"marker.txt"};
    config.engine_process.working_directory = temp_dir.path().string();

    TestRuntime runtime(std::move(config));
    const json health = get_health(runtime.port());
    check(health.at("state") == "error" && health.at("model_loaded") == false &&
              health.at("sd_server_pid") == 0,
          "start failure must not pretend the process is running");
    check(health.contains("engine_error") &&
              !health.at("engine_error").get<std::string>().empty(),
          "start failure must record engine_error");

    const json caps = get_capabilities(runtime.port());
    check(caps.at("ready") == false && caps.at("state") == "error" &&
              !caps.contains("pid") && caps.contains("engine_error"),
          "start failure must not claim readiness or expose a PID");
}

void test_process_natural_exit_clears_stale_pid() {
    TempDir temp_dir;
    SdWorkerConfig config = base_config(temp_dir.path(), unused_port());
    enable_helper_process(config, temp_dir.path(), {"marker.txt", "exit-now"});

    TestRuntime runtime(std::move(config));
    const json health = wait_for_health_state(runtime.port(), "error");
    check(health.at("sd_server_pid") == 0,
          "natural process exit must clear the stale PID");
    check(health.at("model_loaded") == false,
          "natural process exit must not claim a loaded model");
    check(health.contains("engine_error") &&
              health.at("engine_error").get<std::string>().find("exited") !=
                  std::string::npos,
          "natural process exit must be recorded as engine_error");

    const json caps = get_capabilities(runtime.port());
    check(caps.at("ready") == false && caps.at("state") == "error" &&
              !caps.contains("pid") && caps.contains("engine_error"),
          "natural process exit must keep capabilities unready");
}

void test_clean_stop_with_probe_registration_and_job_service() {
    TempDir temp_dir;
    SdWorkerConfig config = base_config(temp_dir.path(), unused_port());
    enable_helper_process(config, temp_dir.path(), {"marker.txt"});

    config.engine_probe.enabled = true;
    config.engine_probe.interval = std::chrono::milliseconds{10};
    config.registration.enabled = true;
    config.registration.balancer_url =
        "http://127.0.0.1:" + std::to_string(unused_port());
    config.registration.api_token = "secret-token";
    config.registration.timeout = std::chrono::milliseconds{200};
    config.registration.backend_id = "sdworker-process-test";
    config.registration.advertise_host = "worker.test";
    config.registration.advertise_port = 18093;
    config.registration.retry_interval = std::chrono::milliseconds{10};
    config.registration.heartbeat_interval = std::chrono::milliseconds{0};

    TestRuntime runtime(std::move(config));
    const std::filesystem::path marker = temp_dir.path() / "marker.txt";
    check(wait_until([&] { return marker_ready(marker); }),
          "helper process did not start with all components enabled");

    const json health =
        wait_for_health_state(runtime.port(), "error");
    check(health.at("sd_server_pid").is_number_integer() &&
              health.at("sd_server_pid").get<std::int64_t>() > 0,
          "running process PID must remain exposed while the probe errors");
    const std::uint64_t pid =
        static_cast<std::uint64_t>(health.at("sd_server_pid").get<std::int64_t>());
    check(process_is_alive(pid), "process must be alive before combined stop");

    const auto stop_started = std::chrono::steady_clock::now();
    runtime.stop();
    const auto stopped_after = std::chrono::steady_clock::now();
    check(stopped_after - stop_started < std::chrono::seconds{5},
          "probe/registration/job service/process stop must not hang");
    check(wait_until([&] { return !process_is_alive(pid); },
                     std::chrono::milliseconds{3000}),
          "helper process must not survive combined adapter stop");
}

} // namespace

int main(int argc, char** argv) {
    if (argc < 2) {
        fail("missing helper executable path");
    }
    g_helper_path = argv[1];

    test_process_disabled_by_default();
    test_process_start_stop_pid_and_no_orphan();
    test_process_start_failure_is_reported();
    test_process_natural_exit_clears_stale_pid();
    test_clean_stop_with_probe_registration_and_job_service();

    std::cout << "PASS: sdworker engine process lifecycle\n";
    return 0;
}
