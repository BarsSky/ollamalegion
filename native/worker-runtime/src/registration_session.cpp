#include "ol/worker_runtime/registration_session.hpp"

#include "ol/worker_runtime/http_client.hpp"

#include <stdexcept>
#include <utility>

namespace ol::worker_runtime {

namespace {

std::string trim_trailing_slashes(std::string value) {
    while (!value.empty() && value.back() == '/') {
        value.pop_back();
    }
    return value;
}

} // namespace

RegistrationSession::RegistrationSession(RegistrationSessionConfig config)
    : config_(std::move(config)) {
    if (config_.schedule.retry_interval.count() < 0) {
        config_.schedule.retry_interval = std::chrono::milliseconds{0};
    }
    if (config_.schedule.heartbeat_interval.count() < 0) {
        config_.schedule.heartbeat_interval = std::chrono::milliseconds{0};
    }
}

RegistrationSession::~RegistrationSession() {
    stop();
}

void RegistrationSession::start() {
    if (started_.exchange(true)) {
        return;
    }
    if (config_.endpoint.base_url.empty() || config_.registration.id.empty() ||
        config_.registration.host.empty()) {
        return;
    }
    thread_ = std::thread([this] { run(); });
}

void RegistrationSession::stop() noexcept {
    {
        std::lock_guard<std::mutex> lock(mutex_);
        stopping_.store(true);
    }
    wakeup_.notify_all();
    if (thread_.joinable()) {
        thread_.join();
    }
    if (registered_.load()) {
        if (config_.unregister_on_stop) {
            unregister_once();
        }
        registered_.store(false);
    }
}

void RegistrationSession::run() {
    while (!stopping_.load()) {
        attempts_.fetch_add(1);
        const RegistrationResult result =
            register_backend(config_.endpoint, config_.registration);
        if (stopping_.load()) {
            return;
        }
        if (result.done) {
            if (result.http_status == 409 && !config_.treat_conflict_as_done) {
                {
                    std::lock_guard<std::mutex> lock(status_mutex_);
                    last_error_ =
                        "backend id is taken by a non-auto-registered record";
                }
                return;
            }
            registered_.store(true);
            {
                std::lock_guard<std::mutex> lock(status_mutex_);
                last_error_.clear();
            }
            break;
        }
        {
            std::lock_guard<std::mutex> lock(status_mutex_);
            last_error_ = result.error.empty()
                              ? "registration failed"
                              : result.error;
        }
        if (config_.schedule.max_attempts > 0 &&
            attempts_.load() >= config_.schedule.max_attempts) {
            return;
        }
        if (pause(config_.schedule.retry_interval)) {
            return;
        }
    }
    if (stopping_.load() || !registered_.load()) {
        return;
    }
    if (config_.schedule.heartbeat_interval.count() <= 0) {
        return;
    }
    while (!stopping_.load()) {
        if (pause(config_.schedule.heartbeat_interval)) {
            return;
        }
        heartbeat_once();
    }
}

bool RegistrationSession::pause(std::chrono::milliseconds duration) {
    if (duration.count() <= 0) {
        return stopping_.load();
    }
    std::unique_lock<std::mutex> lock(mutex_);
    wakeup_.wait_for(lock, duration, [this] { return stopping_.load(); });
    return stopping_.load();
}

void RegistrationSession::heartbeat_once() {
    HttpRequest request;
    request.method = boost::beast::http::verb::get;
    request.url = backend_url();
    request.timeout = config_.endpoint.timeout;
    if (!config_.endpoint.api_token.empty()) {
        request.headers.emplace_back("X-API-Token", config_.endpoint.api_token);
    }
    const HttpResponse response = HttpClient::send(request);
    if (!response.ok) {
        std::lock_guard<std::mutex> lock(status_mutex_);
        last_error_ = "heartbeat failed: " + response.error;
        return;
    }
    if (response.status >= 200 && response.status < 300) {
        std::lock_guard<std::mutex> lock(status_mutex_);
        last_error_.clear();
        return;
    }
    if (response.status == 404) {
        // Match the Go workers: a missing backend record is surfaced through
        // the balancer's own polling; heartbeat remains best-effort.
        return;
    }
    std::lock_guard<std::mutex> lock(status_mutex_);
    last_error_ = "heartbeat returned HTTP " + std::to_string(response.status);
}

void RegistrationSession::unregister_once() noexcept {
    try {
        HttpRequest request;
        request.method = boost::beast::http::verb::delete_;
        request.url = backend_url();
        request.timeout = config_.endpoint.timeout;
        if (!config_.endpoint.api_token.empty()) {
            request.headers.emplace_back("X-API-Token", config_.endpoint.api_token);
        }
        const HttpResponse response = HttpClient::send(request);
        if (!response.ok || response.status < 200 || response.status >= 300) {
            std::lock_guard<std::mutex> lock(status_mutex_);
            last_error_ = response.ok
                              ? "unregister returned HTTP " +
                                    std::to_string(response.status)
                              : "unregister failed: " + response.error;
        }
    } catch (...) {
        // stop() is noexcept and unregister is best-effort.
    }
}

std::string RegistrationSession::backend_url() const {
    return trim_trailing_slashes(config_.endpoint.base_url) +
           "/api/v1/backends/" + encode_path_segment(config_.registration.id);
}

std::string RegistrationSession::encode_path_segment(const std::string& value) {
    static constexpr char hex[] = "0123456789ABCDEF";
    std::string out;
    out.reserve(value.size());
    for (const unsigned char ch : value) {
        const bool unreserved =
            (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') ||
            (ch >= '0' && ch <= '9') || ch == '-' || ch == '.' ||
            ch == '_' || ch == '~';
        if (unreserved) {
            out.push_back(static_cast<char>(ch));
        } else {
            out.push_back('%');
            out.push_back(hex[(ch >> 4) & 0x0F]);
            out.push_back(hex[ch & 0x0F]);
        }
    }
    return out;
}

bool RegistrationSession::registered() const noexcept {
    return registered_.load();
}

std::size_t RegistrationSession::attempts() const noexcept {
    return attempts_.load();
}

std::string RegistrationSession::last_error() const {
    std::lock_guard<std::mutex> lock(status_mutex_);
    return last_error_;
}

} // namespace ol::worker_runtime
