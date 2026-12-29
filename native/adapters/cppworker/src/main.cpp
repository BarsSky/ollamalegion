// Standalone native cppworker composition root (R1118 Stage 1/2b).
//
// This is intentionally a thin composition root: the adapter owns HTTP routes,
// engine service, generation scheduler and the common runtime owns transport,
// auth and lifecycle. Configuration is explicit (CLI or documented env); the
// Go worker remains the reference/fallback until native parity is proven.

#include "ol/adapters/cppworker/cppworker_adapter.hpp"

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/host_name.hpp>
#include <boost/asio/signal_set.hpp>

#include <algorithm>
#include <cctype>
#include <chrono>
#include <csignal>
#include <cstdint>
#include <cstdlib>
#include <filesystem>
#include <iostream>
#include <set>
#include <stdexcept>
#include <string>
#include <vector>

namespace {

using ol::adapters::cppworker::CppWorkerAdapter;
using ol::adapters::cppworker::CppWorkerConfig;
using ol::adapters::cppworker::CppWorkerEngineConfig;
using ol::adapters::cppworker::CppWorkerModelSpec;
using ol::adapters::cppworker::CppWorkerRegistrationConfig;
using ol::adapters::cppworker::CppWorkerState;

constexpr const char* kDefaultHost = "127.0.0.1";
constexpr std::uint16_t kDefaultPort = 18092;
constexpr std::uint32_t kDefaultCtxSize = 512;
constexpr std::uint32_t kDefaultBatchSize = 2048;
constexpr std::uint32_t kDefaultUBatchSize = 512;
constexpr std::uint32_t kDefaultMaxTokens = 32;

std::string env_string(const char* name) {
    const char* value = std::getenv(name);
    return value == nullptr ? std::string{} : std::string(value);
}

bool env_truthy(const char* name) {
    std::string value = env_string(name);
    std::transform(value.begin(), value.end(), value.begin(), [](unsigned char c) {
        return static_cast<char>(std::tolower(c));
    });
    const auto first = value.find_first_not_of(" \t\r\n");
    if (first == std::string::npos) return false;
    const auto last = value.find_last_not_of(" \t\r\n");
    value = value.substr(first, last - first + 1);
    return value == "1" || value == "true" || value == "yes" || value == "on";
}

bool parse_u64(const std::string& text, std::uint64_t& out);

std::chrono::milliseconds parse_duration_ms(const std::string& raw,
                                            std::chrono::milliseconds fallback) {
    std::string text = raw;
    text.erase(std::remove_if(text.begin(), text.end(), [](unsigned char c) {
        return std::isspace(c);
    }), text.end());
    if (text.empty()) return fallback;
    std::size_t used = 0;
    double value = 0.0;
    try {
        value = std::stod(text, &used);
    } catch (...) {
        return fallback;
    }
    if (used == 0 || value < 0.0) return fallback;
    const std::string unit = text.substr(used);
    double multiplier = 1000.0;  // Go default unit is seconds only for "s"
    if (unit == "ms") {
        multiplier = 1.0;
    } else if (unit == "s" || unit.empty()) {
        multiplier = 1000.0;
    } else if (unit == "m") {
        multiplier = 60000.0;
    } else if (unit == "h") {
        multiplier = 3600000.0;
    } else {
        return fallback;
    }
    const double ms = value * multiplier;
    if (ms <= 0.0 || ms > 2.0e12) return fallback;
    return std::chrono::milliseconds(static_cast<long long>(ms));
}

void apply_registration_env(CppWorkerConfig& config,
                            std::uint16_t listen_port) {
    if (env_truthy("CPPWORKER_REGISTER_DISABLE")) return;
    const std::string url = env_string("CPPWORKER_BALANCER_URL");
    if (url.empty()) return;
    std::string host;
    try {
        host = boost::asio::ip::host_name();
    } catch (...) {
        host = "localhost";
    }
    if (host.empty()) host = "localhost";
    CppWorkerRegistrationConfig& reg = config.registration;
    reg.enabled = true;
    reg.balancer_url = url;
    reg.api_token = env_string("CPPWORKER_BALANCER_TOKEN");
    if (reg.api_token.empty()) reg.api_token = env_string("LB_API_TOKEN");
    reg.cppworker_api_token = config.api_token;
    reg.backend_id = env_string("CPPWORKER_REGISTER_NAME");
    if (reg.backend_id.empty()) reg.backend_id = "cppworker-" + host;
    reg.advertise_host = env_string("CPPWORKER_ADVERTISE_HOST");
    if (reg.advertise_host.empty()) reg.advertise_host = host;
    reg.advertise_port = listen_port;
    const std::string port_text = env_string("CPPWORKER_ADVERTISE_PORT");
    if (!port_text.empty()) {
        std::uint64_t parsed = 0;
        if (parse_u64(port_text, parsed) && parsed > 0 && parsed <= 65535) {
            reg.advertise_port = static_cast<std::uint16_t>(parsed);
        }
    }
    const std::string gpu_mode = env_string("CPPWORKER_REGISTER_GPU_MODE");
    if (!gpu_mode.empty()) reg.gpu_mode = gpu_mode;
    reg.retry_interval = parse_duration_ms(
        env_string("CPPWORKER_REGISTER_RETRY_INTERVAL"),
        reg.retry_interval);
    const std::string heartbeat = env_string("CPPWORKER_REGISTER_HEARTBEAT");
    if (!heartbeat.empty()) {
        reg.heartbeat_interval = parse_duration_ms(
            heartbeat, std::chrono::milliseconds(60000));
    }
    const std::string max_retries = env_string("CPPWORKER_REGISTER_MAX_RETRIES");
    if (!max_retries.empty()) {
        std::uint64_t parsed = 0;
        if (parse_u64(max_retries, parsed)) {
            reg.max_attempts = static_cast<std::size_t>(parsed);
        }
    }
}

bool parse_u64(const std::string& text, std::uint64_t& out) {
    if (text.empty()) return false;
    std::size_t used = 0;
    try {
        const unsigned long long value = std::stoull(text, &used, 10);
        if (used != text.size()) return false;
        out = static_cast<std::uint64_t>(value);
        return true;
    } catch (...) {
        return false;
    }
}

bool parse_u32(const std::string& text, std::uint32_t& out) {
    std::uint64_t value = 0;
    if (!parse_u64(text, value) || value > 0xffffffffULL) return false;
    out = static_cast<std::uint32_t>(value);
    return true;
}

bool parse_i32(const std::string& text, std::int32_t& out) {
    if (text.empty()) return false;
    std::size_t used = 0;
    try {
        const long long value = std::stoll(text, &used, 10);
        if (used != text.size() || value < -2147483648LL || value > 2147483647LL)
            return false;
        out = static_cast<std::int32_t>(value);
        return true;
    } catch (...) {
        return false;
    }
}

bool parse_u16(const std::string& text, std::uint16_t& out) {
    std::uint32_t value = 0;
    if (!parse_u32(text, value) || value > 65535U) return false;
    out = static_cast<std::uint16_t>(value);
    return true;
}

void print_usage(std::ostream& out) {
    out << "native cppworker (R1118 Stage 2b)\n"
           "Usage: ol_cppworker [options]\n"
           "\n"
           "Connection:\n"
           "  --host <addr>             listener host (env CPPWORKER_HOST; default 127.0.0.1)\n"
           "  --port <n>                listener port (env CPPWORKER_PORT; default 18092)\n"
           "  --api-token <token>       inbound admin token (env CPPWORKER_API_TOKEN, API_TOKEN)\n"
           "\n"
           "Model catalog (explicit; no implicit host/model discovery):\n"
           "  --model <name=path>       add a local model (repeatable)\n"
           "  --models-dir <dir>        add every *.gguf below dir (env CPPWORKER_MODELS_DIR)\n"
           "  --default-model <name>    default for requests without a model (env CPPWORKER_DEFAULT_MODEL)\n"
           "\n"
           "Engine (CPU default; explicit offload only):\n"
           "  --n-gpu-layers <n>        llama.cpp GPU layers; -1 = all (env CPPWORKER_GPU_LAYERS; default 0)\n"
           "  --ctx-size <n>            n_ctx (env CPPWORKER_CTX_SIZE; default 512)\n"
           "  --batch-size <n>          n_batch (env CPPWORKER_BATCH_SIZE; default 2048)\n"
           "  --ubatch-size <n>         n_ubatch (default 512)\n"
           "  --parallel <n>            n_seq_max (env CPPWORKER_N_PARALLEL; default 1)\n"
           "  --rpc-enable              enable RPC server registration (env CPPWORKER_RPC_ENABLE)\n"
           "  --rpc-servers <list>      comma-separated host:port RPC endpoints\n"
           "                             (env CPPWORKER_RPC_SERVERS)\n"
           "  --rpc-server-enable       start local ggml-rpc-server donor\n"
           "                             (env CPPWORKER_RPC_SERVER_ENABLED)\n"
           "  --rpc-server-bin <path>   rpc-server binary (env CPPWORKER_RPC_SERVER_BIN)\n"
           "  --rpc-server-bind <addr>  bind address (env CPPWORKER_RPC_SERVER_BIND; default 0.0.0.0)\n"
           "  --rpc-server-port <n>     port (env CPPWORKER_RPC_SERVER_PORT; default 50052)\n"
           "  --rpc-server-devices <l>  comma-separated -d devices (env CPPWORKER_RPC_SERVER_DEVICES)\n"
           "  --rpc-server-restart      restart child after exit (default on; env CPPWORKER_RPC_SERVER_RESTART)\n"
           "  --rpc-server-debug        set GGML_RPC_DEBUG=1 for local child (env CPPWORKER_RPC_SERVER_DEBUG)\n"
           "  --rpc-server-no-include-cpu  do not add local GPUs+CPU to child -d\n"
           "                             (env CPPWORKER_RPC_SERVER_INCLUDE_CPU; default on)\n"
           "  --rpc-external-addr <a>   manage external donor addr host:port instead of spawning child\n"
           "                             (env CPPWORKER_RPC_EXTERNAL_ADDR)\n"
           "  --threads <n>             n_threads (env CPPWORKER_N_THREADS; default 0)\n"
           "  --threads-batch <n>       n_threads_batch (default 0)\n"
           "  --default-max-tokens <n>  default max tokens when request omits it (default 32)\n"
           "  --generation-timeout-ms <n>  cooperative engine timeout (env CPPWORKER_GENERATION_TIMEOUT_MS; 0=off)\n"
           "  --generation-queue-timeout-ms <n>  queue wait timeout (env CPPWORKER_GENERATION_QUEUE_TIMEOUT_MS; 0=off)\n"
           "  --load-timeout-ms <n>     cooperative model-load timeout (env CPPWORKER_LOAD_TIMEOUT_MS; 0=off)\n"
           "  --queue-limit <n>         waiting generation queue (default 0 = one active, no waiters)\n"
           "  --identity-file <path>    build identity JSON (env IDENTITY_FILE; default /app/identity.json if present)\n"
           "  --env-file <path>         runtime reload env file (env CPPWORKER_ENV_FILE)\n"
           "  self-registration env: CPPWORKER_BALANCER_URL, CPPWORKER_BALANCER_TOKEN,\n"
           "    CPPWORKER_REGISTER_NAME, CPPWORKER_ADVERTISE_HOST/PORT,\n"
           "    CPPWORKER_REGISTER_RETRY_INTERVAL/HEARTBEAT/MAX_RETRIES/GPU_MODE,\n"
           "    CPPWORKER_REGISTER_DISABLE\n"
           "\n"
           "Other:\n"
           "  --help                    show this help and exit\n"
           "  --version                 show native adapter version marker and exit\n";
}

struct Options {
    std::string host = kDefaultHost;
    std::uint16_t port = kDefaultPort;
    std::string api_token;
    std::vector<CppWorkerModelSpec> models;
    std::string models_dir;
    std::string default_model;
    std::int32_t n_gpu_layers = 0;
    std::uint32_t n_ctx = kDefaultCtxSize;
    std::uint32_t n_batch = kDefaultBatchSize;
    std::uint32_t n_ubatch = kDefaultUBatchSize;
    std::uint32_t n_seq_max = 1;
    std::int32_t n_threads = 0;
    std::int32_t n_threads_batch = 0;
    std::uint32_t default_max_tokens = kDefaultMaxTokens;
    std::uint32_t generation_timeout_ms = 0;
    std::uint32_t generation_queue_timeout_ms = 0;
    std::uint32_t load_timeout_ms = 0;
    std::uint32_t queue_limit = 0;
    bool rpc_enabled = false;
    std::vector<std::string> rpc_servers;
    bool rpc_server_enabled = false;
    std::string rpc_server_bin;
    std::string rpc_server_bind = "0.0.0.0";
    std::uint16_t rpc_server_port = 50052;
    std::vector<std::string> rpc_server_devices;
    bool rpc_server_restart = true;
    std::string rpc_external_addr;
    bool rpc_server_debug = false;
    bool rpc_server_include_cpu = true;
    std::string identity_file;
    std::string env_file;
    bool help = false;
    bool version = false;
};

void add_model(Options& options, const std::string& spec);
void add_models_from_directory(Options& options, const std::string& directory);

void apply_env_defaults(Options& options) {
    if (const std::string v = env_string("CPPWORKER_HOST"); !v.empty()) options.host = v;
    if (const std::string v = env_string("CPPWORKER_PORT"); !v.empty()) {
        if (!parse_u16(v, options.port)) throw std::invalid_argument("invalid CPPWORKER_PORT: " + v);
    }
    std::string token = env_string("CPPWORKER_API_TOKEN");
    if (token.empty()) token = env_string("API_TOKEN");
    if (!token.empty()) options.api_token = token;
    if (const std::string v = env_string("CPPWORKER_DEFAULT_MODEL"); !v.empty()) {
        options.default_model = v;
    }
    if (const std::string v = env_string("CPPWORKER_GPU_LAYERS"); !v.empty()) {
        if (!parse_i32(v, options.n_gpu_layers)) throw std::invalid_argument("invalid CPPWORKER_GPU_LAYERS: " + v);
    }
    if (const std::string v = env_string("CPPWORKER_CTX_SIZE"); !v.empty()) {
        if (!parse_u32(v, options.n_ctx)) throw std::invalid_argument("invalid CPPWORKER_CTX_SIZE: " + v);
    }
    if (const std::string v = env_string("CPPWORKER_BATCH_SIZE"); !v.empty()) {
        if (!parse_u32(v, options.n_batch)) throw std::invalid_argument("invalid CPPWORKER_BATCH_SIZE: " + v);
    }
    if (const std::string v = env_string("CPPWORKER_N_PARALLEL"); !v.empty()) {
        if (!parse_u32(v, options.n_seq_max)) throw std::invalid_argument("invalid CPPWORKER_N_PARALLEL: " + v);
    }
    if (const std::string v = env_string("CPPWORKER_N_THREADS"); !v.empty()) {
        if (!parse_i32(v, options.n_threads)) throw std::invalid_argument("invalid CPPWORKER_N_THREADS: " + v);
    }
    if (const std::string v = env_string("CPPWORKER_GENERATION_TIMEOUT_MS"); !v.empty()) {
        if (!parse_u32(v, options.generation_timeout_ms)) throw std::invalid_argument("invalid CPPWORKER_GENERATION_TIMEOUT_MS: " + v);
    }
    if (const std::string v = env_string("CPPWORKER_GENERATION_QUEUE_TIMEOUT_MS"); !v.empty()) {
        if (!parse_u32(v, options.generation_queue_timeout_ms)) throw std::invalid_argument("invalid CPPWORKER_GENERATION_QUEUE_TIMEOUT_MS: " + v);
    }
    if (const std::string v = env_string("CPPWORKER_LOAD_TIMEOUT_MS"); !v.empty()) {
        if (!parse_u32(v, options.load_timeout_ms)) throw std::invalid_argument("invalid CPPWORKER_LOAD_TIMEOUT_MS: " + v);
    }
    if (const std::string v = env_string("CPPWORKER_MODELS_DIR"); !v.empty()) {
        add_models_from_directory(options, v);
        options.models_dir = v;
    }
    if (const std::string v = env_string("CPPWORKER_RPC_ENABLE"); !v.empty()) {
        const std::string lower = [&] {
            std::string out = v;
            std::transform(out.begin(), out.end(), out.begin(),
                           [](unsigned char c) { return static_cast<char>(std::tolower(c)); });
            return out;
        }();
        options.rpc_enabled = lower == "1" || lower == "true";
    }
    if (const std::string v = env_string("CPPWORKER_RPC_SERVERS"); !v.empty()) {
        std::size_t start = 0;
        while (start <= v.size()) {
            const std::size_t comma = v.find(',', start);
            const std::string item = v.substr(start, comma == std::string::npos
                                                      ? std::string::npos
                                                      : comma - start);
            const auto first = item.find_first_not_of(" \t\r\n");
            const auto last = item.find_last_not_of(" \t\r\n");
            if (first != std::string::npos) {
                options.rpc_servers.push_back(item.substr(first, last - first + 1));
            }
            if (comma == std::string::npos) break;
            start = comma + 1;
        }
    }
    if (const std::string v = env_string("CPPWORKER_RPC_SERVER_ENABLED"); !v.empty()) {
        const std::string lower = [&] {
            std::string out = v;
            std::transform(out.begin(), out.end(), out.begin(),
                           [](unsigned char c) { return static_cast<char>(std::tolower(c)); });
            return out;
        }();
        options.rpc_server_enabled = lower == "1" || lower == "true" ||
                                     lower == "yes" || lower == "on";
    }
    if (const std::string v = env_string("CPPWORKER_RPC_SERVER_BIN"); !v.empty()) {
        options.rpc_server_bin = v;
    }
    if (const std::string v = env_string("CPPWORKER_RPC_SERVER_BIND"); !v.empty()) {
        options.rpc_server_bind = v;
    }
    if (const std::string v = env_string("CPPWORKER_RPC_SERVER_PORT"); !v.empty()) {
        if (!parse_u16(v, options.rpc_server_port)) {
            throw std::invalid_argument("invalid CPPWORKER_RPC_SERVER_PORT: " + v);
        }
    }
    if (const std::string v = env_string("CPPWORKER_RPC_SERVER_DEVICES"); !v.empty()) {
        std::size_t start = 0;
        while (start <= v.size()) {
            const std::size_t comma = v.find(',', start);
            const std::string item = v.substr(start, comma == std::string::npos
                                                      ? std::string::npos
                                                      : comma - start);
            const auto first = item.find_first_not_of(" \t\r\n");
            const auto last = item.find_last_not_of(" \t\r\n");
            if (first != std::string::npos) {
                options.rpc_server_devices.push_back(item.substr(first, last - first + 1));
            }
            if (comma == std::string::npos) break;
            start = comma + 1;
        }
    }
    if (const std::string v = env_string("CPPWORKER_RPC_SERVER_INCLUDE_CPU"); !v.empty()) {
        const std::string lower = [&] {
            std::string out = v;
            std::transform(out.begin(), out.end(), out.begin(),
                           [](unsigned char c) { return static_cast<char>(std::tolower(c)); });
            return out;
        }();
        options.rpc_server_include_cpu = !(lower == "0" || lower == "false" ||
                                           lower == "no" || lower == "off");
    }
    if (const std::string v = env_string("CPPWORKER_RPC_SERVER_DEBUG"); !v.empty()) {
        const std::string lower = [&] {
            std::string out = v;
            std::transform(out.begin(), out.end(), out.begin(),
                           [](unsigned char c) { return static_cast<char>(std::tolower(c)); });
            return out;
        }();
        options.rpc_server_debug = lower == "1" || lower == "true" || lower == "yes" || lower == "on";
    }
    if (const std::string v = env_string("CPPWORKER_RPC_EXTERNAL_ADDR"); !v.empty()) {
        options.rpc_external_addr = v;
    }
    if (const std::string v = env_string("CPPWORKER_RPC_SERVER_RESTART"); !v.empty()) {
        const std::string lower = [&] {
            std::string out = v;
            std::transform(out.begin(), out.end(), out.begin(),
                           [](unsigned char c) { return static_cast<char>(std::tolower(c)); });
            return out;
        }();
        options.rpc_server_restart = !(lower == "0" || lower == "false" ||
                                       lower == "no" || lower == "off");
    }
    if (const std::string v = env_string("IDENTITY_FILE"); !v.empty()) {
        options.identity_file = v;
    }
    if (const std::string v = env_string("CPPWORKER_ENV_FILE"); !v.empty()) {
        options.env_file = v;
    }
    if (const std::string v = env_string("CPPWORKER_MODEL_NAME"); !v.empty()) {
        const std::string path = env_string("CPPWORKER_MODEL_PATH");
        if (!path.empty()) options.models.push_back({v, path});
    }
}

void add_model(Options& options, const std::string& spec) {
    const std::size_t eq = spec.find('=');
    if (eq == std::string::npos || eq == 0 || eq + 1 >= spec.size()) {
        throw std::invalid_argument("--model expects name=path, got: " + spec);
    }
    const std::string name = spec.substr(0, eq);
    const std::string path = spec.substr(eq + 1);
    for (const auto& existing : options.models) {
        if (existing.name == name) {
            throw std::invalid_argument("duplicate model name: " + name);
        }
    }
    options.models.push_back({name, path});
}

void add_models_from_directory(Options& options, const std::string& directory) {
    std::error_code ec;
    std::filesystem::directory_iterator it(directory, ec);
    if (ec) throw std::invalid_argument("cannot read models directory: " + directory + ": " + ec.message());
    std::vector<std::pair<std::string, std::string>> found;
    for (const auto& entry : it) {
        if (!entry.is_regular_file(ec) || ec) continue;
        std::string name = entry.path().filename().string();
        if (name.size() < 5) continue;
        std::string lower = name;
        std::transform(lower.begin(), lower.end(), lower.begin(),
                       [](unsigned char c) { return static_cast<char>(std::tolower(c)); });
        if (lower.size() < 5 || lower.substr(lower.size() - 5) != ".gguf") continue;
        found.emplace_back(name.substr(0, name.size() - 5), entry.path().string());
    }
    std::sort(found.begin(), found.end());
    for (const auto& [name, path] : found) add_model(options, name + "=" + path);
}

Options parse_options(int argc, char** argv) {
    Options options;
    apply_env_defaults(options);
    for (int i = 1; i < argc; ++i) {
        const std::string arg = argv[i];
        auto value = [&](const char* flag) -> std::string {
            if (i + 1 >= argc) throw std::invalid_argument(std::string("missing value for ") + flag);
            return argv[++i];
        };
        if (arg == "--help" || arg == "-h") { options.help = true; }
        else if (arg == "--version") { options.version = true; }
        else if (arg == "--host") { options.host = value("--host"); }
        else if (arg == "--port") {
            if (!parse_u16(value("--port"), options.port)) throw std::invalid_argument("invalid --port");
        } else if (arg == "--api-token") { options.api_token = value("--api-token"); }
        else if (arg == "--model") { add_model(options, value("--model")); }
        else if (arg == "--models-dir") {
            const std::string models_dir = value("--models-dir");
            add_models_from_directory(options, models_dir);
            options.models_dir = models_dir;
        } else if (arg == "--default-model") { options.default_model = value("--default-model"); }
        else if (arg == "--n-gpu-layers") {
            if (!parse_i32(value("--n-gpu-layers"), options.n_gpu_layers)) throw std::invalid_argument("invalid --n-gpu-layers");
        } else if (arg == "--ctx-size") {
            if (!parse_u32(value("--ctx-size"), options.n_ctx)) throw std::invalid_argument("invalid --ctx-size");
        } else if (arg == "--batch-size") {
            if (!parse_u32(value("--batch-size"), options.n_batch)) throw std::invalid_argument("invalid --batch-size");
        } else if (arg == "--ubatch-size") {
            if (!parse_u32(value("--ubatch-size"), options.n_ubatch)) throw std::invalid_argument("invalid --ubatch-size");
        } else if (arg == "--parallel") {
            if (!parse_u32(value("--parallel"), options.n_seq_max)) throw std::invalid_argument("invalid --parallel");
        } else if (arg == "--threads") {
            if (!parse_i32(value("--threads"), options.n_threads)) throw std::invalid_argument("invalid --threads");
        } else if (arg == "--threads-batch") {
            if (!parse_i32(value("--threads-batch"), options.n_threads_batch)) throw std::invalid_argument("invalid --threads-batch");
        } else if (arg == "--default-max-tokens") {
            if (!parse_u32(value("--default-max-tokens"), options.default_max_tokens)) throw std::invalid_argument("invalid --default-max-tokens");
        } else if (arg == "--generation-timeout-ms") {
            if (!parse_u32(value("--generation-timeout-ms"), options.generation_timeout_ms)) throw std::invalid_argument("invalid --generation-timeout-ms");
        } else if (arg == "--generation-queue-timeout-ms") {
            if (!parse_u32(value("--generation-queue-timeout-ms"), options.generation_queue_timeout_ms)) throw std::invalid_argument("invalid --generation-queue-timeout-ms");
        } else if (arg == "--load-timeout-ms") {
            if (!parse_u32(value("--load-timeout-ms"), options.load_timeout_ms)) throw std::invalid_argument("invalid --load-timeout-ms");
        } else if (arg == "--queue-limit") {
            if (!parse_u32(value("--queue-limit"), options.queue_limit)) throw std::invalid_argument("invalid --queue-limit");
        } else if (arg == "--rpc-enable") {
            options.rpc_enabled = true;
        } else if (arg == "--rpc-server-enable") {
            options.rpc_server_enabled = true;
        } else if (arg == "--rpc-server-bin") {
            options.rpc_server_bin = value("--rpc-server-bin");
        } else if (arg == "--rpc-server-bind") {
            options.rpc_server_bind = value("--rpc-server-bind");
        } else if (arg == "--rpc-server-port") {
            if (!parse_u16(value("--rpc-server-port"), options.rpc_server_port)) {
                throw std::invalid_argument("invalid --rpc-server-port");
            }
        } else if (arg == "--rpc-server-no-include-cpu") {
            options.rpc_server_include_cpu = false;
        } else if (arg == "--rpc-server-include-cpu") {
            options.rpc_server_include_cpu = true;
        } else if (arg == "--rpc-server-debug") {
            options.rpc_server_debug = true;
        } else if (arg == "--rpc-external-addr") {
            options.rpc_external_addr = value("--rpc-external-addr");
        } else if (arg == "--rpc-server-restart") {
            options.rpc_server_restart = true;
        } else if (arg == "--rpc-server-no-restart") {
            options.rpc_server_restart = false;
        } else if (arg == "--rpc-server-devices") {
            const std::string list = value("--rpc-server-devices");
            std::size_t start = 0;
            while (start <= list.size()) {
                const std::size_t comma = list.find(',', start);
                const std::string item = list.substr(start, comma == std::string::npos
                                                              ? std::string::npos
                                                              : comma - start);
                const auto first = item.find_first_not_of(" \t\r\n");
                const auto last = item.find_last_not_of(" \t\r\n");
                if (first != std::string::npos) {
                    options.rpc_server_devices.push_back(item.substr(first, last - first + 1));
                }
                if (comma == std::string::npos) break;
                start = comma + 1;
            }
        } else if (arg == "--rpc-servers") {
            const std::string list = value("--rpc-servers");
            std::size_t start = 0;
            while (start <= list.size()) {
                const std::size_t comma = list.find(',', start);
                const std::string item = list.substr(start, comma == std::string::npos
                                                               ? std::string::npos
                                                               : comma - start);
                const auto first = item.find_first_not_of(" \t\r\n");
                const auto last = item.find_last_not_of(" \t\r\n");
                if (first != std::string::npos) {
                    options.rpc_servers.push_back(item.substr(first, last - first + 1));
                }
                if (comma == std::string::npos) break;
                start = comma + 1;
            }
        } else if (arg == "--identity-file") {
            options.identity_file = value("--identity-file");
        } else if (arg == "--env-file") {
            options.env_file = value("--env-file");
        } else {
            throw std::invalid_argument("unknown option: " + arg);
        }
    }
    if (options.default_model.empty() && options.models.size() == 1) {
        options.default_model = options.models.front().name;
    }
    return options;
}

}  // namespace

int main(int argc, char** argv) {
    Options options;
    try {
        options = parse_options(argc, argv);
        if (options.help) { print_usage(std::cout); return 0; }
        if (options.version) { std::cout << "native-cppworker stage2b\n"; return 0; }
        std::set<std::string> names;
        for (const auto& model : options.models) {
            if (model.name.empty() || model.path.empty()) throw std::invalid_argument("empty model name/path");
            if (!names.insert(model.name).second) throw std::invalid_argument("duplicate model name: " + model.name);
        }
        if (!options.default_model.empty() && !names.count(options.default_model)) {
            throw std::invalid_argument("--default-model is not in the model catalog: " + options.default_model);
        }
        if (options.host.empty()) throw std::invalid_argument("--host must not be empty");
    } catch (const std::exception& error) {
        std::cerr << "ol_cppworker: " << error.what() << "\n";
        print_usage(std::cerr);
        return 2;
    }

    CppWorkerConfig config;
    config.api_token = options.api_token;
    config.engine.enabled = !options.models.empty();
    config.engine.models = options.models;
    config.engine.models_dir = options.models_dir;
    config.engine.default_model = options.default_model;
    config.engine.n_gpu_layers = options.n_gpu_layers;
    config.engine.n_ctx = options.n_ctx;
    config.engine.n_batch = options.n_batch;
    config.engine.n_ubatch = options.n_ubatch;
    config.engine.n_seq_max = options.n_seq_max;
    config.engine.n_threads = options.n_threads;
    config.engine.n_threads_batch = options.n_threads_batch;
    config.engine.default_max_tokens = options.default_max_tokens;
    config.engine.generation_timeout_ms = options.generation_timeout_ms;
    config.engine.generation_queue_timeout_ms =
        options.generation_queue_timeout_ms;
    config.engine.load_timeout_ms = options.load_timeout_ms;
    config.engine.generation_queue_limit = options.queue_limit;
    config.engine.rpc_enabled = options.rpc_enabled;
    config.engine.rpc_servers = options.rpc_servers;
    config.engine.rpc_server_enabled = options.rpc_server_enabled;
    config.engine.rpc_server_bin = options.rpc_server_bin;
    config.engine.rpc_server_bind = options.rpc_server_bind;
    config.engine.rpc_server_port = options.rpc_server_port;
    config.engine.rpc_server_devices = options.rpc_server_devices;
    config.engine.rpc_server_restart = options.rpc_server_restart;
    config.engine.rpc_server_external_addr = options.rpc_external_addr;
    config.engine.rpc_server_debug = options.rpc_server_debug;
    config.engine.rpc_server_include_cpu = options.rpc_server_include_cpu;
    config.env_file = options.env_file;
    apply_registration_env(config, options.port);

    std::string identity_path = options.identity_file;
    if (identity_path.empty()) {
        const std::string default_identity = "/app/identity.json";
        std::error_code exists_error;
        if (std::filesystem::exists(default_identity, exists_error) &&
            !exists_error) {
            identity_path = default_identity;
        }
    }
    if (!identity_path.empty()) {
        std::error_code exists_error;
        if (!std::filesystem::exists(identity_path, exists_error) ||
            exists_error) {
            std::cerr << "ol_cppworker: identity file not found: "
                      << identity_path << "\n";
            return 2;
        }
        std::string identity_error;
        if (!load_build_identity_file(identity_path, config.build_identity,
                                      &identity_error)) {
            std::cerr << "ol_cppworker: " << identity_error << "\n";
            return 2;
        }
    }

    try {
        boost::asio::io_context io;
        ol::worker_runtime::HttpServerOptions server_options;
        server_options.host = options.host;
        server_options.port = options.port;
        auto adapter = std::make_unique<CppWorkerAdapter>(config, CppWorkerState{});
        ol::worker_runtime::WorkerRuntime runtime(
            io, server_options, ol::adapters::cppworker::make_api_auth(config),
            std::unique_ptr<ol::worker_runtime::WorkerAdapter>(std::move(adapter)));
        boost::asio::signal_set signals(io, SIGINT, SIGTERM);
        signals.async_wait([&runtime](const boost::system::error_code& error, int) {
            if (!error) runtime.stop();
        });
        runtime.start();
        std::cerr << "native cppworker listening on " << options.host << ":"
                  << runtime.port() << " (engine "
                  << (config.engine.enabled ? "enabled" : "disabled") << ")\n";
        io.run();
        runtime.stop();
    } catch (const std::exception& error) {
        std::cerr << "ol_cppworker: " << error.what() << "\n";
        return 1;
    }
    return 0;
}
