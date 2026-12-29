#pragma once

#include <cstddef>
#include <cstdint>
#include <memory>
#include <string>
#include <vector>

namespace ol::adapters::cppworker {

struct RpcServerChildConfig {
    bool enabled = false;
    std::string binary;
    std::string bind = "0.0.0.0";
    std::uint16_t port = 50052;
    std::vector<std::string> devices;
    bool restart = true;
    bool debug = false;
    std::string external_addr;
};

struct RpcServerStatus {
    bool configured = false;
    bool enabled = false;
    bool running = false;
    bool listening = false;
    std::string state = "disabled";  // disabled|starting|running|exited|failed
    std::string binary;
    std::string bind;
    std::uint16_t port = 0;
    std::uint64_t pid = 0;
    std::string error;
    std::string log_path;
    std::string started_at;
    std::vector<std::string> devices;
    int restarts = 0;
    bool restarting = false;
    int restart_in_ms = 0;
    bool restart_enabled = true;
    bool debug = false;
    std::string last_exit;
    std::string last_exit_at;
    std::uint64_t last_exit_pid = 0;
    std::uint64_t uptime_sec = 0;
    std::vector<std::string> notes;
    bool external = false;
    std::string addr;
};

struct RpcServerLogSnapshot {
    std::vector<std::string> lines;
    std::size_t total_lines = 0;
    std::size_t dropped_lines = 0;
    std::string log_path;
};

// Minimal llama.cpp rpc-server process supervisor. The child is an optional
// donor node owned by this worker; the RPC client role and model loading remain
// explicit and are not inferred from child availability.
class RpcServerChild {
public:
    explicit RpcServerChild(RpcServerChildConfig config);
    ~RpcServerChild();

    RpcServerChild(const RpcServerChild&) = delete;
    RpcServerChild& operator=(const RpcServerChild&) = delete;

    void start();
    void stop() noexcept;
    void reconfigure(bool enabled, std::uint16_t port);
    RpcServerStatus status() const;
    RpcServerLogSnapshot log_snapshot(std::size_t max_lines = 2000) const;

private:
    void monitor_loop();
    struct Impl;
    std::unique_ptr<Impl> impl_;
};

}  // namespace ol::adapters::cppworker
