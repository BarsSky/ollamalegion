#include "engine_service.hpp"

#include "reasoning_parser.hpp"

#include <algorithm>
#include <cctype>
#include <chrono>
#include <cstdio>
#include <cstdlib>
#include <filesystem>
#include <fstream>
#include <limits>
#include <map>
#include <mutex>
#include <string>
#include <system_error>
#include <utility>
#include <vector>

#include "ol/worker_runtime/http_client.hpp"
#include <nlohmann/json.hpp>

#if defined(OL_CPPWORKER_ENGINE_ENABLED)
#include "llama_engine.hpp"
#endif

namespace ol::adapters::cppworker {

namespace {

bool engine_reasoning_capable(const std::string& architecture,
                              const std::string& model) {
    std::string text = architecture + " " + model;
    std::transform(text.begin(), text.end(), text.begin(), [](unsigned char c) {
        return static_cast<char>(std::tolower(c));
    });
    static const char* const fragments[] = {
        "qwen3.5", "qwen3.6", "qwen35", "qwen3.8", "qwen38", "qwen4",
        "qwen3moe", "qwen3-thinking", "qwen3_thinking", "deepseek-r1",
        "deepseek_r1", "deepseekr1", "kimi-k2", "kimi_k2", "gemma4",
        "gemma-4", "seed-oss", "seedoss", "apriel", "smallthinker",
        "step3.5", "step-3.5", "-thinking", ":thinking", "_thinking",
        "/thinking", ".thinking", "-reasoning", ":reasoning", "-r1",
        "_r1", "-instruct-r1"};
    for (const char* fragment : fragments) {
        if (text.find(fragment) != std::string::npos) return true;
    }
    return false;
}

std::uint32_t native_reasoning_min_npredict() {
    const char* raw = std::getenv("CPPWORKER_REASONING_MIN_N_PREDICT");
    if (raw == nullptr) return 1024;
    const std::string text(raw);
    const auto first = text.find_first_not_of(" \t\r\n");
    if (first == std::string::npos) return 1024;
    const auto last = text.find_last_not_of(" \t\r\n");
    try {
        std::size_t used = 0;
        const long long value = std::stoll(
            text.substr(first, last - first + 1), &used, 10);
        if (value <= 0 || value > 2147483647LL) return 0;
        return static_cast<std::uint32_t>(value);
    } catch (...) {
        return 1024;
    }
}

std::uint32_t native_reasoning_default_npredict() {
    const char* raw = std::getenv("CPPWORKER_DEFAULT_N_PREDICT_REASONING");
    if (raw == nullptr) return 8192;
    const std::string text(raw);
    const auto first = text.find_first_not_of(" \t\r\n");
    if (first == std::string::npos) return 8192;
    const auto last = text.find_last_not_of(" \t\r\n");
    try {
        std::size_t used = 0;
        const long long value = std::stoll(
            text.substr(first, last - first + 1), &used, 10);
        if (value <= 0 || value > 2147483647LL) return 8192;
        return static_cast<std::uint32_t>(value);
    } catch (...) {
        return 8192;
    }
}

bool native_chat_parse_enabled() {
    const char* raw = std::getenv("CPPWORKER_CHAT_PARSE");
    if (raw == nullptr) return true;
    std::string value(raw);
    const auto first = value.find_first_not_of(" \t\r\n");
    if (first == std::string::npos) return true;
    const auto last = value.find_last_not_of(" \t\r\n");
    value = value.substr(first, last - first + 1);
    for (char& ch : value) ch = static_cast<char>(std::tolower(static_cast<unsigned char>(ch)));
    return !(value == "0" || value == "off" || value == "false" ||
             value == "no" || value == "legacy");
}

std::uint32_t native_max_n_predict_cap() {
    const char* raw = std::getenv("CPPWORKER_MAX_N_PREDICT");
    if (raw == nullptr) return 16384;
    const std::string text(raw);
    const auto first = text.find_first_not_of(" \t\r\n");
    if (first == std::string::npos) return 16384;
    const auto last = text.find_last_not_of(" \t\r\n");
    const std::string trimmed = text.substr(first, last - first + 1);
    try {
        std::size_t used = 0;
        const unsigned long value = std::stoul(trimmed, &used, 10);
        if (used != trimmed.size() || value == 0 || value > 0xffffffffUL) {
            return 16384;
        }
        return static_cast<std::uint32_t>(value);
    } catch (...) {
        return 16384;
    }
}

int env_reasoning_budget() {
    auto parse_value = [](const char* raw) -> std::optional<int> {
        if (raw == nullptr) return std::nullopt;
        std::string text(raw);
        const auto first = text.find_first_not_of(" \t\r\n");
        if (first == std::string::npos) return std::nullopt;
        const auto last = text.find_last_not_of(" \t\r\n");
        text = text.substr(first, last - first + 1);
        try {
            std::size_t consumed = 0;
            const int value = std::stoi(text, &consumed, 10);
            if (consumed != text.size()) return std::nullopt;
            return value;
        } catch (...) {
            return std::nullopt;
        }
    };
    if (const auto token = parse_value(
            std::getenv("CPPWORKER_REASONING_TOKEN_BUDGET"))) {
        return *token < 0 ? -1 : *token;
    }
    if (const auto soft = parse_value(
            std::getenv("CPPWORKER_REASONING_BUDGET"))) {
        return *soft > 0 ? *soft : -1;
    }
    return -1;
}

struct ScopeGuard {
    std::function<void()> fn;
    ~ScopeGuard() {
        if (fn) fn();
    }
};

std::string model_history_path_for(const std::string& models_dir,
                                   const std::string& raw) {
    if (models_dir.empty() || raw.empty()) return {};
    const std::string filename =
        std::filesystem::path(raw).filename().string();
    if (filename.empty()) return {};
    std::filesystem::path candidate =
        std::filesystem::path(models_dir) / filename;
    std::error_code error;
    if (!std::filesystem::is_regular_file(candidate, error)) return {};
    return candidate.string();
}

std::string rpc_node_http_port() {
    const char* env = std::getenv("CPPWORKER_RPC_NODE_HTTP_PORT");
    if (env == nullptr) return "18092";
    std::string value(env);
    const auto first = value.find_first_not_of(" \t\r\n");
    const auto last = value.find_last_not_of(" \t\r\n");
    if (first == std::string::npos) return "18092";
    return value.substr(first, last - first + 1);
}

bool rpc_fetch_node_build(const std::string& endpoint, std::string& build,
                          std::string& proto, std::string& error) {
    const std::size_t colon = endpoint.rfind(':');
    if (colon == std::string::npos || colon == 0 ||
        colon + 1 >= endpoint.size()) {
        error = "invalid RPC endpoint";
        return false;
    }
    std::string host = endpoint.substr(0, colon);
    if (host.size() >= 2 && host.front() == '[' && host.back() == ']') {
        host = host.substr(1, host.size() - 2);
    }
    ol::worker_runtime::HttpRequest request;
    request.url = "http://" + host + ":" + rpc_node_http_port() +
                  "/api/v1/cppworker/config";
    request.timeout = std::chrono::milliseconds(1500);
    const ol::worker_runtime::HttpResponse response =
        ol::worker_runtime::HttpClient::send(request);
    if (!response.ok || response.status != 200) {
        error = response.error.empty()
                    ? "node config HTTP status " + std::to_string(response.status)
                    : response.error;
        return false;
    }
    const nlohmann::json payload =
        nlohmann::json::parse(response.body, nullptr, false);
    if (!payload.is_object() || !payload.contains("config") ||
        !payload.at("config").is_object()) {
        error = "node config has no config object";
        return false;
    }
    const auto& config = payload.at("config");
    if (config.contains("llamaBuild") && config.at("llamaBuild").is_string()) {
        build = config.at("llamaBuild").get<std::string>();
    }
    if (config.contains("rpcProto") && config.at("rpcProto").is_string()) {
        proto = config.at("rpcProto").get<std::string>();
    }
    const auto trim = [](std::string value) {
        const auto first = value.find_first_not_of(" \t\r\n");
        if (first == std::string::npos) return std::string{};
        const auto last = value.find_last_not_of(" \t\r\n");
        return value.substr(first, last - first + 1);
    };
    build = trim(build);
    proto = trim(proto);
    return true;
}

struct RpcBuildCacheEntry {
    bool ok = false;
    std::string build;
    std::string proto;
    std::string error;
    std::chrono::steady_clock::time_point at;
};

bool rpc_fetch_node_build_cached(const std::string& endpoint,
                                 std::string& build, std::string& proto,
                                 std::string& error) {
    static std::mutex cache_mutex;
    static std::map<std::string, RpcBuildCacheEntry> cache;
    constexpr auto kTtl = std::chrono::seconds(120);
    {
        std::lock_guard<std::mutex> lock(cache_mutex);
        const auto found = cache.find(endpoint);
        if (found != cache.end() &&
            std::chrono::steady_clock::now() - found->second.at < kTtl) {
            build = found->second.build;
            proto = found->second.proto;
            error = found->second.error;
            return found->second.ok;
        }
    }
    std::string fetched_build;
    std::string fetched_proto;
    std::string fetched_error;
    const bool ok =
        rpc_fetch_node_build(endpoint, fetched_build, fetched_proto,
                             fetched_error);
    {
        std::lock_guard<std::mutex> lock(cache_mutex);
        cache[endpoint] = RpcBuildCacheEntry{ok, fetched_build, fetched_proto,
                                             fetched_error,
                                             std::chrono::steady_clock::now()};
    }
    build = std::move(fetched_build);
    proto = std::move(fetched_proto);
    error = std::move(fetched_error);
    return ok;
}

bool rpc_version_gate_admit(const std::string& endpoint,
                            const std::string& expected_build,
                            const std::string& expected_proto,
                            std::string& reason) {
    if (expected_build.empty()) {
        reason = "master_version_unknown";
        return true;
    }
    std::string build;
    std::string proto;
    std::string error;
    if (!rpc_fetch_node_build_cached(endpoint, build, proto, error)) {
        build.clear();
        proto.clear();
    }
    if (build.empty()) {
        const char* declared = std::getenv("CPPWORKER_RPC_EXPECT_BUILD");
        if (declared != nullptr && declared[0] != '\0') {
            if (std::string(declared) != expected_build) {
                reason = "version_declared_mismatch:" + std::string(declared) +
                         "!=" + expected_build;
                return false;
            }
            reason = "version_declared";
            return true;
        }
        const char* strict = std::getenv("CPPWORKER_RPC_REQUIRE_VERSION");
        if (strict != nullptr &&
            (std::string(strict) == "1" || std::string(strict) == "true")) {
            reason = "version_unknown";
            return false;
        }
        reason = "version_unknown_allowed";
        return true;
    }
    if (build != expected_build) {
        reason = "version_mismatch:" + build + "!=" + expected_build;
        return false;
    }
    if (!expected_proto.empty() && !proto.empty() && proto != expected_proto) {
        reason = "rpc_proto_mismatch:" + proto + "!=" + expected_proto;
        return false;
    }
    reason = "version_match";
    return true;
}

void write_model_name_history(
    const std::string& models_dir,
    const std::map<std::string, std::string>& history) {
    if (models_dir.empty()) return;
    std::ofstream output(
        std::filesystem::path(models_dir) / ".name_history.json",
        std::ios::binary | std::ios::trunc);
    if (!output) return;
    nlohmann::json object = nlohmann::json::object();
    for (const auto& [name, path] : history) object[name] = path;
    output << object.dump(2) << '\n';
}

bool parse_split_gguf_filename(const std::string& filename,
                               std::string& base, int& part, int& total) {
    std::string lower = filename;
    for (char& c : lower) {
        c = static_cast<char>(std::tolower(static_cast<unsigned char>(c)));
    }
    if (lower.size() < 5 || lower.substr(lower.size() - 5) != ".gguf") {
        return false;
    }
    const std::string stem = filename.substr(0, filename.size() - 5);
    const std::string marker = "-of-";
    const std::size_t pos = stem.rfind(marker);
    if (pos == std::string::npos || pos < 6 ||
        stem.size() != pos + marker.size() + 5 || stem[pos - 6] != '-') {
        return false;
    }
    const std::string part_text = stem.substr(pos - 5, 5);
    const std::string total_text = stem.substr(pos + marker.size(), 5);
    for (const char c : part_text) {
        if (!std::isdigit(static_cast<unsigned char>(c))) return false;
    }
    for (const char c : total_text) {
        if (!std::isdigit(static_cast<unsigned char>(c))) return false;
    }
    part = std::stoi(part_text);
    total = std::stoi(total_text);
    if (part < 1 || total < 2 || part > total) return false;
    base = stem.substr(0, pos - 6);
    if (base.size() < 5 || base.substr(base.size() - 5) != ".gguf") {
        base += ".gguf";
    }
    return true;
}

bool has_model_deletion_marker(const std::string& models_dir,
                               const std::string& name) {
    if (models_dir.empty() || name.empty()) return false;
    std::error_code error;
    return std::filesystem::exists(
        std::filesystem::path(models_dir) / (name + ".deleted.json"),
        error);
}

const CppWorkerModelSpec* find_model(const std::vector<CppWorkerModelSpec>& models,
                                     const std::string& name) {
    for (const auto& model : models) {
        if (model.name == name) {
            return &model;
        }
    }
    return nullptr;
}

bool ends_with_ci(const std::string& value, const std::string& suffix) {
    if (value.size() < suffix.size()) return false;
    const std::size_t offset = value.size() - suffix.size();
    for (std::size_t i = 0; i < suffix.size(); ++i) {
        const unsigned char a =
            static_cast<unsigned char>(value[offset + i]);
        const unsigned char b = static_cast<unsigned char>(suffix[i]);
        if (std::tolower(a) != std::tolower(b)) return false;
    }
    return true;
}

bool read_alias_sidecar(const std::filesystem::path& path, std::string& name,
                        std::string& source) {
    std::ifstream input(path, std::ios::binary);
    if (!input) return false;
    nlohmann::json body = nlohmann::json::parse(input, nullptr, false);
    if (body.is_discarded() || !body.is_object()) return false;
    if (body.contains("name") && body.at("name").is_string()) {
        name = body.at("name").get<std::string>();
    }
    if (body.contains("source") && body.at("source").is_string()) {
        source = body.at("source").get<std::string>();
    }
    return !source.empty();
}

bool parse_split_gguf_name(const std::string& filename, std::string& prefix,
                           int& part, int& total) {
    if (!ends_with_ci(filename, ".gguf")) return false;
    const std::string stem = filename.substr(0, filename.size() - 5);
    const std::string marker = "-of-";
    const std::size_t marker_pos = stem.rfind(marker);
    if (marker_pos == std::string::npos || marker_pos < 6) return false;
    if (stem.size() != marker_pos + marker.size() + 5) return false;
    if (stem[marker_pos - 6] != '-') return false;
    const std::string part_text = stem.substr(marker_pos - 5, 5);
    const std::string total_text = stem.substr(marker_pos + marker.size(), 5);
    for (const char c : part_text) {
        if (!std::isdigit(static_cast<unsigned char>(c))) return false;
    }
    for (const char c : total_text) {
        if (!std::isdigit(static_cast<unsigned char>(c))) return false;
    }
    part = std::stoi(part_text);
    total = std::stoi(total_text);
    if (part < 1 || total < 2 || part > total) return false;
    prefix = stem.substr(0, marker_pos - 6);
    return true;
}

std::string normalize_split_model_path(const std::string& path) {
    const std::filesystem::path source(path);
    std::string filename = source.filename().string();
    std::string prefix;
    int part = 0;
    int total = 0;
    if (!parse_split_gguf_name(filename, prefix, part, total) || part <= 1) {
        return path;
    }
    std::filesystem::path directory = source.parent_path();
    if (directory.empty()) directory = ".";
    std::error_code error;
    std::filesystem::directory_iterator iterator(directory, error);
    if (error) return path;
    std::vector<std::string> parts;
    for (const auto& entry : iterator) {
        if (!entry.is_regular_file(error) || error) {
            error.clear();
            continue;
        }
        std::string entry_prefix;
        int entry_part = 0;
        int entry_total = 0;
        const std::string name = entry.path().filename().string();
        if (!parse_split_gguf_name(name, entry_prefix, entry_part,
                                   entry_total) ||
            entry_prefix != prefix || entry_total != total) {
            continue;
        }
        parts.push_back(name);
    }
    if (parts.empty()) return path;
    std::sort(parts.begin(), parts.end());
    return (directory / parts.front()).string();
}

bool resolve_alias_source(const std::vector<CppWorkerModelSpec>& models,
                          const std::string& models_dir, std::string source,
                          std::string& resolved) {
    for (int depth = 0; depth < 8; ++depth) {
        if (const CppWorkerModelSpec* model = find_model(models, source)) {
            resolved = model->path;
            return true;
        }
        const std::filesystem::path candidate =
            std::filesystem::path(models_dir) / std::filesystem::path(source);
        std::error_code error;
        if (std::filesystem::is_regular_file(candidate, error) && !error) {
            resolved = candidate.string();
            return true;
        }
        if (!ends_with_ci(source, ".gguf")) {
            const std::filesystem::path with_extension =
                std::filesystem::path(models_dir) /
                std::filesystem::path(source + ".gguf");
            std::error_code extension_error;
            if (std::filesystem::is_regular_file(with_extension,
                                                 extension_error) &&
                !extension_error) {
                resolved = with_extension.string();
                return true;
            }
        }
        const std::filesystem::path sidecar =
            std::filesystem::path(models_dir) /
            std::filesystem::path(source + ".gguf.json");
        std::string next_name;
        std::string next_source;
        if (read_alias_sidecar(sidecar, next_name, next_source)) {
            source = std::move(next_source);
            continue;
        }
        return false;
    }
    return false;
}

std::string validate_config(const CppWorkerEngineConfig& config) {
    if (config.default_max_tokens == 0) {
        return "default_max_tokens must be greater than zero";
    }
    for (std::size_t i = 0; i < config.models.size(); ++i) {
        const auto& model = config.models[i];
        if (model.name.empty()) {
            return "model name must not be empty";
        }
        if (model.path.empty()) {
            return "model path must not be empty for '" + model.name + "'";
        }
        for (std::size_t j = 0; j < i; ++j) {
            if (config.models[j].name == model.name) {
                return "duplicate model name: " + model.name;
            }
        }
    }
    if (!config.default_model.empty() &&
        find_model(config.models, config.default_model) == nullptr) {
        return "default_model '" + config.default_model +
               "' is not present in models";
    }
    return {};
}

std::uint64_t model_size_bytes(const std::string& path) {
    std::error_code error;
    const std::filesystem::path source(path);
    const std::string filename = source.filename().string();
    std::string prefix;
    int part = 0;
    int total = 0;
    if (parse_split_gguf_name(filename, prefix, part, total)) {
        std::filesystem::path directory = source.parent_path();
        if (directory.empty()) directory = ".";
        std::filesystem::directory_iterator iterator(directory, error);
        if (!error) {
            std::uint64_t sum = 0;
            bool any = false;
            for (const auto& entry : iterator) {
                if (!entry.is_regular_file(error) || error) {
                    error.clear();
                    continue;
                }
                std::string entry_prefix;
                int entry_part = 0;
                int entry_total = 0;
                if (!parse_split_gguf_name(entry.path().filename().string(),
                                           entry_prefix, entry_part,
                                           entry_total) ||
                    entry_prefix != prefix || entry_total != total) {
                    continue;
                }
                const auto size = entry.file_size(error);
                if (!error) {
                    sum += size;
                    any = true;
                } else {
                    error.clear();
                }
            }
            if (any) return sum;
        }
    }
    const auto size = std::filesystem::file_size(source, error);
    return error ? 0 : size;
}

bool file_size_of(const std::string& path, std::uint64_t& size_bytes) {
    std::error_code error;
    const auto size = std::filesystem::file_size(path, error);
    if (error) {
        return false;
    }
    size_bytes = static_cast<std::uint64_t>(size);
    return true;
}

#if defined(OL_CPPWORKER_ENGINE_ENABLED)
EngineModelMetadata to_metadata(const LlamaEngineMetadata& metadata) {
    EngineModelMetadata result;
    result.n_vocab = metadata.n_vocab;
    result.n_ctx_train = metadata.n_ctx_train;
    result.n_embd = metadata.n_embd;
    result.n_layer = metadata.n_layer;
    result.n_ctx = metadata.n_ctx;
    result.n_batch = metadata.n_batch;
    result.n_ubatch = metadata.n_ubatch;
    result.n_seq_max = metadata.n_seq_max;
    result.architecture = metadata.architecture;
    result.model_description = metadata.model_description;
    return result;
}
#endif

}  // namespace

struct EngineService::Impl {
    CppWorkerEngineConfig config;
    std::vector<CppWorkerModelSpec> models;
    std::vector<EngineAliasInfo> aliases;
    std::map<std::string, std::string> name_history;
    std::string default_model;

    bool available = false;
    std::string unavailable_error;
    std::string version;

    struct ModelMetric {
        std::uint64_t requests = 0;
        std::uint64_t errors = 0;
        std::uint64_t cancelled = 0;
        std::uint64_t tokens = 0;
        std::uint64_t prompt_tokens_reused = 0;
        std::uint64_t total_duration_ms = 0;
        std::uint64_t last_used_at_unix = 0;
        std::vector<std::uint64_t> duration_samples_ms;
    };
    mutable std::mutex metrics_mutex;
    std::map<std::string, ModelMetric> model_metrics;
    std::uint64_t total_metrics_requests = 0;
    std::uint64_t total_metrics_errors = 0;
    std::uint64_t total_metrics_tokens = 0;
    std::uint64_t total_metrics_prompt_tokens_reused = 0;
    std::uint64_t total_metrics_cancelled = 0;
    std::uint64_t models_loaded_total = 0;
    std::uint64_t models_unloaded_total = 0;
    EngineGenerateResult last_generate;
    bool has_last_generate = false;

    void record_metric(const std::string& model, bool error, bool cancelled,
                       std::uint64_t tokens, std::uint64_t prompt_tokens_reused,
                       std::uint64_t duration_ms, std::uint64_t now_unix) {
        std::lock_guard<std::mutex> lock(metrics_mutex);
        ModelMetric& metric = model_metrics[model];
        ++metric.requests;
        ++total_metrics_requests;
        if (error) {
            ++metric.errors;
            ++total_metrics_errors;
        }
        if (cancelled) {
            ++metric.cancelled;
            ++total_metrics_cancelled;
        }
        metric.tokens += tokens;
        total_metrics_tokens += tokens;
        metric.prompt_tokens_reused += prompt_tokens_reused;
        total_metrics_prompt_tokens_reused += prompt_tokens_reused;
        metric.total_duration_ms += duration_ms;
        metric.last_used_at_unix = now_unix;
        metric.duration_samples_ms.push_back(duration_ms);
        if (metric.duration_samples_ms.size() > 256) {
            metric.duration_samples_ms.erase(metric.duration_samples_ms.begin());
        }
    }

    mutable std::mutex state_mutex;
    mutable std::mutex rpc_config_mutex;
    bool loaded = false;
    bool unloading = false;
    std::string unloading_name;
    bool loaded_has_chat_template = false;
    std::string loaded_name;
    std::uint64_t loaded_at_unix = 0;
    EngineLoadOptions loaded_options;
    EngineModelMetadata loaded_metadata;

#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    std::mutex operation_mutex;
    std::mutex load_cancel_mutex;
    std::shared_ptr<std::atomic<bool>> load_cancel;
    mutable std::mutex load_progress_mutex;
    EngineLoadProgress load_progress;
    std::shared_ptr<std::atomic<int>> load_progress_pct;
    // Separate from operation_mutex: tokenization only reads the immutable
    // vocabulary and must not wait for a long generation (Go R722/D2 parity).
    // load/unload/shutdown take this mutex while replacing/freeing the engine.
    std::mutex tokenize_mutex;
    std::unique_ptr<LlamaEngine> engine;
    std::vector<std::unique_ptr<LlamaEngine>> slot_engines;
    std::size_t slot_count = 1;
    std::vector<std::unique_ptr<std::mutex>> slot_mutexes;
#endif
};

EngineService::EngineService(CppWorkerEngineConfig config)
    : impl_(std::make_unique<Impl>()) {
    impl_->config = std::move(config);
    impl_->models = impl_->config.models;
    impl_->default_model = impl_->config.default_model;
    impl_->models.erase(
        std::remove_if(impl_->models.begin(), impl_->models.end(),
                       [&](const CppWorkerModelSpec& model) {
                           return has_model_deletion_marker(
                               impl_->config.models_dir, model.name);
                       }),
        impl_->models.end());
    refresh_aliases();

#if !defined(OL_CPPWORKER_ENGINE_ENABLED)
    impl_->unavailable_error =
        "engine unavailable: built without OL_CPPWORKER_ENABLE_LLAMA";
    return;
#else
    if (!impl_->config.enabled) {
        impl_->unavailable_error =
            "engine disabled: enable CppWorkerEngineConfig::enabled";
        return;
    }

    const std::string validation = validate_config(impl_->config);
    if (!validation.empty()) {
        impl_->unavailable_error = "engine configuration invalid: " + validation;
        return;
    }

    impl_->available = true;
    impl_->version = llama_engine_version();
#endif
}

std::size_t EngineService::refresh_models_from_dir() {
    if (impl_->config.models_dir.empty()) return 0;
    std::error_code error;
    std::filesystem::directory_iterator iterator(impl_->config.models_dir,
                                                 error);
    if (error) return 0;
    std::map<std::string, std::string> found;
    for (const auto& entry : iterator) {
        std::error_code entry_error;
        if (!entry.is_regular_file(entry_error) || entry_error) continue;
        const std::string filename = entry.path().filename().string();
        std::string base;
        int part = 0;
        int total = 0;
        std::string model_name;
        if (parse_split_gguf_filename(filename, base, part, total)) {
            if (part != 1) continue;
            model_name = base;
        } else {
            model_name = filename;
        }
        if (model_name.size() >= 5 &&
            model_name.substr(model_name.size() - 5) == ".gguf") {
            model_name.resize(model_name.size() - 5);
        }
        if (model_name.empty() ||
            has_model_deletion_marker(impl_->config.models_dir, model_name)) {
            continue;
        }
        found.emplace(model_name, entry.path().string());
    }
    std::size_t added = 0;
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        for (const auto& [name, path] : found) {
            bool present = false;
            for (const auto& model : impl_->models) {
                if (model.name == name || model.path == path) {
                    present = true;
                    break;
                }
            }
            if (present) continue;
            impl_->models.push_back(CppWorkerModelSpec{name, path});
            ++added;
        }
    }
    refresh_aliases();
    return added;
}

bool EngineService::add_model_file(const std::string& name,
                                   const std::string& path) {
    if (name.empty() || path.empty()) return false;
    std::lock_guard<std::mutex> lock(impl_->state_mutex);
    for (auto& model : impl_->models) {
        if (model.name == name) {
            model.path = path;
            return true;
        }
    }
    impl_->models.push_back(CppWorkerModelSpec{name, path});
    return true;
}

bool EngineService::forget_model_file(const std::string& name) {
    if (name.empty()) return false;
    std::lock_guard<std::mutex> lock(impl_->state_mutex);
    if (impl_->loaded && impl_->loaded_name == name) return false;
    const auto before = impl_->models.size();
    impl_->models.erase(
        std::remove_if(impl_->models.begin(), impl_->models.end(),
                       [&](const CppWorkerModelSpec& model) {
                           return model.name == name;
                       }),
        impl_->models.end());
    return impl_->models.size() != before;
}

std::size_t EngineService::refresh_aliases() {
    std::size_t added = 0;
    std::lock_guard<std::mutex> lock(impl_->state_mutex);
    if (!impl_->config.models_dir.empty()) {
        {
            std::ifstream history_input(
                std::filesystem::path(impl_->config.models_dir) /
                ".name_history.json");
            if (history_input) {
                nlohmann::json history =
                    nlohmann::json::parse(history_input, nullptr, false);
                if (history.is_object()) {
                    for (auto iterator = history.begin();
                         iterator != history.end(); ++iterator) {
                        const std::string alias_name = iterator.key();
                        const nlohmann::json& value = iterator.value();
                        if (!value.is_string()) continue;
                        const std::string raw = value.get<std::string>();
                        impl_->name_history[alias_name] = raw;
                        if (find_model(impl_->models, alias_name) != nullptr) {
                            continue;
                        }
                        const std::string resolved =
                            model_history_path_for(impl_->config.models_dir,
                                                   raw);
                        if (resolved.empty()) continue;
                        impl_->models.push_back(
                            CppWorkerModelSpec{alias_name, resolved});
                        ++added;
                    }
                }
            }
        }
        std::error_code error;
        std::filesystem::directory_iterator iterator(
            impl_->config.models_dir, error);
        std::vector<std::string> sidecar_aliases;
        if (!error) {
            for (const auto& entry : iterator) {
                const std::string filename =
                    entry.path().filename().string();
                if (!ends_with_ci(filename, ".gguf.json")) continue;
                std::string alias_name;
                std::string source;
                if (!read_alias_sidecar(entry.path(), alias_name, source)) {
                    continue;
                }
                if (alias_name.empty()) {
                    alias_name = filename.substr(0, filename.size() - 10);
                }
                sidecar_aliases.push_back(alias_name);
                if (find_model(impl_->models, alias_name) != nullptr) {
                    continue;
                }
                std::string resolved;
                if (!resolve_alias_source(impl_->models,
                                          impl_->config.models_dir, source,
                                          resolved)) {
                    continue;
                }
                impl_->aliases.push_back(
                    EngineAliasInfo{alias_name, source, resolved});
                impl_->models.push_back(CppWorkerModelSpec{alias_name, resolved});
                ++added;
            }
        }
        // Drop alias catalog entries whose sidecars disappeared. Keep the
        // currently loaded alias even if its file vanished, so unload/show
        // remain consistent until the operation completes.
        std::vector<std::string> stale;
        for (const auto& alias : impl_->aliases) {
            if (alias.name == impl_->loaded_name) continue;
            if (std::find(sidecar_aliases.begin(), sidecar_aliases.end(),
                          alias.name) == sidecar_aliases.end()) {
                stale.push_back(alias.name);
            }
        }
        for (const auto& name : stale) {
            impl_->aliases.erase(
                std::remove_if(impl_->aliases.begin(), impl_->aliases.end(),
                               [&](const EngineAliasInfo& alias) {
                                   return alias.name == name;
                               }),
                impl_->aliases.end());
            impl_->models.erase(
                std::remove_if(impl_->models.begin(), impl_->models.end(),
                               [&](const CppWorkerModelSpec& model) {
                                   return model.name == name;
                               }),
                impl_->models.end());
        }
    }
    return added;
}


bool EngineService::remove_model(const std::string& name) {
    std::lock_guard<std::mutex> lock(impl_->state_mutex);
    const CppWorkerModelSpec* found = find_model(impl_->models, name);
    if (found == nullptr) return false;
    const std::string removed_path = found->path;
    std::vector<std::string> removed_aliases;
    for (const auto& alias : impl_->aliases) {
        if (alias.name == name || alias.source == name ||
            alias.source_path == removed_path) {
            removed_aliases.push_back(alias.name);
        }
    }
    impl_->aliases.erase(
        std::remove_if(impl_->aliases.begin(), impl_->aliases.end(),
                       [&](const EngineAliasInfo& alias) {
                           return alias.name == name ||
                                  alias.source == name ||
                                  alias.source_path == removed_path;
                       }),
        impl_->aliases.end());
    impl_->models.erase(
        std::remove_if(impl_->models.begin(), impl_->models.end(),
                       [&](const CppWorkerModelSpec& model) {
                           return model.name == name ||
                                  std::find(removed_aliases.begin(),
                                            removed_aliases.end(),
                                            model.name) !=
                                      removed_aliases.end();
                       }),
        impl_->models.end());
    if (impl_->default_model == name) impl_->default_model.clear();
    return true;
}

bool EngineService::remove_alias(const std::string& name) {
    std::lock_guard<std::mutex> lock(impl_->state_mutex);
    bool found = false;
    for (auto it = impl_->aliases.begin(); it != impl_->aliases.end(); ++it) {
        if (it->name == name) {
            impl_->aliases.erase(it);
            found = true;
            break;
        }
    }
    if (!found) return false;
    for (auto it = impl_->models.begin(); it != impl_->models.end(); ++it) {
        if (it->name == name) {
            impl_->models.erase(it);
            break;
        }
    }
    return true;
}

EngineService::~EngineService() {
    shutdown();
}

EngineServiceHealth EngineService::health() const {
    EngineServiceHealth result;
    result.available = impl_->available;
    if (!impl_->available) {
        result.state = "unavailable";
        result.error = impl_->unavailable_error;
        return result;
    }

    result.version = impl_->version;
    std::lock_guard<std::mutex> lock(impl_->state_mutex);
    result.loaded = impl_->loaded;
    result.state = impl_->unloading
                       ? "unloading"
                       : (impl_->loaded ? "loaded" : "unloaded");
    if (impl_->loaded) {
        result.loaded_model =
            impl_->unloading ? impl_->unloading_name : impl_->loaded_name;
    }
    return result;
}

bool EngineService::is_unloading() const {
    std::lock_guard<std::mutex> lock(impl_->state_mutex);
    return impl_->unloading;
}

EngineModelListResult EngineService::list_models() const {
    EngineModelListResult result;
    if (!impl_->available) {
        result.status = EngineServiceStatus::unavailable;
        result.error = impl_->unavailable_error;
        return result;
    }

    std::string loaded_name;
    std::uint64_t loaded_at_unix = 0;
    bool unloading = false;
    std::string unloading_name;
    std::vector<CppWorkerModelSpec> models;
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        models = impl_->models;
        unloading = impl_->unloading;
        unloading_name = impl_->unloading_name;
        if (impl_->loaded) {
            loaded_name = impl_->loaded_name;
            loaded_at_unix = impl_->loaded_at_unix;
        }
    }

    result.models.reserve(models.size());
    for (const auto& model : models) {
        EngineModelInfo info;
        info.name = model.name;
        info.path = model.path;
        info.loaded = model.name == loaded_name;
        info.unloading = unloading && model.name == unloading_name;
        info.is_default = model.name == impl_->default_model;
        if (info.loaded) info.loaded_at_unix = loaded_at_unix;
        std::uint64_t size_bytes = 0;
        if (file_size_of(model.path, size_bytes)) {
            size_bytes = model_size_bytes(model.path);
            info.has_size = true;
            info.size_bytes = size_bytes;
        }
        result.models.push_back(std::move(info));
    }
    result.status = EngineServiceStatus::ok;
    return result;
}

EngineLoadOptions EngineService::loaded_load_options() const {
    EngineLoadOptions result;
    if (!impl_->available) return result;
    std::lock_guard<std::mutex> lock(impl_->state_mutex);
    if (impl_->loaded) result = impl_->loaded_options;
    return result;
}

void EngineService::set_rpc_config(bool enabled,
                                   std::vector<std::string> servers) {
    std::lock_guard<std::mutex> lock(impl_->rpc_config_mutex);
    impl_->config.rpc_enabled = enabled;
    impl_->config.rpc_servers = std::move(servers);
}

bool EngineService::rpc_server_admitted(const std::string& endpoint,
                                        std::string& reason) const {
    return rpc_version_gate_admit(endpoint, impl_->config.rpc_llama_build,
                                  impl_->config.rpc_proto, reason);
}

std::size_t EngineService::slot_count() const {
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    return impl_->slot_count;
#else
    return 1;
#endif
}

EngineMtpStats EngineService::mtp_stats() const {
    EngineMtpStats result;
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    std::lock_guard<std::mutex> lock(impl_->tokenize_mutex);
    const auto add = [&result](const LlamaMtpStats& stats) {
        result.active = result.active || stats.active;
        result.requests += stats.requests;
        result.drafted += stats.drafted;
        result.accepted += stats.accepted;
        result.generated += stats.generated;
    };
    if (impl_->engine) add(impl_->engine->mtp_stats());
    for (const auto& slot_engine : impl_->slot_engines) {
        if (slot_engine) add(slot_engine->mtp_stats());
    }
#endif
    return result;
}

std::vector<EngineAliasInfo> EngineService::aliases() const {
    std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
    return impl_->aliases;
}

EngineShowResult EngineService::show(const std::string& requested_name) const {
    EngineShowResult result;
    if (!impl_->available) {
        result.status = EngineServiceStatus::unavailable;
        result.error = impl_->unavailable_error;
        return result;
    }

    const std::string name =
        requested_name.empty() ? impl_->default_model : requested_name;
    if (name.empty()) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "model name is required";
        return result;
    }

    std::optional<CppWorkerModelSpec> model;
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        if (const CppWorkerModelSpec* found =
                find_model(impl_->models, name)) {
            model = *found;
        }
    }
    if (!model) {
        result.status = EngineServiceStatus::not_found;
        result.error = "model not found: " + name;
        return result;
    }

    result.name = name;
    result.is_default = name == impl_->default_model;
    std::uint64_t size_bytes = 0;
    if (file_size_of(model->path, size_bytes)) {
        result.has_size = true;
        result.size_bytes = model_size_bytes(model->path);
    }

    std::lock_guard<std::mutex> lock(impl_->state_mutex);
    if (impl_->loaded && impl_->loaded_name == name) {
        result.loaded = true;
        result.unloading = impl_->unloading && impl_->unloading_name == name;
        result.has_metadata = true;
        result.metadata = impl_->loaded_metadata;
    }
    result.status = EngineServiceStatus::ok;
    return result;
}

EngineOperationResult EngineService::load(
    const std::string& requested_name, const std::string& requested_path,
    const EngineLoadOptions& options) {
    EngineOperationResult result;
    if (!impl_->available) {
        result.status = EngineServiceStatus::unavailable;
        result.error = impl_->unavailable_error;
        return result;
    }

    if (options.n_ctx.has_value() && *options.n_ctx == 0) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "n_ctx must be greater than zero";
        return result;
    }
    if (options.n_batch.has_value() && *options.n_batch == 0) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "n_batch must be greater than zero";
        return result;
    }
    if (options.n_ubatch.has_value() && *options.n_ubatch == 0) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "n_ubatch must be greater than zero";
        return result;
    }
    if (options.n_seq_max.has_value() && *options.n_seq_max == 0) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "n_seq_max must be greater than zero";
        return result;
    }
    if (options.n_threads.has_value() && *options.n_threads < 0) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "n_threads must not be negative";
        return result;
    }
    if (options.n_threads_batch.has_value() && *options.n_threads_batch < 0) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "n_threads_batch must not be negative";
        return result;
    }
    if (options.flash_attn_type.has_value() &&
        (*options.flash_attn_type < -1 || *options.flash_attn_type > 1)) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "flashAttn must be -1 (auto), 0 (disabled), or 1 (enabled)";
        return result;
    }

    std::optional<CppWorkerModelSpec> model;
    std::string name = requested_name;
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        if (!name.empty()) {
            if (const CppWorkerModelSpec* found =
                    find_model(impl_->models, name)) {
                model = *found;
            }
            if (!model) {
                result.status = EngineServiceStatus::not_found;
                result.error = "model not found: " + name;
                return result;
            }
            if (!requested_path.empty() && requested_path != model->path) {
                result.status = EngineServiceStatus::invalid_argument;
                result.error = "path does not match configured model '" + name + "'";
                return result;
            }
        } else if (!requested_path.empty()) {
            int matches = 0;
            for (const auto& candidate : impl_->models) {
                if (candidate.path == requested_path) {
                    model = candidate;
                    ++matches;
                }
            }
            if (matches == 0) {
                result.status = EngineServiceStatus::not_found;
                result.error = "model path not found in catalog: " + requested_path;
                return result;
            }
            if (matches > 1) {
                result.status = EngineServiceStatus::invalid_argument;
                result.error = "model path matches multiple configured entries";
                return result;
            }
            name = model->name;
        } else {
            name = impl_->default_model;
            if (name.empty()) {
                result.status = EngineServiceStatus::invalid_argument;
                result.error = "model name is required (or configure default_model)";
                return result;
            }
            if (const CppWorkerModelSpec* found =
                    find_model(impl_->models, name)) {
                model = *found;
            }
            if (!model) {
                result.status = EngineServiceStatus::not_found;
                result.error = "model not found: " + name;
                return result;
            }
        }
    }

    result.name = name;

#if !defined(OL_CPPWORKER_ENGINE_ENABLED)
    result.status = EngineServiceStatus::unavailable;
    result.error =
        "engine unavailable: built without OL_CPPWORKER_ENABLE_LLAMA";
    return result;
#else
    std::lock_guard<std::mutex> operation_lock(impl_->operation_mutex);
    {
        std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
        if (impl_->loaded) {
            if (impl_->loaded_name == name) {
                result.status = EngineServiceStatus::ok;
                result.already_loaded = true;
                return result;
            }
            result.status = EngineServiceStatus::conflict;
            result.error = "model '" + impl_->loaded_name +
                           "' is already loaded; unload it first";
            return result;
        }
    }

    const auto load_progress_pct = std::make_shared<std::atomic<int>>(0);
    {
        std::lock_guard<std::mutex> lock(impl_->load_progress_mutex);
        impl_->load_progress = EngineLoadProgress{};
        impl_->load_progress.found = true;
        impl_->load_progress.name = name;
        impl_->load_progress.state = "loading";
        impl_->load_progress.progress_pct = 0;
        impl_->load_progress.loading_size_bytes = model_size_bytes(model->path);
        impl_->load_progress.started_at_unix = static_cast<std::uint64_t>(
            std::chrono::duration_cast<std::chrono::seconds>(
                std::chrono::system_clock::now().time_since_epoch())
                .count());
        impl_->load_progress_pct = load_progress_pct;
    }
    ScopeGuard load_progress_guard{[&]() {
        std::lock_guard<std::mutex> lock(impl_->load_progress_mutex);
        impl_->load_progress_pct.reset();
    }};
    const auto load_cancel = std::make_shared<std::atomic<bool>>(false);
    {
        std::lock_guard<std::mutex> lock(impl_->load_cancel_mutex);
        impl_->load_cancel = load_cancel;
    }
    ScopeGuard load_cancel_guard{[&]() {
        std::lock_guard<std::mutex> lock(impl_->load_cancel_mutex);
        if (impl_->load_cancel == load_cancel) {
            impl_->load_cancel.reset();
        }
    }};

    LlamaEngineConfig engine_config;
    engine_config.mtp_auto = true;
    engine_config.load_cancel = load_cancel;
    engine_config.load_progress_pct = load_progress_pct;
    engine_config.model_path = normalize_split_model_path(model->path);
    engine_config.n_gpu_layers =
        options.n_gpu_layers.value_or(impl_->config.n_gpu_layers);
    engine_config.check_tensors = impl_->config.check_tensors;
    engine_config.load_timeout_ms = impl_->config.load_timeout_ms;
    if (options.tensor_split) {
        engine_config.tensor_split = *options.tensor_split;
    }
    if (options.split_mode) {
        engine_config.split_mode = *options.split_mode;
    }
    engine_config.n_ctx = options.n_ctx.value_or(impl_->config.n_ctx);
    engine_config.n_batch =
        options.n_batch.value_or(impl_->config.n_batch);
    engine_config.n_ubatch =
        options.n_ubatch.value_or(impl_->config.n_ubatch);
    if (engine_config.n_ubatch > engine_config.n_batch) {
        engine_config.n_ubatch = engine_config.n_batch;
    }
    engine_config.n_seq_max =
        options.n_seq_max.value_or(impl_->config.n_seq_max);
    bool rpc_enabled = false;
    std::vector<std::string> rpc_servers;
    {
        std::lock_guard<std::mutex> lock(impl_->rpc_config_mutex);
        rpc_enabled = impl_->config.rpc_enabled;
        rpc_servers = impl_->config.rpc_servers;
    }
    if (rpc_enabled && !rpc_servers.empty()) {
        std::vector<std::string> admitted;
        for (const auto& endpoint : rpc_servers) {
            std::string reason;
            if (rpc_version_gate_admit(endpoint, impl_->config.rpc_llama_build,
                                       impl_->config.rpc_proto, reason)) {
                admitted.push_back(endpoint);
            } else {
                std::fprintf(stderr,
                             "[native-rpc] excluded %s by version/proto gate: "
                             "%s\n",
                             endpoint.c_str(), reason.c_str());
            }
        }
        if (admitted.empty()) {
            result.status = EngineServiceStatus::failed;
            result.error = "no RPC server admitted by version/proto gate";
            return result;
        }
        engine_config.rpc_servers = std::move(admitted);
    }
    engine_config.n_threads =
        options.n_threads.value_or(impl_->config.n_threads);
    engine_config.n_threads_batch =
        options.n_threads_batch.value_or(impl_->config.n_threads_batch);
    engine_config.use_mmap = options.use_mmap;
    engine_config.numa = options.numa;
    engine_config.flash_attn_type = options.flash_attn_type;
    if (options.kv_cache_type) engine_config.kv_cache_type = *options.kv_cache_type;
    if (options.operator_load) {
        const EngineOperatorLoadOptions& operator_load = *options.operator_load;
        if (operator_load.n_cpu_moe) {
            engine_config.n_cpu_moe = *operator_load.n_cpu_moe;
        }
        if (operator_load.moe_cache_mib) {
            if (*operator_load.moe_cache_mib >
                std::numeric_limits<std::uint64_t>::max() / (1024u * 1024u)) {
                result.status = EngineServiceStatus::invalid_argument;
                result.error = "operatorLoad.moeCacheMib is too large";
                return result;
            }
            engine_config.moe_cache_size_bytes =
                *operator_load.moe_cache_mib * 1024u * 1024u;
        }
        if (operator_load.moe_cache_cpu_share) {
            engine_config.moe_cache_cpu_share = static_cast<float>(
                *operator_load.moe_cache_cpu_share);
        }
        if (operator_load.mtp.has_value()) {
            engine_config.mtp_enabled = *operator_load.mtp;
            engine_config.mtp_auto = false;
            if (*operator_load.mtp) {
                engine_config.mtp_max_draft =
                    operator_load.mtp_max_draft.value_or(3);
            }
        }
    }

    if (engine_config.mtp_enabled) {
        const char* mtp_env = std::getenv("CPPWORKER_ENABLE_MTP");
        std::string mtp_value = mtp_env == nullptr ? std::string{} : mtp_env;
        std::transform(mtp_value.begin(), mtp_value.end(), mtp_value.begin(),
                       [](unsigned char ch) {
                           return static_cast<char>(std::tolower(ch));
                       });
        if (mtp_value != "1" && mtp_value != "true") {
            result.status = EngineServiceStatus::invalid_argument;
            result.error =
                "operatorLoad.mtp is not supported by the native worker "
                "(CPPWORKER_ENABLE_MTP=false)";
            return result;
        }
    }
    if (engine_config.mtp_enabled && engine_config.n_seq_max > 1) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "operatorLoad.mtp currently requires parallel=1";
        return result;
    }

    auto fail_model_load = [&](const std::string& message) {
        result.status = EngineServiceStatus::failed;
        result.error = message.empty()
                           ? "failed to load model '" + name + "'"
                           : message;
        std::lock_guard<std::mutex> lock(impl_->load_progress_mutex);
        impl_->load_progress.state = "failed";
        impl_->load_progress.error = result.error;
        impl_->load_progress.progress_pct =
            load_progress_pct->load(std::memory_order_relaxed);
        impl_->load_progress.finished_at_unix = static_cast<std::uint64_t>(
            std::chrono::duration_cast<std::chrono::seconds>(
                std::chrono::system_clock::now().time_since_epoch())
                .count());
        return result;
    };

    std::vector<LlamaEngineConfig> slot_configs;
    if (options.slot_plan) {
        for (const auto& cls : options.slot_plan->classes) {
            for (std::uint32_t index = 0; index < cls.count; ++index) {
                LlamaEngineConfig slot_config = engine_config;
                slot_config.n_ctx = cls.ctx;
                slot_config.n_seq_max = 1;
                slot_configs.push_back(std::move(slot_config));
            }
        }
    }
    if (slot_configs.empty()) {
        slot_configs.push_back(engine_config);
    }
    std::stable_sort(slot_configs.begin(), slot_configs.end(),
                     [](const LlamaEngineConfig& left,
                        const LlamaEngineConfig& right) {
                         return left.n_ctx > right.n_ctx;
                     });

    auto engine =
        std::make_unique<LlamaEngine>(std::move(slot_configs.front()));
    std::string load_error;
    if (!engine->load(load_error)) {
        return fail_model_load(load_error);
    }
    std::vector<std::unique_ptr<LlamaEngine>> slot_engines;
    slot_engines.reserve(slot_configs.size() > 0 ? slot_configs.size() - 1 : 0);
    for (std::size_t slot_index = 1; slot_index < slot_configs.size();
         ++slot_index) {
        auto slot_engine =
            std::make_unique<LlamaEngine>(std::move(slot_configs[slot_index]));
        if (!slot_engine->load(load_error)) {
            return fail_model_load(load_error);
        }
        slot_engines.push_back(std::move(slot_engine));
    }

    EngineModelMetadata metadata = to_metadata(engine->metadata());
    {
        std::lock_guard<std::mutex> tokenize_lock(impl_->tokenize_mutex);
        std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
        impl_->engine = std::move(engine);
        impl_->slot_engines = std::move(slot_engines);
        impl_->slot_count = 1 + impl_->slot_engines.size();
        impl_->slot_mutexes.clear();
        for (std::size_t slot = 0; slot < impl_->slot_count; ++slot) {
            impl_->slot_mutexes.push_back(std::make_unique<std::mutex>());
        }
        impl_->loaded = true;
        impl_->loaded_name = name;
        if (!impl_->config.models_dir.empty()) {
            const std::string filename =
                std::filesystem::path(model->path).filename().string();
            if (!filename.empty()) {
                impl_->name_history[name] = "/app/models/" + filename;
                write_model_name_history(impl_->config.models_dir,
                                         impl_->name_history);
            }
        }
        impl_->loaded_has_chat_template =
            impl_->engine && impl_->engine->has_chat_template();
        impl_->loaded_at_unix = static_cast<std::uint64_t>(
            std::chrono::duration_cast<std::chrono::seconds>(
                std::chrono::system_clock::now().time_since_epoch())
                .count());
        impl_->loaded_options.n_gpu_layers = engine_config.n_gpu_layers;
        impl_->loaded_options.n_ctx = engine_config.n_ctx;
        impl_->loaded_options.n_batch = engine_config.n_batch;
        impl_->loaded_options.n_ubatch = engine_config.n_ubatch;
        impl_->loaded_options.n_seq_max = engine_config.n_seq_max;
        impl_->loaded_options.n_threads = engine_config.n_threads;
        impl_->loaded_options.n_threads_batch = engine_config.n_threads_batch;
        impl_->loaded_options.use_mmap = engine_config.use_mmap;
        impl_->loaded_options.numa = options.numa;
        impl_->loaded_options.enable_reasoning = options.enable_reasoning;
        impl_->loaded_options.flash_attn_type = engine_config.flash_attn_type;
        if (!engine_config.kv_cache_type.empty()) {
            impl_->loaded_options.kv_cache_type = engine_config.kv_cache_type;
        }
        impl_->loaded_options.operator_load = options.operator_load;
        impl_->loaded_options.slot_plan = options.slot_plan;
        impl_->loaded_options.tensor_split = options.tensor_split;
        impl_->loaded_options.split_mode = options.split_mode;
        impl_->loaded_metadata = std::move(metadata);
        std::lock_guard<std::mutex> metrics_lock(impl_->metrics_mutex);
        ++impl_->models_loaded_total;
    }
    {
        std::lock_guard<std::mutex> lock(impl_->load_progress_mutex);
        impl_->load_progress.state = "loaded";
        impl_->load_progress.progress_pct = 100;
        impl_->load_progress.error.clear();
        impl_->load_progress.finished_at_unix = static_cast<std::uint64_t>(
            std::chrono::duration_cast<std::chrono::seconds>(
                std::chrono::system_clock::now().time_since_epoch())
                .count());
    }
    result.status = EngineServiceStatus::ok;
    return result;
#endif
}

void EngineService::record_load_failure(const std::string& name,
                                          const std::string& error) {
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    std::lock_guard<std::mutex> lock(impl_->load_progress_mutex);
    const auto now = static_cast<std::uint64_t>(
        std::chrono::duration_cast<std::chrono::seconds>(
            std::chrono::system_clock::now().time_since_epoch())
            .count());
    impl_->load_progress = EngineLoadProgress{};
    impl_->load_progress.found = true;
    impl_->load_progress.name = name;
    impl_->load_progress.state = "failed";
    impl_->load_progress.error = error;
    impl_->load_progress.started_at_unix = now;
    impl_->load_progress.finished_at_unix = now;
#else
    (void)name;
    (void)error;
#endif
}

EngineGenerateResult EngineService::last_generate_result() const {
    std::lock_guard<std::mutex> lock(impl_->state_mutex);
    if (!impl_->has_last_generate) return {};
    return impl_->last_generate;
}

EngineLoadProgress EngineService::load_progress() const {
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    std::lock_guard<std::mutex> lock(impl_->load_progress_mutex);
    return impl_->load_progress;
#else
    return {};
#endif
}

bool EngineService::cancel_load() {
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    std::lock_guard<std::mutex> lock(impl_->load_cancel_mutex);
    if (!impl_->load_cancel) return false;
    impl_->load_cancel->store(true, std::memory_order_relaxed);
    return true;
#else
    return false;
#endif
}

EngineOperationResult EngineService::unload(const std::string& requested_name) {
    EngineOperationResult result;
    if (!impl_->available) {
        result.status = EngineServiceStatus::unavailable;
        result.error = impl_->unavailable_error;
        return result;
    }

    const std::string name =
        requested_name.empty() ? impl_->default_model : requested_name;
    if (name.empty()) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "model name is required (or configure default_model)";
        return result;
    }
    bool model_exists = false;
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        model_exists = find_model(impl_->models, name) != nullptr;
    }
    if (!model_exists) {
        result.status = EngineServiceStatus::not_found;
        result.error = "model not found: " + name;
        return result;
    }

    result.name = name;
#if !defined(OL_CPPWORKER_ENGINE_ENABLED)
    result.status = EngineServiceStatus::unavailable;
    result.error =
        "engine unavailable: built without OL_CPPWORKER_ENABLE_LLAMA";
    return result;
#else
    std::lock_guard<std::mutex> operation_lock(impl_->operation_mutex);
    {
        std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
        if (!impl_->loaded) {
            result.status = EngineServiceStatus::not_found;
            result.error = "model is not loaded: " + name;
            return result;
        }
        if (impl_->loaded_name != name) {
            result.status = EngineServiceStatus::not_found;
            result.error = "model is not loaded: " + name + " (loaded: '" +
                           impl_->loaded_name + "')";
            return result;
        }
    }

    {
        std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
        impl_->unloading = true;
        impl_->unloading_name = name;
    }
    ScopeGuard unloading_guard{[&]() {
        std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
        impl_->unloading = false;
        impl_->unloading_name.clear();
    }};
    {
        std::lock_guard<std::mutex> tokenize_lock(impl_->tokenize_mutex);
        impl_->engine.reset();
        impl_->slot_engines.clear();
        impl_->slot_count = 1;
        impl_->slot_mutexes.clear();
        std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
        impl_->loaded = false;
        impl_->loaded_has_chat_template = false;
        impl_->loaded_name.clear();
        impl_->loaded_at_unix = 0;
        impl_->loaded_options = {};
        impl_->loaded_metadata = {};
    }
    {
        std::lock_guard<std::mutex> lock(impl_->load_progress_mutex);
        if (impl_->load_progress.name == name) {
            impl_->load_progress = EngineLoadProgress{};
        }
    }
    result.status = EngineServiceStatus::ok;
    return result;
#endif
}

EngineGenerateResult EngineService::validate_generate(
    const EngineGenerateRequest& request) const {
    EngineGenerateResult result;
    if (!impl_->available) {
        result.status = EngineServiceStatus::unavailable;
        result.error = impl_->unavailable_error;
        return result;
    }
    const bool is_embedding =
        request.response_kind == EngineResponseKind::embedding_ollama ||
        request.response_kind == EngineResponseKind::embedding_legacy ||
        request.response_kind == EngineResponseKind::embedding_openai;
    const bool has_chat = !request.chat_messages.empty();
    if (is_embedding) {
        if (request.embedding_inputs.empty()) {
            result.status = EngineServiceStatus::invalid_argument;
            result.error = "embedding input must not be empty";
            return result;
        }
    } else {
        if (request.prompt.empty() && !has_chat) {
            result.status = EngineServiceStatus::invalid_argument;
            result.error = "prompt must not be empty";
            return result;
        }
        if (!request.prompt.empty() && has_chat) {
            result.status = EngineServiceStatus::invalid_argument;
            result.error = "prompt and chat_messages are mutually exclusive";
            return result;
        }
    }

    const std::string name =
        request.model.empty() ? impl_->default_model : request.model;
    if (name.empty()) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "model name is required (or configure default_model)";
        return result;
    }
    bool model_exists = false;
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        model_exists = find_model(impl_->models, name) != nullptr;
    }
    if (!model_exists) {
        result.status = EngineServiceStatus::not_found;
        result.error = "model not found: " + name;
        return result;
    }

    bool reasoning_model = false;
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        const std::string model_name =
            request.model.empty() ? impl_->config.default_model : request.model;
        reasoning_model = engine_reasoning_capable(
            impl_->loaded_metadata.architecture, model_name);
    }
    std::uint32_t max_tokens;
    if (request.max_tokens) {
        max_tokens = *request.max_tokens;
    } else if (reasoning_model) {
        max_tokens = native_reasoning_default_npredict();
    } else {
        max_tokens = impl_->config.default_max_tokens;
    }
    if (reasoning_model && request.include_reasoning) {
        const std::uint32_t minimum = native_reasoning_min_npredict();
        if (minimum > 0 && max_tokens < minimum) max_tokens = minimum;
    }
    const std::uint32_t max_predict_cap = native_max_n_predict_cap();
    if (max_tokens > max_predict_cap) max_tokens = max_predict_cap;
    if (max_tokens == 0) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "max_tokens must be greater than zero";
        return result;
    }
    result.model = name;

    std::string loaded_name;
    bool loaded_has_chat_template = false;
    {
        std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
        if (impl_->loaded) {
            loaded_name = impl_->loaded_name;
            loaded_has_chat_template = impl_->loaded_has_chat_template;
        }
    }
    if (loaded_name.empty()) {
        result.status = EngineServiceStatus::conflict;
        result.error = "no model is loaded; load one with POST /api/models/load";
        return result;
    }
    if (loaded_name != name) {
        result.status = EngineServiceStatus::conflict;
        result.error = "model '" + name + "' is not loaded (loaded: '" +
                       loaded_name + "')";
        return result;
    }

    if (!request.tools.empty() && !loaded_has_chat_template) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "tool calling requires an embedded model chat template";
        return result;
    }
    result.status = EngineServiceStatus::ok;
    return result;
}

EngineGenerateResult EngineService::generate(
    const EngineGenerateRequest& request) {
    return generate(request, EngineTokenCallback{});
}

EngineGenerateResult EngineService::generate(
    const EngineGenerateRequest& request,
    const EngineTokenCallback& on_token) {
    EngineGenerateResult result = generate_impl(request, on_token);
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        impl_->last_generate = result;
        impl_->has_last_generate = true;
    }
    return result;
}

EngineGenerateResult EngineService::generate_impl(
    const EngineGenerateRequest& request,
    const EngineTokenCallback& on_token) {
    EngineGenerateResult result;
    if (!impl_->available) {
        result.status = EngineServiceStatus::unavailable;
        result.error = impl_->unavailable_error;
        return result;
    }
    const bool has_chat = !request.chat_messages.empty();
    if (request.prompt.empty() && !has_chat) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "prompt must not be empty";
        return result;
    }
    if (!request.prompt.empty() && has_chat) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "prompt and chat_messages are mutually exclusive";
        return result;
    }

    const std::string name =
        request.model.empty() ? impl_->default_model : request.model;
    if (name.empty()) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "model name is required (or configure default_model)";
        return result;
    }
    bool model_exists = false;
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        model_exists = find_model(impl_->models, name) != nullptr;
    }
    if (!model_exists) {
        result.status = EngineServiceStatus::not_found;
        result.error = "model not found: " + name;
        return result;
    }

    bool reasoning_model = false;
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        const std::string model_name =
            request.model.empty() ? impl_->config.default_model : request.model;
        reasoning_model = engine_reasoning_capable(
            impl_->loaded_metadata.architecture, model_name);
    }
    std::uint32_t max_tokens;
    if (request.max_tokens) {
        max_tokens = *request.max_tokens;
    } else if (reasoning_model) {
        max_tokens = native_reasoning_default_npredict();
    } else {
        max_tokens = impl_->config.default_max_tokens;
    }
    if (reasoning_model && request.include_reasoning) {
        const std::uint32_t minimum = native_reasoning_min_npredict();
        if (minimum > 0 && max_tokens < minimum) max_tokens = minimum;
    }
    const std::uint32_t max_predict_cap = native_max_n_predict_cap();
    if (max_tokens > max_predict_cap) max_tokens = max_predict_cap;
    if (max_tokens == 0) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "max_tokens must be greater than zero";
        return result;
    }

    result.model = name;
    const auto metrics_started = std::chrono::steady_clock::now();
    ScopeGuard metrics_guard{[&]() {
        const auto duration_ms =
            std::chrono::duration_cast<std::chrono::milliseconds>(
                std::chrono::steady_clock::now() - metrics_started)
                .count();
        const auto now_unix = static_cast<std::uint64_t>(
            std::chrono::duration_cast<std::chrono::seconds>(
                std::chrono::system_clock::now().time_since_epoch())
                .count());
        impl_->record_metric(
            name, result.status != EngineServiceStatus::ok,
            result.done_reason == "cancelled", result.generated_token_count,
            result.prompt_tokens_reused,
            duration_ms > 0 ? static_cast<std::uint64_t>(duration_ms) : 0,
            now_unix);
    }};
#if !defined(OL_CPPWORKER_ENGINE_ENABLED)
    result.status = EngineServiceStatus::unavailable;
    result.error =
        "engine unavailable: built without OL_CPPWORKER_ENABLE_LLAMA";
    return result;
#else
    std::string loaded_name;
    {
        std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
        if (impl_->loaded) {
            loaded_name = impl_->loaded_name;
        }
    }
    if (loaded_name.empty()) {
        result.status = EngineServiceStatus::conflict;
        result.error = "no model is loaded; load one with POST /api/models/load";
        return result;
    }
    if (loaded_name != name) {
        result.status = EngineServiceStatus::conflict;
        result.error = "model '" + name + "' is not loaded (loaded: '" +
                       loaded_name + "')";
        return result;
    }
    std::size_t slot = request.slot_id;
    if (slot >= impl_->slot_count || slot >= impl_->slot_mutexes.size()) {
        slot = 0;
    }
    std::unique_lock<std::mutex> slot_lock(*impl_->slot_mutexes[slot]);
    LlamaEngine* engine =
        slot == 0 ? impl_->engine.get() : impl_->slot_engines[slot - 1].get();
    if (engine == nullptr) {
        result.status = EngineServiceStatus::failed;
        result.error = "engine state is inconsistent (no engine instance)";
        return result;
    }

    std::string prompt = request.prompt;
    std::string response_grammar;
    std::vector<std::string> stop_strings;
    std::vector<LlamaChatMessage> chat_messages;
    std::vector<LlamaChatTool> chat_tools;
    for (const auto& tool : request.tools) {
        chat_tools.push_back(
            LlamaChatTool{tool.name, tool.description, tool.parameters});
    }
    if (!request.chat_messages.empty()) {
        chat_messages.reserve(request.chat_messages.size());
        for (const auto& message : request.chat_messages) {
            LlamaChatMessage converted;
            converted.role = message.role;
            converted.content = message.content;
            converted.tool_name = message.tool_name;
            converted.tool_call_id = message.tool_call_id;
            for (const auto& call : message.tool_calls) {
                converted.tool_calls.push_back(
                    LlamaChatToolCall{call.id, call.name, call.arguments});
            }
            chat_messages.push_back(std::move(converted));
        }
        LlamaChatPromptResult formatted = engine->format_chat(
            chat_messages, true, request.include_reasoning, chat_tools,
            request.tool_choice_mode, request.tool_choice_name,
            request.parallel_tool_calls, request.response_schema,
            request.chat_template);
        if (!formatted.ok) {
            result.status = EngineServiceStatus::invalid_argument;
            result.error = formatted.error.empty()
                               ? "failed to format chat prompt"
                               : formatted.error;
            return result;
        }
        prompt = std::move(formatted.prompt);
        stop_strings = std::move(formatted.stop_strings);
        response_grammar = request.grammar.empty()
                               ? std::move(formatted.grammar)
                               : request.grammar;
        // Protocol turn-end markers are stops even when the model's EOS list
        // does not include the template's chatml marker (seen with Qwen3).
        for (const char* marker :
             {"<|im_end|>", "<|endoftext|>", "<|end|>", "<|eot_id|>",
              "</s>"}) {
            if (std::find(stop_strings.begin(), stop_strings.end(), marker) ==
                stop_strings.end()) {
                stop_strings.emplace_back(marker);
            }
        }
    }

    if (request.chat_messages.empty()) {
        if (!request.generate_raw) {
            bool used_template = false;
            if (!request.prompt.empty() &&
                (engine->has_chat_template() ||
                 !request.chat_template.empty())) {
                std::vector<LlamaChatMessage> generate_messages;
                if (!request.generate_system.empty()) {
                    generate_messages.push_back(
                        LlamaChatMessage{"system", request.generate_system, {},
                                         {}, {}});
                }
                generate_messages.push_back(
                    LlamaChatMessage{"user", prompt, {}, {}, {}});
                LlamaChatPromptResult formatted = engine->format_chat(
                    generate_messages, true, request.include_reasoning, {}, 0,
                    "", false, request.response_schema,
                    request.chat_template);
                if (formatted.ok && formatted.used_template) {
                    prompt = std::move(formatted.prompt);
                    stop_strings = std::move(formatted.stop_strings);
                    if (request.grammar.empty()) {
                        response_grammar = std::move(formatted.grammar);
                    }
                    used_template = true;
                    for (const char* marker :
                         {"<|im_end|>", "<|endoftext|>", "<|end|>",
                          "<|eot_id|>", "</s>"}) {
                        if (std::find(stop_strings.begin(),
                                      stop_strings.end(),
                                      marker) == stop_strings.end()) {
                            stop_strings.emplace_back(marker);
                        }
                    }
                }
            }
            if (!used_template && !request.generate_system.empty()) {
                prompt = request.generate_system + "\n" + prompt;
            }
        }
        if (!request.grammar.empty()) {
            response_grammar = request.grammar;
        } else if (!request.response_schema.empty()) {
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
            if (!llama_json_schema_grammar(request.response_schema,
                                           response_grammar)) {
                result.status = EngineServiceStatus::invalid_argument;
                result.error = "failed to build response_format grammar";
                return result;
            }
#else
            result.status = EngineServiceStatus::unavailable;
            result.error =
                "engine unavailable: built without OL_CPPWORKER_ENABLE_LLAMA";
            return result;
#endif
        }
    }

    for (const auto& stop : request.stop_strings) {
        if (!stop.empty() &&
            std::find(stop_strings.begin(), stop_strings.end(), stop) ==
                stop_strings.end()) {
            stop_strings.push_back(stop);
        }
    }

    const bool prompt_opens = prompt_opens_reasoning(prompt);
    result.prompt_opens_reasoning = prompt_opens;
    if (request.prompt_opens_reasoning) {
        request.prompt_opens_reasoning->store(prompt_opens,
                                              std::memory_order_relaxed);
    }

    LlamaGenerationOptions options;
    options.max_tokens = max_tokens;
    // Go bridge_infer tokenizes generation prompts with add_special=true and
    // parse_special=true so chat-template markers become real special tokens.
    // A supplied Ollama context already starts with its BOS; avoid a second one.
    options.add_special = request.context_tokens.empty();
    options.parse_special = true;
    options.prompt_prefix_tokens = request.context_tokens;
    options.logprobs_top = request.logprobs_top;
    if (request.logprob_callback) {
        options.logprob_callback = [callback = request.logprob_callback](
                                       const LlamaTokenLogprob& entry) {
            callback(EngineTokenLogprob{entry.token, entry.text, entry.logprob,
                                        entry.top_logprobs});
        };
    }
    options.stop_strings = std::move(stop_strings);
    options.temperature = request.temperature;
    options.top_k = request.top_k;
    options.top_p = request.top_p;
    options.seed = request.seed;
    options.grammar = std::move(response_grammar);
    options.logit_bias = request.logit_bias;
    options.repeat_penalty = request.repeat_penalty;
    options.frequency_penalty = request.frequency_penalty;
    options.presence_penalty = request.presence_penalty;
    options.repeat_last_n = request.repeat_last_n;
    options.min_p = request.min_p;
    options.typical_p = request.typical_p;
    options.mirostat = request.mirostat;
    options.mirostat_tau = request.mirostat_tau;
    options.mirostat_eta = request.mirostat_eta;
    options.min_keep = request.min_keep;
    options.top_n_sigma = request.top_n_sigma;
    options.xtc_probability = request.xtc_probability;
    options.xtc_threshold = request.xtc_threshold;
    options.dry_multiplier = request.dry_multiplier;
    options.dry_base = request.dry_base;
    options.dry_allowed_length = request.dry_allowed_length;
    options.dry_penalty_last_n = request.dry_penalty_last_n;
    options.dry_sequence_breakers = request.dry_sequence_breakers;
    int reasoning_budget =
        request.reasoning_budget.value_or(env_reasoning_budget());
    if (!request.include_reasoning) reasoning_budget = -1;
    options.reasoning_budget = reasoning_budget;
    const std::uint32_t timeout_ms = impl_->config.generation_timeout_ms;
    std::shared_ptr<std::atomic<bool>> timed_out;
    if (request.cancelled || timeout_ms > 0) {
        const std::shared_ptr<std::atomic<bool>> cancelled = request.cancelled;
        const auto deadline =
            std::chrono::steady_clock::now() +
            std::chrono::milliseconds(timeout_ms);
        timed_out = std::make_shared<std::atomic<bool>>(false);
        options.should_cancel = [cancelled, timed_out, deadline, timeout_ms]() {
            if (timeout_ms > 0 &&
                std::chrono::steady_clock::now() >= deadline) {
                timed_out->store(true, std::memory_order_relaxed);
                return true;
            }
            return cancelled && cancelled->load(std::memory_order_relaxed);
        };
    }
    const LlamaGenerationResult generated =
        engine->generate(prompt, options, on_token);
    result.prompt_tokens = generated.prompt_tokens;
    result.generated_tokens = generated.generated_tokens;
    result.prompt_token_count = generated.prompt_token_count;
    result.generated_token_count = generated.generated_token_count;
    result.prompt_tokens_reused = generated.prompt_tokens_reused;
    result.logprobs.reserve(generated.logprobs.size());
    for (const auto& entry : generated.logprobs) {
        result.logprobs.push_back(EngineTokenLogprob{
            entry.token, entry.text, entry.logprob, entry.top_logprobs});
    }
    if (!generated.ok) {
        result.status = EngineServiceStatus::failed;
        result.error =
            generated.error.empty() ? "generation failed" : generated.error;
        return result;
    }

    result.text = generated.text;
    if (!chat_messages.empty() && native_chat_parse_enabled()) {
        const LlamaChatParseResult parsed = engine->parse_chat(
            chat_messages, generated.text, request.include_reasoning,
            chat_tools, request.tool_choice_mode, request.tool_choice_name,
            request.parallel_tool_calls);
        if (parsed.ok) {
            result.text = parsed.content;
            result.reasoning = parsed.reasoning;
            result.parsed_chat = true;
            for (const auto& call : parsed.tool_calls) {
                result.tool_calls.push_back(
                    EngineToolCall{call.id, call.name, call.arguments});
            }
        }
    }
    switch (generated.stop_reason) {
        case LlamaStopReason::eos:
            result.done_reason = "stop";
            break;
        case LlamaStopReason::max_tokens:
        case LlamaStopReason::context_limit:
            result.done_reason = "length";
            break;
        case LlamaStopReason::cancelled:
            result.done_reason =
                timed_out && timed_out->load(std::memory_order_relaxed)
                    ? "timeout"
                    : "cancelled";
            break;
        case LlamaStopReason::none:
            result.done_reason = "stop";
            break;
    }
    if (!result.tool_calls.empty()) result.done_reason = "tool_calls";
    result.status = EngineServiceStatus::ok;
    return result;
#endif
}

EngineEmbeddingResult EngineService::embed(
    const std::string& requested_model,
    const std::vector<std::string>& inputs) {
    EngineEmbeddingResult result;
    if (!impl_->available) {
        result.status = EngineServiceStatus::unavailable;
        result.error = impl_->unavailable_error;
        return result;
    }
    if (inputs.empty()) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "embedding input must not be empty";
        return result;
    }
    const std::string name =
        requested_model.empty() ? impl_->default_model : requested_model;
    if (name.empty()) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "model name is required";
        return result;
    }
    bool model_exists = false;
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        model_exists = find_model(impl_->models, name) != nullptr;
    }
    if (!model_exists) {
        result.status = EngineServiceStatus::not_found;
        result.error = "model not found: " + name;
        return result;
    }
    result.model = name;
    const auto metrics_started = std::chrono::steady_clock::now();
    ScopeGuard metrics_guard{[&]() {
        const auto duration_ms =
            std::chrono::duration_cast<std::chrono::milliseconds>(
                std::chrono::steady_clock::now() - metrics_started)
                .count();
        const auto now_unix = static_cast<std::uint64_t>(
            std::chrono::duration_cast<std::chrono::seconds>(
                std::chrono::system_clock::now().time_since_epoch())
                .count());
        impl_->record_metric(
            name, result.status != EngineServiceStatus::ok, false, 0, 0,
            duration_ms > 0 ? static_cast<std::uint64_t>(duration_ms) : 0,
            now_unix);
    }};
#if !defined(OL_CPPWORKER_ENGINE_ENABLED)
    result.status = EngineServiceStatus::unavailable;
    result.error =
        "engine unavailable: built without OL_CPPWORKER_ENABLE_LLAMA";
    return result;
#else
    std::lock_guard<std::mutex> operation_lock(impl_->operation_mutex);
    std::string loaded_name;
    {
        std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
        if (impl_->loaded) loaded_name = impl_->loaded_name;
    }
    if (loaded_name.empty()) {
        result.status = EngineServiceStatus::conflict;
        result.error = "no model is loaded";
        return result;
    }
    if (loaded_name != name) {
        result.status = EngineServiceStatus::conflict;
        result.error = "model '" + name + "' is not loaded (loaded: '" +
                       loaded_name + "')";
        return result;
    }
    if (!impl_->engine) {
        result.status = EngineServiceStatus::failed;
        result.error = "engine state is inconsistent (no engine instance)";
        return result;
    }
    std::unique_lock<std::mutex> slot_lock;
    if (!impl_->slot_mutexes.empty()) {
        slot_lock = std::unique_lock<std::mutex>(*impl_->slot_mutexes[0]);
    }
    for (const auto& input : inputs) {
        const LlamaEmbeddingResult embedding = impl_->engine->embed(input);
        if (!embedding.ok) {
            result.status = EngineServiceStatus::failed;
            result.error = embedding.error.empty()
                               ? "embedding failed"
                               : embedding.error;
            return result;
        }
        result.prompt_token_count += embedding.token_count;
        result.embeddings.push_back(embedding.embedding);
    }
    result.status = EngineServiceStatus::ok;
    return result;
#endif
}

EngineMetricsSnapshot EngineService::metrics_snapshot() const {
    EngineMetricsSnapshot snapshot;
    std::lock_guard<std::mutex> lock(impl_->metrics_mutex);
    snapshot.total_requests = impl_->total_metrics_requests;
    snapshot.total_errors = impl_->total_metrics_errors;
    snapshot.total_tokens = impl_->total_metrics_tokens;
    snapshot.total_prompt_tokens_reused =
        impl_->total_metrics_prompt_tokens_reused;
    snapshot.total_cancelled = impl_->total_metrics_cancelled;
    snapshot.models_loaded_total = impl_->models_loaded_total;
    snapshot.models_unloaded_total = impl_->models_unloaded_total;
    for (const auto& [name, metric] : impl_->model_metrics) {
        EngineModelMetrics item;
        item.name = name;
        item.requests = metric.requests;
        item.errors = metric.errors;
        item.cancelled = metric.cancelled;
        item.tokens = metric.tokens;
        item.prompt_tokens_reused = metric.prompt_tokens_reused;
        item.total_duration_ms = metric.total_duration_ms;
        item.last_used_at_unix = metric.last_used_at_unix;
        item.duration_samples_ms = metric.duration_samples_ms;
        snapshot.models.push_back(std::move(item));
    }
    return snapshot;
}

EngineTokenizeResult EngineService::tokenize(
    const std::string& requested_model, const std::string& text) {
    EngineTokenizeResult result;
    result.model = requested_model;
    if (!impl_->available) {
        result.status = EngineServiceStatus::unavailable;
        result.error = impl_->unavailable_error;
        return result;
    }
    const std::string name =
        requested_model.empty() ? impl_->default_model : requested_model;
    if (name.empty()) {
        result.status = EngineServiceStatus::invalid_argument;
        result.error = "model name is required";
        return result;
    }
    bool model_exists = false;
    {
        std::lock_guard<std::mutex> lock(impl_->state_mutex);
        model_exists = find_model(impl_->models, name) != nullptr;
    }
    if (!model_exists) {
        result.status = EngineServiceStatus::not_found;
        result.error = "model not found: " + name;
        return result;
    }
    result.model = name;
#if !defined(OL_CPPWORKER_ENGINE_ENABLED)
    result.status = EngineServiceStatus::unavailable;
    result.error =
        "engine unavailable: built without OL_CPPWORKER_ENABLE_LLAMA";
    return result;
#else
    std::lock_guard<std::mutex> tokenize_lock(impl_->tokenize_mutex);
    std::string loaded_name;
    {
        std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
        if (impl_->loaded) loaded_name = impl_->loaded_name;
    }
    if (loaded_name.empty()) {
        result.status = EngineServiceStatus::conflict;
        result.error = "no model is loaded";
        return result;
    }
    if (loaded_name != name) {
        result.status = EngineServiceStatus::conflict;
        result.error = "model '" + name + "' is not loaded (loaded: '" +
                       loaded_name + "')";
        return result;
    }
    if (!impl_->engine) {
        result.status = EngineServiceStatus::failed;
        result.error = "engine state is inconsistent (no engine instance)";
        return result;
    }
    std::vector<std::int32_t> tokens;
    std::string error;
    const bool ok = impl_->engine->tokenize(
        text, tokens, error,
        LlamaTokenizeOptions{/*add_special=*/true, /*parse_special=*/true});
    if (!ok) {
        result.status = EngineServiceStatus::failed;
        result.error = error.empty() ? "tokenization failed" : error;
        return result;
    }
    if (tokens.size() > std::numeric_limits<std::uint32_t>::max()) {
        result.status = EngineServiceStatus::failed;
        result.error = "token count is too large";
        return result;
    }
    result.token_count = static_cast<std::uint32_t>(tokens.size());
    result.status = EngineServiceStatus::ok;
    return result;
#endif
}

void EngineService::shutdown() noexcept {
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    try {
        std::lock_guard<std::mutex> operation_lock(impl_->operation_mutex);
        std::lock_guard<std::mutex> tokenize_lock(impl_->tokenize_mutex);
        impl_->engine.reset();
        std::lock_guard<std::mutex> state_lock(impl_->state_mutex);
        impl_->loaded = false;
        impl_->loaded_has_chat_template = false;
        impl_->loaded_name.clear();
        impl_->loaded_at_unix = 0;
        impl_->loaded_options = {};
        impl_->loaded_metadata = {};
    } catch (...) {
        // stop() is noexcept; an impossible lock failure must not escape.
    }
#endif
}

}  // namespace ol::adapters::cppworker
