#include "rpc_server_child.hpp"

#include <algorithm>
#include <array>
#include <atomic>
#include <chrono>
#include <condition_variable>
#include <cstdio>
#include <cstdlib>
#include <cwchar>
#include <cstring>
#include <ctime>
#include <deque>
#include <filesystem>
#include <fstream>
#include <mutex>
#include <sstream>
#include <thread>
#include <vector>

#if defined(_WIN32)
#ifndef NOMINMAX
#define NOMINMAX
#endif
#include <winsock2.h>
#include <ws2tcpip.h>
#include <windows.h>
#else
#include <fcntl.h>
#include <signal.h>
#include <sys/types.h>
#include <sys/wait.h>
#include <netdb.h>
#include <sys/select.h>
#include <unistd.h>
#endif

namespace ol::adapters::cppworker {

namespace {

std::string utc_now_text() {
    const auto now = std::chrono::system_clock::now();
    const std::time_t value = std::chrono::system_clock::to_time_t(now);
    std::tm tm{};
#if defined(_WIN32)
    gmtime_s(&tm, &value);
#else
    gmtime_r(&value, &tm);
#endif
    char buffer[32] = {};
    std::strftime(buffer, sizeof(buffer), "%Y-%m-%dT%H:%M:%SZ", &tm);
    return buffer;
}

std::string current_process_id_text() {
#if defined(_WIN32)
    return std::to_string(static_cast<unsigned long>(GetCurrentProcessId()));
#else
    return std::to_string(static_cast<long long>(getpid()));
#endif
}

bool tcp_probe(const std::string& bind, std::uint16_t port) {
    std::string host = bind;
    if (host.empty() || host == "0.0.0.0" || host == "::") host = "127.0.0.1";
#if defined(_WIN32)
    WSADATA wsa{};
    if (WSAStartup(MAKEWORD(2, 2), &wsa) != 0) return false;
    SOCKET fd = INVALID_SOCKET;
    addrinfo hints{};
    hints.ai_family = AF_UNSPEC;
    hints.ai_socktype = SOCK_STREAM;
    addrinfo* result = nullptr;
    const std::string port_text = std::to_string(port);
    if (getaddrinfo(host.c_str(), port_text.c_str(), &hints, &result) != 0) {
        WSACleanup();
        return false;
    }
    bool connected = false;
    for (addrinfo* entry = result; entry != nullptr;) {
        fd = socket(entry->ai_family, entry->ai_socktype, entry->ai_protocol);
        if (fd == INVALID_SOCKET) {
            entry = entry->ai_next;
            continue;
        }
        u_long nonblock = 1;
        ioctlsocket(fd, FIONBIO, &nonblock);
        const int rc = connect(fd, entry->ai_addr,
                               static_cast<int>(entry->ai_addrlen));
        if (rc == 0) {
            connected = true;
        } else if (WSAGetLastError() == WSAEWOULDBLOCK) {
            fd_set write_set;
            FD_ZERO(&write_set);
            FD_SET(fd, &write_set);
            timeval timeout{};
            timeout.tv_usec = 250000;
            if (select(0, nullptr, &write_set, nullptr, &timeout) > 0 &&
                FD_ISSET(fd, &write_set)) {
                int error = 0;
                int length = sizeof(error);
                if (getsockopt(fd, SOL_SOCKET, SO_ERROR,
                               reinterpret_cast<char*>(&error), &length) == 0 &&
                    error == 0) {
                    connected = true;
                }
            }
        }
        closesocket(fd);
        if (connected) break;
        entry = entry->ai_next;
    }
    freeaddrinfo(result);
    WSACleanup();
    return connected;
#else
    // POSIX build: use a small nonblocking connect.
    addrinfo hints{};
    hints.ai_family = AF_UNSPEC;
    hints.ai_socktype = SOCK_STREAM;
    addrinfo* result = nullptr;
    const std::string port_text = std::to_string(port);
    if (getaddrinfo(host.c_str(), port_text.c_str(), &hints, &result) != 0) {
        return false;
    }
    bool connected = false;
    for (addrinfo* entry = result; entry != nullptr; entry = entry->ai_next) {
        const int fd = socket(entry->ai_family, entry->ai_socktype,
                              entry->ai_protocol);
        if (fd < 0) continue;
        const int flags = fcntl(fd, F_GETFL, 0);
        if (flags >= 0) fcntl(fd, F_SETFL, flags | O_NONBLOCK);
        const int rc = connect(fd, entry->ai_addr, entry->ai_addrlen);
        if (rc == 0) {
            connected = true;
        } else {
            fd_set write_set;
            FD_ZERO(&write_set);
            FD_SET(fd, &write_set);
            timeval timeout{};
            timeout.tv_usec = 250000;
            if (select(fd + 1, nullptr, &write_set, nullptr, &timeout) > 0 &&
                FD_ISSET(fd, &write_set)) {
                int error = 0;
                socklen_t length = sizeof(error);
                if (getsockopt(fd, SOL_SOCKET, SO_ERROR, &error, &length) == 0 &&
                    error == 0) {
                    connected = true;
                }
            }
        }
        close(fd);
        if (connected) break;
    }
    freeaddrinfo(result);
    return connected;
#endif
}

bool split_host_port(const std::string& addr, std::string& host,
                     std::uint16_t& port) {
    const std::size_t separator = addr.rfind(':');
    if (separator == std::string::npos || separator + 1 >= addr.size()) {
        return false;
    }
    host = addr.substr(0, separator);
    if (host.empty()) host = "127.0.0.1";
    try {
        const int value = std::stoi(addr.substr(separator + 1));
        if (value <= 0 || value > 65535) return false;
        port = static_cast<std::uint16_t>(value);
        return true;
    } catch (...) {
        return false;
    }
}

std::string make_log_path() {
    std::error_code error;
    std::filesystem::path directory =
        std::filesystem::temp_directory_path(error);
    if (error) directory = std::filesystem::current_path(error);
    return (directory / ("ol_cppworker_rpc_server_" +
                         current_process_id_text() + ".log"))
        .string();
}

}  // namespace

struct RpcServerChild::Impl {
    explicit Impl(RpcServerChildConfig value) : config(std::move(value)) {
        log_path = make_log_path();
    }

    RpcServerChildConfig config;
    mutable std::mutex mutex;
    std::string log_path;
    std::string state = "disabled";
    std::string error;
    std::string started_at;
    std::uint64_t started_at_unix = 0;
    std::uint64_t pid = 0;
    std::vector<std::string> devices;
    int restarts = 0;
    bool restarting = false;
    int restart_in_ms = 0;
    std::string last_exit;
    std::string last_exit_at;
    std::uint64_t last_exit_pid = 0;
    std::thread monitor_thread;
    std::condition_variable cv;
    bool monitor_stop = false;
    bool monitor_started = false;
    std::deque<std::chrono::steady_clock::time_point> restart_times;
#if defined(_WIN32)
    HANDLE process = nullptr;
#else
    mutable pid_t child_pid = 0;
#endif

    bool process_alive() const {
#if defined(_WIN32)
        if (process == nullptr) return false;
        return WaitForSingleObject(process, 0) == WAIT_TIMEOUT;
#else
        if (child_pid <= 0) return false;
        int status = 0;
        const pid_t rc = waitpid(child_pid, &status, WNOHANG);
        if (rc == 0) return true;
        child_pid = 0;
        return false;
#endif
    }

    std::string quote_win_arg(const std::string& arg) const {
        if (arg.find_first_of(" \t\"") == std::string::npos) return arg;
        std::string out = "\"";
        for (char c : arg) {
            if (c == '"') out += "\\\"";
            else out += c;
        }
        out += "\"";
        return out;
    }

    std::wstring command_line() const {
        std::vector<std::string> args;
        args.push_back(config.binary);
        args.push_back("-H");
        args.push_back(config.bind.empty() ? std::string("0.0.0.0") : config.bind);
        args.push_back("-p");
        args.push_back(std::to_string(config.port));
        if (!config.devices.empty()) {
            std::string devices;
            for (std::size_t i = 0; i < config.devices.size(); ++i) {
                if (i != 0) devices += ",";
                devices += config.devices[i];
            }
            args.push_back("-d");
            args.push_back(devices);
        }
        std::wstring line;
        for (const auto& arg : args) {
            if (!line.empty()) line.push_back(L' ');
            const std::string quoted = quote_win_arg(arg);
            line += std::wstring(quoted.begin(), quoted.end());
        }
        return line;
    }
};

RpcServerChild::RpcServerChild(RpcServerChildConfig config)
    : impl_(std::make_unique<Impl>(std::move(config))) {}

RpcServerChild::~RpcServerChild() {
    stop();
}

void RpcServerChild::start() {
    std::lock_guard<std::mutex> lock(impl_->mutex);
    if (!impl_->config.enabled) {
        impl_->state = "disabled";
        impl_->error.clear();
        return;
    }
    if (!impl_->config.external_addr.empty()) {
        impl_->state = "external";
        impl_->error.clear();
        return;
    }
    if (impl_->process_alive()) return;
#if defined(_WIN32)
    if (impl_->process != nullptr) {
        CloseHandle(impl_->process);
        impl_->process = nullptr;
    }
#else
    impl_->child_pid = 0;
#endif
    impl_->pid = 0;
    impl_->error.clear();
    if (impl_->config.binary.empty()) {
        impl_->state = "failed";
        impl_->error = "rpc_server_bin is empty";
        return;
    }
    std::error_code file_error;
    std::filesystem::remove(impl_->log_path, file_error);
#if defined(_WIN32)
    SECURITY_ATTRIBUTES security{};
    security.nLength = sizeof(security);
    security.bInheritHandle = TRUE;
    const std::wstring log_w = std::filesystem::path(impl_->log_path).wstring();
    HANDLE log_handle = CreateFileW(log_w.c_str(), GENERIC_WRITE,
                                    FILE_SHARE_READ | FILE_SHARE_WRITE,
                                    &security, CREATE_ALWAYS,
                                    FILE_ATTRIBUTE_NORMAL, nullptr);
    if (log_handle == INVALID_HANDLE_VALUE) {
        impl_->state = "failed";
        impl_->error = "cannot open rpc-server log";
        return;
    }
    HANDLE nul_handle = CreateFileW(L"NUL", GENERIC_READ,
                                    FILE_SHARE_READ | FILE_SHARE_WRITE,
                                    &security, OPEN_EXISTING,
                                    FILE_ATTRIBUTE_NORMAL, nullptr);
    STARTUPINFOW startup{};
    startup.cb = sizeof(startup);
    startup.dwFlags = STARTF_USESTDHANDLES;
    startup.hStdInput = nul_handle;
    startup.hStdOutput = log_handle;
    startup.hStdError = log_handle;
    PROCESS_INFORMATION info{};
    std::wstring command = impl_->command_line();
    std::vector<wchar_t> mutable_command(command.begin(), command.end());
    mutable_command.push_back(L'\0');
    std::vector<wchar_t> child_environment;
    if (impl_->config.debug) {
        wchar_t* environment = GetEnvironmentStringsW();
        if (environment != nullptr) {
            for (wchar_t* entry = environment; *entry != L'\0';
                 entry += std::wcslen(entry) + 1) {
                child_environment.insert(child_environment.end(), entry,
                                         entry + std::wcslen(entry) + 1);
            }
            FreeEnvironmentStringsW(environment);
            const wchar_t debug_entry[] = L"GGML_RPC_DEBUG=1";
            child_environment.insert(child_environment.end(), debug_entry,
                                     debug_entry + std::wcslen(debug_entry) + 1);
            child_environment.push_back(L'\0');
        }
    }
    DWORD creation_flags = CREATE_NO_WINDOW | CREATE_NEW_PROCESS_GROUP;
    if (!child_environment.empty()) creation_flags |= CREATE_UNICODE_ENVIRONMENT;
    const BOOL created = CreateProcessW(
        nullptr, mutable_command.data(), nullptr, nullptr, TRUE,
        creation_flags,
        child_environment.empty() ? nullptr : child_environment.data(),
        nullptr, &startup, &info);
    CloseHandle(log_handle);
    if (nul_handle != INVALID_HANDLE_VALUE) CloseHandle(nul_handle);
    if (!created) {
        impl_->state = "failed";
        impl_->error = "cannot start rpc-server";
        return;
    }
    CloseHandle(info.hThread);
    impl_->process = info.hProcess;
    impl_->pid = static_cast<std::uint64_t>(info.dwProcessId);
#else
    const pid_t child = fork();
    if (child < 0) {
        impl_->state = "failed";
        impl_->error = "cannot fork rpc-server";
        return;
    }
    if (child == 0) {
        const int log_fd = open(impl_->log_path.c_str(),
                                O_WRONLY | O_CREAT | O_TRUNC, 0600);
        if (log_fd >= 0) {
            dup2(log_fd, STDOUT_FILENO);
            dup2(log_fd, STDERR_FILENO);
            close(log_fd);
        }
        const int nul_fd = open("/dev/null", O_RDONLY);
        if (nul_fd >= 0) {
            dup2(nul_fd, STDIN_FILENO);
            close(nul_fd);
        }
        std::vector<std::string> args;
        args.push_back(impl_->config.binary);
        args.push_back("-H");
        args.push_back(impl_->config.bind.empty() ? std::string("0.0.0.0")
                                                  : impl_->config.bind);
        args.push_back("-p");
        args.push_back(std::to_string(impl_->config.port));
        if (!impl_->config.devices.empty()) {
            std::string devices;
            for (std::size_t i = 0; i < impl_->config.devices.size(); ++i) {
                if (i != 0) devices += ",";
                devices += impl_->config.devices[i];
            }
            args.push_back("-d");
            args.push_back(devices);
        }
        if (impl_->config.debug) setenv("GGML_RPC_DEBUG", "1", 1);
        std::vector<char*> argv;
        argv.reserve(args.size() + 1);
        for (auto& arg : args) argv.push_back(const_cast<char*>(arg.c_str()));
        argv.push_back(nullptr);
        execvp(argv[0], argv.data());
        _exit(127);
    }
    impl_->child_pid = child;
    impl_->pid = static_cast<std::uint64_t>(child);
#endif
    impl_->state = "starting";
    impl_->started_at = utc_now_text();
    impl_->started_at_unix = static_cast<std::uint64_t>(std::time(nullptr));
    impl_->devices = impl_->config.devices;
    impl_->error.clear();
    if (!impl_->monitor_started) {
        impl_->monitor_stop = false;
        impl_->monitor_started = true;
        impl_->monitor_thread =
            std::thread([this]() { monitor_loop(); });
    }
}

void RpcServerChild::stop() noexcept {
    std::thread monitor;
    {
        std::lock_guard<std::mutex> lock(impl_->mutex);
        impl_->monitor_stop = true;
        impl_->cv.notify_all();
        if (impl_->monitor_thread.joinable()) {
            monitor = std::move(impl_->monitor_thread);
        }
    }
    if (monitor.joinable()) monitor.join();
    std::lock_guard<std::mutex> lock(impl_->mutex);
    impl_->monitor_started = false;
    impl_->restarting = false;
    impl_->restart_in_ms = 0;
    if (!impl_->process_alive()) {
#if defined(_WIN32)
        if (impl_->process != nullptr) {
            CloseHandle(impl_->process);
            impl_->process = nullptr;
        }
#else
        impl_->child_pid = 0;
#endif
        impl_->pid = 0;
        if (impl_->config.enabled && impl_->state != "failed") {
            impl_->state = "disabled";
        }
        return;
    }
#if defined(_WIN32)
    TerminateProcess(impl_->process, 1);
    WaitForSingleObject(impl_->process, 5000);
    CloseHandle(impl_->process);
    impl_->process = nullptr;
#else
    kill(impl_->child_pid, SIGTERM);
    int status = 0;
    for (int i = 0; i < 50; ++i) {
        const pid_t rc = waitpid(impl_->child_pid, &status, WNOHANG);
        if (rc != 0) break;
        std::this_thread::sleep_for(std::chrono::milliseconds(100));
    }
    if (impl_->child_pid > 0) {
        int probe = 0;
        if (waitpid(impl_->child_pid, &probe, WNOHANG) == 0) {
            kill(impl_->child_pid, SIGKILL);
            waitpid(impl_->child_pid, &probe, 0);
        }
    }
    impl_->child_pid = 0;
#endif
    impl_->pid = 0;
    impl_->state = "disabled";
}

void RpcServerChild::monitor_loop() {
    std::unique_lock<std::mutex> lock(impl_->mutex);
    while (!impl_->monitor_stop) {
        impl_->cv.wait_for(lock, std::chrono::milliseconds(250),
                           [&]() { return impl_->monitor_stop; });
        if (impl_->monitor_stop) break;
        if (!impl_->config.enabled) break;
        if (impl_->process_alive()) {
            impl_->restarting = false;
            impl_->restart_in_ms = 0;
            continue;
        }
        if (impl_->restarting) continue;
        std::string exit_text = "rpc-server process exited";
#if defined(_WIN32)
        if (impl_->process != nullptr) {
            DWORD exit_code = 0;
            if (GetExitCodeProcess(impl_->process, &exit_code) &&
                exit_code != STILL_ACTIVE) {
                exit_text = "rpc-server exited with code " +
                            std::to_string(static_cast<unsigned long>(exit_code));
            }
            CloseHandle(impl_->process);
            impl_->process = nullptr;
        }
#endif
        impl_->last_exit_pid = impl_->pid;
        impl_->pid = 0;
        impl_->last_exit = exit_text;
        impl_->last_exit_at = utc_now_text();
        impl_->state = "exited";
        impl_->error = exit_text;
        if (!impl_->config.restart) {
            while (!impl_->monitor_stop && impl_->config.enabled &&
                   !impl_->process_alive()) {
                impl_->cv.wait_for(lock, std::chrono::milliseconds(250));
            }
            continue;
        }
        const auto now = std::chrono::steady_clock::now();
        while (!impl_->restart_times.empty() &&
               now - impl_->restart_times.front() > std::chrono::hours(1)) {
            impl_->restart_times.pop_front();
        }
        if (impl_->restart_times.size() >= 5) {
            impl_->state = "failed";
            impl_->error = "restart budget exhausted";
            while (!impl_->monitor_stop && impl_->config.enabled &&
                   !impl_->process_alive()) {
                impl_->cv.wait_for(lock, std::chrono::milliseconds(250));
            }
            continue;
        }
        int delay_ms = 500;
        for (std::size_t i = 0; i < impl_->restart_times.size() && delay_ms < 30000; ++i) {
            delay_ms *= 2;
        }
        if (delay_ms > 30000) delay_ms = 30000;
        impl_->restarting = true;
        impl_->restart_in_ms = delay_ms;
        impl_->state = "restarting";
        const bool interrupted = impl_->cv.wait_for(
            lock, std::chrono::milliseconds(delay_ms),
            [&]() { return impl_->monitor_stop || !impl_->config.enabled; });
        impl_->restarting = false;
        impl_->restart_in_ms = 0;
        if (interrupted || impl_->monitor_stop || !impl_->config.enabled) break;
        impl_->restart_times.push_back(std::chrono::steady_clock::now());
        ++impl_->restarts;
        impl_->state = "starting";
        impl_->error.clear();
        lock.unlock();
        start();
        lock.lock();
    }
}

void RpcServerChild::reconfigure(bool enabled, std::uint16_t port) {
    {
        std::lock_guard<std::mutex> lock(impl_->mutex);
        if (impl_->config.enabled == enabled && impl_->config.port == port) {
            return;
        }
    }
    stop();
    {
        std::lock_guard<std::mutex> lock(impl_->mutex);
        impl_->config.enabled = enabled;
        impl_->config.port = port;
    }
    if (enabled) start();
}

RpcServerStatus RpcServerChild::status() const {
    std::lock_guard<std::mutex> lock(impl_->mutex);
    RpcServerStatus value;
    value.configured = !impl_->config.binary.empty() || impl_->config.enabled;
    value.enabled = impl_->config.enabled;
    value.binary = impl_->config.binary;
    value.bind = impl_->config.bind.empty() ? "0.0.0.0" : impl_->config.bind;
    value.port = impl_->config.port;
    value.log_path = impl_->log_path;
    value.started_at = impl_->started_at;
    value.error = impl_->error;
    value.state = impl_->state;
    value.devices = impl_->config.devices;
    value.external = !impl_->config.external_addr.empty();
    value.addr = impl_->config.external_addr;
    value.restarts = impl_->restarts;
    value.restarting = impl_->restarting;
    value.restart_in_ms = impl_->restart_in_ms;
    value.restart_enabled = impl_->config.restart;
    value.debug = impl_->config.debug;
    value.last_exit = impl_->last_exit;
    value.last_exit_at = impl_->last_exit_at;
    value.last_exit_pid = impl_->last_exit_pid;
    if (impl_->started_at_unix != 0) {
        const std::uint64_t now =
            static_cast<std::uint64_t>(std::time(nullptr));
        if (now >= impl_->started_at_unix) {
            value.uptime_sec = now - impl_->started_at_unix;
        }
    }
    if (!impl_->config.external_addr.empty()) {
        value.configured = true;
        std::string host;
        std::uint16_t port = 0;
        if (split_host_port(impl_->config.external_addr, host, port)) {
            value.bind = host;
            value.port = port;
        }
        value.running = false;
        value.listening = false;
        value.pid = 0;
        if (!impl_->config.enabled) {
            value.state = "disabled";
            return value;
        }
        if (value.port != 0 && tcp_probe(value.bind, value.port)) {
            value.running = true;
            value.listening = true;
            value.state = "running";
        } else {
            value.state = "external_unavailable";
            value.error = "external RPC node is not reachable: " +
                          impl_->config.external_addr;
            value.notes.push_back(
                "external RPC node did not answer the TCP probe");
        }
        return value;
    }
    if (!impl_->config.enabled) {
        value.state = "disabled";
        value.running = false;
        value.listening = false;
        value.pid = 0;
        return value;
    }
    const bool alive = impl_->process_alive();
    if (alive) {
        value.running = true;
        value.pid = impl_->pid;
        value.state = "starting";
        if (tcp_probe(value.bind, value.port)) {
            value.listening = true;
            value.state = "running";
        } else {
            value.notes.push_back(
                "process is running but the RPC port is not answering");
        }
    } else {
        value.running = false;
        if (impl_->restarting) {
            value.state = "restarting";
            value.notes.push_back("restart is scheduled");
        } else if (impl_->state == "failed") {
            value.state = "failed";
        } else if (impl_->state == "restarting") {
            value.state = "restarting";
        } else {
            value.state = "exited";
        }
        if (value.error.empty() && impl_->pid != 0) {
            value.error = "rpc-server process exited";
        }
        value.pid = 0;
    }
    return value;
}

RpcServerLogSnapshot RpcServerChild::log_snapshot(std::size_t max_lines) const {
    std::lock_guard<std::mutex> lock(impl_->mutex);
    RpcServerLogSnapshot snapshot;
    snapshot.log_path = impl_->log_path;
    std::ifstream input(impl_->log_path, std::ios::binary);
    if (!input) return snapshot;
    std::vector<std::string> lines;
    std::string line;
    while (std::getline(input, line)) {
        if (!line.empty() && line.back() == '\r') line.pop_back();
        lines.push_back(std::move(line));
    }
    snapshot.total_lines = lines.size();
    if (max_lines == 0) max_lines = 1;
    if (lines.size() > max_lines) {
        snapshot.dropped_lines = lines.size() - max_lines;
        snapshot.lines.assign(lines.end() - static_cast<std::ptrdiff_t>(max_lines),
                              lines.end());
    } else {
        snapshot.lines = std::move(lines);
    }
    return snapshot;
}

}  // namespace ol::adapters::cppworker
