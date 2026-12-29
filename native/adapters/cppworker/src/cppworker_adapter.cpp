#include "ol/adapters/cppworker/cppworker_adapter.hpp"
#include "native_kv_plan_test.hpp"
#include "ol/worker_runtime/http_client.hpp"
#include "operator_load_advisor.hpp"

#include "engine_service.hpp"
#include "hf_client.hpp"
#include "hf_download.hpp"
#include "tool_call_parser.hpp"
#include "tool_args_coercion.hpp"
#include "generation_scheduler.hpp"
#include "reasoning_parser.hpp"
#include "rpc_server_child.hpp"

#if defined(OL_CPPWORKER_ENGINE_ENABLED)
#include "gguf.h"
#include "ggml-backend.h"
#endif

#if defined(_WIN32)
#include <winsock2.h>
#include <ws2tcpip.h>
#include <windows.h>
#endif

extern "C" {
#include "sha256/sha256.h"
}

#include <nlohmann/json.hpp>

#include <boost/beast/http.hpp>

#include <algorithm>
#include <atomic>
#include <cctype>
#include <chrono>
#include <cmath>
#include <cstddef>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <ctime>
#include <filesystem>
#include <fstream>
#include <iomanip>
#include <iterator>
#include <exception>
#include <limits>
#include <map>
#include <mutex>
#include <optional>
#include <regex>
#include <sstream>
#include <string>
#include <string_view>
#include <thread>
#include <utility>
#include <vector>

namespace ol::adapters::cppworker {

namespace {

using json = nlohmann::json;
using ol::worker_runtime::AsyncResponse;

std::vector<std::string> native_local_rpc_devices() {
    std::vector<std::string> result;
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    ggml_backend_load_all();
    const std::size_t count = ggml_backend_dev_count();
    for (std::size_t i = 0; i < count; ++i) {
        ggml_backend_dev_t device = ggml_backend_dev_get(i);
        if (device == nullptr) continue;
        const auto type = ggml_backend_dev_type(device);
        if (type != GGML_BACKEND_DEVICE_TYPE_GPU &&
            type != GGML_BACKEND_DEVICE_TYPE_IGPU) {
            continue;
        }
        const char* name = ggml_backend_dev_name(device);
        if (name != nullptr && name[0] != '\0') {
            const std::string value(name);
            if (std::find(result.begin(), result.end(), value) == result.end()) {
                result.push_back(value);
            }
        }
    }
    if (!result.empty() &&
        std::find(result.begin(), result.end(), "CPU") == result.end()) {
        result.push_back("CPU");
    }
#endif
    return result;
}
using ol::worker_runtime::DispatchResult;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::ResponseCompletion;
using ol::worker_runtime::StreamResponse;
using ol::worker_runtime::StreamWriter;
namespace http = boost::beast::http;

#if defined(_WIN32)
bool probe_rpc_endpoint(const std::string& endpoint, int timeout_ms,
                        int& latency_ms, std::string& error) {
    latency_ms = 0;
    error.clear();
    const std::size_t colon = endpoint.rfind(':');
    if (colon == std::string::npos || colon == 0 ||
        colon + 1 >= endpoint.size()) {
        error = "invalid RPC endpoint (expected host:port)";
        return false;
    }
    const std::string host = endpoint.substr(0, colon);
    const std::string port = endpoint.substr(colon + 1);
    WSADATA wsa{};
    if (WSAStartup(MAKEWORD(2, 2), &wsa) != 0) {
        error = "WSAStartup failed";
        return false;
    }
    addrinfo hints{};
    hints.ai_family = AF_INET;
    hints.ai_socktype = SOCK_STREAM;
    addrinfo* results = nullptr;
    if (getaddrinfo(host.c_str(), port.c_str(), &hints, &results) != 0 ||
        results == nullptr) {
        WSACleanup();
        error = "cannot resolve RPC endpoint";
        return false;
    }
    const auto started = std::chrono::steady_clock::now();
    bool reachable = false;
    for (addrinfo* entry = results; entry != nullptr && !reachable;
         entry = entry->ai_next) {
        SOCKET fd = socket(entry->ai_family, entry->ai_socktype,
                           entry->ai_protocol);
        if (fd == INVALID_SOCKET) continue;
        u_long nonblock = 1;
        ioctlsocket(fd, FIONBIO, &nonblock);
        const int rc = connect(fd, entry->ai_addr,
                               static_cast<int>(entry->ai_addrlen));
        if (rc == 0) {
            reachable = true;
        } else if (WSAGetLastError() == WSAEWOULDBLOCK) {
            fd_set write_set;
            FD_ZERO(&write_set);
            FD_SET(fd, &write_set);
            timeval timeout{};
            timeout.tv_sec = timeout_ms / 1000;
            timeout.tv_usec = (timeout_ms % 1000) * 1000;
            if (select(0, nullptr, &write_set, nullptr, &timeout) > 0) {
                int socket_error = 0;
                int length = static_cast<int>(sizeof(socket_error));
                if (getsockopt(fd, SOL_SOCKET, SO_ERROR,
                               reinterpret_cast<char*>(&socket_error),
                               &length) == 0 &&
                    socket_error == 0) {
                    reachable = true;
                }
            }
        }
        linger linger_value{};
        linger_value.l_onoff = 1;
        linger_value.l_linger = 0;
        setsockopt(fd, SOL_SOCKET, SO_LINGER,
                   reinterpret_cast<const char*>(&linger_value),
                   sizeof(linger_value));
        closesocket(fd);
    }
    freeaddrinfo(results);
    WSACleanup();
    latency_ms = static_cast<int>(
        std::chrono::duration_cast<std::chrono::milliseconds>(
            std::chrono::steady_clock::now() - started)
            .count());
    if (!reachable) error = "TCP connect failed or timed out";
    return reachable;
}
#else
bool probe_rpc_endpoint(const std::string&, int, int& latency_ms,
                        std::string& error) {
    latency_ms = 0;
    error = "RPC TCP probe is not implemented on this platform";
    return false;
}
#endif

struct RpcMemoryInfo {
    std::uint64_t vram_free = 0;
    std::uint64_t vram_total = 0;
    std::uint64_t ram_free = 0;
    std::uint64_t ram_total = 0;
    int vram_devices = 0;
    int ram_devices = 0;
    bool known = false;
};

std::string rpc_http_host(const std::string& endpoint) {
    const std::size_t colon = endpoint.rfind(':');
    if (colon == std::string::npos || colon == 0) return {};
    std::string host = endpoint.substr(0, colon);
    if (host.size() >= 2 && host.front() == '[' && host.back() == ']') {
        host = host.substr(1, host.size() - 2);
    }
    return host;
}

std::string rpc_http_port() {
    const char* env = std::getenv("CPPWORKER_RPC_NODE_HTTP_PORT");
    if (env == nullptr || env[0] == '\0') return "18092";
    return env;
}

bool fetch_rpc_device_manifest(const std::string& endpoint,
                               std::vector<std::string>& devices) {
    const std::string host = rpc_http_host(endpoint);
    if (host.empty()) return false;
    ol::worker_runtime::HttpRequest request;
    request.url = "http://" + host + ":" + rpc_http_port() +
                  "/api/v1/cppworker/rpc-devices";
    request.timeout = std::chrono::milliseconds(1500);
    const ol::worker_runtime::HttpResponse response =
        ol::worker_runtime::HttpClient::send(request);
    if (!response.ok || response.status != 200) return false;
    const json payload = json::parse(response.body, nullptr, false);
    if (!payload.is_object() || !payload.contains("devices") ||
        !payload.at("devices").is_array()) {
        return false;
    }
    for (const auto& item : payload.at("devices")) {
        if (item.is_string()) devices.push_back(item.get<std::string>());
    }
    return !devices.empty();
}

bool query_remote_rpc_memory(const std::string& endpoint,
                             RpcMemoryInfo& info) {
    std::vector<std::string> manifest;
    if (!fetch_rpc_device_manifest(endpoint, manifest)) return false;
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    ggml_backend_load_all();
    ggml_backend_reg_t rpc_reg = ggml_backend_reg_by_name("RPC");
    if (rpc_reg == nullptr) return false;
    typedef ggml_backend_reg_t (*rpc_add_server_fn)(const char*);
    auto add_server = reinterpret_cast<rpc_add_server_fn>(
        ggml_backend_reg_get_proc_address(rpc_reg,
                                          "ggml_backend_rpc_add_server"));
    if (add_server == nullptr) return false;
    ggml_backend_reg_t server_reg = add_server(endpoint.c_str());
    if (server_reg == nullptr) return false;
    const std::size_t count = ggml_backend_reg_dev_count(server_reg);
    for (std::size_t index = 0; index < count; ++index) {
        ggml_backend_dev_t device =
            ggml_backend_reg_dev_get(server_reg, index);
        if (device == nullptr) continue;
        std::size_t free_bytes = 0;
        std::size_t total_bytes = 0;
        ggml_backend_dev_memory(device, &free_bytes, &total_bytes);
        const std::string kind =
            index < manifest.size() ? manifest[index] : std::string{};
        if (kind == "CPU") {
            info.ram_free += free_bytes;
            info.ram_total += total_bytes;
            ++info.ram_devices;
        } else if (!kind.empty()) {
            info.vram_free += free_bytes;
            info.vram_total += total_bytes;
            ++info.vram_devices;
        }
    }
    info.known = info.vram_devices + info.ram_devices > 0;
    return info.known;
#else
    (void)endpoint;
    (void)info;
    return false;
#endif
}

std::string request_header_value(const Request& request, const char* name);

// Go's pkg/version.cleanStampR486 trims and treats "unknown" (any case) as
// absent, so a placeholder never reaches the response as a build fact.
bool is_ascii_space(unsigned char value) {
    return value == ' ' || value == '\t' || value == '\n' || value == '\r' ||
           value == '\f' || value == '\v';
}

std::string trim_ascii(std::string_view value) {
    std::size_t begin = 0;
    while (begin < value.size() &&
           is_ascii_space(static_cast<unsigned char>(value[begin]))) {
        ++begin;
    }
    std::size_t end = value.size();
    while (end > begin &&
           is_ascii_space(static_cast<unsigned char>(value[end - 1]))) {
        --end;
    }
    return std::string{value.substr(begin, end - begin)};
}

bool ascii_iequals(std::string_view lhs, std::string_view rhs) {
    if (lhs.size() != rhs.size()) {
        return false;
    }
    for (std::size_t i = 0; i < lhs.size(); ++i) {
        auto a = static_cast<unsigned char>(lhs[i]);
        auto b = static_cast<unsigned char>(rhs[i]);
        if (a >= 'A' && a <= 'Z') {
            a = static_cast<unsigned char>(a + ('a' - 'A'));
        }
        if (b >= 'A' && b <= 'Z') {
            b = static_cast<unsigned char>(b + ('a' - 'A'));
        }
        if (a != b) {
            return false;
        }
    }
    return true;
}

std::string clean_stamp(std::string_view raw) {
    std::string value = trim_ascii(raw);
    if (ascii_iequals(value, "unknown")) {
        return {};
    }
    return value;
}

std::string first_clean_stamp(const std::string& primary,
                              const std::string& fallback) {
    std::string value = clean_stamp(primary);
    if (!value.empty()) {
        return value;
    }
    return clean_stamp(fallback);
}

void put_optional_string(json& out, const char* key, const std::string& value) {
    if (!value.empty()) {
        out[key] = value;
    }
}

std::unique_ptr<ol::worker_runtime::RegistrationSession>
make_registration_session(const CppWorkerConfig& config) {
    const CppWorkerRegistrationConfig& reg = config.registration;
    const std::string base_url = trim_ascii(reg.balancer_url);
    const std::string backend_id = trim_ascii(reg.backend_id);
    const std::string advertise_host = trim_ascii(reg.advertise_host);
    if (!reg.enabled || base_url.empty() || backend_id.empty() ||
        advertise_host.empty() || reg.advertise_port == 0) {
        return nullptr;
    }

    ol::worker_runtime::RegistrationSessionConfig session;
    session.endpoint.base_url = base_url;
    session.endpoint.api_token = reg.api_token;
    session.endpoint.timeout = reg.timeout;

    session.registration.id = backend_id;
    // Go cppworker uses the backend id as both id and name.
    session.registration.name = backend_id;
    session.registration.host = advertise_host;
    session.registration.port = reg.advertise_port;
    session.registration.port_field = "cppWorkerPort";
    session.registration.backend_type = "llama_cpp";
    // The Go cppworker payload has no apiStyle field.
    session.registration.api_style.clear();
    session.registration.labels = reg.labels;

    json extra = json::object();
    std::string gpu_mode = trim_ascii(reg.gpu_mode);
    if (gpu_mode.empty()) {
        gpu_mode = "auto";
    }
    extra["gpuMode"] = gpu_mode;
    extra["weight"] = reg.weight;
    extra["maxConcurrentRequests"] = reg.max_concurrent_requests;
    extra["maxModels"] = reg.max_models;

    // Go sends its own API token as cppWorkerApiToken so the balancer can call
    // protected worker admin routes. An explicit registration value wins; the
    // inbound token is the Go-compatible fallback. It is not the X-API-Token
    // used to authenticate to the balancer.
    const std::string cppworker_api_token =
        reg.cppworker_api_token.empty() ? config.api_token
                                        : reg.cppworker_api_token;
    put_optional_string(extra, "cppWorkerApiToken", cppworker_api_token);

    // pkg/version.About-derived identity, with CppWorkerConfig::build_identity
    // as the fallback when the registration overrides are empty. Empty and
    // literal "unknown" values are omitted, matching Go omitempty/cleanStamp.
    put_optional_string(
        extra, "buildInfo",
        first_clean_stamp(reg.build_info, config.build_identity.llama_commit));
    put_optional_string(
        extra, "workerVersion",
        first_clean_stamp(reg.worker_version, config.build_identity.version));
    put_optional_string(
        extra, "workerCommit",
        first_clean_stamp(reg.worker_commit, config.build_identity.commit));
    put_optional_string(
        extra, "workerBuildDate",
        first_clean_stamp(reg.worker_build_date, config.build_identity.build_date));
    put_optional_string(
        extra, "workerRpcProto",
        first_clean_stamp(reg.worker_rpc_proto, config.build_identity.rpc_proto));
    put_optional_string(
        extra, "workerIdentityDigest",
        first_clean_stamp(reg.worker_identity_digest,
                          config.build_identity.identity_digest));
    session.registration.extra = std::move(extra);

    session.schedule.retry_interval = reg.retry_interval;
    session.schedule.heartbeat_interval = reg.heartbeat_interval;
    session.schedule.max_attempts = reg.max_attempts;

    // Go cppworker policy: a 409 means the record already exists and is an
    // idempotent success; a registered worker removes its own backend on
    // shutdown with a best-effort DELETE.
    session.treat_conflict_as_done = true;
    session.unregister_on_stop = true;

    return std::make_unique<ol::worker_runtime::RegistrationSession>(
        std::move(session));
}

// Mirrors pkg/version.About.String(): "version (commit <sha>, <build date>)".
// Missing parts are omitted, but a missing version is rendered as "unknown"
// exactly like the Go summary. With no identity data at all the result is
// "unknown"; About.Fields() then omits the "build" key.
std::string build_summary(const CppWorkerBuildIdentity& identity) {
    const std::string version = clean_stamp(identity.version);
    const std::string commit = clean_stamp(identity.commit);
    const std::string build_date = clean_stamp(identity.build_date);

    std::string parts;
    if (!commit.empty()) {
        parts = "commit " + commit;
    }
    if (!build_date.empty()) {
        if (!parts.empty()) {
            parts += ", ";
        }
        parts += build_date;
    }

    const std::string version_part = version.empty() ? "unknown" : version;
    if (parts.empty()) {
        return version_part;
    }
    return version_part + " (" + parts + ")";
}

void put_identity_field(json& out, const char* key, const std::string& raw) {
    const std::string value = clean_stamp(raw);
    if (!value.empty()) {
        out[key] = value;
    }
}

// Mirrors pkg/version.About.Fields() for the keys used by
// handleCppWorkerVersion. Every value is cleaned first; empty and "unknown"
// values are omitted rather than published as facts.
json build_identity_fields(const CppWorkerBuildIdentity& identity) {
    json out = json::object();
    put_identity_field(out, "build_commit", identity.commit);
    put_identity_field(out, "build_date", identity.build_date);
    put_identity_field(out, "build_version", identity.version);
    const std::string summary = build_summary(identity);
    if (!summary.empty() && summary != "unknown") {
        out["build"] = summary;
    }
    put_identity_field(out, "build_commit_full", identity.commit_full);
    put_identity_field(out, "build_commit_date", identity.commit_date);
    put_identity_field(out, "build_author", identity.author);
    put_identity_field(out, "build_image_tag", identity.image_tag);
    put_identity_field(out, "build_service", identity.service);
    put_identity_field(out, "llama_commit", identity.llama_commit);
    put_identity_field(out, "llama_date", identity.llama_date);
    put_identity_field(out, "rpc_proto", identity.rpc_proto);
    put_identity_field(out, "build_identity_digest", identity.identity_digest);
    return out;
}

// Go's cppworker writeJSON sets exactly "application/json" and json.Marshal
// emits compact JSON without a trailing newline.
Response ok_json(const json& body) {
    Response response{http::status::ok, 11};
    response.set(http::field::content_type, "application/json");
    response.body() = body.dump();
    return response;
}

bool valid_gguf_header(std::string_view body) {
    if (body.size() < 24 || body.substr(0, 4) != "GGUF") return false;
    const auto byte = [&](std::size_t index) {
        return static_cast<std::uint32_t>(
            static_cast<unsigned char>(body[index]));
    };
    const std::uint32_t version = byte(4) | (byte(5) << 8) |
                                  (byte(6) << 16) | (byte(7) << 24);
    return version >= 1 && version <= 3;
}

std::string debug_log_line(std::string value) {
    for (char& ch : value) {
        if (ch == '\n' || ch == '\r') ch = ' ';
    }
    return value;
}

std::string request_id_for(const Request& request, const char* prefix) {
    std::string value = request_header_value(request, "X-Request-Id");
    if (!value.empty()) return value;
    const auto stamp = std::chrono::duration_cast<std::chrono::nanoseconds>(
                           std::chrono::system_clock::now().time_since_epoch())
                           .count();
    return std::string(prefix) + "-" + std::to_string(stamp);
}

void append_u16_le(std::string& out, std::uint16_t value) {
    out.push_back(static_cast<char>(value & 0xFFu));
    out.push_back(static_cast<char>((value >> 8) & 0xFFu));
}

void append_u32_le(std::string& out, std::uint32_t value) {
    out.push_back(static_cast<char>(value & 0xFFu));
    out.push_back(static_cast<char>((value >> 8) & 0xFFu));
    out.push_back(static_cast<char>((value >> 16) & 0xFFu));
    out.push_back(static_cast<char>((value >> 24) & 0xFFu));
}

std::uint32_t zip_crc32(std::string_view data) {
    std::uint32_t crc = 0xFFFFFFFFu;
    for (const unsigned char value : data) {
        crc ^= value;
        for (int bit = 0; bit < 8; ++bit) {
            crc = (crc >> 1) ^
                  (0xEDB88320u * static_cast<std::uint32_t>(crc & 1u));
        }
    }
    return crc ^ 0xFFFFFFFFu;
}

// R1218 native debug bundle: a small stored (uncompressed) ZIP containing
// the native diagnostics subset. The Go worker also has logs/crash rings; the
// native build deliberately advertises only the files it can produce.
std::string build_store_zip(
    const std::vector<std::pair<std::string, std::string>>& files) {
    struct Entry {
        const std::string* name;
        const std::string* data;
        std::uint32_t crc;
        std::uint32_t size;
        std::uint32_t local_offset;
    };
    constexpr std::uint16_t kDosDate = 0x0021;  // 1980-01-01
    std::string out;
    std::vector<Entry> entries;
    entries.reserve(files.size());
    for (const auto& file : files) {
        Entry entry{&file.first, &file.second, 0,
                    static_cast<std::uint32_t>(file.second.size()),
                    static_cast<std::uint32_t>(out.size())};
        entry.crc = zip_crc32(file.second);
        append_u32_le(out, 0x04034B50u);
        append_u16_le(out, 20);  // version needed
        append_u16_le(out, 0);   // flags
        append_u16_le(out, 0);   // stored
        append_u16_le(out, 0);   // mod time
        append_u16_le(out, kDosDate);
        append_u32_le(out, entry.crc);
        append_u32_le(out, entry.size);
        append_u32_le(out, entry.size);
        append_u16_le(out, static_cast<std::uint16_t>(file.first.size()));
        append_u16_le(out, 0);
        out.append(file.first);
        out.append(file.second);
        entries.push_back(entry);
    }
    const std::uint32_t central_offset =
        static_cast<std::uint32_t>(out.size());
    for (const auto& entry : entries) {
        append_u32_le(out, 0x02014B50u);
        append_u16_le(out, 20);  // version made by
        append_u16_le(out, 20);  // version needed
        append_u16_le(out, 0);   // flags
        append_u16_le(out, 0);   // stored
        append_u16_le(out, 0);   // mod time
        append_u16_le(out, kDosDate);
        append_u32_le(out, entry.crc);
        append_u32_le(out, entry.size);
        append_u32_le(out, entry.size);
        append_u16_le(out, static_cast<std::uint16_t>(entry.name->size()));
        append_u16_le(out, 0);  // extra
        append_u16_le(out, 0);  // comment
        append_u16_le(out, 0);  // disk
        append_u16_le(out, 0);  // internal attrs
        append_u32_le(out, 0);  // external attrs
        append_u32_le(out, entry.local_offset);
        out.append(*entry.name);
    }
    const std::uint32_t central_size =
        static_cast<std::uint32_t>(out.size()) - central_offset;
    append_u32_le(out, 0x06054B50u);
    append_u16_le(out, 0);
    append_u16_le(out, 0);
    append_u16_le(out, static_cast<std::uint16_t>(entries.size()));
    append_u16_le(out, static_cast<std::uint16_t>(entries.size()));
    append_u32_le(out, central_size);
    append_u32_le(out, central_offset);
    append_u16_le(out, 0);
    return out;
}

Response json_response(http::status status, const json& body) {
    Response response{status, 11};
    response.set(http::field::content_type, "application/json");
    response.body() = body.dump();
    return response;
}

Response error_response(http::status status, const std::string& message) {
    return json_response(status, json{{"error", message}});
}

std::string native_model_state(bool loaded, bool unloading) {
    if (unloading) return "unloading";
    return loaded ? "loaded" : "unloaded";
}

Response model_unloading_conflict_response(const std::string& name) {
    return json_response(
        http::status::conflict,
        json{{"error", "model is currently unloading"},
             {"code", "model_unloading"},
             {"name", name},
             {"retryAfterMs", 2000},
             {"hint",
              "wait until the model disappears from /api/models, then retry the operation"}});
}

// R1218: native operator-load failures carry the stable code expected by the
// profile-apply/operation-history surfaces. MTP is not implemented, so its
// explicit enable is reported as a disabled feature gate; malformed operator
// options and MoE capability mismatches are invalid requests.
std::string operator_load_error_code(const std::string& message) {
    if (message.find("operatorLoad.mtp is not supported") != std::string::npos ||
        message.find("disabled by CPPWORKER_ENABLE_") != std::string::npos) {
        return "operator_gate_disabled";
    }
    return "operator_load_invalid";
}

Response operator_load_error_response(const std::string& message) {
    return json_response(
        http::status::bad_request,
        json{{"error", message}, {"code", operator_load_error_code(message)}});
}

Response openai_error_response(http::status status, const std::string& message,
                               const char* type = "invalid_request_error") {
    return json_response(
        status, json{{"error", json{{"message", message}, {"type", type}}}});
}

class AdminOperationGuard {
public:
    explicit AdminOperationGuard(GenerationScheduler& scheduler)
        : scheduler_(&scheduler) {}
    ~AdminOperationGuard() {
        scheduler_->end_admin();
    }

    AdminOperationGuard(const AdminOperationGuard&) = delete;
    AdminOperationGuard& operator=(const AdminOperationGuard&) = delete;

private:
    GenerationScheduler* scheduler_;
};

http::status engine_status_to_http(EngineServiceStatus status) {
    switch (status) {
        case EngineServiceStatus::ok:
            return http::status::ok;
        case EngineServiceStatus::unavailable:
            return http::status::service_unavailable;
        case EngineServiceStatus::invalid_argument:
            return http::status::bad_request;
        case EngineServiceStatus::not_found:
            return http::status::not_found;
        case EngineServiceStatus::conflict:
            return http::status::conflict;
        case EngineServiceStatus::failed:
            return http::status::internal_server_error;
    }
    return http::status::internal_server_error;
}

http::status scheduler_status_to_http(GenerationSubmitStatus status) {
    switch (status) {
        case GenerationSubmitStatus::accepted:
            return http::status::ok;
        case GenerationSubmitStatus::stopping:
            return http::status::service_unavailable;
        case GenerationSubmitStatus::admin_busy:
            return http::status::conflict;
        case GenerationSubmitStatus::queue_full:
            return http::status::too_many_requests;
    }
    return http::status::internal_server_error;
}

Response engine_error_response(EngineServiceStatus status,
                               const std::string& error,
                               const char* fallback) {
    return error_response(engine_status_to_http(status),
                          error.empty() ? std::string(fallback) : error);
}

Response scheduler_error_response(GenerationSubmitStatus status) {
    switch (status) {
        case GenerationSubmitStatus::accepted:
            break;
        case GenerationSubmitStatus::stopping:
            return error_response(
                http::status::service_unavailable,
                "worker is stopping; generation was not accepted");
        case GenerationSubmitStatus::admin_busy:
            return error_response(
                http::status::conflict,
                "engine is busy with a model load or unload");
        case GenerationSubmitStatus::queue_full:
            return error_response(
                http::status::too_many_requests,
                "generation queue is full; retry later");
    }
    return error_response(http::status::internal_server_error,
                          "generation could not be scheduled");
}

bool require_engine(const EngineService& service, Response& unavailable) {
    const EngineServiceHealth health = service.health();
    if (health.available) {
        return true;
    }
    unavailable = error_response(
        http::status::service_unavailable,
        health.error.empty() ? "engine unavailable" : health.error);
    return false;
}

int hex_digit(char value) {
    if (value >= '0' && value <= '9') {
        return value - '0';
    }
    if (value >= 'a' && value <= 'f') {
        return value - 'a' + 10;
    }
    if (value >= 'A' && value <= 'F') {
        return value - 'A' + 10;
    }
    return -1;
}

std::string percent_decode(std::string_view input) {
    std::string output;
    output.reserve(input.size());
    for (std::size_t i = 0; i < input.size(); ++i) {
        const char current = input[i];
        if (current == '+') {
            output.push_back(' ');
            continue;
        }
        if (current == '%' && i + 2 < input.size()) {
            const int high = hex_digit(input[i + 1]);
            const int low = hex_digit(input[i + 2]);
            if (high >= 0 && low >= 0) {
                output.push_back(static_cast<char>((high << 4) | low));
                i += 2;
                continue;
            }
        }
        output.push_back(current);
    }
    return output;
}

bool query_parameter(const Request& request, const std::string& name,
                     std::string& value) {
    const auto raw_target = request.target();
    const std::string target(raw_target.data(), raw_target.size());
    const std::size_t question = target.find('?');
    if (question == std::string::npos) {
        return false;
    }

    std::string_view query(target.data() + question + 1,
                           target.size() - question - 1);
    while (!query.empty()) {
        const std::size_t ampersand = query.find('&');
        const std::string_view part = query.substr(0, ampersand);
        if (!part.empty()) {
            const std::size_t equals = part.find('=');
            const std::string key = percent_decode(part.substr(0, equals));
            if (key == name) {
                value = equals == std::string_view::npos
                            ? std::string{}
                            : percent_decode(part.substr(equals + 1));
                return true;
            }
        }
        if (ampersand == std::string_view::npos) {
            break;
        }
        query.remove_prefix(ampersand + 1);
    }
    return false;
}

bool read_string_field(const json& object, const char* key, bool& present,
                       std::string& value, std::string& error) {
    present = object.contains(key);
    if (!present) {
        return true;
    }
    const auto& field = object.at(key);
    if (!field.is_string()) {
        error = std::string("'") + key + "' must be a string";
        return false;
    }
    value = field.get<std::string>();
    return true;
}

bool read_json_alias(const json& body, std::string& name, bool& present,
                     std::string& error) {
    bool has_name = false;
    bool has_model = false;
    std::string name_value;
    std::string model_value;
    if (!read_string_field(body, "name", has_name, name_value, error) ||
        !read_string_field(body, "model", has_model, model_value, error)) {
        return false;
    }
    if (has_name && name_value.empty()) {
        error = "'name' must not be empty";
        return false;
    }
    if (has_model && model_value.empty()) {
        error = "'model' must not be empty";
        return false;
    }
    if (has_name && has_model && name_value != model_value) {
        error = "'name' and 'model' must match";
        return false;
    }
    present = has_name || has_model;
    name = has_name ? name_value : model_value;
    return true;
}

bool read_query_alias(const Request& request, std::string& name, bool& present,
                      std::string& error) {
    std::string name_value;
    std::string model_value;
    const bool has_name = query_parameter(request, "name", name_value);
    const bool has_model = query_parameter(request, "model", model_value);
    if (has_name && name_value.empty()) {
        error = "'name' must not be empty";
        return false;
    }
    if (has_model && model_value.empty()) {
        error = "'model' must not be empty";
        return false;
    }
    if (has_name && has_model && name_value != model_value) {
        error = "'name' and 'model' must match";
        return false;
    }
    present = has_name || has_model;
    name = has_name ? name_value : model_value;
    return true;
}

bool parse_positive_u32(const json& value, const char* field,
                        std::uint32_t& out, std::string& error) {
    std::uint64_t magnitude = 0;
    if (value.is_number_unsigned()) {
        magnitude = value.get<std::uint64_t>();
    } else if (value.is_number_integer()) {
        const auto signed_value = value.get<std::int64_t>();
        if (signed_value <= 0) {
            error = std::string("'") + field + "' must be greater than zero";
            return false;
        }
        magnitude = static_cast<std::uint64_t>(signed_value);
    } else {
        error = std::string("'") + field + "' must be a positive integer";
        return false;
    }
    if (magnitude == 0 ||
        magnitude > std::numeric_limits<std::uint32_t>::max()) {
        error = std::string("'") + field + "' must be a positive 32-bit integer";
        return false;
    }
    out = static_cast<std::uint32_t>(magnitude);
    return true;
}

bool read_stop_sequences(const json& value, std::vector<std::string>& out,
                         std::string& error) {
    if (value.is_null()) return true;
    if (value.is_string()) {
        const std::string text = value.get<std::string>();
        if (!text.empty()) out.push_back(text);
        return true;
    }
    if (!value.is_array()) {
        error = "'stop' must be a string or an array of strings";
        return false;
    }
    for (std::size_t i = 0; i < value.size(); ++i) {
        if (!value.at(i).is_string()) {
            error = "'stop[" + std::to_string(i) + "]' must be a string";
            return false;
        }
        const std::string text = value.at(i).get<std::string>();
        if (!text.empty()) out.push_back(text);
    }
    return true;
}

bool read_ollama_stop(const json& body, std::vector<std::string>& out,
                      std::string& error) {
    if (!body.contains("options")) return true;
    if (!body.at("options").is_object()) {
        error = "'options' must be an object";
        return false;
    }
    const auto& options = body.at("options");
    if (!options.contains("stop") || options.at("stop").is_null()) return true;
    return read_stop_sequences(options.at("stop"), out, error);
}

bool read_sampling_number(const json& object, const char* key,
                          std::optional<double>& out, double minimum,
                          double maximum, std::string& error) {
    if (!object.contains(key) || object.at(key).is_null()) return true;
    const auto& value = object.at(key);
    if (!value.is_number()) {
        error = std::string("'") + key + "' must be a number";
        return false;
    }
    const double number = value.get<double>();
    if (!std::isfinite(number) || number < minimum ||
        (maximum > minimum && number > maximum)) {
        error = std::string("'") + key + "' is out of range";
        return false;
    }
    out = number;
    return true;
}

bool read_sampling_top_k(const json& object, std::int32_t& out,
                         std::string& error) {
    if (!object.contains("top_k") || object.at("top_k").is_null()) return true;
    const auto& value = object.at("top_k");
    if (!value.is_number_integer()) {
        error = "'top_k' must be a non-negative integer";
        return false;
    }
    if (value.is_number_unsigned()) {
        const auto raw = value.get<std::uint64_t>();
        if (raw > static_cast<std::uint64_t>(std::numeric_limits<std::int32_t>::max())) {
            error = "'top_k' is out of range";
            return false;
        }
        out = static_cast<std::int32_t>(raw);
        return true;
    }
    const auto raw = value.get<std::int64_t>();
    if (raw < 0 ||
        raw > std::numeric_limits<std::int32_t>::max()) {
        error = "'top_k' must be a non-negative integer";
        return false;
    }
    out = static_cast<std::int32_t>(raw);
    return true;
}

bool read_sampling_seed(const json& object,
                        std::optional<std::uint32_t>& out,
                        std::string& error) {
    if (!object.contains("seed") || object.at("seed").is_null()) return true;
    const auto& value = object.at("seed");
    if (!value.is_number_integer()) {
        error = "'seed' must be an integer";
        return false;
    }
    if (value.is_number_unsigned()) {
        const auto raw = value.get<std::uint64_t>();
        if (raw > std::numeric_limits<std::uint32_t>::max()) {
            error = "'seed' is out of range";
            return false;
        }
        out = static_cast<std::uint32_t>(raw);
        return true;
    }
    const auto raw = value.get<std::int64_t>();
    if (raw < 0) {
        if (raw == -1) {
            out.reset();
            return true;
        }
        error = "'seed' must not be negative (use -1 for random)";
        return false;
    }
    if (raw > std::numeric_limits<std::uint32_t>::max()) {
        error = "'seed' is out of range";
        return false;
    }
    out = static_cast<std::uint32_t>(raw);
    return true;
}

struct SamplingPenalties {
    std::optional<double> repeat_penalty;
    std::optional<double> frequency_penalty;
    std::optional<double> presence_penalty;
    std::optional<std::int32_t> repeat_last_n;
    std::optional<double> min_p;
    std::optional<double> typical_p;
    std::optional<std::int32_t> mirostat;
    std::optional<double> mirostat_tau;
    std::optional<double> mirostat_eta;
    std::optional<std::int32_t> min_keep;
    std::optional<double> top_n_sigma;
    std::optional<double> xtc_probability;
    std::optional<double> xtc_threshold;
    std::optional<double> dry_multiplier;
    std::optional<double> dry_base;
    std::optional<std::int32_t> dry_allowed_length;
    std::optional<std::int32_t> dry_penalty_last_n;
    std::optional<std::vector<std::string>> dry_sequence_breakers;
};

bool read_sampling_repeat_last_n(const json& object,
                                 std::optional<std::int32_t>& out,
                                 std::string& error) {
    if (!object.contains("repeat_last_n") || object.at("repeat_last_n").is_null()) {
        return true;
    }
    const auto& value = object.at("repeat_last_n");
    if (!value.is_number_integer()) {
        error = "'repeat_last_n' must be a non-negative integer";
        return false;
    }
    if (value.is_number_unsigned()) {
        const auto raw = value.get<std::uint64_t>();
        if (raw > static_cast<std::uint64_t>(
                      std::numeric_limits<std::int32_t>::max())) {
            error = "'repeat_last_n' is out of range";
            return false;
        }
        out = static_cast<std::int32_t>(raw);
        return true;
    }
    const auto raw = value.get<std::int64_t>();
    if (raw < 0 || raw > std::numeric_limits<std::int32_t>::max()) {
        error = "'repeat_last_n' must be a non-negative integer";
        return false;
    }
    out = static_cast<std::int32_t>(raw);
    return true;
}

bool read_sampling_nonnegative_int(const json& object, const char* field,
                                   std::optional<std::int32_t>& out,
                                   std::string& error) {
    if (!object.contains(field) || object.at(field).is_null()) return true;
    const auto& value = object.at(field);
    if (!value.is_number_integer()) {
        error = std::string("'") + field + "' must be an integer";
        return false;
    }
    if (value.is_number_unsigned()) {
        const auto raw = value.get<std::uint64_t>();
        if (raw > static_cast<std::uint64_t>(
                      std::numeric_limits<std::int32_t>::max())) {
            error = std::string("'") + field + "' is out of range";
            return false;
        }
        out = static_cast<std::int32_t>(raw);
        return true;
    }
    const auto raw = value.get<std::int64_t>();
    if (raw < 0 || raw > std::numeric_limits<std::int32_t>::max()) {
        error = std::string("'") + field + "' must be non-negative";
        return false;
    }
    out = static_cast<std::int32_t>(raw);
    return true;
}

bool read_sampling_string_array(const json& object, const char* field,
                                std::optional<std::vector<std::string>>& out,
                                std::string& error) {
    if (!object.contains(field) || object.at(field).is_null()) return true;
    const auto& value = object.at(field);
    if (!value.is_array()) {
        error = std::string("'") + field + "' must be an array of strings";
        return false;
    }
    std::vector<std::string> items;
    for (const auto& item : value) {
        if (!item.is_string()) {
            error = std::string("'") + field + "' must contain only strings";
            return false;
        }
        items.push_back(item.get<std::string>());
    }
    out = std::move(items);
    return true;
}

bool read_sampling_penalties(const json& object, SamplingPenalties& out,
                             std::string& error) {
    if (!read_sampling_number(object, "repeat_penalty",
                              out.repeat_penalty, 0.0, 0.0, error) ||
        !read_sampling_number(object, "frequency_penalty",
                              out.frequency_penalty, -100.0, 100.0, error) ||
        !read_sampling_number(object, "presence_penalty",
                              out.presence_penalty, -100.0, 100.0, error) ||
        !read_sampling_repeat_last_n(object, out.repeat_last_n, error) ||
        !read_sampling_number(object, "min_p", out.min_p, 0.0, 1.0,
                              error) ||
        !read_sampling_number(object, "typical_p", out.typical_p, 0.0, 1.0,
                              error) ||
        !read_sampling_nonnegative_int(object, "mirostat", out.mirostat,
                                       error) ||
        !read_sampling_nonnegative_int(object, "min_keep", out.min_keep,
                                       error) ||
        !read_sampling_number(object, "mirostat_tau", out.mirostat_tau,
                              0.0, 100.0, error) ||
        !read_sampling_number(object, "mirostat_eta", out.mirostat_eta,
                              0.0, 1.0, error) ||
        !read_sampling_number(object, "top_n_sigma", out.top_n_sigma,
                              -1.0, 100.0, error) ||
        !read_sampling_number(object, "xtc_probability",
                              out.xtc_probability, 0.0, 1.0, error) ||
        !read_sampling_number(object, "xtc_threshold", out.xtc_threshold,
                              0.0, 1.0, error) ||
        !read_sampling_number(object, "dry_multiplier",
                              out.dry_multiplier, 0.0, 100.0, error) ||
        !read_sampling_number(object, "dry_base", out.dry_base, 0.0,
                              100.0, error) ||
        !read_sampling_nonnegative_int(object, "dry_allowed_length",
                                       out.dry_allowed_length, error) ||
        !read_sampling_nonnegative_int(object, "dry_penalty_last_n",
                                       out.dry_penalty_last_n, error) ||
        !read_sampling_string_array(object, "dry_sequence_breakers",
                                    out.dry_sequence_breakers, error)) {
        return false;
    }
    if (out.mirostat && *out.mirostat > 2) {
        error = "'mirostat' must be 0, 1 or 2";
        return false;
    }
    return true;
}

bool read_ollama_sampling(const json& body, std::optional<double>& temperature,
                          std::int32_t& top_k, std::optional<double>& top_p,
                          std::optional<std::uint32_t>& seed,
                          SamplingPenalties& penalties, std::string& error) {
    if (!body.contains("options") || body.at("options").is_null()) return true;
    if (!body.at("options").is_object()) {
        error = "'options' must be an object";
        return false;
    }
    const auto& options = body.at("options");
    if (!read_sampling_number(options, "temperature", temperature, 0.0, 0.0,
                              error) ||
        !read_sampling_top_k(options, top_k, error) ||
        !read_sampling_number(options, "top_p", top_p, 0.0, 1.0, error) ||
        !read_sampling_seed(options, seed, error) ||
        !read_sampling_penalties(options, penalties, error)) {
        return false;
    }
    return true;
}

bool read_openai_sampling(const json& body, std::optional<double>& temperature,
                          std::int32_t& top_k, std::optional<double>& top_p,
                          std::optional<std::uint32_t>& seed,
                          SamplingPenalties& penalties, std::string& error) {
    return read_sampling_number(body, "temperature", temperature, 0.0, 0.0,
                                error) &&
           read_sampling_top_k(body, top_k, error) &&
           read_sampling_number(body, "top_p", top_p, 0.0, 1.0, error) &&
           read_sampling_seed(body, seed, error) &&
           read_sampling_penalties(body, penalties, error);
}

bool read_embedding_inputs(const json& body, bool legacy,
                           std::vector<std::string>& inputs,
                           std::string& error) {
    inputs.clear();
    if (legacy) {
        std::string text;
        bool has_input = false;
        if (!read_string_field(body, "input", has_input, text, error)) {
            return false;
        }
        if (!has_input) {
            std::string prompt;
            bool has_prompt = false;
            if (!read_string_field(body, "prompt", has_prompt, prompt, error)) {
                return false;
            }
            if (has_prompt) {
                has_input = true;
                text = std::move(prompt);
            }
        }
        if (!has_input || text.empty()) {
            error = "input or prompt is required and must be a non-empty string";
            return false;
        }
        inputs.push_back(std::move(text));
        return true;
    }
    if (!body.contains("input") || body.at("input").is_null()) {
        error = "input is required";
        return false;
    }
    const auto& input = body.at("input");
    if (input.is_string()) {
        const std::string text = input.get<std::string>();
        if (text.empty()) {
            error = "input must not be empty";
            return false;
        }
        inputs.push_back(text);
        return true;
    }
    if (!input.is_array()) {
        error = "input must be a string or an array of strings";
        return false;
    }
    if (input.empty()) {
        error = "input must contain at least one string";
        return false;
    }
    for (const auto& item : input) {
        if (!item.is_string() || item.get<std::string>().empty()) {
            error = "input array must contain only non-empty strings";
            return false;
        }
        inputs.push_back(item.get<std::string>());
    }
    return true;
}

bool read_generate_max_tokens(const json& body,
                              std::optional<std::uint32_t>& out,
                              std::string& error) {
    out.reset();
    const auto read_field = [&](const json& object, const char* field) {
        if (!object.contains(field)) {
            return true;
        }
        std::uint32_t value = 0;
        if (!parse_positive_u32(object.at(field), field, value, error)) {
            return false;
        }
        if (out.has_value() && *out != value) {
            error = "conflicting max token fields";
            return false;
        }
        out = value;
        return true;
    };

    if (!read_field(body, "max_tokens") || !read_field(body, "maxTokens")) {
        return false;
    }
    if (body.contains("options")) {
        const auto& options = body.at("options");
        if (!options.is_object()) {
            error = "'options' must be an object";
            return false;
        }
        if (!read_field(options, "num_predict")) {
            return false;
        }
    }
    return true;
}

bool read_chat_messages(const json& body,
                        std::vector<EngineChatMessage>& messages,
                        std::string& error) {
    messages.clear();
    if (!body.contains("messages") || !body.at("messages").is_array()) {
        error = "'messages' is required and must be an array";
        return false;
    }
    const auto& array = body.at("messages");
    if (array.empty()) {
        error = "'messages' must not be empty";
        return false;
    }
    for (std::size_t i = 0; i < array.size(); ++i) {
        const auto& item = array.at(i);
        if (!item.is_object()) {
            error = "messages[" + std::to_string(i) + "] must be an object";
            return false;
        }
        if (!item.contains("role") || !item.at("role").is_string()) {
            error = "messages[" + std::to_string(i) +
                    "].role is required and must be a string";
            return false;
        }
        const std::string role = item.at("role").get<std::string>();
        if (role != "system" && role != "user" && role != "assistant" &&
            role != "tool") {
            error = "messages[" + std::to_string(i) +
                    "].role is not supported: " + role;
            return false;
        }
        const bool has_tool_calls =
            item.contains("tool_calls") && !item.at("tool_calls").is_null() &&
            item.at("tool_calls").is_array() && !item.at("tool_calls").empty();
        const bool content_is_string =
            item.contains("content") && item.at("content").is_string();
        if (!content_is_string &&
            !(role == "assistant" && has_tool_calls &&
              item.contains("content") && item.at("content").is_null())) {
            error = "messages[" + std::to_string(i) +
                    "].content is required and must be a string";
            return false;
        }
        EngineChatMessage message;
        message.role = role;
        if (content_is_string) {
            message.content = item.at("content").get<std::string>();
        }
        if (item.contains("tool_calls") && !item.at("tool_calls").is_null()) {
            if (!item.at("tool_calls").is_array()) {
                error = "messages[" + std::to_string(i) +
                        "].tool_calls must be an array";
                return false;
            }
            for (const auto& call : item.at("tool_calls")) {
                if (!call.is_object() || !call.contains("function") ||
                    !call.at("function").is_object()) {
                    error = "messages[" + std::to_string(i) +
                            "].tool_calls entries must be function objects";
                    return false;
                }
                const auto& function = call.at("function");
                if (!function.contains("name") ||
                    !function.at("name").is_string()) {
                    error = "tool call function.name must be a string";
                    return false;
                }
                EngineToolCall parsed;
                parsed.name = function.at("name").get<std::string>();
                if (call.contains("id") && call.at("id").is_string()) {
                    parsed.id = call.at("id").get<std::string>();
                }
                if (function.contains("arguments")) {
                    const auto& arguments = function.at("arguments");
                    if (arguments.is_string()) {
                        parsed.arguments = arguments.get<std::string>();
                    } else if (!arguments.is_null()) {
                        parsed.arguments = arguments.dump();
                    }
                }
                message.tool_calls.push_back(std::move(parsed));
            }
        }
        if (item.contains("tool_call_id") && item.at("tool_call_id").is_string()) {
            message.tool_call_id = item.at("tool_call_id").get<std::string>();
        }
        if (item.contains("tool_name") && item.at("tool_name").is_string()) {
            message.tool_name = item.at("tool_name").get<std::string>();
        } else if (item.contains("name") && item.at("name").is_string()) {
            message.tool_name = item.at("name").get<std::string>();
        }
        messages.push_back(std::move(message));
    }
    return true;
}

std::string lower_trim(std::string value);

bool read_chat_tools(const json& body, std::vector<EngineChatTool>& tools,
                     int& tool_choice_mode, std::string& tool_choice_name,
                     bool& parallel_tool_calls, std::string& error) {
    tools.clear();
    tool_choice_mode = 0;
    tool_choice_name.clear();
    parallel_tool_calls = false;
    if (body.contains("tools") && !body.at("tools").is_null()) {
        if (!body.at("tools").is_array()) {
            error = "'tools' must be an array";
            return false;
        }
        for (std::size_t i = 0; i < body.at("tools").size(); ++i) {
            const auto& item = body.at("tools").at(i);
            if (!item.is_object() || !item.contains("function") ||
                !item.at("function").is_object()) {
                error = "tools[" + std::to_string(i) +
                        "] must be a function tool object";
                return false;
            }
            const auto& function = item.at("function");
            if (!function.contains("name") || !function.at("name").is_string() ||
                function.at("name").get<std::string>().empty()) {
                error = "tools[" + std::to_string(i) +
                        "].function.name is required and must not be empty";
                return false;
            }
            EngineChatTool tool;
            tool.name = function.at("name").get<std::string>();
            if (function.contains("description") &&
                !function.at("description").is_null()) {
                if (!function.at("description").is_string()) {
                    error = "tools[" + std::to_string(i) +
                            "].function.description must be a string";
                    return false;
                }
                tool.description = function.at("description").get<std::string>();
            }
            tool.parameters = "{}";
            if (function.contains("parameters") &&
                !function.at("parameters").is_null()) {
                if (function.at("parameters").is_string()) {
                    tool.parameters = function.at("parameters").get<std::string>();
                } else if (function.at("parameters").is_object() ||
                           function.at("parameters").is_array()) {
                    tool.parameters = function.at("parameters").dump();
                } else {
                    error = "tools[" + std::to_string(i) +
                            "].function.parameters must be a JSON schema";
                    return false;
                }
            }
            tools.push_back(std::move(tool));
        }
    }
    if (body.contains("tool_choice") && !body.at("tool_choice").is_null()) {
        const auto& choice = body.at("tool_choice");
        if (choice.is_string()) {
            const std::string value = lower_trim(choice.get<std::string>());
            if (value == "auto") {
                tool_choice_mode = 0;
            } else if (value == "required") {
                tool_choice_mode = 1;
            } else if (value == "none") {
                tool_choice_mode = 2;
            } else {
                error = "'tool_choice' must be auto, required, none or a function object";
                return false;
            }
        } else if (choice.is_object() && choice.contains("function") &&
                   choice.at("function").is_object() &&
                   choice.at("function").contains("name") &&
                   choice.at("function").at("name").is_string()) {
            tool_choice_mode = 0;
            tool_choice_name =
                choice.at("function").at("name").get<std::string>();
        } else {
            error = "'tool_choice' must be auto, required, none or a function object";
            return false;
        }
    }
    if (body.contains("parallel_tool_calls") &&
        !body.at("parallel_tool_calls").is_null()) {
        if (!body.at("parallel_tool_calls").is_boolean()) {
            error = "'parallel_tool_calls' must be a boolean";
            return false;
        }
        parallel_tool_calls = body.at("parallel_tool_calls").get<bool>();
    }
    return true;
}

bool read_openai_max_tokens(const json& body,
                            std::optional<std::uint32_t>& out,
                            std::string& error) {
    out.reset();
    for (const char* field : {"max_tokens", "max_completion_tokens"}) {
        if (!body.contains(field)) continue;
        std::uint32_t value = 0;
        if (!parse_positive_u32(body.at(field), field, value, error)) {
            return false;
        }
        if (out.has_value() && *out != value) {
            error = "conflicting max token fields";
            return false;
        }
        out = value;
    }
    return true;
}

bool parse_json_object(const std::string& raw, json& out, std::string& error) {
    if (raw.empty()) {
        error = "request body must be a JSON object";
        return false;
    }
    out = json::parse(raw, nullptr, false);
    if (out.is_discarded()) {
        error = "invalid JSON";
        return false;
    }
    if (!out.is_object()) {
        error = "request body must be a JSON object";
        return false;
    }
    return true;
}

std::string utc_timestamp_value(std::time_t value) {
    static std::mutex clock_mutex;
    std::lock_guard<std::mutex> lock(clock_mutex);
    const std::time_t now = value;
    std::tm utc{};
#if defined(_MSC_VER)
    if (gmtime_s(&utc, &now) != 0) {
        return {};
    }
#else
    const std::tm* converted = std::gmtime(&now);
    if (converted == nullptr) {
        return {};
    }
    utc = *converted;
#endif
    char buffer[32];
    if (std::strftime(buffer, sizeof(buffer), "%Y-%m-%dT%H:%M:%SZ", &utc) == 0) {
        return {};
    }
    return buffer;
}

std::string http_date_value(std::time_t value) {
    static std::mutex clock_mutex;
    std::lock_guard<std::mutex> lock(clock_mutex);
    const std::time_t now = value;
    std::tm utc{};
#if defined(_MSC_VER)
    if (gmtime_s(&utc, &now) != 0) return {};
#else
    const std::tm* converted = std::gmtime(&now);
    if (converted == nullptr) return {};
    utc = *converted;
#endif
    char buffer[64];
    if (std::strftime(buffer, sizeof(buffer),
                      "%a, %d %b %Y %H:%M:%S GMT", &utc) == 0) {
        return {};
    }
    return buffer;
}

bool parse_http_date_value(const std::string& text, std::time_t& out) {
    std::tm tm{};
    std::istringstream input(text);
    input >> std::get_time(&tm, "%a, %d %b %Y %H:%M:%S GMT");
    if (input.fail()) return false;
    const int year = tm.tm_year + 1900;
    const int month = tm.tm_mon + 1;
    const int day = tm.tm_mday;
    if (month < 1 || month > 12 || day < 1 || day > 31) return false;
    const int adjusted_year = year - (month <= 2 ? 1 : 0);
    const int era = (adjusted_year >= 0 ? adjusted_year : adjusted_year - 399) / 400;
    const unsigned year_of_era = static_cast<unsigned>(adjusted_year - era * 400);
    const unsigned day_of_year = (153u * static_cast<unsigned>(month + (month > 2 ? -3 : 9)) + 2u) / 5u +
                                 static_cast<unsigned>(day) - 1u;
    const unsigned day_of_era = year_of_era * 365u + year_of_era / 4u -
                                year_of_era / 100u + day_of_year;
    const std::int64_t days = static_cast<std::int64_t>(era) * 146097 +
                              static_cast<std::int64_t>(day_of_era) - 719468;
    out = static_cast<std::time_t>(days * 86400 +
                                   tm.tm_hour * 3600 + tm.tm_min * 60 +
                                   tm.tm_sec);
    return true;
}

std::string utc_timestamp_offset(std::time_t offset_seconds) {
    return utc_timestamp_value(std::time(nullptr) + offset_seconds);
}

bool env_has_prefix(const std::string& name,
                     const std::vector<std::string>& prefixes) {
    for (const std::string& prefix : prefixes) {
        if (name.rfind(prefix, 0) == 0) return true;
    }
    return false;
}

bool env_name_is_secret(const std::string& name) {
    std::string upper = name;
    std::transform(upper.begin(), upper.end(), upper.begin(),
                   [](unsigned char c) { return static_cast<char>(std::toupper(c)); });
    static const char* markers[] = {"TOKEN", "SECRET", "PASSWORD", "PASSWD",
                                    "API_KEY", "APIKEY", "PRIVATE_KEY"};
    for (const char* marker : markers) {
        if (upper.find(marker) != std::string::npos) return true;
    }
    return false;
}

json env_snapshot_json(std::size_t* count) {
    static const std::vector<std::string> prefixes = {
        "CPPWORKER_", "LLAMA_", "GGML_", "CUDA_", "HF_",
        "APP_", "GIT_", "BUILD_", "BALANCER_"};
    std::map<std::string, std::string> selected;
    auto add = [&](const char* entry) {
        if (entry == nullptr || *entry == '\0') return;
        const std::string text(entry);
        const std::size_t eq = text.find('=');
        if (eq == std::string::npos || eq == 0) return;
        const std::string name = text.substr(0, eq);
        if (!env_has_prefix(name, prefixes)) return;
        const std::string value = text.substr(eq + 1);
        if (env_name_is_secret(name)) {
            selected[name] = "<redacted len=" + std::to_string(value.size()) + ">";
        } else {
            selected[name] = value;
        }
    };
#if defined(_WIN32)
    LPCH block = GetEnvironmentStringsA();
    if (block != nullptr) {
        for (const char* p = block; *p != '\0'; p += std::strlen(p) + 1) add(p);
        FreeEnvironmentStringsA(block);
    }
#else
    extern char** environ;
    for (char** p = environ; p != nullptr && *p != nullptr; ++p) add(*p);
#endif
    if (count != nullptr) *count = selected.size();
    json out = json::object();
    for (const auto& item : selected) out[item.first] = item.second;
    return out;
}

std::string utc_timestamp() {
    return utc_timestamp_value(std::time(nullptr));
}

std::int64_t unix_seconds_now() {
    return static_cast<std::int64_t>(std::time(nullptr));
}

std::string openai_completion_id() {
    static std::atomic<std::uint64_t> counter{0};
    const auto now = std::chrono::duration_cast<std::chrono::nanoseconds>(
                         std::chrono::steady_clock::now().time_since_epoch())
                         .count();
    return "chatcmpl-" + std::to_string(now) + "-" +
           std::to_string(counter.fetch_add(1));
}

std::string openai_text_completion_id() {
    static std::atomic<std::uint64_t> counter{0};
    const auto now = std::chrono::duration_cast<std::chrono::nanoseconds>(
                         std::chrono::steady_clock::now().time_since_epoch())
                         .count();
    return "cmpl-" + std::to_string(now) + "-" +
           std::to_string(counter.fetch_add(1));
}

std::string openai_finish_reason(const std::string& done_reason) {
    if (done_reason == "length") return "length";
    if (done_reason == "tool_calls") return "tool_calls";
    return "stop";
}

std::string generated_tool_call_id(const EngineToolCall& call,
                                   std::size_t index) {
    if (!call.id.empty()) return call.id;
    static std::atomic<std::uint64_t> counter{0};
    return "call_" + std::to_string(counter.fetch_add(1)) + "_" +
           std::to_string(index);
}

json ollama_tool_calls_json(const std::vector<EngineToolCall>& calls) {
    json out = json::array();
    for (std::size_t i = 0; i < calls.size(); ++i) {
        const auto& call = calls[i];
        json item = {{"id", generated_tool_call_id(call, i)},
                     {"type", "function"},
                     {"function", json{{"name", call.name}}}};
        json arguments = json::parse(call.arguments, nullptr, false);
        if (arguments.is_discarded()) arguments = json::object();
        item["function"]["arguments"] = arguments;
        out.push_back(std::move(item));
    }
    return out;
}

json openai_tool_calls_json(const std::vector<EngineToolCall>& calls) {
    json out = json::array();
    for (std::size_t i = 0; i < calls.size(); ++i) {
        const auto& call = calls[i];
        out.push_back(json{
            {"id", generated_tool_call_id(call, i)},
            {"type", "function"},
            {"function", json{{"name", call.name},
                              {"arguments", call.arguments}}},
        });
    }
    return out;
}

std::string strip_leading_chat_markers(std::string text) {
    for (;;) {
        const std::size_t begin = text.find_first_not_of(" \t\r\n");
        if (begin == std::string::npos) return {};
        if (begin > 0) text.erase(0, begin);
        if (text.rfind("<|im_start|>assistant", 0) == 0) {
            text.erase(0, std::string("<|im_start|>assistant").size());
            continue;
        }
        if (text.rfind("<|assistant|>", 0) == 0) {
            text.erase(0, std::string("<|assistant|>").size());
            continue;
        }
        break;
    }
    return text;
}

bool parse_fallback_tool_call(std::string_view block, EngineToolCall& out) {
    const std::string inner = trim_ascii(block);
    if (inner.empty()) return false;
    if (inner.front() == '{') {
        const json parsed = json::parse(inner, nullptr, false);
        if (parsed.is_discarded() || !parsed.is_object()) return false;
        std::string name;
        if (parsed.contains("name") && parsed.at("name").is_string()) {
            name = parsed.at("name").get<std::string>();
        } else if (parsed.contains("function") &&
                   parsed.at("function").is_object() &&
                   parsed.at("function").contains("name") &&
                   parsed.at("function").at("name").is_string()) {
            name = parsed.at("function").at("name").get<std::string>();
        }
        if (name.empty()) return false;
        std::string arguments = "{}";
        const json* args = nullptr;
        if (parsed.contains("arguments")) args = &parsed.at("arguments");
        else if (parsed.contains("parameters")) args = &parsed.at("parameters");
        if (args != nullptr) {
            if (args->is_string()) {
                arguments = args->get<std::string>();
            } else if (!args->is_null()) {
                arguments = args->dump();
            }
        }
        out.name = std::move(name);
        out.arguments = std::move(arguments);
        return true;
    }
    const std::size_t function_pos = inner.find("<function=");
    if (function_pos == std::string::npos) return false;
    const std::size_t name_start = function_pos + 10;
    const std::size_t name_end = inner.find('>', name_start);
    if (name_end == std::string::npos) return false;
    std::string name = trim_ascii(
        std::string_view(inner).substr(name_start, name_end - name_start));
    if (name.empty()) return false;
    json arguments = json::object();
    std::size_t pos = name_end + 1;
    while (true) {
        const std::size_t parameter = inner.find("<parameter=", pos);
        if (parameter == std::string::npos) break;
        const std::size_t key_start = parameter + 11;
        const std::size_t key_end = inner.find('>', key_start);
        if (key_end == std::string::npos) break;
        const std::string key = trim_ascii(
            std::string_view(inner).substr(key_start, key_end - key_start));
        const std::size_t value_start = key_end + 1;
        const std::size_t close = inner.find("</parameter>", value_start);
        if (close == std::string::npos || key.empty()) break;
        arguments[key] = trim_ascii(
            std::string_view(inner).substr(value_start, close - value_start));
        pos = close + 12;
    }
    out.name = std::move(name);
    out.arguments = arguments.dump();
    return true;
}

void apply_fallback_tool_calls(EngineGenerateResult& result) {
    if (result.tool_calls.empty()) {
        FallbackToolCallParseResult parsed =
            parse_fallback_tool_calls(result.text);
        if (parsed.parsed) {
            result.tool_calls = std::move(parsed.tool_calls);
            result.text = std::move(parsed.text);
            result.parsed_chat = false;
            result.reasoning.clear();
        }
    }
    if (!result.tool_calls.empty()) {
        result.done_reason = "tool_calls";
    }
}

void apply_nested_tool_argument_coercion(
    EngineGenerateResult& result, const std::vector<EngineChatTool>& tools) {
    if (result.tool_calls.empty() || tools.empty()) return;
    for (EngineToolCall& call : result.tool_calls) {
        std::string name = call.name;
        std::transform(name.begin(), name.end(), name.begin(), [](unsigned char c) {
            return static_cast<char>(std::tolower(c));
        });
        const EngineChatTool* matched = nullptr;
        for (const EngineChatTool& tool : tools) {
            std::string candidate = tool.name;
            std::transform(candidate.begin(), candidate.end(), candidate.begin(),
                           [](unsigned char c) {
                               return static_cast<char>(std::tolower(c));
                           });
            if (candidate == name) {
                matched = &tool;
                break;
            }
        }
        if (matched == nullptr || matched->parameters.empty()) continue;
        call.arguments =
            coerce_nested_tool_arguments_r1253(call.arguments, matched->parameters);
    }
}

ReasoningSplit parsed_chat_reasoning(const EngineGenerateResult& result) {
    if (result.parsed_chat) {
        ReasoningSplit parsed;
        parsed.reasoning = result.reasoning;
        parsed.content = result.text;
        parsed.has_reasoning = !result.reasoning.empty();
        return parsed;
    }
    return result.prompt_opens_reasoning
               ? split_reasoning_content_implied(result.text)
               : split_reasoning_content(result.text);
}
bool native_reasoning_fallback_enabled();

EngineGenerateResult retry_reasoning_without_thinking(
    EngineService& engine_service, const EngineGenerateRequest& request,
    EngineGenerateResult result, bool* retried = nullptr) {
    if (retried != nullptr) *retried = false;
    if (!native_reasoning_fallback_enabled() || !request.include_reasoning ||
        !result.tool_calls.empty()) {
        return result;
    }
    const ReasoningSplit original = parsed_chat_reasoning(result);
    if (original.reasoning.empty() || !trim_ascii(original.content).empty()) {
        return result;
    }
    EngineGenerateRequest retry = request;
    retry.include_reasoning = false;
    retry.reasoning_budget.reset();
    retry.prompt_opens_reasoning.reset();
    EngineGenerateResult fallback = engine_service.generate(retry);
    if (fallback.status != EngineServiceStatus::ok) return result;
    const ReasoningSplit parsed = parsed_chat_reasoning(fallback);
    if (parsed.reasoning.empty() && trim_ascii(parsed.content).empty() &&
        fallback.tool_calls.empty()) {
        return result;
    }
    fallback.parsed_chat = true;
    fallback.reasoning = original.reasoning;
    if (retried != nullptr) *retried = true;
    return fallback;
}

bool read_openai_stream_usage(const json& body, bool& include_usage,
                              std::string& error) {
    include_usage = true;
    if (!body.contains("stream_options") || body.at("stream_options").is_null()) {
        return true;
    }
    if (!body.at("stream_options").is_object()) {
        error = "'stream_options' must be an object";
        return false;
    }
    const auto& stream_options = body.at("stream_options");
    if (stream_options.contains("include_usage") &&
        !stream_options.at("include_usage").is_null()) {
        if (!stream_options.at("include_usage").is_boolean()) {
            error = "'stream_options.include_usage' must be a boolean";
            return false;
        }
        include_usage = stream_options.at("include_usage").get<bool>();
    }
    return true;
}

std::uint64_t detect_free_ram_bytes() {
    if (const char* override = std::getenv("CPPWORKER_AVAILABLE_RAM_BYTES");
        override != nullptr && override[0] != '\0') {
        try {
            const std::uint64_t value = std::stoull(override);
            if (value > 0) return value;
        } catch (...) {
        }
    }
#if defined(_WIN32)
    MEMORYSTATUSEX status{};
    status.dwLength = sizeof(status);
    if (!GlobalMemoryStatusEx(&status)) return 0;
    return static_cast<std::uint64_t>(status.ullAvailPhys);
#else
    std::ifstream input("/proc/meminfo");
    std::string line;
    while (std::getline(input, line)) {
        const std::string prefix = "MemAvailable:";
        if (line.rfind(prefix, 0) != 0) continue;
        try {
            std::size_t pos = prefix.size();
            while (pos < line.size() &&
                   std::isspace(static_cast<unsigned char>(line[pos]))) {
                ++pos;
            }
            std::size_t end = 0;
            const unsigned long long kb =
                std::stoull(line.substr(pos), &end, 10);
            return static_cast<std::uint64_t>(kb) * 1024ull;
        } catch (...) {
            return 0;
        }
    }
    return 0;
#endif
}

std::uint64_t detect_total_ram_bytes() {
#if defined(_WIN32)
    MEMORYSTATUSEX status{};
    status.dwLength = sizeof(status);
    if (!GlobalMemoryStatusEx(&status)) return 0;
    return static_cast<std::uint64_t>(status.ullTotalPhys);
#else
    std::ifstream input("/proc/meminfo");
    std::string line;
    while (std::getline(input, line)) {
        const std::string prefix = "MemTotal:";
        if (line.rfind(prefix, 0) != 0) continue;
        try {
            std::size_t pos = prefix.size();
            while (pos < line.size() &&
                   std::isspace(static_cast<unsigned char>(line[pos]))) {
                ++pos;
            }
            std::size_t end = 0;
            const unsigned long long kb =
                std::stoull(line.substr(pos), &end, 10);
            return static_cast<std::uint64_t>(kb) * 1024ull;
        } catch (...) {
            return 0;
        }
    }
    return 0;
#endif
}

std::uint64_t detect_total_vram_bytes() {
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    static std::once_flag backend_load_once;
    std::call_once(backend_load_once, [] { ggml_backend_load_all(); });
    std::uint64_t total = 0;
    const std::size_t count = ggml_backend_dev_count();
    for (std::size_t i = 0; i < count; ++i) {
        ggml_backend_dev_t device = ggml_backend_dev_get(i);
        if (device == nullptr ||
            ggml_backend_dev_type(device) != GGML_BACKEND_DEVICE_TYPE_GPU) {
            continue;
        }
        std::size_t free_bytes = 0;
        std::size_t total_bytes = 0;
        ggml_backend_dev_memory(device, &free_bytes, &total_bytes);
        total += total_bytes;
    }
    return total;
#else
    return 0;
#endif
}

std::uint64_t detect_free_vram_bytes() {
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    static std::once_flag backend_load_once;
    std::call_once(backend_load_once, [] { ggml_backend_load_all(); });
    std::uint64_t total = 0;
    const std::size_t count = ggml_backend_dev_count();
    for (std::size_t i = 0; i < count; ++i) {
        ggml_backend_dev_t device = ggml_backend_dev_get(i);
        if (device == nullptr ||
            ggml_backend_dev_type(device) != GGML_BACKEND_DEVICE_TYPE_GPU) {
            continue;
        }
        std::size_t free_bytes = 0;
        std::size_t total_bytes = 0;
        ggml_backend_dev_memory(device, &free_bytes, &total_bytes);
        total += free_bytes;
    }
    return total;
#else
    return 0;
#endif
}

bool read_ollama_format_schema(const json& body, std::string& schema,
                               std::string& error) {
    schema.clear();
    if (!body.contains("format") || body.at("format").is_null()) {
        return true;
    }
    const json& value = body.at("format");
    if (value.is_string()) {
        const std::string text = lower_trim(value.get<std::string>());
        if (text.empty() || text == "text") return true;
        if (text == "json") {
            schema = R"({"type":"object"})";
            return true;
        }
        error = "unsupported 'format': " + text;
        return false;
    }
    if (value.is_object() || value.is_array()) {
        schema = value.dump();
        return true;
    }
    error = "'format' must be \"json\" or a JSON schema";
    return false;
}

bool read_logit_bias(const json& body,
                     std::vector<std::pair<std::int32_t, double>>& out,
                     std::string& error) {
    out.clear();
    if (!body.contains("logit_bias") || body.at("logit_bias").is_null()) {
        return true;
    }
    if (!body.at("logit_bias").is_object()) {
        error = "'logit_bias' must be an object";
        return false;
    }
    for (const auto& [key, value] : body.at("logit_bias").items()) {
        std::int64_t token = -1;
        try {
            std::size_t consumed = 0;
            token = std::stoll(key, &consumed, 10);
            if (consumed != key.size() || token < 0 ||
                token > std::numeric_limits<std::int32_t>::max()) {
                continue;
            }
        } catch (...) {
            continue;
        }
        if (!value.is_number()) {
            error = "'logit_bias' values must be numbers";
            return false;
        }
        double bias = value.get<double>();
        if (!std::isfinite(bias)) continue;
        if (bias < -100.0) bias = -100.0;
        if (bias > 100.0) bias = 100.0;
        if (bias == 0.0) continue;
        out.emplace_back(static_cast<std::int32_t>(token), bias);
    }
    std::sort(out.begin(), out.end(),
              [](const auto& lhs, const auto& rhs) {
                  return lhs.first < rhs.first;
              });
    return true;
}

std::string lower_trim(std::string value);

bool read_openai_response_schema(const json& body, std::string& schema,
                                 std::string& error) {
    schema.clear();
    if (!body.contains("response_format") || body.at("response_format").is_null()) {
        return true;
    }
    if (!body.at("response_format").is_object()) {
        error = "'response_format' must be an object";
        return false;
    }
    const json& format = body.at("response_format");
    if (!format.contains("type") || !format.at("type").is_string()) {
        error = "'response_format.type' must be a string";
        return false;
    }
    const std::string type = lower_trim(format.at("type").get<std::string>());
    if (type == "text") return true;
    if (type == "json_object") {
        schema = R"({"type":"object"})";
        return true;
    }
    if (type == "json_schema") {
        if (!format.contains("json_schema") ||
            !format.at("json_schema").is_object()) {
            error = "'response_format.json_schema' must be an object";
            return false;
        }
        const json& definition = format.at("json_schema");
        if (!definition.contains("schema")) {
            error = "'response_format.json_schema.schema' is required";
            return false;
        }
        if (definition.at("schema").is_object()) {
            schema = definition.at("schema").dump();
            return true;
        }
        if (definition.at("schema").is_string()) {
            const std::string candidate =
                definition.at("schema").get<std::string>();
            const json parsed = json::parse(candidate, nullptr, false);
            if (parsed.is_discarded()) {
                error = "'response_format.json_schema.schema' must be valid JSON";
                return false;
            }
            schema = parsed.dump();
            return true;
        }
        error = "'response_format.json_schema.schema' must be an object or JSON string";
        return false;
    }
    error = "unsupported response_format type: " + type;
    return false;
}

std::string lower_trim(std::string value);

bool read_engine_runtime_options(const json& body, EngineLoadOptions& options,
                                 std::string& error) {
    if (body.contains("flashAttn") && !body.at("flashAttn").is_null()) {
        const auto& value = body.at("flashAttn");
        if (!value.is_number_integer()) {
            error = "'flashAttn' must be an integer (-1 auto, 0 disabled, 1 enabled)";
            return false;
        }
        const std::int64_t value64 = value.get<std::int64_t>();
        if (value64 < -1 || value64 > 1) {
            error = "'flashAttn' must be -1, 0 or 1";
            return false;
        }
        options.flash_attn_type = static_cast<std::int32_t>(value64);
    }
    if (body.contains("useMmap") && !body.at("useMmap").is_null()) {
        if (!body.at("useMmap").is_boolean()) {
            error = "'useMmap' must be a boolean";
            return false;
        }
        options.use_mmap = body.at("useMmap").get<bool>();
    }
    if (body.contains("numa") && !body.at("numa").is_null()) {
        if (!body.at("numa").is_boolean()) {
            error = "'numa' must be a boolean";
            return false;
        }
        options.numa = body.at("numa").get<bool>();
    }
    if (body.contains("enableReasoning") &&
        !body.at("enableReasoning").is_null()) {
        if (!body.at("enableReasoning").is_boolean()) {
            error = "'enableReasoning' must be a boolean";
            return false;
        }
        options.enable_reasoning = body.at("enableReasoning").get<bool>();
    }
    if (body.contains("splitMode") && !body.at("splitMode").is_null()) {
        if (!body.at("splitMode").is_number_integer()) {
            error = "'splitMode' must be an integer (-1 default, 0..3)";
            return false;
        }
        const auto value = body.at("splitMode").get<std::int64_t>();
        if (value < -1 || value > 3) {
            error = "'splitMode' must be -1 or 0..3";
            return false;
        }
        options.split_mode = static_cast<std::int32_t>(value);
    }
    if (body.contains("tensorSplit") && !body.at("tensorSplit").is_null()) {
        if (!body.at("tensorSplit").is_array()) {
            error = "'tensorSplit' must be an array of numbers";
            return false;
        }
        std::vector<float> values;
        for (const auto& item : body.at("tensorSplit")) {
            if (!item.is_number()) {
                error = "'tensorSplit' must contain only numbers";
                return false;
            }
            const double value = item.get<double>();
            if (!std::isfinite(value) || value < 0.0) {
                error = "'tensorSplit' values must be finite and non-negative";
                return false;
            }
            values.push_back(static_cast<float>(value));
        }
        options.tensor_split = std::move(values);
    }
    if (body.contains("kvCacheType") && !body.at("kvCacheType").is_null()) {
        if (!body.at("kvCacheType").is_string()) {
            error = "'kvCacheType' must be a string";
            return false;
        }
        std::string value = lower_trim(body.at("kvCacheType").get<std::string>());
        static const char* allowed[] = {"f32", "f16", "bf16", "f8_e4m3",
                                        "q8_0", "q4_0", "q4_1", "iq4_nl",
                                        "q5_0", "q5_1"};
        bool known = false;
        for (const char* candidate : allowed) {
            if (value == candidate) {
                known = true;
                break;
            }
        }
        if (!known) {
            error = "unsupported 'kvCacheType': " + value;
            return false;
        }
        options.kv_cache_type = value;
    }
    return true;
}

json operator_load_json(const EngineOperatorLoadOptions& options) {
    json out = json::object();
    if (options.n_cpu_moe) out["nCpuMoe"] = *options.n_cpu_moe;
    if (options.moe_cache_mib) out["moeCacheMib"] = *options.moe_cache_mib;
    if (options.moe_cache_cpu_share) {
        out["moeCacheCpuShare"] = *options.moe_cache_cpu_share;
    }
    if (options.mtp) out["mtp"] = *options.mtp;
    if (options.mtp_max_draft) out["mtpMaxDraft"] = *options.mtp_max_draft;
    return out;
}

bool read_operator_load_options(const json& body, EngineLoadOptions& options,
                                std::string& error) {
    if (!body.contains("operatorLoad") || body.at("operatorLoad").is_null()) {
        return true;
    }
    if (!body.at("operatorLoad").is_object()) {
        error = "'operatorLoad' must be an object";
        return false;
    }
    EngineOperatorLoadOptions parsed;
    for (const auto& [key, value] : body.at("operatorLoad").items()) {
        if (value.is_null()) continue;
        if (key == "nCpuMoe") {
            if (!value.is_number_integer()) {
                error = "operatorLoad.nCpuMoe must be an integer";
                return false;
            }
            const auto number = value.get<std::int64_t>();
            if (number < 0 ||
                number > std::numeric_limits<std::int32_t>::max()) {
                error = "operatorLoad.nCpuMoe must be a non-negative 32-bit integer";
                return false;
            }
            parsed.n_cpu_moe = static_cast<std::int32_t>(number);
        } else if (key == "moeCacheMib") {
            if (!value.is_number_integer()) {
                error = "operatorLoad.moeCacheMib must be an integer";
                return false;
            }
            const auto number = value.get<std::int64_t>();
            if (number < 0) {
                error = "operatorLoad.moeCacheMib must be >= 0";
                return false;
            }
            parsed.moe_cache_mib = static_cast<std::uint64_t>(number);
        } else if (key == "moeCacheCpuShare") {
            if (!value.is_number()) {
                error = "operatorLoad.moeCacheCpuShare must be a number";
                return false;
            }
            const double number = value.get<double>();
            if (number < 0.0 || number > 1.0) {
                error = "operatorLoad.moeCacheCpuShare must be in [0,1]";
                return false;
            }
            parsed.moe_cache_cpu_share = number;
        } else if (key == "mtp") {
            if (!value.is_boolean()) {
                error = "operatorLoad.mtp must be a boolean";
                return false;
            }
            parsed.mtp = value.get<bool>();
        } else if (key == "mtpMaxDraft") {
            if (!value.is_number_integer()) {
                error = "operatorLoad.mtpMaxDraft must be an integer";
                return false;
            }
            const auto number = value.get<std::int64_t>();
            if (number < 1 || number > 16 ||
                number > std::numeric_limits<std::int32_t>::max()) {
                error = "operatorLoad: mtpMaxDraft must be in [1,16], got " +
                        std::to_string(number);
                return false;
            }
            parsed.mtp_max_draft = static_cast<std::int32_t>(number);
        } else {
            error = "unsupported operatorLoad field '" + key + "'";
            return false;
        }
    }
    if (parsed.mtp_max_draft) {
        if (!parsed.mtp || !*parsed.mtp) {
            error = "operatorLoad: mtpMaxDraft requires mtp=true";
            return false;
        }
    }
    options.operator_load = std::move(parsed);
    return true;
}

bool read_slot_plan_options(const json& body, EngineLoadOptions& options,
                            std::string& error) {
    if (!body.contains("slotPlan") || body.at("slotPlan").is_null()) return true;
    const auto& plan = body.at("slotPlan");
    if (!plan.is_object()) {
        error = "slotPlan must be an object";
        return false;
    }
    const auto read_int = [&](const json& object, const char* key,
                              std::int64_t& out, bool required) {
        if (!object.contains(key) || object.at(key).is_null()) {
            if (required) {
                error = std::string("slotPlan.") + key + " is required";
                return false;
            }
            return true;
        }
        if (!object.at(key).is_number_integer()) {
            error = std::string("slotPlan.") + key + " must be an integer";
            return false;
        }
        out = object.at(key).get<std::int64_t>();
        return true;
    };
    std::int64_t version = 0;
    std::int64_t total_ctx = 0;
    std::int64_t reserve = 0;
    if (!read_int(plan, "version", version, true) ||
        !read_int(plan, "total_ctx", total_ctx, true) ||
        !read_int(plan, "reserve", reserve, false)) {
        return false;
    }
    if (version != 1) {
        error = "slotPlan.version must be 1";
        return false;
    }
    if (total_ctx <= 0 || total_ctx % 256 != 0) {
        error = "slotPlan.total_ctx must be a positive multiple of 256";
        return false;
    }
    if (reserve < 0 || reserve % 256 != 0) {
        error = "slotPlan.reserve must be a non-negative multiple of 256";
        return false;
    }
    if (!plan.contains("classes") || !plan.at("classes").is_array()) {
        error = "slotPlan.classes must be an array";
        return false;
    }
    if (plan.at("classes").empty()) {
        error = "slotPlan.classes must not be empty";
        return false;
    }
    EngineSlotPlan slot_plan;
    slot_plan.version = static_cast<std::uint32_t>(version);
    slot_plan.total_ctx = static_cast<std::uint32_t>(total_ctx);
    slot_plan.reserve = static_cast<std::uint32_t>(reserve);
    std::uint64_t reserved = static_cast<std::uint64_t>(reserve);
    std::int64_t max_ctx = 0;
    for (std::size_t index = 0; index < plan.at("classes").size(); ++index) {
        const auto& cls = plan.at("classes").at(index);
        const std::string prefix =
            "slotPlan.classes[" + std::to_string(index) + "]";
        if (!cls.is_object()) {
            error = prefix + " must be an object";
            return false;
        }
        if (!cls.contains("name") || !cls.at("name").is_string() ||
            cls.at("name").get<std::string>().empty()) {
            error = prefix + ".name is required";
            return false;
        }
        std::int64_t count = 0;
        std::int64_t ctx = 0;
        if (!read_int(cls, "count", count, true) ||
            !read_int(cls, "ctx", ctx, true)) {
            return false;
        }
        if (count < 1) {
            error = prefix + ".count must be >= 1";
            return false;
        }
        if (ctx <= 0 || ctx % 256 != 0 || ctx > total_ctx) {
            error = prefix + ".ctx must be a positive multiple of 256 and <= total_ctx";
            return false;
        }
        const std::uint64_t requested =
            static_cast<std::uint64_t>(count) * static_cast<std::uint64_t>(ctx);
        if (requested > static_cast<std::uint64_t>(total_ctx) ||
            reserved > static_cast<std::uint64_t>(total_ctx) -
                           requested) {
            error = "slotPlan classes and reserve exceed total_ctx";
            return false;
        }
        reserved += requested;
        max_ctx = std::max(max_ctx, ctx);
        slot_plan.classes.push_back(EngineSlotPlanClass{
            cls.at("name").get<std::string>(),
            static_cast<std::uint32_t>(count),
            static_cast<std::uint32_t>(ctx)});
    }
    if (plan.contains("policy") && !plan.at("policy").is_null()) {
        if (!plan.at("policy").is_string()) {
            error = "slotPlan.policy must be a string";
            return false;
        }
        const std::string policy = plan.at("policy").get<std::string>();
        if (!policy.empty() && policy != "best_fit_no_spill") {
            error = "slotPlan.policy is unsupported";
            return false;
        }
    }
    slot_plan.policy =
        plan.contains("policy") && plan.at("policy").is_string()
            ? plan.at("policy").get<std::string>()
            : std::string{};
    options.slot_plan = std::move(slot_plan);
    // The native scheduler still has one active slot. A multi-class plan is
    // accepted for profile/card parity, but the single context is sized to
    // the largest class; parallel slot scheduling remains open.
    options.n_ctx = static_cast<std::uint32_t>(max_ctx);
    options.n_seq_max = 1;
    return true;
}

bool read_load_options_body(const json& body, EngineLoadOptions& options,
                            std::string& error) {
    if (body.contains("gpuLayers")) {
        const auto& value = body.at("gpuLayers");
        if (!value.is_number_integer()) {
            error = "'gpuLayers' must be an integer";
            return false;
        }
        const std::int64_t requested = value.get<std::int64_t>();
        if (requested < std::numeric_limits<std::int32_t>::min() ||
            requested > std::numeric_limits<std::int32_t>::max()) {
            error = "'gpuLayers' is out of range";
            return false;
        }
        options.n_gpu_layers = static_cast<std::int32_t>(requested);
    }
    const auto read_positive_option = [&](const char* field,
                                          std::optional<std::uint32_t>& out) {
        if (!body.contains(field)) return true;
        std::uint32_t value = 0;
        if (!parse_positive_u32(body.at(field), field, value, error)) {
            return false;
        }
        out = value;
        return true;
    };
    if (!read_positive_option("contextSize", options.n_ctx) ||
        !read_positive_option("contextPerSeq", options.n_ctx) ||
        !read_positive_option("batchSize", options.n_batch) ||
        !read_positive_option("parallel", options.n_seq_max)) {
        return false;
    }
    if (body.contains("contextSize") && body.contains("contextPerSeq")) {
        error = "'contextSize' and 'contextPerSeq' are mutually exclusive";
        return false;
    }
    if (body.contains("contextPerSeq")) {
        const std::uint64_t parallel =
            body.contains("parallel") ? options.n_seq_max.value_or(1) : 1;
        const std::uint64_t product =
            static_cast<std::uint64_t>(*options.n_ctx) * parallel;
        const std::uint64_t padded = ((product + 255) / 256) * 256;
        if (padded > std::numeric_limits<std::uint32_t>::max()) {
            error = "contextPerSeq * parallel is out of range";
            return false;
        }
        options.n_ctx = static_cast<std::uint32_t>(padded);
    }
    if (body.contains("nThreads")) {
        const auto& value = body.at("nThreads");
        if (!value.is_number_integer()) {
            error = "'nThreads' must be an integer";
            return false;
        }
        const std::int64_t requested = value.get<std::int64_t>();
        if (requested < 0 ||
            requested > std::numeric_limits<std::int32_t>::max()) {
            error = "'nThreads' must be a non-negative 32-bit integer";
            return false;
        }
        options.n_threads = static_cast<std::int32_t>(requested);
    }
    if (!read_engine_runtime_options(body, options, error) ||
        !read_operator_load_options(body, options, error)) {
        return false;
    }
    if (!read_slot_plan_options(body, options, error)) return false;
    return true;
}

void merge_operator_load_options(EngineOperatorLoadOptions& target,
                                 const EngineOperatorLoadOptions& override) {
    if (override.n_cpu_moe) target.n_cpu_moe = override.n_cpu_moe;
    if (override.moe_cache_mib) target.moe_cache_mib = override.moe_cache_mib;
    if (override.moe_cache_cpu_share) {
        target.moe_cache_cpu_share = override.moe_cache_cpu_share;
    }
    if (override.mtp) target.mtp = override.mtp;
    if (override.mtp_max_draft) target.mtp_max_draft = override.mtp_max_draft;
}

bool set_process_env_value(const char* name, const std::string& value) {
#if defined(_WIN32)
    return _putenv_s(name, value.c_str()) == 0;
#else
    return setenv(name, value.c_str(), 1) == 0;
#endif
}

std::string request_header_value(const Request& request, const char* name) {
    const auto it = request.find(name);
    if (it == request.end()) return {};
    return std::string(it->value());
}

std::string lower_trim(std::string value) {
    std::size_t begin = 0;
    while (begin < value.size() &&
           std::isspace(static_cast<unsigned char>(value[begin]))) {
        ++begin;
    }
    std::size_t end = value.size();
    while (end > begin &&
           std::isspace(static_cast<unsigned char>(value[end - 1]))) {
        --end;
    }
    value = value.substr(begin, end - begin);
    std::transform(value.begin(), value.end(), value.begin(),
                   [](unsigned char c) {
                       return static_cast<char>(std::tolower(c));
                   });
    return value;
}

bool native_mtp_feature_enabled() {
    const char* env = std::getenv("CPPWORKER_ENABLE_MTP");
    if (env == nullptr) return false;
    const std::string value = lower_trim(env);
    return value == "1" || value == "true";
}

bool native_tools_thinking_echo(bool client_echo) {
    const char* raw = std::getenv("CPPWORKER_TOOLS_THINKING");
    if (raw == nullptr) return client_echo;
    const std::string mode = lower_trim(raw);
    if (mode.empty() || mode == "auto") return client_echo;
    if (mode == "on" || mode == "1" || mode == "true" || mode == "yes") {
        return true;
    }
    if (mode == "off" || mode == "0" || mode == "false" || mode == "no") {
        return false;
    }
    return client_echo;
}

bool native_tools_stream_content_enabled() {
    const char* raw = std::getenv("CPPWORKER_TOOLS_STREAM_CONTENT");
    if (raw == nullptr) return true;
    const std::string value = lower_trim(raw);
    return !(value == "0" || value == "off" || value == "false" || value == "no");
}

bool native_operator_load_shadow_enabled() {
    const char* raw = std::getenv("CPPWORKER_OPERATOR_LOAD_SHADOW");
    if (raw == nullptr) return false;
    const std::string value = lower_trim(raw);
    return value == "1" || value == "true" || value == "yes" || value == "on";
}

std::uint32_t native_max_n_ctx_cap() {
    const char* raw = std::getenv("CPPWORKER_MAX_N_CTX");
    if (raw == nullptr) return 0;
    const std::string text = lower_trim(raw);
    if (text.empty()) return 0;
    std::size_t used = 0;
    try {
        const unsigned long value = std::stoul(text, &used, 10);
        if (used != text.size() || value == 0 || value > 0xffffffffUL) return 0;
        return static_cast<std::uint32_t>(value);
    } catch (...) {
        return 0;
    }
}

void apply_max_n_ctx_cap(EngineLoadOptions& options,
                         const CppWorkerEngineConfig& config) {
    const std::uint32_t cap = native_max_n_ctx_cap();
    if (cap == 0 || !options.n_ctx) return;
    const std::uint32_t parallel = options.n_seq_max.value_or(config.n_seq_max);
    const std::uint64_t limit =
        static_cast<std::uint64_t>(cap) * std::max<std::uint32_t>(parallel, 1);
    if (*options.n_ctx > limit) options.n_ctx = static_cast<std::uint32_t>(limit);
}

bool native_env_flag_default_true(const char* name) {
    const char* env = std::getenv(name);
    if (env == nullptr) return true;
    const std::string value = lower_trim(env);
    if (value.empty()) return true;
    return !(value == "0" || value == "false" || value == "off");
}

std::string hf_bearer_token(const Request& request) {
    std::string token = request_header_value(request, "X-HF-Token");
    if (!token.empty()) return token;
    token = request_header_value(request, "Authorization");
    constexpr const char kBearer[] = "Bearer ";
    if (token.rfind(kBearer, 0) == 0) {
        token.erase(0, sizeof(kBearer) - 1);
    }
    return token;
}

bool hf_weight_file(const std::string& path) {
    const std::size_t dot = path.rfind('.');
    if (dot == std::string::npos) return false;
    const std::string extension = lower_trim(path.substr(dot));
    return extension == ".gguf" || extension == ".safetensors" ||
           extension == ".sft" || extension == ".ckpt";
}

std::string hf_weight_format(const std::string& path) {
    const std::size_t dot = path.rfind('.');
    if (dot == std::string::npos) return {};
    return lower_trim(path.substr(dot + 1));
}

std::string hf_quantization(const std::string& path) {
    const std::size_t slash = path.rfind('/');
    std::string name =
        slash == std::string::npos ? path : path.substr(slash + 1);
    std::transform(name.begin(), name.end(), name.begin(),
                   [](unsigned char ch) {
                       return static_cast<char>(std::toupper(ch));
                   });
    for (std::size_t i = 0; i < name.size(); ++i) {
        const bool start_iq =
            name[i] == 'I' && i + 1 < name.size() && name[i + 1] == 'Q';
        const bool start_q = name[i] == 'Q' && i + 1 < name.size() &&
                             std::isdigit(
                                 static_cast<unsigned char>(name[i + 1]));
        const bool start_f = name[i] == 'F' && i + 1 < name.size() &&
                             std::isdigit(
                                 static_cast<unsigned char>(name[i + 1]));
        const bool start_b = name[i] == 'B' && i + 1 < name.size() &&
                             name[i + 1] == 'F';
        if (!start_iq && !start_q && !start_f && !start_b) {
            continue;
        }
        std::size_t end = i;
        bool has_digit = false;
        while (end < name.size() &&
               (std::isalnum(static_cast<unsigned char>(name[end])) ||
                name[end] == '_')) {
            has_digit = has_digit ||
                        std::isdigit(static_cast<unsigned char>(name[end]));
            ++end;
        }
        std::string token = name.substr(i, end - i);
        const bool prefix_ok = token.rfind("Q", 0) == 0 ||
                               token.rfind("IQ", 0) == 0 ||
                               token.rfind("F", 0) == 0 ||
                               token.rfind("BF", 0) == 0;
        if (has_digit && prefix_ok && token.size() <= 12) return token;
        if (end > i) i = end - 1;
    }
    return {};
}

std::string hf_model_path(const std::string& model_id) {
    std::string encoded = hf_url_encode(model_id);
    std::size_t position = 0;
    while ((position = encoded.find("%2F", position)) != std::string::npos) {
        encoded.replace(position, 3, "/");
        ++position;
    }
    return encoded;
}

json hf_file_json(const std::string& path, std::int64_t size) {
    const std::string format = hf_weight_format(path);
    return json{{"path", path},
                {"sizeBytes", size},
                {"isGGUF", format == "gguf"},
                {"quantization", hf_quantization(path)},
                {"format", format}};
}

std::string hf_choose_recommended(const json& files) {
    if (!files.is_array() || files.empty()) return {};
    static constexpr const char* kPriority[] = {
        "Q4_K_M", "Q4_K_S", "Q5_K_M", "Q5_K_S", "Q6_K", "Q8_0",
        "Q4_0",   "Q3_K_M", "Q2_K",   "MXFP4_MOE", "F16", "BF16"};
    for (const char* quant : kPriority) {
        for (const auto& file : files) {
            if (file.value("quantization", std::string{}) == quant) {
                return file.value("path", std::string{});
            }
        }
    }
    return files.front().value("path", std::string{});
}

std::string hf_next_cursor(const std::string& link_header) {
    const std::size_t next = link_header.find("rel=\"next\"");
    if (next == std::string::npos) return {};
    const std::size_t open = link_header.rfind('<', next);
    if (open == std::string::npos) return {};
    const std::size_t cursor = link_header.find("cursor=", open);
    if (cursor == std::string::npos || cursor > next) return {};
    const std::size_t begin = cursor + 7;
    const std::size_t end = link_header.find_first_of("&>", begin);
    if (end == std::string::npos || end == begin) return {};
    return link_header.substr(begin, end - begin);
}

bool hf_fetch_files(const std::string& model_id, const std::string& revision,
                    const std::string& token, json& files,
                    std::uint64_t& total_size, bool& has_gguf,
                    std::string& error) {
    std::vector<json> entries;
    total_size = 0;
    has_gguf = false;
    std::string cursor;
    for (int page = 0; page < 10; ++page) {
        std::string url = hf_endpoint() + "/api/models/" +
                          hf_model_path(model_id) + "/tree/" +
                          hf_url_encode(revision) + "?recursive=true";
        if (!cursor.empty()) {
            url += "&cursor=" + cursor;
        }
        const HfHttpResponse response = hf_http_get(url, token);
        if (!response.ok) {
            if (page == 0) {
                error = response.error;
                return false;
            }
            break;
        }
        json tree;
        try {
            tree = json::parse(response.body);
        } catch (const std::exception& parse_error) {
            if (page == 0) {
                error = std::string("invalid HF tree response: ") +
                        parse_error.what();
                return false;
            }
            break;
        }
        if (!tree.is_array()) {
            if (page == 0) {
                error = "HF tree response is not an array";
                return false;
            }
            break;
        }
        for (const auto& item : tree) {
            if (!item.is_object()) continue;
            const std::string type = item.value("type", std::string{});
            if (type != "file") continue;
            const std::string path = item.value("path", std::string{});
            if (path.empty() || !hf_weight_file(path)) continue;
            std::int64_t size = 0;
            if (item.contains("size") && item.at("size").is_number()) {
                try {
                    size = item.at("size").get<std::int64_t>();
                } catch (...) {
                    size = 0;
                }
            }
            total_size +=
                static_cast<std::uint64_t>(std::max<std::int64_t>(0, size));
            has_gguf = has_gguf || hf_weight_format(path) == "gguf";
            entries.push_back(hf_file_json(path, size));
        }
        cursor = hf_next_cursor(response.link);
        if (cursor.empty()) break;
    }
    std::sort(entries.begin(), entries.end(), [](const json& left,
                                                  const json& right) {
        return left.value("sizeBytes", std::int64_t{0}) <
               right.value("sizeBytes", std::int64_t{0});
    });
    files = json::array();
    for (auto& entry : entries) files.push_back(std::move(entry));
    error.clear();
    return true;
}

json hf_progress_json(const HfDownloadProgress& progress) {
    json out{{"modelId", progress.model_id},
             {"filename", progress.filename},
             {"totalBytes", progress.total_bytes},
             {"downloaded", progress.downloaded},
             {"progressPct", progress.progress_pct},
             {"speedBps", progress.speed_bps},
             {"status", progress.status},
             {"startedAt", progress.started_at},
             {"resumable", progress.resumable}};
    if (!progress.error_message.empty()) {
        out["errorMessage"] = progress.error_message;
    }
    if (!progress.completed_at.empty()) {
        out["completedAt"] = progress.completed_at;
    }
    if (!progress.temp_path.empty()) out["tempPath"] = progress.temp_path;
    if (!progress.final_path.empty()) out["finalPath"] = progress.final_path;
    if (progress.resumed_from > 0) {
        out["resumedFrom"] = progress.resumed_from;
    }
    return out;
}

json hf_orphan_json(const HfOrphanFile& orphan) {
    return json{{"path", orphan.path},
                {"filename", orphan.filename},
                {"size", orphan.size},
                {"modified", orphan.modified}};
}

// Mirrors cmd/cppworker's thinkEnabledFromRaw: null/absent/invalid means
// "client did not specify"; string modes low/medium/high enable reasoning.
bool think_enabled_from_value(const json& value, bool& enabled) {
    if (value.is_null()) return false;
    if (value.is_boolean()) {
        enabled = value.get<bool>();
        return true;
    }
    if (value.is_string()) {
        const std::string mode = lower_trim(value.get<std::string>());
        if (mode.empty() || mode == "false" || mode == "none" ||
            mode == "off") {
            enabled = false;
        } else {
            enabled = true;
        }
        return true;
    }
    return false;
}

bool bool_from_json_value(const json& value, bool& enabled) {
    if (value.is_boolean()) {
        enabled = value.get<bool>();
        return true;
    }
    if (value.is_string()) {
        const std::string mode = lower_trim(value.get<std::string>());
        if (mode == "true" || mode == "1" || mode == "on" || mode == "yes") {
            enabled = true;
            return true;
        }
        if (mode == "false" || mode == "0" || mode == "off" ||
            mode == "no" || mode == "none") {
            enabled = false;
            return true;
        }
    }
    return false;
}

bool openai_include_reasoning(const json& body, bool& include,
                              std::string& error) {
    include = false;
    bool enabled = true;
    if (body.contains("think")) {
        if (!think_enabled_from_value(body.at("think"), enabled)) {
            // Invalid values are treated as absent by Go.
        } else {
            include = enabled;
            return true;
        }
    }
    if (body.contains("chat_template_kwargs") &&
        body.at("chat_template_kwargs").is_object()) {
        const auto& kwargs = body.at("chat_template_kwargs");
        if (kwargs.contains("enable_thinking") &&
            bool_from_json_value(kwargs.at("enable_thinking"), enabled)) {
            include = enabled;
            return true;
        }
    }
    if (body.contains("reasoning_effort")) {
        const auto& effort = body.at("reasoning_effort");
        if (effort.is_string()) {
            const std::string mode = lower_trim(effort.get<std::string>());
            if (mode == "none" || mode == "minimal") {
                include = false;
                return true;
            }
            if (mode == "low" || mode == "medium" || mode == "high") {
                include = true;
                return true;
            }
        }
    }
    (void)error;
    return true;
}

bool read_reasoning_budget(const json& body, std::optional<int>& out,
                          std::string& error) {
    if (!body.contains("reasoning_budget") ||
        body.at("reasoning_budget").is_null()) {
        return true;
    }
    const auto& field = body.at("reasoning_budget");
    if (!field.is_number_integer()) {
        error = "'reasoning_budget' must be an integer";
        return false;
    }
    const std::int64_t value = field.get<std::int64_t>();
    if (value < std::numeric_limits<int>::min() ||
        value > std::numeric_limits<int>::max()) {
        error = "'reasoning_budget' is out of range";
        return false;
    }
    out = static_cast<int>(value);
    return true;
}

std::string hex_bytes(const unsigned char* data, std::size_t size) {
    static constexpr char kHex[] = "0123456789abcdef";
    std::string out;
    out.reserve(size * 2);
    for (std::size_t i = 0; i < size; ++i) {
        out.push_back(kHex[(data[i] >> 4) & 0x0f]);
        out.push_back(kHex[data[i] & 0x0f]);
    }
    return out;
}

std::string model_digest(const std::string& path, const std::string& name,
                         std::uint64_t size_bytes) {
    if (path.empty() && name.empty()) return {};
    sha256_t hash;
    sha256_init(&hash);
    sha256_update(&hash, reinterpret_cast<const unsigned char*>(path.data()),
                  path.size());
    const unsigned char separator = 0;
    sha256_update(&hash, &separator, 1);
    sha256_update(&hash, reinterpret_cast<const unsigned char*>(name.data()),
                  name.size());
    sha256_update(&hash, &separator, 1);
    const std::string size_text = std::to_string(size_bytes);
    sha256_update(&hash,
                  reinterpret_cast<const unsigned char*>(size_text.data()),
                  size_text.size());
    unsigned char digest[SHA256_DIGEST_SIZE] = {};
    sha256_final(&hash, digest);
    return "sha256:" + hex_bytes(digest, sizeof(digest));
}

std::string history_compact_mode() {
    const char* raw = std::getenv("CPPWORKER_HISTORY_COMPACT");
    if (raw == nullptr) return "auto";
    const std::string value = lower_trim(raw);
    if (value == "on" || value == "1" || value == "true" ||
        value == "yes" || value == "enabled") {
        return "on";
    }
    if (value == "off" || value == "0" || value == "false" ||
        value == "no" || value == "disabled") {
        return "off";
    }
    return "auto";
}

bool history_compact_enabled() {
    // Native has no prefix-reuse observation, so auto is the safe
    // no-compaction mode; operators can force it with "on".
    return history_compact_mode() == "on";
}

bool native_reasoning_fallback_enabled() {
    const char* raw = std::getenv(
        "CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING");
    if (raw == nullptr) return true;
    std::string value = lower_trim(raw);
    return !(value == "0" || value == "false" || value == "off" ||
             value == "no");
}

bool history_anchor_key(const std::string& key) {
    std::string lower = key;
    std::transform(lower.begin(), lower.end(), lower.begin(), [](unsigned char c) {
        return static_cast<char>(std::tolower(c));
    });
    return lower == "path" || lower == "file_path" || lower == "filepath" ||
           lower == "filename" || lower == "name" || lower == "url" ||
           lower == "query" || lower == "command" || lower == "commands";
}

std::string history_body_digest(const std::string& body) {
    unsigned char digest[SHA256_DIGEST_SIZE] = {};
    sha256_hash(digest, reinterpret_cast<const unsigned char*>(body.data()),
                body.size());
    return "[тело аргумента было передано инструменту: " +
           std::to_string(body.size()) + " символов, sha256=" +
           hex_bytes(digest, 4) + "]";
}

bool compact_json_value(json& value, int depth, bool anchor) {
    if (depth > 6) return false;
    if (value.is_string()) {
        if (anchor) return false;
        const std::string text = value.get<std::string>();
        if (text.size() <= 1200) return false;
        value = history_body_digest(text);
        return true;
    }
    bool changed = false;
    if (value.is_object()) {
        for (auto& [key, item] : value.items()) {
            const bool item_anchor = history_anchor_key(key);
            if (item.is_string()) {
                if (!item_anchor && item.get<std::string>().size() > 1200) {
                    item = history_body_digest(item.get<std::string>());
                    changed = true;
                }
            } else if (compact_json_value(item, depth + 1, item_anchor)) {
                changed = true;
            }
        }
    } else if (value.is_array()) {
        for (auto& item : value) {
            if (item.is_string()) {
                if (item.get<std::string>().size() > 1200) {
                    item = history_body_digest(item.get<std::string>());
                    changed = true;
                }
            } else if (compact_json_value(item, depth + 1, false)) {
                changed = true;
            }
        }
    }
    return changed;
}

std::string compact_tool_arguments(const std::string& raw) {
    if (raw.empty()) return raw;
    json parsed = json::parse(raw, nullptr, false);
    if (parsed.is_discarded()) return raw;
    if (parsed.is_string()) {
        const std::string inner_text = parsed.get<std::string>();
        json inner = json::parse(inner_text, nullptr, false);
        if (inner.is_discarded()) return raw;
        if (!compact_json_value(inner, 0, false)) return raw;
        return json(inner.dump()).dump();
    }
    if (!compact_json_value(parsed, 0, false)) return raw;
    return parsed.dump();
}

void apply_history_compaction(std::vector<EngineChatMessage>& messages) {
    if (!history_compact_enabled() || messages.empty()) return;
    int keep_from = -1;
    for (int i = static_cast<int>(messages.size()) - 1; i >= 0; --i) {
        std::string role = messages[static_cast<std::size_t>(i)].role;
        std::transform(role.begin(), role.end(), role.begin(), [](unsigned char c) {
            return static_cast<char>(std::tolower(c));
        });
        if (role == "user") {
            keep_from = i;
            break;
        }
    }
    if (keep_from <= 0) return;
    for (int i = 0; i < keep_from; ++i) {
        EngineChatMessage& message = messages[static_cast<std::size_t>(i)];
        if (message.role != "assistant" || message.tool_calls.empty()) continue;
        for (EngineToolCall& call : message.tool_calls) {
            call.arguments = compact_tool_arguments(call.arguments);
        }
    }
}

int native_tool_loop_limit() {
    const char* raw = std::getenv("CPPWORKER_TOOL_LOOP_LIMIT");
    if (raw == nullptr) return 3;
    try {
        const int value = std::stoi(lower_trim(raw));
        if (value < 0) return 3;
        return value;
    } catch (...) {
        return 3;
    }
}

struct ToolLoopState {
    std::string signature;
    int count = 0;
    std::chrono::steady_clock::time_point updated;
};

std::mutex g_tool_loop_mutex;
std::map<std::string, ToolLoopState> g_tool_loop_states;

std::string tool_loop_signature(const std::string& name,
                                const std::string& arguments) {
    std::string normalized = arguments;
    json parsed = json::parse(arguments, nullptr, false);
    if (!parsed.is_discarded()) normalized = parsed.dump();
    std::string material = name;
    material.push_back('\0');
    material += normalized;
    unsigned char digest[SHA256_DIGEST_SIZE] = {};
    sha256_hash(digest,
                reinterpret_cast<const unsigned char*>(material.data()),
                material.size());
    return name + ":" + hex_bytes(digest, 6);
}

bool apply_tool_loop_guard(EngineGenerateResult& result,
                           const EngineGenerateRequest& request,
                           const std::string& model) {
    const int limit = native_tool_loop_limit();
    if (limit <= 0 || result.tool_calls.empty()) return false;
    const std::string key =
        model + '\0' + (request.session_id.empty() ? std::string()
                                                    : request.session_id);
    const auto now = std::chrono::steady_clock::now();
    std::lock_guard<std::mutex> lock(g_tool_loop_mutex);
    for (auto it = g_tool_loop_states.begin(); it != g_tool_loop_states.end();) {
        if (now - it->second.updated > std::chrono::minutes(30)) {
            it = g_tool_loop_states.erase(it);
        } else {
            ++it;
        }
    }
    if (g_tool_loop_states.size() > 64 && !g_tool_loop_states.empty()) {
        auto oldest = g_tool_loop_states.begin();
        for (auto it = g_tool_loop_states.begin(); it != g_tool_loop_states.end();
             ++it) {
            if (it->second.updated < oldest->second.updated) oldest = it;
        }
        g_tool_loop_states.erase(oldest);
    }
    ToolLoopState& state = g_tool_loop_states[key];
    for (const EngineToolCall& call : result.tool_calls) {
        const std::string signature = tool_loop_signature(call.name, call.arguments);
        if (signature == state.signature) {
            ++state.count;
        } else {
            state.signature = signature;
            state.count = 1;
        }
        state.updated = now;
        if (state.count > limit) {
            result.tool_calls.clear();
            const std::string tool_name =
                call.name.empty() ? std::string("tool") : call.name;
            result.text =
                "Инструмент «" + tool_name +
                "» вызван с теми же аргументами " +
                std::to_string(limit) +
                " раза подряд; следующая попытка остановлена. Результат не "
                "изменится, дальнейшие вызовы остановлены. Измените аргументы, "
                "выберите другой способ проверки или завершите ответ объяснением.";
            result.done_reason = "stop";
            result.parsed_chat = true;
            return true;
        }
    }
    return false;
}

std::time_t file_modified_time(const std::string& path) {
    std::error_code error;
    const auto file_time =
        std::filesystem::last_write_time(path, error);
    if (error) return 0;
    const auto system_time =
        std::chrono::time_point_cast<std::chrono::system_clock::duration>(
            file_time - std::filesystem::file_time_type::clock::now() +
            std::chrono::system_clock::now());
    return std::chrono::system_clock::to_time_t(system_time);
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
    const std::string total_text =
        stem.substr(pos + marker.size(), 5);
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
    if (base.size() < 5 ||
        base.substr(base.size() - 5) != ".gguf") {
        base += ".gguf";
    }
    return true;
}

std::string quantization_from_path(const std::string& path) {
    if (path.empty()) return {};
    std::string base = path;
    const std::size_t slash = base.find_last_of("/\\");
    if (slash != std::string::npos) base = base.substr(slash + 1);
    if (base.size() >= 5) {
        std::string lower = base;
        std::transform(lower.begin(), lower.end(), lower.begin(),
                       [](unsigned char c) { return static_cast<char>(std::tolower(c)); });
        if (lower.substr(lower.size() - 5) == ".gguf") base.resize(base.size() - 5);
    }
    if (base.empty()) return {};
    std::vector<std::string> parts;
    std::size_t start = 0;
    while (true) {
        const std::size_t dash = base.find('-', start);
        parts.push_back(base.substr(start, dash == std::string::npos
                                               ? std::string::npos
                                               : dash - start));
        if (dash == std::string::npos) break;
        start = dash + 1;
    }
    static const std::regex standard(
        R"(^(I?Q)(\d+)(_(K_[SML]|K|0|1|S|M|L|XS|XXS))?$)");
    static const std::regex compressed(
        R"(^(I?Q)(\d+)(KM|KS|KL|0|1|S|M|L|XS|XXS|K)$)");
    static const std::regex float_quant(R"(^(F|BF|FP)(\d+)$)");
    const std::size_t n = parts.size();
    std::vector<std::string> candidates;
    if (n >= 3) {
        candidates.push_back(parts[n - 3] + "_" + parts[n - 2] + "_" + parts[n - 1]);
        candidates.push_back(parts[n - 3] + parts[n - 2] + parts[n - 1]);
    }
    if (n >= 2) {
        candidates.push_back(parts[n - 2] + "_" + parts[n - 1]);
        candidates.push_back(parts[n - 2] + parts[n - 1]);
    }
    candidates.push_back(parts[n - 1]);
    for (const auto& candidate : candidates) {
        std::string upper = candidate;
        std::transform(upper.begin(), upper.end(), upper.begin(),
                       [](unsigned char c) { return static_cast<char>(std::toupper(c)); });
        std::smatch match;
        if (std::regex_match(upper, match, float_quant)) {
            return match[1].str() == "FP" ? "F" + match[2].str()
                                          : match[1].str() + match[2].str();
        }
        if (std::regex_match(upper, match, standard)) {
            return match[1].str() + match[2].str() + match[3].str();
        }
        if (std::regex_match(upper, match, compressed)) {
            const std::string prefix = match[1].str();
            const std::string bits = match[2].str();
            const std::string suffix = match[3].str();
            if (suffix == "KM") return prefix + bits + "_K_M";
            if (suffix == "KS") return prefix + bits + "_K_S";
            if (suffix == "KL") return prefix + bits + "_K_L";
            if (suffix == "K") return prefix + bits + "_K";
            if (suffix == "XS" || suffix == "XXS") return prefix + bits + "_" + suffix;
            return prefix + bits + "_" + suffix;
        }
    }
    return {};
}

std::string parameter_size_string(std::uint32_t n_layers,
                                  std::uint32_t n_embd) {
    if (n_layers == 0 || n_embd == 0) return "unknown";
    const double billions =
        12.0 * static_cast<double>(n_layers) * static_cast<double>(n_embd) *
        static_cast<double>(n_embd) / 1.0e9;
    if (billions < 0.05) return "unknown";
    char buffer[32];
    std::snprintf(buffer, sizeof(buffer), "%.1fB", billions);
    return buffer;
}

struct TextStats {
    std::uint64_t chars = 0;
    std::uint64_t tokens = 0;
};

TextStats estimate_text_stats(const std::string& text) {
    std::uint64_t chars = 0;
    std::uint64_t compressible = 0;
    for (std::size_t i = 0; i < text.size();) {
        const unsigned char byte = static_cast<unsigned char>(text[i]);
        std::size_t width = 1;
        if (byte >= 0xF0) width = 4;
        else if (byte >= 0xE0) width = 3;
        else if (byte >= 0xC0) width = 2;
        if (i + width > text.size()) width = 1;
        ++chars;
        if (width == 1 && byte < 0x80) {
            if ((byte >= '0' && byte <= '9') || (byte >= 'A' && byte <= 'Z') ||
                (byte >= 'a' && byte <= 'z')) {
                ++compressible;
            }
        }
        i += width;
    }
    const std::uint64_t uncompressible = chars - compressible;
    const std::uint64_t estimated =
        (compressible + 1) / 2 + uncompressible;
    return TextStats{chars, estimated};
}

void cancel_if_stream_disconnected(const EngineGenerateRequest& request,
                                   const StreamSink& sink) {
    if (!sink.closed()) return;
    if (request.cancelled) {
        request.cancelled->store(true, std::memory_order_relaxed);
    }
}

Response add_request_id_header(Response response,
                               const EngineGenerateRequest& request) {
    if (!request.request_id.empty()) {
        response.set("X-Request-Id", request.request_id);
    }
    return response;
}

json generate_context_json(const EngineGenerateResult& result) {
    json context = json::array();
    for (const std::int32_t token : result.prompt_tokens) {
        context.push_back(token);
    }
    for (const std::int32_t token : result.generated_tokens) {
        context.push_back(token);
    }
    return context;
}

// P-9/R1129: tools streaming content. Content is forwarded in deltas while
// holding back the longest tool-call marker; once a marker or JSON structure
// appears, streaming stops and the full buffered result is parsed for
// tool_calls at end of turn.
class ToolContentStreamGuard {
public:
    std::string feed(std::string_view piece) {
        if (stopped_) return {};
        buffer_.append(piece);
        const std::size_t marker = find_marker();
        const std::size_t json = find_json();
        const std::size_t stop = std::min(marker, json);
        if (stop != std::string::npos) {
            stopped_ = true;
            std::string out = buffer_.substr(0, stop);
            buffer_.erase(0, stop);
            return out;
        }
        if (buffer_.size() <= 32) return {};
        std::size_t safe = buffer_.size() - 32;
        while (safe > 0 && safe < buffer_.size() &&
               (static_cast<unsigned char>(buffer_[safe]) & 0xC0) == 0x80) {
            --safe;
        }
        std::string out = buffer_.substr(0, safe);
        buffer_.erase(0, safe);
        return out;
    }

    std::string finish(bool keep_held) {
        if (!stopped_ || keep_held) {
            std::string out;
            out.swap(buffer_);
            return out;
        }
        buffer_.clear();
        return {};
    }

    bool stopped() const noexcept { return stopped_; }

private:
    static const std::vector<std::string>& markers() {
        static const std::vector<std::string> value = {
            "<tool_call>", "<tool_call|>", "<|tool_call|>", "<|tool_call>",
            "</tool_call>", "<|python_tag|>", "[TOOL_CALLS]", "[TOOL_CALL]",
            "[tool_code]", "```tool_code"};
        return value;
    }

    std::size_t find_marker() const {
        std::size_t best = std::string::npos;
        for (const auto& marker : markers()) {
            const std::size_t at = buffer_.find(marker);
            if (at != std::string::npos &&
                (best == std::string::npos || at < best)) {
                best = at;
            }
        }
        return best;
    }

    std::size_t find_json() const {
        for (std::size_t i = 0; i < buffer_.size(); ++i) {
            if (buffer_[i] != '{' && buffer_[i] != '[') continue;
            std::size_t j = i + 1;
            while (j < buffer_.size() &&
                   std::isspace(static_cast<unsigned char>(buffer_[j]))) {
                ++j;
            }
            if (j < buffer_.size() &&
                (buffer_[j] == '"' || buffer_[j] == '{' || buffer_[j] == '[')) {
                return i;
            }
        }
        return std::string::npos;
    }

    std::string buffer_;
    bool stopped_ = false;
};

void stream_generate_response(EngineService& engine_service,
                              const EngineGenerateRequest& request,
                              StreamSink sink) {
    if (!sink) {
        return;
    }
    const auto started = std::chrono::steady_clock::now();
    const std::string model = request.model;
    const std::string created_at = utc_timestamp();
    const auto write_frame = [&sink](const json& frame) {
        std::string line = frame.dump();
        line.push_back('\n');
        sink.write(std::move(line));
    };

    ReasoningStreamState parser;
    parser.set_implied_open(prompt_opens_reasoning(request.prompt));
    const auto emit = [&](const std::string& thinking,
                          const std::string& response) {
        if (!thinking.empty()) {
            write_frame(json{
                {"model", model},
                {"created_at", created_at},
                {"thinking", thinking},
                {"done", false},
            });
        }
        if (!response.empty()) {
            write_frame(json{
                {"model", model},
                {"created_at", created_at},
                {"response", response},
                {"done", false},
            });
        }
    };
    try {
        const EngineGenerateResult result = engine_service.generate(
            request, [&](std::string_view piece) {
                if (sink.closed()) {
                    cancel_if_stream_disconnected(request, sink);
                    return;
                }
                auto [thinking, response] = parser.feed(piece);
                emit(thinking, response);
            });
        if (result.status != EngineServiceStatus::ok) {
            write_frame(json{
                {"error", result.error.empty() ? std::string("generation failed")
                                               : result.error},
            });
            sink.finish();
            return;
        }
        {
            auto [thinking, response] = parser.finalize_for_stream();
            emit(thinking, response);
        }
        const auto duration_ms =
            std::chrono::duration_cast<std::chrono::milliseconds>(
                std::chrono::steady_clock::now() - started)
                .count();
        const double tokens_per_sec =
            duration_ms > 0
                ? static_cast<double>(result.generated_token_count) /
                      (static_cast<double>(duration_ms) / 1000.0)
                : 0.0;
        write_frame(json{
            {"model", result.model.empty() ? model : result.model},
            {"created_at", created_at},
            {"response", ""},
            {"done", true},
            {"done_reason",
             result.done_reason.empty() ? std::string("stop")
                                        : result.done_reason},
            {"context", generate_context_json(result)},
            {"tokens", result.generated_token_count},
            {"durationMs", duration_ms},
            {"tokensPerSec", tokens_per_sec},
            {"prompt_eval_count", result.prompt_token_count},
            {"eval_count", result.generated_token_count},
        });
    } catch (const std::exception& error) {
        try {
            write_frame(json{
                {"error",
                 std::string("stream generation failed: ") + error.what()},
            });
        } catch (...) {
        }
    } catch (...) {
        try {
            write_frame(json{{"error", "stream generation failed"}});
        } catch (...) {
        }
    }
    sink.finish();
}

json openai_stream_tool_calls_json(const std::vector<EngineToolCall>& calls) {
    json out = json::array();
    for (std::size_t i = 0; i < calls.size(); ++i) {
        const auto& call = calls[i];
        out.push_back(json{
            {"index", i},
            {"id", generated_tool_call_id(call, i)},
            {"type", "function"},
            {"function", json{{"name", call.name},
                              {"arguments", call.arguments}}},
        });
    }
    return out;
}

void stream_chat_tools_response(EngineService& engine_service,
                                const EngineGenerateRequest& request,
                                StreamSink sink) {
    if (!sink) return;
    const auto started = std::chrono::steady_clock::now();
    const std::string model = request.model;
    const std::string created_at = utc_timestamp();
    const auto write_frame = [&sink](const json& frame) {
        std::string line = frame.dump();
        line.push_back('\n');
        sink.write(std::move(line));
    };
    bool stream_content = native_tools_stream_content_enabled();
    ReasoningStreamState parser;
    ToolContentStreamGuard content_guard;
    bool initial_written = false;
    const auto implied = [&]() {
        return request.prompt_opens_reasoning &&
               request.prompt_opens_reasoning->load(std::memory_order_relaxed);
    };
    const auto ensure_initial = [&]() {
        if (initial_written) return;
        initial_written = true;
        write_frame(json{
            {"model", model},
            {"created_at", created_at},
            {"message", json{{"role", "assistant"}, {"content", ""}}},
            {"done", false},
        });
    };
    const auto emit_content = [&](const std::string& delta) {
        if (delta.empty()) return;
        ensure_initial();
        write_frame(json{
            {"model", model},
            {"created_at", created_at},
            {"message", json{{"role", "assistant"},
                             {"content", delta}}},
            {"done", false},
        });
    };
    try {
        cancel_if_stream_disconnected(request, sink);
        EngineGenerateResult result = engine_service.generate(
            request, [&](std::string_view piece) {
                cancel_if_stream_disconnected(request, sink);
                if (!stream_content) return;
                if (implied()) parser.set_implied_open(true);
                auto [thinking, content] = parser.feed(piece);
                (void)thinking;
                emit_content(content_guard.feed(content));
            });
        if (result.status != EngineServiceStatus::ok) {
            write_frame(json{
                {"error", result.error.empty() ? std::string("chat failed")
                                               : result.error},
            });
            sink.finish();
            return;
        }
        if (stream_content) {
            if (implied()) parser.set_implied_open(true);
            auto [thinking, tail] = parser.finalize_for_stream();
            (void)thinking;
            emit_content(content_guard.feed(tail));
        }
        apply_fallback_tool_calls(result);
        apply_nested_tool_argument_coercion(result, request.tools);
        result.text = strip_leading_chat_markers(std::move(result.text));
        bool reasoning_retried = false;
        result = retry_reasoning_without_thinking(
            engine_service, request, std::move(result), &reasoning_retried);
        result.text = strip_leading_chat_markers(std::move(result.text));
        if (reasoning_retried && stream_content) {
            (void)content_guard.finish(false);
            stream_content = false;
        }
        const std::string guard_model = result.model.empty() ? model : result.model;
        const bool loop_tripped = apply_tool_loop_guard(result, request, guard_model);
        if (loop_tripped && stream_content) {
            (void)content_guard.finish(false);
            stream_content = false;
        }
        const ReasoningSplit parsed = parsed_chat_reasoning(result);
        std::string content = parsed.content;
        if (!result.tool_calls.empty() && trim_ascii(content).empty()) {
            content.clear();
        }
        const auto duration =
            std::chrono::duration_cast<std::chrono::nanoseconds>(
                std::chrono::steady_clock::now() - started)
                .count();

        ensure_initial();
        if (request.include_reasoning && !parsed.reasoning.empty()) {
            write_frame(json{
                {"model", model},
                {"created_at", created_at},
                {"message", json{{"role", "assistant"},
                                 {"thinking", parsed.reasoning}}},
                {"done", false},
            });
        }
        if (result.tool_calls.empty()) {
            if (stream_content) {
                emit_content(content_guard.finish(true));
            } else if (!content.empty()) {
                write_frame(json{
                    {"model", model},
                    {"created_at", created_at},
                    {"message", json{{"role", "assistant"},
                                     {"content", content}}},
                    {"done", false},
                });
            }
            const std::string final_content = stream_content ? std::string() : content;
            write_frame(json{
                {"model", result.model.empty() ? model : result.model},
                {"created_at", created_at},
                {"message", json{{"role", "assistant"},
                                 {"content", final_content}}},
                {"done", true},
                {"done_reason",
                 result.done_reason.empty() ? std::string("stop")
                                            : result.done_reason},
                {"prompt_eval_count", result.prompt_token_count},
                {"eval_count", result.generated_token_count},
                {"total_duration", duration},
            });
            return;
        }
        if (stream_content) {
            (void)content_guard.finish(false);
        }
        write_frame(json{
            {"model", result.model.empty() ? model : result.model},
            {"created_at", created_at},
            {"message", json{{"role", "assistant"},
                             {"content", ""},
                             {"tool_calls",
                              ollama_tool_calls_json(result.tool_calls)}}},
            {"done", true},
            {"done_reason", "tool_calls"},
            {"prompt_eval_count", result.prompt_token_count},
            {"eval_count", result.generated_token_count},
            {"total_duration", duration},
        });
    } catch (const std::exception& error) {
        try {
            write_frame(json{
                {"error",
                 std::string("stream chat failed: ") + error.what()},
            });
        } catch (...) {
        }
    } catch (...) {
        try {
            write_frame(json{{"error", "stream chat failed"}});
        } catch (...) {
        }
    }
    sink.finish();
}

void stream_chat_response(EngineService& engine_service,
                          const EngineGenerateRequest& request,
                          StreamSink sink) {
    if (!sink) {
        return;
    }
    if (!request.tools.empty()) {
        stream_chat_tools_response(engine_service, request, std::move(sink));
        return;
    }
    const auto started = std::chrono::steady_clock::now();
    const std::string model = request.model;
    const std::string created_at = utc_timestamp();
    const auto write_frame = [&sink](const json& frame) {
        std::string line = frame.dump();
        line.push_back('\n');
        sink.write(std::move(line));
    };
    ReasoningStreamState parser;
    std::string full_content;
    const auto implied = [&]() {
        return request.prompt_opens_reasoning &&
               request.prompt_opens_reasoning->load(std::memory_order_relaxed);
    };
    const auto emit = [&](const std::string& thinking,
                          const std::string& content) {
        if (request.include_reasoning && !thinking.empty()) {
            write_frame(json{
                {"model", model},
                {"created_at", created_at},
                {"message", json{{"role", "assistant"},
                                 {"thinking", thinking}}},
                {"done", false},
            });
        }
        if (!content.empty()) {
            full_content += content;
            write_frame(json{
                {"model", model},
                {"created_at", created_at},
                {"message", json{{"role", "assistant"},
                                 {"content", content}}},
                {"done", false},
            });
        }
    };
    write_frame(json{
        {"model", model},
        {"created_at", created_at},
        {"message", json{{"role", "assistant"}, {"content", ""}}},
        {"done", false},
    });
    try {
        EngineGenerateResult result = engine_service.generate(
            request, [&](std::string_view piece) {
                if (sink.closed()) {
                    cancel_if_stream_disconnected(request, sink);
                    return;
                }
                if (implied()) parser.set_implied_open(true);
                auto [thinking, content] = parser.feed(piece);
                emit(thinking, content);
            });
        if (result.status != EngineServiceStatus::ok) {
            write_frame(json{
                {"error", result.error.empty() ? std::string("chat failed")
                                               : result.error},
            });
            sink.finish();
            return;
        }
        {
            if (implied()) parser.set_implied_open(true);
            auto [thinking, content] = parser.finalize_for_stream();
            emit(thinking, content);
        }
        {
            bool reasoning_retried = false;
            result = retry_reasoning_without_thinking(
                engine_service, request, std::move(result), &reasoning_retried);
            if (reasoning_retried) {
                const ReasoningSplit fallback = parsed_chat_reasoning(result);
                if (!fallback.content.empty()) emit(std::string(), fallback.content);
            }
        }
        const auto duration =
            std::chrono::duration_cast<std::chrono::nanoseconds>(
                std::chrono::steady_clock::now() - started)
                .count();
        write_frame(json{
            {"model", result.model.empty() ? model : result.model},
            {"created_at", created_at},
            {"message", json{{"role", "assistant"},
                             {"content", full_content}}},
            {"done", true},
            {"done_reason",
             result.done_reason.empty() ? std::string("stop")
                                        : result.done_reason},
            {"prompt_eval_count", result.prompt_token_count},
            {"eval_count", result.generated_token_count},
            {"total_duration", duration},
        });
    } catch (const std::exception& error) {
        try {
            write_frame(json{
                {"error",
                 std::string("stream chat failed: ") + error.what()},
            });
        } catch (...) {
        }
    } catch (...) {
        try {
            write_frame(json{{"error", "stream chat failed"}});
        } catch (...) {
        }
    }
    sink.finish();
}

void stream_openai_chat_tools_response(EngineService& engine_service,
                                       const EngineGenerateRequest& request,
                                       StreamSink sink) {
    if (!sink) return;
    const auto started = std::chrono::steady_clock::now();
    const std::string model = request.model;
    const std::string id = openai_completion_id();
    const std::int64_t created = unix_seconds_now();
    const auto write_frame = [&sink](const json& frame) {
        std::string line = "data: " + frame.dump() + "\n\n";
        sink.write(std::move(line));
    };
    const auto write_done = [&sink]() { sink.write("data: [DONE]\n\n"); };
    bool stream_content = native_tools_stream_content_enabled();
    ReasoningStreamState parser;
    ToolContentStreamGuard content_guard;
    bool role_written = false;
    const auto implied = [&]() {
        return request.prompt_opens_reasoning &&
               request.prompt_opens_reasoning->load(std::memory_order_relaxed);
    };
    const auto ensure_role = [&]() {
        if (role_written) return;
        role_written = true;
        write_frame(json{
            {"id", id},
            {"object", "chat.completion.chunk"},
            {"created", created},
            {"model", model},
            {"choices", json::array({json{
                {"index", 0},
                {"delta", json{{"role", "assistant"}}},
                {"finish_reason", nullptr}}})},
        });
    };
    const auto emit_content = [&](const std::string& delta) {
        if (delta.empty()) return;
        ensure_role();
        write_frame(json{
            {"id", id},
            {"object", "chat.completion.chunk"},
            {"created", created},
            {"model", model},
            {"choices", json::array({json{
                {"index", 0},
                {"delta", json{{"content", delta}}},
                {"finish_reason", nullptr}}})},
        });
    };
    try {
        cancel_if_stream_disconnected(request, sink);
        EngineGenerateResult result = engine_service.generate(
            request, [&](std::string_view piece) {
                cancel_if_stream_disconnected(request, sink);
                if (!stream_content) return;
                if (implied()) parser.set_implied_open(true);
                auto [thinking, content] = parser.feed(piece);
                (void)thinking;
                emit_content(content_guard.feed(content));
            });
        if (result.status != EngineServiceStatus::ok) {
            write_frame(json{
                {"error", json{{"message",
                                result.error.empty() ? std::string("chat failed")
                                                     : result.error},
                               {"type", "server_error"}}},
            });
            write_done();
            sink.finish();
            return;
        }
        if (stream_content) {
            if (implied()) parser.set_implied_open(true);
            auto [thinking, tail] = parser.finalize_for_stream();
            (void)thinking;
            emit_content(content_guard.feed(tail));
        }
        apply_fallback_tool_calls(result);
        apply_nested_tool_argument_coercion(result, request.tools);
        result.text = strip_leading_chat_markers(std::move(result.text));
        bool reasoning_retried = false;
        result = retry_reasoning_without_thinking(
            engine_service, request, std::move(result), &reasoning_retried);
        result.text = strip_leading_chat_markers(std::move(result.text));
        if (reasoning_retried && stream_content) {
            (void)content_guard.finish(false);
            stream_content = false;
        }
        const std::string guard_model = result.model.empty() ? model : result.model;
        const bool loop_tripped = apply_tool_loop_guard(result, request, guard_model);
        if (loop_tripped && stream_content) {
            (void)content_guard.finish(false);
            stream_content = false;
        }
        const ReasoningSplit parsed = parsed_chat_reasoning(result);
        std::string content = parsed.content;
        if (!result.tool_calls.empty() && trim_ascii(content).empty()) {
            content.clear();
        }
        const auto duration =
            std::chrono::duration_cast<std::chrono::milliseconds>(
                std::chrono::steady_clock::now() - started)
                .count();
        if (!result.tool_calls.empty()) {
            if (stream_content) {
                (void)content_guard.finish(false);
            }
            json delta = {
                {"role", "assistant"},
                {"content", nullptr},
                {"tool_calls",
                 openai_stream_tool_calls_json(result.tool_calls)},
            };
            if (request.include_reasoning && !parsed.reasoning.empty()) {
                delta["reasoning_content"] = parsed.reasoning;
            }
            write_frame(json{
                {"id", id},
                {"object", "chat.completion.chunk"},
                {"created", created},
                {"model", result.model.empty() ? model : result.model},
                {"choices", json::array({json{
                    {"index", 0},
                    {"delta", delta},
                    {"finish_reason", "tool_calls"}}})},
            });
        } else {
            ensure_role();
            if (request.include_reasoning && !parsed.reasoning.empty()) {
                write_frame(json{
                    {"id", id},
                    {"object", "chat.completion.chunk"},
                    {"created", created},
                    {"model", model},
                    {"choices", json::array({json{
                        {"index", 0},
                        {"delta",
                         json{{"reasoning_content", parsed.reasoning}}},
                        {"finish_reason", nullptr}}})},
                });
            }
            if (stream_content) {
                emit_content(content_guard.finish(true));
            } else if (!content.empty()) {
                write_frame(json{
                    {"id", id},
                    {"object", "chat.completion.chunk"},
                    {"created", created},
                    {"model", model},
                    {"choices", json::array({json{
                        {"index", 0},
                        {"delta", json{{"content", content}}},
                        {"finish_reason", nullptr}}})},
                });
            }
            write_frame(json{
                {"id", id},
                {"object", "chat.completion.chunk"},
                {"created", created},
                {"model", result.model.empty() ? model : result.model},
                {"choices", json::array({json{
                    {"index", 0},
                    {"delta", json{{"content", nullptr},
                                   {"role", "assistant"}}},
                    {"finish_reason",
                     openai_finish_reason(result.done_reason)}}})},
                {"duration_ms", duration},
            });
        }
        if (request.include_usage) {
            write_frame(json{
                {"id", id},
                {"object", "chat.completion.chunk"},
                {"created", created},
                {"model", result.model.empty() ? model : result.model},
                {"choices", json::array()},
                {"usage",
                 json{{"prompt_tokens", result.prompt_token_count},
                      {"completion_tokens", result.generated_token_count},
                      {"total_tokens", result.prompt_token_count +
                                           result.generated_token_count}}},
            });
        }
        write_done();
    } catch (const std::exception& error) {
        try {
            write_frame(json{
                {"error", json{{"message",
                                std::string("stream chat failed: ") +
                                    error.what()},
                               {"type", "server_error"}}},
            });
            write_done();
        } catch (...) {
        }
    } catch (...) {
        try {
            write_frame(json{
                {"error", json{{"message", "stream chat failed"},
                               {"type", "server_error"}}},
            });
            write_done();
        } catch (...) {
        }
    }
    sink.finish();
}

void stream_openai_chat_response(EngineService& engine_service,
                                 const EngineGenerateRequest& request,
                                 StreamSink sink) {
    if (!sink) {
        return;
    }
    if (!request.tools.empty()) {
        stream_openai_chat_tools_response(engine_service, request,
                                          std::move(sink));
        return;
    }
    const auto started = std::chrono::steady_clock::now();
    const std::string model = request.model;
    const std::string id = openai_completion_id();
    const std::int64_t created = unix_seconds_now();
    const auto write_frame = [&sink](const json& frame) {
        std::string line = "data: " + frame.dump() + "\n\n";
        sink.write(std::move(line));
    };
    const auto write_done = [&sink]() { sink.write("data: [DONE]\n\n"); };
    try {
        write_frame(json{
            {"id", id},
            {"object", "chat.completion.chunk"},
            {"created", created},
            {"model", model},
            {"choices", json::array({json{{"index", 0},
                                           {"delta", json{{"role", "assistant"}}},
                                           {"finish_reason", nullptr}}})},
        });
        ReasoningStreamState parser;
        const auto implied = [&]() {
            return request.prompt_opens_reasoning &&
                   request.prompt_opens_reasoning->load(
                       std::memory_order_relaxed);
        };
        const auto emit = [&](const std::string& reasoning,
                              const std::string& content) {
            if (request.include_reasoning && !reasoning.empty()) {
                write_frame(json{
                    {"id", id},
                    {"object", "chat.completion.chunk"},
                    {"created", created},
                    {"model", model},
                    {"choices", json::array({json{
                        {"index", 0},
                        {"delta", json{{"reasoning_content", reasoning}}},
                        {"finish_reason", nullptr}}})},
                });
            }
            if (!content.empty()) {
                write_frame(json{
                    {"id", id},
                    {"object", "chat.completion.chunk"},
                    {"created", created},
                    {"model", model},
                    {"choices", json::array({json{
                        {"index", 0},
                        {"delta", json{{"content", content}}},
                        {"finish_reason", nullptr}}})},
                });
            }
        };
        EngineGenerateResult result = engine_service.generate(
            request, [&](std::string_view piece) {
                if (sink.closed()) {
                    cancel_if_stream_disconnected(request, sink);
                    return;
                }
                if (implied()) parser.set_implied_open(true);
                auto [reasoning, content] = parser.feed(piece);
                emit(reasoning, content);
            });
        if (result.status != EngineServiceStatus::ok) {
            write_frame(json{
                {"error", json{{"message",
                                result.error.empty() ? std::string("chat failed")
                                                     : result.error},
                               {"type", "server_error"}}},
            });
            write_done();
            sink.finish();
            return;
        }
        {
            if (implied()) parser.set_implied_open(true);
            auto [reasoning, content] = parser.finalize_for_stream();
            emit(reasoning, content);
        }
        {
            bool reasoning_retried = false;
            result = retry_reasoning_without_thinking(
                engine_service, request, std::move(result), &reasoning_retried);
            if (reasoning_retried) {
                const ReasoningSplit fallback = parsed_chat_reasoning(result);
                if (!fallback.content.empty()) emit(std::string(), fallback.content);
            }
        }
        const auto duration =
            std::chrono::duration_cast<std::chrono::milliseconds>(
                std::chrono::steady_clock::now() - started)
                .count();
        write_frame(json{
            {"id", id},
            {"object", "chat.completion.chunk"},
            {"created", created},
            {"model", result.model.empty() ? model : result.model},
            {"choices", json::array({json{
                {"index", 0},
                {"delta", json{{"content", nullptr},
                               {"role", "assistant"}}},
                {"finish_reason",
                 openai_finish_reason(result.done_reason)}}})},
            {"duration_ms", duration},
        });
        if (request.include_usage) {
            write_frame(json{
                {"id", id},
                {"object", "chat.completion.chunk"},
                {"created", created},
                {"model", result.model.empty() ? model : result.model},
                {"choices", json::array()},
                {"usage",
                 json{{"prompt_tokens", result.prompt_token_count},
                      {"completion_tokens", result.generated_token_count},
                      {"total_tokens", result.prompt_token_count +
                                           result.generated_token_count}}},
            });
        }
        write_done();
    } catch (const std::exception& error) {
        try {
            write_frame(json{
                {"error", json{{"message",
                                std::string("stream chat failed: ") +
                                    error.what()},
                               {"type", "server_error"}}},
            });
            write_done();
        } catch (...) {
        }
    } catch (...) {
        try {
            write_frame(json{
                {"error", json{{"message", "stream chat failed"},
                               {"type", "server_error"}}},
            });
            write_done();
        } catch (...) {
        }
    }
    sink.finish();
}

json completion_logprobs_json(const EngineTokenLogprob& entry,
                                 std::size_t offset, int top_n) {
    json top = json::object();
    for (const auto& [text, logprob] : entry.top_logprobs) {
        top[text] = logprob;
    }
    return json{
        {"tokens", json::array({entry.text})},
        {"token_logprobs", json::array({entry.logprob})},
        {"top_logprobs", json::array({std::move(top)})},
        {"text_offset", json::array({offset})},
    };
}

void stream_openai_completions_response(EngineService& engine_service,
                                        const EngineGenerateRequest& request,
                                        StreamSink sink) {
    if (!sink) {
        return;
    }
    const auto started = std::chrono::steady_clock::now();
    const std::string model = request.model;
    const std::string id = openai_text_completion_id();
    const std::int64_t created = unix_seconds_now();
    const auto write_frame = [&sink](const json& frame) {
        std::string line = "data: " + frame.dump() + "\n\n";
        sink.write(std::move(line));
    };
    const auto write_done = [&sink]() { sink.write("data: [DONE]\n\n"); };
    ReasoningStreamState parser;
    parser.set_implied_open(prompt_opens_reasoning(request.prompt));
    const auto implied = [&]() {
        return request.prompt_opens_reasoning &&
               request.prompt_opens_reasoning->load(std::memory_order_relaxed);
    };
    const auto emit = [&](const std::string& reasoning,
                          const std::string& text) {
        if (reasoning.empty() && text.empty()) return;
        json choice = {{"index", 0}, {"finish_reason", nullptr}};
        if (!text.empty()) choice["text"] = text;
        if (!reasoning.empty()) choice["reasoning_content"] = reasoning;
        write_frame(json{
            {"id", id},
            {"object", "text_completion"},
            {"created", created},
            {"model", model},
            {"choices", json::array({choice})},
        });
    };
    try {
        if (request.echo && !request.prompt.empty()) {
            emit("", request.prompt);
        }
        EngineGenerateResult result;
        if (request.logprobs_top > 0) {
            EngineGenerateRequest logprob_request = request;
            std::size_t offset = 0;
            logprob_request.logprob_callback = [&](const EngineTokenLogprob& entry) {
                if (sink.closed()) {
                    cancel_if_stream_disconnected(request, sink);
                    return;
                }
                json choice = {
                    {"text", entry.text},
                    {"index", 0},
                    {"finish_reason", nullptr},
                    {"logprobs", completion_logprobs_json(
                                     entry, offset, request.logprobs_top)},
                };
                write_frame(json{
                    {"id", id},
                    {"object", "text_completion"},
                    {"created", created},
                    {"model", model},
                    {"choices", json::array({std::move(choice)})},
                });
                offset += entry.text.size();
            };
            result = engine_service.generate(logprob_request);
        } else {
            result = engine_service.generate(
                request, [&](std::string_view piece) {
                    if (sink.closed()) {
                        cancel_if_stream_disconnected(request, sink);
                        return;
                    }
                    if (implied()) parser.set_implied_open(true);
                    auto [reasoning, text] = parser.feed(piece);
                    emit(reasoning, text);
                });
        }
        if (result.status != EngineServiceStatus::ok) {
            write_frame(json{
                {"error", json{{"message",
                                result.error.empty() ? std::string("completion failed")
                                                     : result.error},
                               {"type", "server_error"}}},
            });
            write_done();
            sink.finish();
            return;
        }
        {
            if (implied()) parser.set_implied_open(true);
            auto [reasoning, text] = parser.finalize_for_stream();
            emit(reasoning, text);
        }
        const auto duration =
            std::chrono::duration_cast<std::chrono::milliseconds>(
                std::chrono::steady_clock::now() - started)
                .count();
        write_frame(json{
            {"id", id},
            {"object", "text_completion"},
            {"created", created},
            {"model", result.model.empty() ? model : result.model},
            {"choices", json::array({json{
                {"text", ""},
                {"index", 0},
                {"finish_reason",
                 openai_finish_reason(result.done_reason)}}})},
            {"duration_ms", duration},
        });
        if (request.include_usage) {
            write_frame(json{
                {"id", id},
                {"object", "text_completion"},
                {"created", created},
                {"model", result.model.empty() ? model : result.model},
                {"choices", json::array()},
                {"usage",
                 json{{"prompt_tokens", result.prompt_token_count},
                      {"completion_tokens", result.generated_token_count},
                      {"total_tokens", result.prompt_token_count +
                                           result.generated_token_count}}},
            });
        }
        write_done();
    } catch (const std::exception& error) {
        try {
            write_frame(json{
                {"error", json{{"message",
                                std::string("stream completion failed: ") +
                                    error.what()},
                               {"type", "server_error"}}},
            });
            write_done();
        } catch (...) {
        }
    } catch (...) {
        try {
            write_frame(json{
                {"error", json{{"message", "stream completion failed"},
                               {"type", "server_error"}}},
            });
            write_done();
        } catch (...) {
        }
    }
    sink.finish();
}

#if defined(OL_CPPWORKER_ENGINE_ENABLED)
struct GgufCapabilities {
    bool has_capabilities = false;
    bool reasoning = false;
    std::uint64_t n_layers = 0;
    std::uint64_t max_context = 0;
    std::uint64_t expert_count = 0;
    std::uint64_t expert_used_count = 0;
    std::uint64_t nextn_predict_layers = 0;
    std::uint64_t full_attention_interval = 0;
    bool has_recurrent_layers = false;
    std::uint64_t explicit_kv_layers = 0;
    std::uint64_t indexer_key_length = 0;
    std::uint64_t sliding_window = 0;
    std::string swa_pattern;
    std::uint64_t swa_period = 0;
    std::uint64_t swa_key_length = 0;
    std::uint64_t swa_value_length = 0;
    std::uint64_t loop_count = 0;
    std::uint64_t loop_core_start = 0;
    std::uint64_t loop_core_end = 0;
    std::uint64_t n_embd = 0;
    std::uint64_t n_heads = 0;
    std::uint64_t n_kv_heads = 0;
    std::uint64_t key_length = 0;
    std::uint64_t value_length = 0;
    std::uint64_t expert_tensor_bytes = 0;
    std::vector<std::uint64_t> expert_bytes_per_layer;
    std::string architecture;
    std::string size_label;
};

double kv_cache_bytes_per_element(const std::string& kv_type) {
    if (kv_type.empty() || kv_type == "f16" || kv_type == "bf16") return 2.0;
    if (kv_type == "q8_0") return 34.0 / 32.0;
    if (kv_type == "q4_0") return 18.0 / 32.0;
    return 0.0;
}

json flat_kv_plan_json(const GgufCapabilities& caps,
                       std::uint32_t context,
                       const std::string& kv_type) {
    if (!caps.has_capabilities || caps.n_layers == 0) return nullptr;
    const std::string effective_type = kv_type.empty() ? "f16" : kv_type;
    const double bytes_per_element = kv_cache_bytes_per_element(effective_type);
    if (bytes_per_element == 0.0) return nullptr;
    std::uint64_t kv_heads = caps.n_kv_heads;
    if (kv_heads == 0) kv_heads = caps.n_heads;
    if (kv_heads == 0) return nullptr;
    std::uint64_t key_dim = caps.key_length;
    if (key_dim == 0 && caps.n_heads > 0) {
        key_dim = caps.n_embd / caps.n_heads;
    }
    if (key_dim == 0) return nullptr;
    std::uint64_t value_dim = caps.value_length;
    if (value_dim == 0) value_dim = key_dim;

    std::string arch = caps.architecture;
    std::transform(arch.begin(), arch.end(), arch.begin(),
                   [](unsigned char ch) {
                       return static_cast<char>(std::tolower(ch));
                   });
    const bool hybrid_arch = arch == "qwen35" || arch == "qwen35moe" ||
                             arch == "qwen3next" || arch == "qwen4exp";
    std::uint64_t kv_layers = caps.n_layers;
    bool exact = false;
    if (hybrid_arch) {
        std::uint64_t trunk = caps.n_layers;
        if (caps.nextn_predict_layers > 0 &&
            trunk > caps.nextn_predict_layers) {
            trunk -= caps.nextn_predict_layers;
        }
        if (caps.has_recurrent_layers && caps.explicit_kv_layers > 0) {
            kv_layers = std::min(caps.explicit_kv_layers, caps.n_layers);
            exact = true;
        } else if (caps.full_attention_interval > 0) {
            std::uint64_t counted = 0;
            for (std::uint64_t layer = 0; layer < trunk; ++layer) {
                if ((layer + 1) % caps.full_attention_interval == 0) {
                    ++counted;
                }
            }
            kv_layers = counted;
            exact = true;
        }
    }
    if (kv_layers == 0) return nullptr;
    const bool loop_arch = arch.size() > 5 &&
                           arch.compare(arch.size() - 5, 5, "_loop") == 0;
    std::uint64_t loop_visits = caps.n_layers;
    bool loop_expanded = false;
    if (loop_arch && caps.loop_count >= 2 && caps.loop_core_start >= 1 &&
        caps.loop_core_end > caps.loop_core_start &&
        caps.loop_core_end <= caps.n_layers) {
        loop_visits =
            caps.n_layers + (caps.loop_count - 1) *
                                (caps.loop_core_end - caps.loop_core_start);
        kv_layers = loop_visits;
        loop_expanded = true;
        exact = true;
    }
    std::uint64_t swa_layers = 0;
    std::uint64_t global_layers = kv_layers;
    std::uint64_t swa_key_dim = 0;
    std::uint64_t swa_value_dim = 0;
    double swa_per_token = 0.0;
    if (!hybrid_arch && caps.sliding_window > 0) {
        std::string pattern = caps.swa_pattern;
        if (pattern.empty() && caps.swa_period > 0) {
            for (std::uint64_t layer = 0; layer < caps.n_layers; ++layer) {
                pattern.push_back(layer % caps.swa_period < caps.swa_period - 1
                                      ? '1'
                                      : '0');
            }
        }
        const std::uint64_t core_size =
            caps.loop_core_end > caps.loop_core_start
                ? caps.loop_core_end - caps.loop_core_start
                : 0;
        const auto physical_of_visit = [&](std::uint64_t visit) {
            if (!loop_expanded || visit < caps.n_layers || core_size == 0) {
                return visit;
            }
            return caps.loop_core_start +
                   (visit - caps.n_layers) % core_size;
        };
        if (!pattern.empty()) {
            for (std::uint64_t visit = 0; visit < kv_layers; ++visit) {
                const std::uint64_t physical = physical_of_visit(visit);
                if (physical < pattern.size() && pattern[physical] == '1') {
                    ++swa_layers;
                }
            }
            if (swa_layers > 0) {
                global_layers = kv_layers - swa_layers;
                swa_key_dim = caps.swa_key_length > 0 ? caps.swa_key_length
                                                      : key_dim;
                swa_value_dim = caps.swa_value_length > 0
                                    ? caps.swa_value_length
                                    : swa_key_dim;
                swa_per_token =
                    static_cast<double>(swa_layers) *
                    static_cast<double>(kv_heads) *
                    static_cast<double>(swa_key_dim + swa_value_dim) *
                    bytes_per_element;
                exact = true;
            }
        }
    }
    const double global_per_token =
        static_cast<double>(global_layers) * static_cast<double>(kv_heads) *
        static_cast<double>(key_dim + value_dim) * bytes_per_element;
    std::uint64_t indexer_layers = 0;
    std::uint64_t indexer_head_dim = 0;
    std::uint64_t indexer_row_slots = 0;
    double indexer_per_token = 0.0;
    if (arch == "qwen4exp" && caps.indexer_key_length > 0) {
        indexer_layers = kv_layers;
        indexer_head_dim = caps.indexer_key_length;
        indexer_row_slots = 3;
        indexer_per_token =
            static_cast<double>(indexer_layers) *
            static_cast<double>(indexer_head_dim) *
            static_cast<double>(indexer_row_slots) * bytes_per_element;
    }
    const double bytes_per_token =
        global_per_token + swa_per_token + indexer_per_token;
    std::uint64_t swa_context = context;
    if (swa_layers > 0 && caps.sliding_window > 0 &&
        swa_context > caps.sliding_window) {
        swa_context = caps.sliding_window;
    }
    const double total_bytes =
        global_per_token * static_cast<double>(context) +
        swa_per_token * static_cast<double>(swa_context) +
        indexer_per_token * static_cast<double>(context);
    const std::uint64_t recurrent_layers =
        caps.n_layers > kv_layers ? caps.n_layers - kv_layers : 0;
    return json{
        {"estimated", true},
        {"source", exact ? "plan" : "flat"},
        {"exact", exact},
        {"layers", caps.n_layers},
        {"slots", loop_visits},
        {"kvLayers", kv_layers},
        {"loopVisits", loop_visits},
        {"loopCount", caps.loop_count},
        {"loopCoreStart", caps.loop_core_start},
        {"loopCoreEnd", caps.loop_core_end},
        {"recurrentLayers", recurrent_layers},
        {"globalLayers", global_layers},
        {"swaLayers", swa_layers},
        {"swaWindow", swa_layers > 0 ? caps.sliding_window : 0},
        {"swaHeadDimK", swa_key_dim},
        {"swaHeadDimV", swa_value_dim},
        {"kvHeads", kv_heads},
        {"headDimK", key_dim},
        {"headDimV", value_dim},
        {"cacheType", effective_type},
        {"contextSize", context},
        {"bytesPerToken", bytes_per_token},
        {"totalBytes", total_bytes},
    };
}

bool gguf_read_uint(const gguf_context* context, const std::string& key,
                    std::uint64_t& out) {
    const std::int64_t id = gguf_find_key(context, key.c_str());
    if (id < 0) return false;
    switch (gguf_get_kv_type(context, id)) {
        case GGUF_TYPE_UINT8: out = gguf_get_val_u8(context, id); return true;
        case GGUF_TYPE_INT8:
            out = static_cast<std::uint64_t>(gguf_get_val_i8(context, id));
            return true;
        case GGUF_TYPE_UINT16:
            out = gguf_get_val_u16(context, id);
            return true;
        case GGUF_TYPE_INT16:
            out = static_cast<std::uint64_t>(gguf_get_val_i16(context, id));
            return true;
        case GGUF_TYPE_UINT32:
            out = gguf_get_val_u32(context, id);
            return true;
        case GGUF_TYPE_INT32:
            out = static_cast<std::uint64_t>(gguf_get_val_i32(context, id));
            return true;
        case GGUF_TYPE_UINT64: out = gguf_get_val_u64(context, id); return true;
        case GGUF_TYPE_INT64:
            out = static_cast<std::uint64_t>(gguf_get_val_i64(context, id));
            return true;
        case GGUF_TYPE_BOOL: out = gguf_get_val_bool(context, id) ? 1 : 0; return true;
        default: return false;
    }
}

std::string gguf_read_string(const gguf_context* context, const char* key) {
    const std::int64_t id = gguf_find_key(context, key);
    if (id < 0 || gguf_get_kv_type(context, id) != GGUF_TYPE_STRING) return {};
    const char* value = gguf_get_val_str(context, id);
    return value != nullptr ? std::string(value) : std::string{};
}

std::string gguf_read_swa_pattern(const gguf_context* context,
                                 const std::string& key) {
    const std::int64_t id = gguf_find_key(context, key.c_str());
    if (id < 0) return {};
    if (gguf_get_kv_type(context, id) == GGUF_TYPE_STRING) {
        const char* value = gguf_get_val_str(context, id);
        return value != nullptr ? std::string(value) : std::string{};
    }
    if (gguf_get_kv_type(context, id) != GGUF_TYPE_ARRAY ||
        gguf_get_arr_type(context, id) != GGUF_TYPE_BOOL) {
        return {};
    }
    const std::size_t count = gguf_get_arr_n(context, id);
    const auto* values = static_cast<const std::uint8_t*>(
        gguf_get_arr_data(context, id));
    if (values == nullptr) return {};
    std::string pattern;
    pattern.reserve(count);
    for (std::size_t index = 0; index < count; ++index) {
        pattern.push_back(values[index] != 0 ? '1' : '0');
    }
    return pattern;
}

bool architecture_reasoning_capability(std::string architecture) {
    std::transform(architecture.begin(), architecture.end(),
                   architecture.begin(), [](unsigned char c) {
                       return static_cast<char>(std::tolower(c));
                   });
    static const char* const fragments[] = {
        "qwen3.5", "qwen3.6", "qwen3.5moe", "qwen35moe", "qwen35",
        "qwen3.8", "qwen38", "qwen4", "qwen4exp", "qwen3moe",
        "qwen3-thinking", "qwen3_thinking", "deepseek-r1", "deepseek_r1",
        "deepseekr1", "kimi-k2", "kimi_k2", "kimik2", "gemma4", "gemma-4",
        "seed-oss", "seedoss", "apriel", "smallthinker", "step3.5",
        "step-3.5", "-thinking", ":thinking", "_thinking", "/thinking",
        ".thinking", "-reasoning", ":reasoning", "-r1", "_r1",
        "-instruct-r1"};
    for (const char* fragment : fragments) {
        if (architecture.find(fragment) != std::string::npos) return true;
    }
    return false;
}

GgufCapabilities read_gguf_capabilities(const std::filesystem::path& path) {
    struct CacheEntry {
        std::filesystem::file_time_type modified{};
        std::uintmax_t size = 0;
        GgufCapabilities capabilities;
    };
    static std::mutex cache_mutex;
    static std::map<std::string, CacheEntry> cache;
    std::error_code time_error;
    const auto modified = std::filesystem::last_write_time(path, time_error);
    std::error_code size_error;
    const std::uintmax_t size =
        time_error ? 0 : std::filesystem::file_size(path, size_error);
    const std::string cache_key = path.string();
    {
        std::lock_guard<std::mutex> lock(cache_mutex);
        const auto found = cache.find(cache_key);
        if (found != cache.end() && !time_error && !size_error &&
            found->second.modified == modified &&
            found->second.size == size) {
            return found->second.capabilities;
        }
    }

    GgufCapabilities capabilities;
    gguf_init_params params{};
    params.no_alloc = true;
    params.ctx = nullptr;
    gguf_context* context = gguf_init_from_file(path.string().c_str(), params);
    if (context == nullptr) return capabilities;
    capabilities.architecture = gguf_read_string(context, "general.architecture");
    capabilities.size_label = gguf_read_string(context, "general.size_label");
    if (!capabilities.architecture.empty()) {
        const std::string prefix = capabilities.architecture + ".";
        gguf_read_uint(context, prefix + "block_count",
                       capabilities.n_layers);
        gguf_read_uint(context, prefix + "context_length",
                       capabilities.max_context);
        gguf_read_uint(context, prefix + "expert_count",
                       capabilities.expert_count);
        gguf_read_uint(context, prefix + "expert_used_count",
                       capabilities.expert_used_count);
        gguf_read_uint(context, prefix + "nextn_predict_layers",
                       capabilities.nextn_predict_layers);
        gguf_read_uint(context, prefix + "full_attention_interval",
                       capabilities.full_attention_interval);
        gguf_read_uint(context, prefix + "attention.indexer.key_length",
                       capabilities.indexer_key_length);
        gguf_read_uint(context, prefix + "attention.sliding_window",
                       capabilities.sliding_window);
        gguf_read_uint(context, prefix + "attention.key_length_swa",
                       capabilities.swa_key_length);
        gguf_read_uint(context, prefix + "attention.value_length_swa",
                       capabilities.swa_value_length);
        gguf_read_uint(context, prefix + "attention.sliding_window_period",
                       capabilities.swa_period);
        capabilities.swa_pattern = gguf_read_swa_pattern(
            context, prefix + "attention.sliding_window_pattern");
        if (capabilities.swa_period == 0) {
            gguf_read_uint(context,
                           prefix + "attention.sliding_window_pattern",
                           capabilities.swa_period);
        }
        gguf_read_uint(context, prefix + "num_loops",
                       capabilities.loop_count);
        if (!gguf_read_uint(context, prefix + "loop.core_start",
                            capabilities.loop_core_start)) {
            gguf_read_uint(context, prefix + "loop.start",
                           capabilities.loop_core_start);
        }
        if (!gguf_read_uint(context, prefix + "loop.core_end",
                            capabilities.loop_core_end)) {
            gguf_read_uint(context, prefix + "loop.end",
                           capabilities.loop_core_end);
        }
        if (const std::int64_t recurrent_key =
                gguf_find_key(context,
                              (prefix + "attention.recurrent_layers").c_str());
            recurrent_key >= 0 &&
            gguf_get_kv_type(context, recurrent_key) == GGUF_TYPE_ARRAY &&
            gguf_get_arr_type(context, recurrent_key) == GGUF_TYPE_BOOL) {
            capabilities.has_recurrent_layers = true;
            const std::size_t count = gguf_get_arr_n(context, recurrent_key);
            const auto* values = static_cast<const std::uint8_t*>(
                gguf_get_arr_data(context, recurrent_key));
            if (values != nullptr) {
                for (std::size_t index = 0; index < count; ++index) {
                    if (values[index] == 0) {
                        ++capabilities.explicit_kv_layers;
                    }
                }
            }
        }
        gguf_read_uint(context, prefix + "embedding_length",
                       capabilities.n_embd);
        gguf_read_uint(context, prefix + "attention.head_count",
                       capabilities.n_heads);
        gguf_read_uint(context, prefix + "attention.head_count_kv",
                       capabilities.n_kv_heads);
        gguf_read_uint(context, prefix + "attention.key_length",
                       capabilities.key_length);
        gguf_read_uint(context, prefix + "attention.value_length",
                       capabilities.value_length);
        capabilities.reasoning =
            architecture_reasoning_capability(capabilities.architecture);
        capabilities.has_capabilities = capabilities.n_layers > 0;
    }
    if (capabilities.n_layers > 0) {
        capabilities.expert_bytes_per_layer.assign(
            static_cast<std::size_t>(capabilities.n_layers), 0);
        const std::int64_t tensor_count = gguf_get_n_tensors(context);
        for (std::int64_t index = 0; index < tensor_count; ++index) {
            const char* raw_name = gguf_get_tensor_name(context, index);
            if (raw_name == nullptr) continue;
            const std::string name(raw_name);
            if (name.find("_exps") == std::string::npos) continue;
            if (name.rfind("blk.", 0) != 0) continue;
            const std::size_t dot = name.find('.', 4);
            if (dot == std::string::npos) continue;
            std::uint64_t block = 0;
            try {
                std::size_t consumed = 0;
                block = std::stoull(name.substr(4, dot - 4), &consumed);
                if (consumed != dot - 4) continue;
            } catch (...) {
                continue;
            }
            if (block >= capabilities.n_layers) continue;
            const std::uint64_t bytes =
                static_cast<std::uint64_t>(gguf_get_tensor_size(context, index));
            capabilities.expert_tensor_bytes += bytes;
            capabilities.expert_bytes_per_layer[static_cast<std::size_t>(block)] +=
                bytes;
        }
    }
    gguf_free(context);
    {
        std::lock_guard<std::mutex> lock(cache_mutex);
        cache[cache_key] = CacheEntry{modified, size, capabilities};
    }
    return capabilities;
}

std::uint64_t estimate_native_size_vram(
    EngineService& engine_service, const CppWorkerEngineConfig& config,
    const EngineModelInfo& entry) {
    if (!entry.loaded || !entry.has_size || entry.size_bytes == 0) return 0;
    const EngineShowResult show = engine_service.show(entry.name);
    if (show.status != EngineServiceStatus::ok || !show.has_metadata ||
        show.metadata.n_layer == 0) {
        return 0;
    }
    const EngineLoadOptions loaded = engine_service.loaded_load_options();
    std::int64_t gpu_layers = loaded.n_gpu_layers.value_or(config.n_gpu_layers);
    if (gpu_layers < 0) gpu_layers = show.metadata.n_layer;
    if (gpu_layers <= 0) return 0;
    if (gpu_layers > static_cast<std::int64_t>(show.metadata.n_layer)) {
        gpu_layers = show.metadata.n_layer;
    }
    const double fraction = static_cast<double>(gpu_layers) /
                            static_cast<double>(show.metadata.n_layer);
    const std::uint64_t weights = static_cast<std::uint64_t>(
        static_cast<double>(entry.size_bytes) * fraction);
    const GgufCapabilities caps = read_gguf_capabilities(entry.path);
    const std::uint32_t context =
        loaded.n_ctx.value_or(config.n_ctx);
    const std::string kv_type =
        loaded.kv_cache_type.value_or(std::string("f16"));
    const json plan = flat_kv_plan_json(caps, context, kv_type);
    double kv = 0.0;
    if (!plan.is_null() && plan.contains("totalBytes")) {
        kv = plan.at("totalBytes").get<double>() * 1.1;
    }
    const double kv_gpu = kv * fraction;
    const std::uint64_t reserve_mb =
        512ull + static_cast<std::uint64_t>(std::min<std::uint32_t>(
                    context / 64u, 2560u));
    return weights + static_cast<std::uint64_t>(kv_gpu) +
           reserve_mb * 1024ull * 1024ull;
}

std::int32_t native_auto_gpu_layers(EngineService& engine_service,
                                         const CppWorkerEngineConfig& engine_config,
                                         const std::string& name,
                                         const std::string& explicit_path,
                                         std::uint32_t context,
                                         const std::string& kv_type,
                                         std::int32_t n_cpu_moe) {
    std::string path = explicit_path;
    std::uint64_t model_bytes = 0;
    if (path.empty()) {
        const EngineModelListResult list = engine_service.list_models();
        if (list.status != EngineServiceStatus::ok) return -1;
        for (const auto& entry : list.models) {
            if (entry.name == name) {
                path = entry.path;
                if (entry.has_size) model_bytes = entry.size_bytes;
                break;
            }
        }
    }
    if (path.empty()) return -1;
    if (model_bytes == 0) {
        std::error_code size_error;
        const auto size = std::filesystem::file_size(path, size_error);
        if (!size_error) model_bytes = static_cast<std::uint64_t>(size);
    }
    const GgufCapabilities caps = read_gguf_capabilities(path);
    if (!caps.has_capabilities || caps.n_layers == 0 || model_bytes == 0) {
        return -1;
    }
    std::uint64_t free_vram = detect_free_vram_bytes();
    if (engine_config.rpc_enabled) {
        for (const auto& endpoint : engine_config.rpc_servers) {
            int latency_ms = 0;
            std::string error;
            if (!probe_rpc_endpoint(endpoint, 1500, latency_ms, error)) continue;
            std::string gate_reason;
            if (!engine_service.rpc_server_admitted(endpoint, gate_reason)) {
                continue;
            }
            RpcMemoryInfo memory;
            if (query_remote_rpc_memory(endpoint, memory) && memory.known) {
                free_vram += memory.vram_free;
            }
        }
    }
    if (free_vram == 0) return -1;
    const json kv = flat_kv_plan_json(caps, context, kv_type);
    if (kv.is_null()) return -1;
    const std::uint64_t kv_total =
        static_cast<std::uint64_t>(std::ceil(kv.at("totalBytes").get<double>()));
    std::uint64_t host_experts = 0;
    if (n_cpu_moe > 0 && !caps.expert_bytes_per_layer.empty()) {
        const std::size_t limit = std::min<std::size_t>(
            caps.expert_bytes_per_layer.size(),
            static_cast<std::size_t>(n_cpu_moe));
        for (std::size_t i = 0; i < limit; ++i) {
            host_experts += caps.expert_bytes_per_layer[i];
        }
    }
    const std::uint64_t gpu_model_bytes =
        host_experts >= model_bytes ? 0 : model_bytes - host_experts;
    const std::uint64_t layers = caps.n_layers;
    const std::uint64_t per_layer_weight = gpu_model_bytes / (layers + 1);
    const std::uint64_t per_layer_kv = kv_total / layers;
    const std::uint64_t headroom = free_vram * 5 / 100;
    const std::uint64_t overhead = 512ull * 1024ull * 1024ull;
    if (free_vram <= headroom + overhead) return 0;
    const std::uint64_t available = free_vram - headroom - overhead;
    if (per_layer_weight + per_layer_kv == 0) return -1;
    const std::uint64_t fit = available / (per_layer_weight + per_layer_kv);
    if (fit >= layers) return -1;  // llama.cpp convention: all layers
    return fit == 0 ? 0 : static_cast<std::int32_t>(fit);
}

bool check_native_ram_fit(const CppWorkerEngineConfig& engine_config,
                          EngineService& engine_service,
                          const std::string& name,
                          const std::string& explicit_path,
                          const EngineLoadOptions& options,
                          std::string& error) {
    std::string path = explicit_path;
    if (path.empty()) {
        const EngineModelListResult list = engine_service.list_models();
        if (list.status != EngineServiceStatus::ok) return true;
        for (const auto& entry : list.models) {
            if (entry.name == name) {
                path = entry.path;
                break;
            }
        }
    }
    if (path.empty()) return true;
    const GgufCapabilities caps = read_gguf_capabilities(path);
    if (!caps.has_capabilities || caps.n_layers == 0) return true;
    std::error_code size_error;
    const std::uintmax_t file_size = std::filesystem::file_size(path, size_error);
    const std::uint64_t model_bytes =
        size_error ? 0 : static_cast<std::uint64_t>(file_size);
    if (model_bytes == 0) return true;
    std::int64_t gpu_layers = options.n_gpu_layers.value_or(
        engine_config.n_gpu_layers);
    if (gpu_layers == -2) {
        gpu_layers = native_auto_gpu_layers(
            engine_service, engine_config, name, path,
            options.n_ctx.value_or(engine_config.n_ctx),
            options.kv_cache_type.value_or(std::string("f16")),
            options.operator_load && options.operator_load->n_cpu_moe
                ? *options.operator_load->n_cpu_moe
                : 0);
    }
    if (gpu_layers < 0) gpu_layers = caps.n_layers;
    if (gpu_layers > static_cast<std::int64_t>(caps.n_layers)) {
        gpu_layers = caps.n_layers;
    }
    const double fraction = static_cast<double>(gpu_layers) /
                            static_cast<double>(caps.n_layers);
    double kv_total = 0.0;
    if (options.slot_plan) {
        for (const auto& cls : options.slot_plan->classes) {
            const json plan = flat_kv_plan_json(
                caps, cls.ctx, options.kv_cache_type.value_or(std::string("f16")));
            if (!plan.is_null()) {
                kv_total += plan.at("totalBytes").get<double>() *
                            static_cast<double>(cls.count);
            }
        }
    } else {
        const json plan = flat_kv_plan_json(
            caps, options.n_ctx.value_or(engine_config.n_ctx),
            options.kv_cache_type.value_or(std::string("f16")));
        if (!plan.is_null()) kv_total = plan.at("totalBytes").get<double>();
    }
    const bool use_mmap = options.use_mmap.value_or(true);
    const double cpu_weights = use_mmap ? 0.0
                                         : static_cast<double>(model_bytes) *
                                               (1.0 - fraction);
    const double cpu_kv = kv_total * (1.0 - fraction);
    const std::uint64_t free_ram = detect_free_ram_bytes();
    constexpr std::uint64_t kRamReserve =
        4ull * 1024ull * 1024ull * 1024ull;
    const std::uint64_t usable_ram =
        free_ram > kRamReserve ? free_ram - kRamReserve : 0;
    if (cpu_weights + cpu_kv >
        static_cast<double>(usable_ram)) {
        error = "not enough RAM for CPU model part: need " +
                std::to_string(static_cast<std::uint64_t>(
                    (cpu_weights + cpu_kv) / (1024.0 * 1024.0))) +
                " MiB, usable " +
                std::to_string(usable_ram / (1024ull * 1024ull)) + " MiB";
        return false;
    }
    return true;
}

bool find_model_capabilities(EngineService& engine_service,
                             const std::string& name,
                             const std::string& explicit_path,
                             GgufCapabilities& caps) {
    std::string path = explicit_path;
    if (path.empty()) {
        const EngineModelListResult list = engine_service.list_models();
        if (list.status == EngineServiceStatus::ok) {
            for (const auto& entry : list.models) {
                if (entry.name == name) {
                    path = entry.path;
                    break;
                }
            }
        }
    }
    if (path.empty()) return false;
    caps = read_gguf_capabilities(path);
    return caps.has_capabilities;
}

bool validate_operator_load_caps(const EngineOperatorLoadOptions& options,
                                 const GgufCapabilities& caps,
                                 std::string& error) {
    if (options.n_cpu_moe && *options.n_cpu_moe > 0) {
        if (!native_env_flag_default_true("CPPWORKER_ENABLE_N_CPU_MOE")) {
            error = "operatorLoad.nCpuMoe is disabled by "
                    "CPPWORKER_ENABLE_N_CPU_MOE=false";
            return false;
        }
        if (caps.expert_count == 0) {
            error = "operatorLoad.nCpuMoe requires a MoE model";
            return false;
        }
        if (caps.n_layers > 0 &&
            static_cast<std::uint64_t>(*options.n_cpu_moe) > caps.n_layers) {
            error = "operatorLoad.nCpuMoe exceeds the model layer count";
            return false;
        }
    }
    if ((options.moe_cache_mib && *options.moe_cache_mib > 0) ||
        (options.moe_cache_cpu_share &&
         *options.moe_cache_cpu_share != 0.0)) {
        if (!native_env_flag_default_true("CPPWORKER_ENABLE_MOE_CACHE")) {
            error = "operatorLoad.moeCacheMib/moeCacheCpuShare is disabled by "
                    "CPPWORKER_ENABLE_MOE_CACHE=false";
            return false;
        }
    }
    if (options.moe_cache_mib && *options.moe_cache_mib > 0 &&
        caps.expert_count == 0) {
        error = "operatorLoad.moeCacheMib requires a MoE model";
        return false;
    }
    if (options.moe_cache_cpu_share) {
        if (*options.moe_cache_cpu_share < 0.0 ||
            *options.moe_cache_cpu_share > 1.0) {
            error = "operatorLoad.moeCacheCpuShare must be in [0,1]";
            return false;
        }
        if (!options.moe_cache_mib || *options.moe_cache_mib == 0) {
            error = "operatorLoad.moeCacheCpuShare requires moeCacheMib > 0";
            return false;
        }
    }
    if (options.mtp && *options.mtp) {
        if (!native_mtp_feature_enabled()) {
            error =
                "operatorLoad.mtp is not supported by the native worker "
                "(CPPWORKER_ENABLE_MTP=false)";
            return false;
        }
        if (caps.nextn_predict_layers == 0) {
            error = "operatorLoad.mtp is not supported for this model";
            return false;
        }
    }
    return true;
}

json gguf_capabilities_json(const GgufCapabilities& caps) {
    json capabilities = {
        {"nLayers", caps.n_layers},
        {"architecture", caps.architecture},
        {"reasoning", caps.reasoning},
        {"moe", caps.expert_count > 0},
        {"mtpModel", caps.nextn_predict_layers > 0},
    };
    if (caps.max_context > 0) capabilities["maxContext"] = caps.max_context;
    if (caps.expert_count > 0) {
        capabilities["expertCount"] = caps.expert_count;
        if (caps.expert_used_count > 0) {
            capabilities["expertUsedCount"] = caps.expert_used_count;
        }
    }
    if (caps.nextn_predict_layers > 0) {
        capabilities["nextnPredictLayers"] = caps.nextn_predict_layers;
    }
    return capabilities;
}

json gguf_load_capabilities_json(const GgufCapabilities& caps) {
    const bool has_moe = caps.expert_count > 0;
    json load = {
        {"moe", has_moe},
        {"moeCache", has_moe},
        {"nCpuMoe", has_moe},
        {"mtpModel", caps.nextn_predict_layers > 0},
        {"mtpFeature",
         caps.nextn_predict_layers > 0 && native_mtp_feature_enabled()},
        {"mtp", caps.nextn_predict_layers > 0 && native_mtp_feature_enabled()},
        {"source", "model+worker"},
        {"mode", has_moe ? "on" : "off"},
    };
    if (caps.nextn_predict_layers > 0 && !native_mtp_feature_enabled()) {
        load["reason"] =
            "mtp feature is disabled (CPPWORKER_ENABLE_MTP=false)";
    } else if (caps.nextn_predict_layers > 0) {
        load["reason"] =
            "mtp helper available (one helper per slot context; n_parallel=1 "
            "per context; draft reserve 256 MiB per slot in fit)";
    } else {
        load["reason"] = "model has no MTP layer";
    }
    return load;
}
#endif

} // namespace

#if !defined(OL_CPPWORKER_ENGINE_ENABLED)
std::uint64_t estimate_native_size_vram(
    EngineService&, const CppWorkerEngineConfig&,
    const EngineModelInfo&) {
    return 0;
}
bool check_native_ram_fit(const CppWorkerEngineConfig&, EngineService&,
                          const std::string&, const std::string&,
                          const EngineLoadOptions&, std::string&) {
    return true;
}
#endif

#if defined(OL_CPPWORKER_ENGINE_ENABLED)
nlohmann::json native_kv_plan_test_probe(const NativeKvPlanTestProbe& probe,
                                         std::uint32_t context,
                                         const std::string& kv_type) {
    GgufCapabilities caps;
    caps.has_capabilities = probe.n_layers > 0;
    caps.architecture = probe.architecture;
    caps.n_layers = probe.n_layers;
    caps.nextn_predict_layers = probe.nextn_predict_layers;
    caps.full_attention_interval = probe.full_attention_interval;
    caps.has_recurrent_layers = probe.has_recurrent_layers;
    caps.explicit_kv_layers = probe.explicit_kv_layers;
    caps.indexer_key_length = probe.indexer_key_length;
    caps.n_embd = probe.n_embd;
    caps.n_heads = probe.n_heads;
    caps.n_kv_heads = probe.n_kv_heads;
    caps.key_length = probe.key_length;
    caps.value_length = probe.value_length;
    caps.sliding_window = probe.sliding_window;
    caps.swa_pattern = probe.swa_pattern;
    caps.swa_period = probe.swa_period;
    caps.swa_key_length = probe.swa_key_length;
    caps.swa_value_length = probe.swa_value_length;
    caps.loop_count = probe.loop_count;
    caps.loop_core_start = probe.loop_core_start;
    caps.loop_core_end = probe.loop_core_end;
    return flat_kv_plan_json(caps, context, kv_type);
}
#endif

FallbackToolCallParseResult parse_fallback_tool_calls(std::string text) {
    FallbackToolCallParseResult result;
    result.text = std::move(text);
    std::vector<EngineToolCall> calls;
    std::string cleaned;
    std::size_t pos = 0;
    std::size_t after_last = 0;
    const std::string& source = result.text;
    while (pos < source.size()) {
        const std::size_t open = source.find("<tool_call>", pos);
        if (open == std::string::npos) break;
        const std::size_t close = source.find("</tool_call>", open + 11);
        const std::size_t block_end =
            close == std::string::npos ? source.size() : close;
        EngineToolCall call;
        if (parse_fallback_tool_call(
                std::string_view(source).substr(open + 11,
                                                block_end - (open + 11)),
                call)) {
            cleaned += source.substr(after_last, open - after_last);
            calls.push_back(std::move(call));
            after_last =
                close == std::string::npos ? source.size() : close + 12;
            pos = after_last;
        } else {
            pos = block_end + 1;
        }
    }
    if (!calls.empty()) {
        cleaned += source.substr(after_last);
        result.tool_calls = std::move(calls);
        result.text = strip_leading_chat_markers(std::move(cleaned));
        result.parsed = true;
    }
    return result;
}

bool load_build_identity_file(const std::string& path,
                              CppWorkerBuildIdentity& identity,
                              std::string* error) {
    std::ifstream input(path, std::ios::binary);
    if (!input) {
        if (error) *error = "cannot open identity file: " + path;
        return false;
    }
    std::string bytes((std::istreambuf_iterator<char>(input)),
                      std::istreambuf_iterator<char>());
    if (bytes.empty()) {
        if (error) *error = "identity file is empty: " + path;
        return false;
    }
    try {
        const json body = json::parse(bytes);
        if (!body.is_object()) {
            if (error) *error = "identity file must contain a JSON object";
            return false;
        }
        CppWorkerBuildIdentity parsed;
        const auto take = [&](const char* key, std::string& out) {
            if (body.contains(key) && body.at(key).is_string()) {
                out = body.at(key).get<std::string>();
            }
        };
        take("service", parsed.service);
        take("version", parsed.version);
        take("image_tag", parsed.image_tag);
        take("commit", parsed.commit);
        take("commit_full", parsed.commit_full);
        take("commit_date", parsed.commit_date);
        take("build_date", parsed.build_date);
        take("author", parsed.author);
        take("llama_commit", parsed.llama_commit);
        take("llama_date", parsed.llama_date);
        take("rpc_proto", parsed.rpc_proto);
        unsigned char digest[SHA256_DIGEST_SIZE] = {};
        sha256_hash(digest,
                    reinterpret_cast<const unsigned char*>(bytes.data()),
                    bytes.size());
        parsed.identity_digest = "sha256:" + hex_bytes(digest, sizeof(digest));
        identity = std::move(parsed);
        return true;
    } catch (const std::exception& ex) {
        if (error) *error = "invalid identity file: " + std::string(ex.what());
        return false;
    } catch (...) {
        if (error) *error = "invalid identity file";
        return false;
    }
}

CppWorkerAdapter::CppWorkerAdapter(CppWorkerConfig config, CppWorkerState state)
    : config_(std::move(config)),
      state_(std::move(state)),
      started_at_(std::chrono::steady_clock::now()) {
    config_.engine.rpc_llama_build = config_.build_identity.llama_commit;
    config_.engine.rpc_proto = config_.build_identity.rpc_proto;
    engine_service_ = std::make_unique<EngineService>(config_.engine);
    {
        RpcServerChildConfig rpc_config;
        rpc_config.enabled = config_.engine.rpc_server_enabled;
        rpc_config.binary = config_.engine.rpc_server_bin;
        rpc_config.bind = config_.engine.rpc_server_bind;
        rpc_config.port = config_.engine.rpc_server_port;
        rpc_config.devices = config_.engine.rpc_server_devices;
        if (rpc_config.devices.empty() &&
            config_.engine.rpc_server_include_cpu) {
            rpc_config.devices = native_local_rpc_devices();
        }
        rpc_config.restart = config_.engine.rpc_server_restart;
        rpc_config.external_addr = config_.engine.rpc_server_external_addr;
        rpc_config.debug = config_.engine.rpc_server_debug;
        rpc_server_ = std::make_unique<RpcServerChild>(std::move(rpc_config));
    }
    hf_downloads_ = std::make_unique<HfDownloadManager>(
        config_.engine.models_dir, [this]() {
            if (engine_service_) {
                engine_service_->refresh_models_from_dir();
            }
        });
    if (engine_service_->health().available) {
        generation_scheduler_ = std::make_shared<GenerationScheduler>(
            config_.engine.generation_queue_limit,
            [this](const EngineGenerateRequest& request) {
                switch (request.response_kind) {
                    case EngineResponseKind::chat:
                        return make_chat_response(request);
                    case EngineResponseKind::openai_chat:
                        return make_openai_chat_response(request);
                    case EngineResponseKind::openai_completions:
                        return make_openai_completions_response(request);
                    case EngineResponseKind::embedding_ollama:
                    case EngineResponseKind::embedding_legacy:
                    case EngineResponseKind::embedding_openai:
                        return make_embeddings_response(request);
                    case EngineResponseKind::generate:
                        break;
                }
                return make_generate_response(request);
            },
            [this](const EngineGenerateRequest& request, StreamSink sink) {
                const bool embedding =
                    request.response_kind == EngineResponseKind::embedding_ollama ||
                    request.response_kind == EngineResponseKind::embedding_legacy ||
                    request.response_kind == EngineResponseKind::embedding_openai;
                switch (request.response_kind) {
                    case EngineResponseKind::chat:
                        stream_chat_response(*engine_service_, request,
                                             std::move(sink));
                        break;
                    case EngineResponseKind::openai_chat:
                        stream_openai_chat_response(*engine_service_, request,
                                                    std::move(sink));
                        break;
                    case EngineResponseKind::openai_completions:
                        stream_openai_completions_response(
                            *engine_service_, request, std::move(sink));
                        break;
                    case EngineResponseKind::embedding_ollama:
                    case EngineResponseKind::embedding_legacy:
                    case EngineResponseKind::embedding_openai:
                        break;
                    case EngineResponseKind::generate:
                        stream_generate_response(*engine_service_, request,
                                                 std::move(sink));
                        break;
                }
                if (!embedding) {
                    const char* endpoint = "/api/generate";
                    switch (request.response_kind) {
                        case EngineResponseKind::chat:
                            endpoint = "/api/chat";
                            break;
                        case EngineResponseKind::openai_chat:
                            endpoint = "/v1/chat/completions";
                            break;
                        case EngineResponseKind::openai_completions:
                            endpoint = "/v1/completions";
                            break;
                        case EngineResponseKind::generate:
                            endpoint = "/api/generate";
                            break;
                        default:
                            break;
                    }
                    record_last_prompt(request,
                                       engine_service_->last_generate_result(),
                                       endpoint);
                }
            },
            config_.engine.generation_queue_timeout_ms);
    }
    record_debug_log(std::string(utc_timestamp()) + " worker initialized");
    registration_ = make_registration_session(config_);
}

CppWorkerAdapter::~CppWorkerAdapter() {
    stopping_.store(true);
    if (rpc_server_) rpc_server_->stop();
    if (engine_service_) {
        engine_service_->cancel_load();
    }
    {
        std::lock_guard<std::mutex> lock(load_threads_mutex_);
        for (auto& thread : load_threads_) {
            if (thread.joinable()) {
                thread.join();
            }
        }
        load_threads_.clear();
    }
}

std::string CppWorkerAdapter::name() const {
    return kAdapterName;
}

void CppWorkerAdapter::start() {
    if (rpc_server_) {
        rpc_server_->start();
    }
    if (registration_) {
        registration_->start();
    }
}

void CppWorkerAdapter::stop() noexcept {
    stopping_.store(true);
    if (engine_service_) {
        engine_service_->cancel_load();
    }
    {
        std::lock_guard<std::mutex> lock(load_threads_mutex_);
        for (auto& thread : load_threads_) {
            if (thread.joinable()) {
                thread.join();
            }
        }
        load_threads_.clear();
    }
    if (generation_scheduler_) {
        generation_scheduler_->stop();
    }
    if (engine_service_) {
        engine_service_->shutdown();
    }
    if (registration_) {
        registration_->stop();
    }
    if (rpc_server_) {
        rpc_server_->stop();
    }
}

void CppWorkerAdapter::register_routes(ol::worker_runtime::Router& router,
                                       const ol::worker_runtime::ApiAuth& auth) {
    // Public health/version surfaces, mirroring cmd/cppworker/router.go. The
    // engine list/show/generate routes are public in Go. Only model load and
    // unload use authMiddleware there, so only those two are wrapped here.
    router.get("/health", [this](const Request& request) {
        return handle_health(request);
    });
    router.get("/api/health", [this](const Request& request) {
        return handle_health(request);
    });
    router.get("/api/v1/cppworker/health", [this](const Request& request) {
        return handle_health(request);
    });
    router.get("/api/version", [this](const Request& request) {
        return handle_version(request);
    });

    router.post("/api/create",
                auth.wrap([this](const Request& request) {
                    return handle_create_alias(request);
                }));
    router.post("/api/copy",
                auth.wrap([this](const Request& request) {
                    return handle_copy_model(request);
                }));
    router.post("/api/delete",
                auth.wrap([this](const Request& request) {
                    return handle_delete_model(request);
                }));
    router.post("/api/models/delete",
                auth.wrap([this](const Request& request) {
                    return handle_delete_model(request);
                }));
    router.add(http::verb::delete_, "/api/delete",
               auth.wrap([this](const Request& request) {
                   return handle_delete_model(request);
               }));
    router.add(http::verb::delete_, "/api/models/delete",
               auth.wrap([this](const Request& request) {
                   return handle_delete_model(request);
               }));
    router.get("/api/tags", [this](const Request& request) {
        return handle_tags(request);
    });
    router.get("/api/ollama/tags", [this](const Request& request) {
        return handle_tags(request);
    });
    router.get("/api/show", [this](const Request& request) {
        return handle_show(request);
    });
    router.post("/api/show", [this](const Request& request) {
        return handle_show(request);
    });
    router.get("/api/info", [this](const Request& request) {
        return handle_info(request);
    });
    router.get("/api/models", [this](const Request& request) {
        return handle_models(request);
    });
    router.get("/api/model", [this](const Request& request) {
        return handle_model(request);
    });
    router.get("/api/models/effective", [this](const Request& request) {
        return handle_model_effective(request);
    });
    router.get("/v1/models", [this](const Request& request) {
        return handle_v1_models(request);
    });
    router.get("/api/gpu", [this](const Request& request) {
        return handle_gpu_info(request);
    });
    router.get("/api/ps", [this](const Request& request) {
        return handle_ps(request);
    });
    router.get("/api/models/files", [this](const Request& request) {
        return handle_models_files(request);
    });
    router.post("/api/models/refresh", [this](const Request& request) {
        if (engine_service_) {
            engine_service_->refresh_models_from_dir();
        }
        return handle_models_files(request);
    });
    router.get("/api/infer/active", [this](const Request& request) {
        return handle_infer_active(request);
    });
    router.get("/api/infer/users", [this](const Request& request) {
        return handle_infer_users(request);
    });
    router.get("/api/infer/metrics", [this](const Request& request) {
        return handle_infer_metrics(request);
    });
    router.get("/metrics", [this](const Request& request) {
        return handle_prometheus_metrics(request);
    });
    router.get("/api/rpc-link-probe", [this](const Request& request) {
        return handle_rpc_link_probe(request);
    });
    router.get("/api/v1/cppworker/rpc-peers",
               [this](const Request& request) {
                   return handle_rpc_peers(request);
               });
    router.get("/api/v1/cppworker/rpc-server/log",
               auth.wrap([this](const Request& request) {
                   return handle_rpc_server_log(request);
               }));
    router.get("/api/v1/cppworker/rpc-devices",
               [this](const Request& request) {
                   return handle_rpc_devices(request);
               });
    router.get("/api/v1/cppworker/link-bench",
               [this](const Request& request) {
                   return handle_link_bench(request);
               });
    router.post("/api/v1/cppworker/link-bench",
                [this](const Request& request) {
                    return handle_link_bench(request);
                });
    router.get("/api/v1/cppworker/debug/last-prompt",
               auth.wrap([this](const Request& request) {
                   return handle_last_prompt(request);
               }));
    router.get("/api/v1/cppworker/debug/bundle",
               auth.wrap([this](const Request& request) {
                   return handle_debug_bundle(request);
               }));
    router.get("/api/models/export/manifest",
               auth.wrap([this](const Request& request) {
                   return handle_export_manifest(request);
               }));
    router.post("/api/models/import",
                auth.wrap([this](const Request& request) {
                    return handle_import_model(request);
                }));
    router.add(http::verb::head, "/api/models/export/manifest",
               auth.wrap([this](const Request& request) {
                   return handle_export_manifest(request);
               }));
    router.stream_get("/api/models/export",
                      auth.wrap_stream([this](const Request& request) {
                          return handle_export_model(request);
                      }));
    router.add(http::verb::head, "/api/models/export",
               auth.wrap([this](const Request& request) {
                   return handle_export_head(request);
               }));
    router.post("/api/v1/cppworker/capacity/plan",
                auth.wrap([this](const Request& request) {
                    return handle_capacity_plan(request);
                }));
    router.post("/api/pull", [this](const Request& request) {
        return handle_pull(request);
    });
    router.post("/api/push", [this](const Request& request) {
        return handle_unsupported_push(request);
    });
    router.get("/api/hf/search", [this](const Request& request) {
        return handle_hf_search(request);
    });
    router.get("/api/hf/files", [this](const Request& request) {
        return handle_hf_files(request);
    });
    router.post("/api/hf/download", [this](const Request& request) {
        return handle_hf_download(request);
    });
    router.get("/api/hf/progress", [this](const Request& request) {
        return handle_hf_progress(request);
    });
    router.get("/api/hf/downloads", [this](const Request& request) {
        return handle_hf_downloads(request);
    });
    router.post("/api/hf/cancel", [this](const Request& request) {
        return handle_hf_cancel(request);
    });
    router.add(http::verb::delete_, "/api/hf/cleanup",
               [this](const Request& request) {
                   return handle_hf_cleanup(request);
               });
    router.post("/api/hf/cleanup", [this](const Request& request) {
        return handle_hf_cleanup(request);
    });
    router.get("/api/v1/cppworker/config",
               [this](const Request& request) {
                   return handle_runtime_config(request);
               });
    router.get("/api/v1/cppworker/config/runtime",
               [this](const Request& request) {
                   return handle_runtime_config_loaded(request);
               });
    router.add(http::verb::put, "/api/v1/cppworker/config/update",
               auth.wrap([this](const Request& request) {
                   return handle_runtime_config_update(request);
               }));
    router.post("/api/v1/cppworker/config/reload",
                auth.wrap([this](const Request& request) {
                    return handle_runtime_config_reload(request);
                }));
    router.get("/api/v1/cppworker/flags",
               auth.wrap([this](const Request& request) {
                   return handle_flags(request);
               }));
    router.get("/api/v1/cppworker/crash-evidence",
               auth.wrap([this](const Request& request) {
                   return handle_crash_evidence(request);
               }));
    router.post("/api/v1/cppworker/reset-reload-counter",
                auth.wrap([this](const Request& request) {
                    return handle_reset_reload_counter(request);
                }));
    router.get("/api/v1/cppworker/operator-load/advice",
               [this](const Request& request) {
                   return handle_operator_load_advice(request);
               });
    router.post("/api/v1/cppworker/operator-load/advice",
                [this](const Request& request) {
                    return handle_operator_load_advice(request);
                });
    router.get("/api/v1/cppworker/metrics", [this](const Request& request) {
        return handle_info(request);
    });
    router.get("/api/models/active-queries", [this](const Request& request) {
        return handle_active_queries(request);
    });
    router.add_dispatch(http::verb::post, "/api/embed",
                        [this](const Request& request) {
                            return handle_embeddings_request(request, 0);
                        });
    router.add_dispatch(http::verb::post, "/api/embeddings",
                        [this](const Request& request) {
                            return handle_embeddings_request(request, 1);
                        });
    router.add_dispatch(http::verb::post, "/v1/embeddings",
                        [this](const Request& request) {
                            return handle_embeddings_request(request, 2);
                        });
    router.add_dispatch(http::verb::post, "/api/generate",
                        [this](const Request& request) {
                            return handle_generate_dispatch(request);
                        });
    router.add_dispatch(http::verb::post, "/api/ollama/generate",
                        [this](const Request& request) {
                            return handle_generate_dispatch(request);
                        });
    router.add_dispatch(http::verb::post, "/api/chat",
                        [this](const Request& request) {
                            return handle_chat_dispatch(request);
                        });
    router.add_dispatch(http::verb::post, "/v1/chat/completions",
                        [this](const Request& request) {
                            return handle_openai_chat_dispatch(request);
                        });
    router.add_dispatch(http::verb::post, "/v1/completions",
                        [this](const Request& request) {
                            return handle_openai_completions_dispatch(request);
                        });
    router.get("/api/models/load/progress",
               [this](const Request& request) {
                   return handle_load_progress(request);
               });
    router.stream_get("/api/models/load/progress/stream",
                      [this](const Request& request) {
                          return handle_load_progress_stream(request);
                      });
    router.add_async(http::verb::post, "/api/models/load",
                     auth.wrap_async([this](const Request& request) {
                         return make_async_model_operation(
                             request, [this](const Request& req) {
                                 return handle_load_model(req);
                             });
                     }));
    router.add_async(http::verb::post, "/load",
                     auth.wrap_async([this](const Request& request) {
                         return make_async_model_operation(
                             request, [this](const Request& req) {
                                 return handle_load_model(req);
                             });
                     }));
    router.add_async(http::verb::post, "/api/models/load-with-params",
                     auth.wrap_async([this](const Request& request) {
                         return make_async_model_operation(
                             request, [this](const Request& req) {
                                 return handle_load_with_params(req);
                             });
                     }));
    router.add_async(http::verb::post, "/api/models/reload",
                     auth.wrap_async([this](const Request& request) {
                         return make_async_model_operation(
                             request, [this](const Request& req) {
                                 return handle_reload_model(req);
                             });
                     }));
    router.post("/api/tokenize", auth.wrap([this](const Request& request) {
        return handle_tokenize(request);
    }));
    router.post("/api/cancel", auth.wrap([this](const Request& request) {
        return handle_cancel(request);
    }));
    router.post("/api/models/unload",
                auth.wrap([this](const Request& request) {
                    return handle_unload_model(request);
                }));
}

void CppWorkerAdapter::sync_generation_slots() {
    if (!generation_scheduler_ || !engine_service_) return;
    generation_scheduler_->set_max_active_slots(engine_service_->slot_count());
}

bool CppWorkerAdapter::ensure_model_loaded_for_generation(
    std::string& model, int& http_status, std::string& error) {
    if (model.empty()) model = config_.engine.default_model;
    if (model.empty()) return true;

    const EngineServiceHealth health = engine_service_->health();
    if (!health.available) {
        http_status = static_cast<int>(http::status::service_unavailable);
        error = health.error.empty() ? "engine unavailable" : health.error;
        return false;
    }
    if (health.loaded) return true;

    const EngineShowResult known = engine_service_->show(model);
    if (known.status != EngineServiceStatus::ok) {
        http_status = static_cast<int>(engine_status_to_http(known.status));
        error = known.error.empty() ? "model not found" : known.error;
        return false;
    }
    if (!generation_scheduler_) {
        http_status = static_cast<int>(http::status::service_unavailable);
        error = "generation worker is unavailable";
        return false;
    }
    switch (generation_scheduler_->try_begin_admin()) {
        case GenerationAdminStatus::acquired:
            break;
        case GenerationAdminStatus::busy:
            http_status = static_cast<int>(http::status::conflict);
            error =
                "engine is busy with a queued or running generation or another model operation; retry later";
            return false;
        case GenerationAdminStatus::stopping:
            http_status = static_cast<int>(http::status::service_unavailable);
            error = "worker is stopping";
            return false;
    }
    AdminOperationGuard admin_guard(*generation_scheduler_);
    EngineLoadOptions options;
    int profile_status = 200;
    if (!apply_profile_defaults(model, options, profile_status, error)) {
        http_status = profile_status;
        return false;
    }
    apply_max_n_ctx_cap(options, config_.engine);
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    // Lazy loads inherit profile operatorLoad; validate the capability gates
    // exactly like explicit loads before applying or shadow-dropping it.
    if (options.operator_load) {
        GgufCapabilities caps;
        if (find_model_capabilities(*engine_service_, model, "", caps)) {
            std::string validation_error;
            if (!validate_operator_load_caps(*options.operator_load, caps,
                                             validation_error)) {
                http_status = static_cast<int>(http::status::bad_request);
                error = validation_error;
                return false;
            }
        }
    }
#endif
    // Lazy loads inherit profile operatorLoad; honor the shadow gate here too
    // so a shadowed operator block is never applied on the generation path.
    if (native_operator_load_shadow_enabled()) options.operator_load.reset();
    if (!check_mtp_draft_reserve(model, "", options, error)) {
        http_status = static_cast<int>(http::status::service_unavailable);
        return false;
    }
    if (!check_native_ram_fit(config_.engine, *engine_service_, model, "",
                              options, error)) {
        http_status = static_cast<int>(http::status::service_unavailable);
        return false;
    }
    const EngineOperationResult loaded = engine_service_->load(model, "", options);
    if (loaded.status != EngineServiceStatus::ok) {
        http_status = static_cast<int>(engine_status_to_http(loaded.status));
        error = loaded.error.empty() ? "failed to load model" : loaded.error;
        return false;
    }
    sync_generation_slots();
    return true;
}

void CppWorkerAdapter::record_last_prompt(
    const EngineGenerateRequest& request,
    const EngineGenerateResult& result, const char* endpoint) {
    LastPrompt snapshot;
    snapshot.present = true;
    snapshot.model = result.model.empty() ? request.model : result.model;
    snapshot.endpoint = endpoint;
    if (!request.prompt.empty()) {
        snapshot.prompt_chars = request.prompt.size();
    } else {
        for (const auto& message : request.chat_messages) {
            snapshot.prompt_chars += message.content.size();
        }
    }
    snapshot.prompt_tokens = result.prompt_token_count;
    snapshot.generated_tokens = result.generated_token_count;
    snapshot.prompt_tokens_reused = result.prompt_tokens_reused;
    snapshot.request_id = request.request_id;
    snapshot.has_tools = !request.tools.empty();
    snapshot.status =
        result.status == EngineServiceStatus::ok ? "ok" : "failed";
    snapshot.error = result.error;
    snapshot.timestamp = utc_timestamp();
    if (!snapshot.model.empty()) {
        const EngineShowResult shown = engine_service_->show(snapshot.model);
        if (shown.status == EngineServiceStatus::ok && shown.has_metadata) {
            snapshot.n_ctx_loaded = shown.metadata.n_ctx;
        }
    }
    {
        std::ostringstream line;
        line << snapshot.timestamp << " inference endpoint="
             << snapshot.endpoint << " model=" << snapshot.model
             << " status=" << snapshot.status
             << " prompt_tokens=" << snapshot.prompt_tokens
             << " generated_tokens=" << snapshot.generated_tokens
             << " prompt_tokens_reused=" << snapshot.prompt_tokens_reused
             << " request_id=" << snapshot.request_id;
        if (!snapshot.error.empty()) {
            line << " error=" << debug_log_line(snapshot.error);
        }
        record_debug_log(line.str());
    }
    {
        std::lock_guard<std::mutex> lock(last_prompt_mutex_);
        last_prompt_ = std::move(snapshot);
    }
}

void CppWorkerAdapter::record_debug_log(const std::string& line) const {
    std::lock_guard<std::mutex> lock(debug_log_mutex_);
    debug_log_.push_back(debug_log_line(line));
    while (debug_log_.size() > 256) debug_log_.pop_front();
}

std::string CppWorkerAdapter::debug_log_text() const {
    std::lock_guard<std::mutex> lock(debug_log_mutex_);
    std::string text;
    for (const auto& line : debug_log_) {
        text += line;
        text.push_back('\n');
    }
    return text;
}

const CppWorkerConfig& CppWorkerAdapter::config() const noexcept {
    return config_;
}

CppWorkerState CppWorkerAdapter::snapshot() const {
    std::lock_guard<std::mutex> lock(state_mutex_);
    return state_;
}

std::string CppWorkerAdapter::reported_version() const {
    const CppWorkerState state = snapshot();
    // Go uses "initializing" while its backend is nil. Keep that contract when
    // a composition root explicitly clears the state value, so the health
    // response can never carry an empty version.
    if (state.bridge_version.empty()) {
        return kInitializingVersion;
    }
    return state.bridge_version;
}

Response CppWorkerAdapter::handle_health(const Request&) const {
    // Keep the Go-compatible status/version pair. When a real engine is
    // available, version is the actual llama.cpp version; otherwise the state
    // fallback (including "initializing") is retained. The engine object makes
    // loaded/unloaded/unavailable state explicit instead of inventing one.
    const EngineServiceHealth health = engine_service_->health();
    const std::string version =
        health.available && !health.version.empty()
            ? health.version
            : reported_version();
    json out = json{
        {"status", "ok"},
        {"version", version},
        {"engine",
         json{
             {"available", health.available},
             {"loaded", health.loaded},
             {"state", health.state},
             {"loaded_model", health.loaded_model},
         }},
    };
    if (health.loaded && !health.loaded_model.empty()) {
        const EngineLoadOptions loaded = engine_service_->loaded_load_options();
        if (loaded.slot_plan) {
            const EngineSlotPlan& plan = *loaded.slot_plan;
            json classes = json::array();
            for (const auto& cls : plan.classes) {
                classes.push_back(json{{"name", cls.name},
                                       {"count", cls.count},
                                       {"ctx", cls.ctx}});
            }
            json plan_json = json{{"version", plan.version},
                                  {"total_ctx", plan.total_ctx},
                                  {"reserve", plan.reserve},
                                  {"classes", classes}};
            if (!plan.policy.empty()) plan_json["policy"] = plan.policy;
            out["slot_plans"] = json{{health.loaded_model,
                                      json{{"plan", plan_json},
                                           {"classes", classes},
                                           {"total_ctx", plan.total_ctx},
                                           {"reserve", plan.reserve},
                                           {"kv_unified", true}}}};
        }
    }
    return ok_json(out);
}

Response CppWorkerAdapter::handle_version(const Request&) const {
    // Go handleCppWorkerVersion: {"version": backend.Version()} plus
    // pkg/version.About.Fields(). The adapter "version" is the bridge/engine
    // version, not the distribution build_version.
    json out = build_identity_fields(config_.build_identity);
    out["version"] = reported_version();
    return ok_json(out);
}

Response CppWorkerAdapter::handle_tags(const Request&) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }

    const EngineModelListResult result = engine_service_->list_models();
    if (result.status != EngineServiceStatus::ok) {
        return engine_error_response(result.status, result.error,
                                     "failed to list models");
    }

    json models = json::array();
    for (const auto& entry : result.models) {
        json item = {
            {"name", entry.name},
            {"model", entry.name},
            {"loaded", entry.loaded},
            {"state", native_model_state(entry.loaded, entry.unloading)},
            {"default", entry.is_default},
        };
        if (entry.has_size) {
            item["size"] = entry.size_bytes;
            item["digest"] = model_digest(entry.path, entry.name,
                                          entry.size_bytes);
        }
        const std::time_t modified_at = file_modified_time(entry.path);
        if (modified_at != 0) {
            item["modified_at"] = utc_timestamp_value(modified_at);
        }
        std::string architecture;
        std::string parameter_size = "unknown";
        std::uint64_t tags_layers = 0;
        std::uint64_t tags_embd = 0;
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
        const GgufCapabilities tags_caps =
            read_gguf_capabilities(entry.path);
        if (tags_caps.has_capabilities) {
            architecture = tags_caps.architecture;
            tags_layers = tags_caps.n_layers;
            tags_embd = tags_caps.n_embd;
            if (!tags_caps.size_label.empty()) {
                parameter_size = tags_caps.size_label;
            }
        }
#endif
        if (parameter_size == "unknown" && tags_layers > 0 &&
            tags_embd > 0 &&
            tags_layers <= std::numeric_limits<std::uint32_t>::max() &&
            tags_embd <= std::numeric_limits<std::uint32_t>::max()) {
            parameter_size = parameter_size_string(
                static_cast<std::uint32_t>(tags_layers),
                static_cast<std::uint32_t>(tags_embd));
        }
        if (architecture.empty()) {
            const EngineShowResult shown =
                engine_service_->show(entry.name);
            if (shown.status == EngineServiceStatus::ok) {
                if (shown.has_metadata) {
                    architecture = shown.metadata.architecture;
                }
                if (shown.has_size && shown.size_bytes > 0 &&
                    !item.contains("size")) {
                    item["size"] = shown.size_bytes;
                    item["digest"] =
                        model_digest(entry.path, entry.name,
                                     shown.size_bytes);
                }
            }
        }
        json details = {
            {"format", "gguf"},
            {"parameter_size", parameter_size},
            {"quantization_level",
             quantization_from_path(entry.path).empty()
                 ? std::string("unknown")
                 : quantization_from_path(entry.path)},
        };
        if (!architecture.empty()) {
            details["family"] = architecture;
            details["families"] = json::array({architecture});
        }
        for (const auto& alias : engine_service_->aliases()) {
            if (alias.name != entry.name) continue;
            details["parent_model"] =
                std::filesystem::path(alias.source).stem().string();
            break;
        }
        item["details"] = std::move(details);
        models.push_back(std::move(item));
    }
    return ok_json(json{{"models", std::move(models)}});
}

#if defined(OL_CPPWORKER_ENGINE_ENABLED)
void append_gguf_geometry_fields(json& item, const GgufCapabilities& caps);
void append_flat_kv_plan_fields(json& item, const GgufCapabilities& caps,
                                std::uint32_t context,
                                const std::string& kv_type);
#endif
void append_split_fields(json& item, const EngineLoadOptions& options);
void append_operator_load_fields(json& item, EngineService& engine_service);

Response CppWorkerAdapter::handle_show(const Request& request) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }

    std::string name;
    bool present = false;
    std::string error;
    if (!read_query_alias(request, name, present, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!request.body().empty()) {
        json body;
        if (!parse_json_object(request.body(), body, error)) {
            return error_response(http::status::bad_request, error);
        }
        std::string body_name;
        bool has_body_name = false;
        if (!read_json_alias(body, body_name, has_body_name, error)) {
            return error_response(http::status::bad_request, error);
        }
        if (has_body_name) {
            if (present && name != body_name) {
                return error_response(http::status::bad_request,
                                      "'name' and 'model' values must match");
            }
            name = body_name;
            present = true;
        }
    }

    const EngineShowResult result = engine_service_->show(name);
    if (result.status != EngineServiceStatus::ok) {
        return engine_error_response(result.status, result.error,
                                     "failed to show model");
    }

    json out = {
        {"name", result.name},
        {"model", result.name},
        {"configured", true},
        {"loaded", result.loaded},
        {"state", native_model_state(result.loaded, result.unloading)},
        {"default", result.is_default},
    };
    if (result.has_size) {
        out["size"] = result.size_bytes;
    }
    if (result.has_metadata) {
        out["metadata"] = {
            {"n_vocab", result.metadata.n_vocab},
            {"n_ctx_train", result.metadata.n_ctx_train},
            {"n_embd", result.metadata.n_embd},
            {"n_layer", result.metadata.n_layer},
            {"n_ctx", result.metadata.n_ctx},
            {"n_batch", result.metadata.n_batch},
            {"n_ubatch", result.metadata.n_ubatch},
            {"n_seq_max", result.metadata.n_seq_max},
            {"architecture", result.metadata.architecture},
            {"model_description", result.metadata.model_description},
        };
    }
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    const EngineModelListResult list = engine_service_->list_models();
    if (list.status == EngineServiceStatus::ok) {
        for (const auto& entry : list.models) {
            if (entry.name != result.name) continue;
            const GgufCapabilities caps = read_gguf_capabilities(entry.path);
            if (entry.has_size || result.has_size) {
                const std::uint64_t shown_size =
                    result.has_size ? result.size_bytes : entry.size_bytes;
                out["digest"] =
                    model_digest(entry.path, entry.name, shown_size);
            }
            const std::time_t modified_at = file_modified_time(entry.path);
            if (modified_at != 0) {
                out["modified_at"] = utc_timestamp_value(modified_at);
            }
            std::string show_parameter = "unknown";
            if (caps.has_capabilities) {
                if (!caps.size_label.empty()) {
                    show_parameter = caps.size_label;
                } else if (caps.n_layers > 0 && caps.n_embd > 0 &&
                           caps.n_layers <=
                               std::numeric_limits<std::uint32_t>::max() &&
                           caps.n_embd <=
                               std::numeric_limits<std::uint32_t>::max()) {
                    show_parameter = parameter_size_string(
                        static_cast<std::uint32_t>(caps.n_layers),
                        static_cast<std::uint32_t>(caps.n_embd));
                }
            }
            json details = {
                {"format", "gguf"},
                {"parameter_size", show_parameter},
                {"quantization_level",
                 quantization_from_path(entry.path).empty()
                     ? std::string("unknown")
                     : quantization_from_path(entry.path)},
            };
            const std::string show_architecture =
                caps.has_capabilities ? caps.architecture
                                      : (result.has_metadata
                                             ? result.metadata.architecture
                                             : std::string());
            if (!show_architecture.empty()) {
                details["family"] = show_architecture;
                details["families"] = json::array({show_architecture});
            }
            for (const auto& alias : engine_service_->aliases()) {
                if (alias.name != entry.name) continue;
                details["parent_model"] =
                    std::filesystem::path(alias.source).stem().string();
                break;
            }
            out["details"] = std::move(details);
            if (caps.has_capabilities) {
                out["capabilities"] = gguf_capabilities_json(caps);
                out["loadCapabilities"] = gguf_load_capabilities_json(caps);
                append_gguf_geometry_fields(out, caps);
                std::uint32_t context = 0;
                if (result.has_metadata) {
                    context = result.metadata.n_ctx;
                } else if (caps.max_context > 0 &&
                           caps.max_context <=
                               std::numeric_limits<std::uint32_t>::max()) {
                    context = static_cast<std::uint32_t>(caps.max_context);
                }
                std::string kv_type = "f16";
                if (result.loaded) {
                    const EngineLoadOptions loaded =
                        engine_service_->loaded_load_options();
                    if (loaded.kv_cache_type) {
                        kv_type = *loaded.kv_cache_type;
                    }
                }
                append_flat_kv_plan_fields(out, caps, context, kv_type);
            }
            break;
        }
    }
#endif
    if (result.loaded) {
        append_operator_load_fields(out, *engine_service_);
        append_split_fields(out, engine_service_->loaded_load_options());
    }
    return ok_json(out);
}

bool string_ends_with_ci(const std::string& value,
                         const std::string& suffix) {
    if (value.size() < suffix.size()) return false;
    return std::equal(suffix.begin(), suffix.end(),
                      value.begin() +
                          static_cast<std::ptrdiff_t>(value.size() - suffix.size()),
                      [](char lhs, char rhs) {
                          return std::tolower(static_cast<unsigned char>(lhs)) ==
                                 std::tolower(static_cast<unsigned char>(rhs));
                      });
}

Response CppWorkerAdapter::handle_capacity_plan(const Request& request) {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    std::string error;
    json body = json::object();
    if (!request.body().empty() &&
        !parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (body.contains("model") && !body.at("model").is_null() &&
        !body.at("model").is_string()) {
        return error_response(http::status::bad_request,
                              "'model' must be a string");
    }
    const std::string requested_model =
        body.contains("model") && body.at("model").is_string()
            ? body.at("model").get<std::string>()
            : std::string{};
    bool lease = true;
    if (body.contains("lease") && !body.at("lease").is_null()) {
        if (!body.at("lease").is_boolean()) {
            return error_response(http::status::bad_request,
                                  "'lease' must be a boolean");
        }
        lease = body.at("lease").get<bool>();
    }
    for (const char* field : {"lease", "allow_last_known"}) {
        if (body.contains(field) && !body.at(field).is_null() &&
            !body.at(field).is_boolean()) {
            return error_response(http::status::bad_request,
                                  std::string("'") + field +
                                      "' must be a boolean");
        }
    }
    constexpr std::uint64_t kMiB = 1024ull * 1024ull;
    const std::uint64_t ram_free = detect_free_ram_bytes();
    const std::uint64_t ram_total = detect_total_ram_bytes();
    const std::uint64_t vram_free = detect_free_vram_bytes();
    const std::uint64_t vram_total = detect_total_vram_bytes();
    std::vector<std::pair<std::string, std::size_t>> active;
    if (generation_scheduler_) {
        for (const auto& item : generation_scheduler_->activity_snapshot()) {
            active.emplace_back(item.model, item.active ? 1u : 0u);
        }
    }
    json models = json::array();
    if (const EngineModelListResult list = engine_service_->list_models();
        list.status == EngineServiceStatus::ok) {
        for (const auto& entry : list.models) {
            std::size_t active_queries = 0;
            for (const auto& item : active) {
                if (item.first == entry.name) active_queries += item.second;
            }
            const std::uint64_t size_vram = estimate_native_size_vram(
                *engine_service_, config_.engine, entry);
            json item = {
                {"name", entry.name},
                {"state", native_model_state(entry.loaded, entry.unloading)},
                {"size_vram", size_vram},
                {"vram_usage", size_vram},
                {"active_queries", active_queries},
            };
            if (entry.has_size) item["size_bytes"] = entry.size_bytes;
            models.push_back(std::move(item));
        }
    }
    const auto now_ms = std::chrono::duration_cast<std::chrono::milliseconds>(
        std::chrono::system_clock::now().time_since_epoch()).count();
    std::string plan_id;
    {
        std::lock_guard<std::mutex> lock(capacity_mutex_);
        plan_id = "native-capacity-" + std::to_string(now_ms) + "-" +
                  std::to_string(++capacity_plan_seq_);
        if (lease) {
            capacity_leases_[plan_id] =
                CapacityLease{requested_model,
                              std::chrono::steady_clock::now() +
                                  std::chrono::seconds(60)};
        }
    }
    json rpc_servers = json::object();
    json rpc_excluded = json::object();
    json rpc_active = json::array();
    bool rpc_ready = false;
    std::uint64_t remote_vram_free = 0;
    std::uint64_t remote_vram_total = 0;
    std::uint64_t remote_ram_free = 0;
    std::uint64_t remote_ram_total = 0;
    int remote_vram_nodes = 0;
    int remote_ram_nodes = 0;
    int remote_device_count = 0;
    bool remote_memory_known = false;
    if (config_.engine.rpc_enabled) {
        for (const auto& endpoint : config_.engine.rpc_servers) {
            int latency_ms = 0;
            std::string error;
            const bool reachable =
                probe_rpc_endpoint(endpoint, 1500, latency_ms, error);
            if (reachable) {
                std::string gate_reason;
                if (!engine_service_->rpc_server_admitted(endpoint,
                                                          gate_reason)) {
                    rpc_excluded[endpoint] = gate_reason;
                    continue;
                }
                json server_info = json{
                    {"reachable", true},
                    {"latencyMs", latency_ms},
                };
                RpcMemoryInfo memory;
                if (query_remote_rpc_memory(endpoint, memory)) {
                    remote_memory_known = true;
                    remote_vram_free += memory.vram_free;
                    remote_vram_total += memory.vram_total;
                    remote_ram_free += memory.ram_free;
                    remote_ram_total += memory.ram_total;
                    remote_vram_nodes += memory.vram_devices;
                    remote_ram_nodes += memory.ram_devices;
                    remote_device_count += memory.vram_devices + memory.ram_devices;
                    server_info["vramFreeMB"] = memory.vram_free / kMiB;
                    server_info["vramTotalMB"] = memory.vram_total / kMiB;
                    server_info["ramFreeMB"] = memory.ram_free / kMiB;
                    server_info["ramTotalMB"] = memory.ram_total / kMiB;
                    server_info["devices"] = memory.vram_devices + memory.ram_devices;
                }
                rpc_servers[endpoint] = std::move(server_info);
                rpc_active.push_back(endpoint);
                rpc_ready = true;
            } else {
                rpc_excluded[endpoint] =
                    error.empty() ? "unreachable" : error;
            }
        }
    }
    json response = {
        {"plan_id", plan_id},
        {"fresh", true},
        {"capacity_source", "native_probe"},
        {"snapshot_age_sec", 0},
        {"snapshot_seq", 0},
        {"capacity_epoch", 0},
        {"rpc_registry_stale", false},
        {"rpc_registry_expected_devices", remote_device_count},
        {"rpc_registry_actual_devices", remote_device_count},
        {"device_classification", json{
            {"vramDevices", remote_vram_nodes},
            {"ramDevices", remote_ram_nodes},
            {"source", remote_memory_known ? "rpc-manifest" : "unavailable"},
        }},
        {"rpc_ready", rpc_ready},
        {"rpc_servers", rpc_servers},
        {"rpc_excluded", rpc_excluded},
        {"models", std::move(models)},
        {"rpc_enabled", config_.engine.rpc_enabled},
        {"rpc_servers_active", rpc_active},
        {"available_vram_mb", vram_free / kMiB},
        {"total_vram_mb", vram_total / kMiB},
        {"available_ram_mb", ram_free / kMiB},
        {"ram_local_avail_mb", ram_free / kMiB},
        {"total_ram_mb", ram_total / kMiB},
        {"ram_local_total_mb", ram_total / kMiB},
        {"vram_layout_free_mb", (vram_free + remote_vram_free) / kMiB},
        {"vram_layout_total_mb", (vram_total + remote_vram_total) / kMiB},
        {"vram_local_free_mb", vram_free / kMiB},
        {"vram_local_total_mb", vram_total / kMiB},
        {"vram_remote_free_mb", remote_vram_free / kMiB},
        {"vram_remote_total_mb", remote_vram_total / kMiB},
        {"vram_remote_nodes", remote_vram_nodes},
        {"ram_remote_free_mb", remote_ram_free / kMiB},
        {"ram_remote_total_mb", remote_ram_total / kMiB},
        {"ram_remote_nodes", remote_ram_nodes},
        {"ram_remote_known", remote_memory_known},
        {"vram_remote_source", remote_memory_known ? "rpc-manifest" : "disabled"},
        {"vram_known", vram_total > 0},
        {"ram_effective_avail_mb", ram_free / kMiB},
        {"ram_usable_mb",
         (ram_free > 4ull * 1024ull * 1024ull * 1024ull
              ? (ram_free - 4ull * 1024ull * 1024ull * 1024ull) / kMiB
              : 0)},
        {"ram_limit_mb", 0},
        {"ram_limit_known", false},
        {"ram_cgroup_current_known", false},
        {"ram_source", "native_probe"},
        {"ram_swap_total_mb", 0},
        {"ram_swap_free_mb", 0},
        {"ram_swap_known", false},
        {"note", "native flat capacity probe; RPC remote VRAM/RAM comes from the donor manifest and reported device memory, without full memfit accounting; lease is a one-time 60s plan token"},
    };
    if (lease) {
        response["expires_at"] =
            utc_timestamp_value(std::time(nullptr) + 60);
    }
    return ok_json(response);
}

namespace {

struct ExportPartInfo {
    std::filesystem::path path;
    std::string name;
    std::uintmax_t size = 0;
    int index = 0;
    bool exists = false;
};

struct ExportModelInfo {
    std::filesystem::path path;
    std::string filename;
    bool split = false;
    bool complete = true;
    std::uintmax_t total_bytes = 0;
    std::vector<ExportPartInfo> parts;
};

std::vector<ExportPartInfo> collect_export_parts(
    const std::filesystem::path& model_path, bool& split, bool& complete,
    std::uintmax_t& total_bytes) {
    std::vector<ExportPartInfo> parts;
    const std::string filename = model_path.filename().string();
    std::string base;
    int part = 0;
    int total = 0;
    split = parse_split_gguf_filename(filename, base, part, total);
    complete = true;
    total_bytes = 0;
    const auto add_part = [&](const std::filesystem::path& path, int index) {
        ExportPartInfo item;
        item.path = path;
        item.name = path.filename().string();
        item.index = index;
        std::error_code size_error;
        if (std::filesystem::is_regular_file(path, size_error) &&
            !size_error) {
            std::error_code file_size_error;
            item.size = std::filesystem::file_size(path, file_size_error);
            item.exists = !file_size_error;
            if (!item.exists) item.size = 0;
        } else {
            complete = false;
        }
        total_bytes += item.size;
        parts.push_back(std::move(item));
    };
    if (split) {
        const std::string prefix =
            filename.substr(0, filename.size() - 20);
        const auto pad5 = [](int value) {
            std::string text = std::to_string(value);
            return std::string(5 - text.size(), '0') + text;
        };
        for (int index = 1; index <= total; ++index) {
            add_part(model_path.parent_path() /
                         (prefix + "-" + pad5(index) + "-of-" +
                          pad5(total) + ".gguf"),
                     index);
        }
    } else {
        add_part(model_path, 1);
    }
    return parts;
}

std::string export_model_name(const EngineModelListResult& list,
                              const std::string& requested,
                              std::filesystem::path& path, bool& found) {
    found = false;
    for (const auto& entry : list.models) {
        if (entry.name == requested ||
            std::filesystem::path(entry.path).filename().string() ==
                requested ||
            std::filesystem::path(entry.path).filename().string() ==
                requested + ".gguf") {
            path = entry.path;
            found = true;
            return entry.name;
        }
    }
    return {};
}

bool export_path_is_managed(const CppWorkerAdapter*,
                            const std::string& models_dir,
                            const std::filesystem::path& path,
                            std::filesystem::path& canonical) {
    if (models_dir.empty()) return false;
    std::error_code error;
    const std::filesystem::path canonical_dir =
        std::filesystem::weakly_canonical(models_dir, error);
    canonical = std::filesystem::weakly_canonical(path, error);
    if (error) return false;
    const std::filesystem::path relative =
        std::filesystem::relative(canonical, canonical_dir, error);
    return !error && !relative.empty() &&
           relative.string().rfind("..", 0) != 0;
}

} // namespace

Response CppWorkerAdapter::handle_export_manifest(
    const Request& request) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    std::string name;
    query_parameter(request, "name", name);
    if (name.empty()) {
        return error_response(http::status::bad_request,
                              "name query parameter is required");
    }
    const EngineModelListResult list = engine_service_->list_models();
    if (list.status != EngineServiceStatus::ok) {
        return engine_error_response(list.status, list.error,
                                     "failed to list models");
    }
    std::filesystem::path path;
    bool found = false;
    export_model_name(list, name, path, found);
    if (!found) {
        return error_response(http::status::not_found,
                              "model not found: " + name);
    }
    std::filesystem::path canonical;
    if (!export_path_is_managed(this, config_.engine.models_dir, path,
                                canonical)) {
        return error_response(
            http::status::forbidden,
            "model path escapes the models directory");
    }
    bool split = false;
    bool complete = true;
    std::uintmax_t total_bytes = 0;
    const std::vector<ExportPartInfo> parts =
        collect_export_parts(canonical, split, complete, total_bytes);
    json part_list = json::array();
    for (const auto& part : parts) {
        part_list.push_back(json{{"name", part.name},
                                 {"size", part.size},
                                 {"index", part.index},
                                 {"exists", part.exists}});
    }
    return ok_json(json{
        {"name", canonical.filename().string()},
        {"model", canonical.filename().string()},
        {"split", split},
        {"complete", complete},
        {"fileCount", parts.size()},
        {"totalBytes", total_bytes},
        {"parts", std::move(part_list)},
    });
}

Response CppWorkerAdapter::handle_import_model(const Request& request) {
    const auto bad = [](http::status status, const std::string& error,
                        const std::string& code) {
        return json_response(status, json{{"error", error}, {"code", code}});
    };
    std::string raw_filename;
    query_parameter(request, "filename", raw_filename);
    const std::string filename =
        std::filesystem::path(raw_filename).filename().string();
    if (raw_filename.empty()) {
        return bad(http::status::bad_request, "filename is required",
                   "filename_required");
    }
    if (filename.empty() || filename == "." ||
        raw_filename.find('/') != std::string::npos ||
        raw_filename.find('\\') != std::string::npos) {
        return bad(http::status::bad_request,
                   "filename must be a plain file name (no path separators)",
                   "invalid_filename");
    }
    if (!string_ends_with_ci(filename, ".gguf")) {
        return bad(http::status::bad_request,
                   "only .gguf files can be imported", "invalid_filename");
    }
    const std::string& dir = config_.engine.models_dir;
    if (dir.empty()) {
        return error_response(http::status::service_unavailable,
                              "models directory is not configured");
    }
    std::error_code directory_error;
    std::filesystem::create_directories(dir, directory_error);
    const std::filesystem::path final_path =
        std::filesystem::path(dir) / filename;
    const std::filesystem::path temp_path =
        std::filesystem::path(final_path.string() + ".importing");
    std::string overwrite_text;
    const bool overwrite =
        query_parameter(request, "overwrite", overwrite_text) &&
        (overwrite_text == "1" || overwrite_text == "true" ||
         overwrite_text == "True");
    std::error_code exists_error;
    const bool exists = std::filesystem::exists(final_path, exists_error);
    if (exists && !overwrite) {
        return json_response(http::status::conflict,
                             json{{"error",
                                   "model \"" + filename +
                                       "\" already exists on this worker"},
                                  {"code", "model_exists"}});
    }
    if (!valid_gguf_header(request.body())) {
        return bad(http::status::bad_request,
                   "uploaded file is not a valid GGUF header", "invalid_gguf");
    }
    {
        std::ofstream out(temp_path, std::ios::binary | std::ios::trunc);
        if (!out) {
            return error_response(http::status::internal_server_error,
                                  "cannot create temp file: " +
                                      temp_path.string());
        }
        out.write(request.body().data(),
                  static_cast<std::streamsize>(request.body().size()));
        out.flush();
        if (!out) {
            std::filesystem::remove(temp_path, exists_error);
            return error_response(http::status::internal_server_error,
                                  "cannot flush temp file");
        }
    }
    const std::uint64_t received = request.body().size();
    std::string size_text;
    if (query_parameter(request, "size", size_text) && !size_text.empty()) {
        try {
            const std::uint64_t expected = std::stoull(size_text);
            if (expected != received) {
                std::filesystem::remove(temp_path, exists_error);
                return json_response(
                    http::status::bad_request,
                    json{{"error", "size mismatch: got " +
                                       std::to_string(received) +
                                       " bytes, want " +
                                       std::to_string(expected)},
                         {"code", "size_mismatch"},
                         {"received", received},
                         {"expected", expected}});
            }
        } catch (...) {
        }
    }
    unsigned char digest[SHA256_DIGEST_SIZE] = {};
    sha256_hash(digest,
                reinterpret_cast<const unsigned char*>(request.body().data()),
                request.body().size());
    const std::string sha256 = hex_bytes(digest, sizeof(digest));
    std::string expected_sha;
    if (query_parameter(request, "sha256", expected_sha) &&
        !expected_sha.empty()) {
        for (char& c : expected_sha) {
            if (c >= 'A' && c <= 'Z') c = static_cast<char>(c - 'A' + 'a');
        }
        if (expected_sha != sha256) {
            std::filesystem::remove(temp_path, exists_error);
            return json_response(
                http::status::bad_request,
                json{{"error", "sha256 mismatch"},
                     {"code", "sha256_mismatch"},
                     {"received", sha256},
                     {"expected", expected_sha}});
        }
    }
    // R1252: reject structurally corrupt GGUF at import time, not just a
    // magic/version header. The full model load still validates tensor data.
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    {
        gguf_init_params params{};
        params.no_alloc = true;
        params.ctx = nullptr;
        gguf_context* context =
            gguf_init_from_file(temp_path.string().c_str(), params);
        if (context == nullptr) {
            std::filesystem::remove(temp_path, exists_error);
            return bad(http::status::bad_request,
                       "uploaded file is not a structurally valid GGUF",
                       "invalid_gguf");
        }
        gguf_free(context);
    }
#endif
    if (overwrite) {
        std::filesystem::remove(final_path, exists_error);
    }
    std::error_code rename_error;
    std::filesystem::rename(temp_path, final_path, rename_error);
    if (rename_error) {
        std::filesystem::remove(temp_path, exists_error);
        return error_response(http::status::internal_server_error,
                              "cannot move into place: " +
                                  rename_error.message());
    }
    std::string model_name = filename;
    model_name.resize(model_name.size() - 5);
    engine_service_->add_model_file(model_name, final_path.string());
    return ok_json(json{{"filename", filename},
                        {"path", final_path.string()},
                        {"sizeBytes", received},
                        {"sha256", sha256}});
}

StreamResponse CppWorkerAdapter::handle_export_model(
    const Request& request) const {
    const auto stream_json = [](
                                http::status status, const json& body,
                                std::vector<std::pair<std::string, std::string>>
                                    extra_headers = {}) {
        StreamResponse response;
        response.status = status;
        response.content_type = "application/json";
        for (const auto& header : extra_headers) {
            response.headers.push_back(header);
        }
        const std::string payload = body.dump();
        response.start = [payload](StreamWriter writer) {
            writer.write(payload);
            writer.finish();
        };
        return response;
    };
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        json body;
        try {
            body = json::parse(unavailable.body());
        } catch (...) {
            body = json{{"error", "engine unavailable"}};
        }
        return stream_json(unavailable.result(), body);
    }
    std::string name;
    query_parameter(request, "name", name);
    if (name.empty()) {
        return stream_json(http::status::bad_request,
                           json{{"error", "name query parameter is required"}});
    }
    const EngineModelListResult list = engine_service_->list_models();
    if (list.status != EngineServiceStatus::ok) {
        return stream_json(engine_status_to_http(list.status),
                           json{{"error", list.error}});
    }
    std::filesystem::path path;
    bool found = false;
    export_model_name(list, name, path, found);
    if (!found) {
        return stream_json(http::status::not_found,
                           json{{"error", "model not found: " + name}});
    }
    std::filesystem::path canonical;
    if (!export_path_is_managed(this, config_.engine.models_dir, path,
                                canonical)) {
        return stream_json(
            http::status::forbidden,
            json{{"error", "model path escapes the models directory"}});
    }
    bool split = false;
    bool complete = true;
    std::uintmax_t total_bytes = 0;
    const std::vector<ExportPartInfo> parts =
        collect_export_parts(canonical, split, complete, total_bytes);
    if (split && !complete) {
        return stream_json(http::status::conflict,
                           json{{"error", "split model is incomplete"}});
    }
    int chosen = 0;
    std::string part_text;
    if (query_parameter(request, "part", part_text) && !part_text.empty()) {
        if (!split) {
            return stream_json(
                http::status::not_found,
                json{{"error", "this model is a single file: no parts to select"}});
        }
        try {
            std::size_t consumed = 0;
            chosen = std::stoi(part_text, &consumed, 10);
            if (consumed != part_text.size()) chosen = 0;
        } catch (...) {
            chosen = 0;
        }
        if (chosen < 1 || chosen > static_cast<int>(parts.size())) {
            return stream_json(
                http::status::not_found,
                json{{"error", "part is out of range"},
                     {"parts", parts.size()}});
        }
    } else if (split) {
        return stream_json(
            http::status::conflict,
            json{{"error", "split model requires part=1..N"},
                 {"parts", parts.size()}});
    } else {
        chosen = 1;
    }
    const ExportPartInfo& selected =
        parts[static_cast<std::size_t>(chosen - 1)];
    if (!selected.exists) {
        return stream_json(http::status::not_found,
                           json{{"error", "selected part is missing"}});
    }
    {
        std::ifstream probe(selected.path, std::ios::binary);
        if (!probe) {
            return stream_json(http::status::not_found,
                               json{{"error", "cannot open model file"}});
        }
    }
    const std::time_t selected_modified =
        file_modified_time(selected.path.string());
    const std::string selected_http_date =
        selected_modified != 0 ? http_date_value(selected_modified) : "";
    const auto range_header = request["Range"];
    const auto if_modified_header = request["If-Modified-Since"];
    const auto if_range_header = request["If-Range"];
    const auto if_none_match_header = request["If-None-Match"];
    const std::string selected_etag =
        "\"" + std::to_string(selected.size) + "-" +
        std::to_string(selected_modified) + "\"";
    const auto etag_matches = [&](const std::string& header,
                                  bool allow_weak) {
        if (header == "*") return true;
        std::size_t start = 0;
        while (start <= header.size()) {
            const std::size_t comma = header.find(',', start);
            std::string candidate =
                header.substr(start, comma == std::string::npos
                                        ? std::string::npos
                                        : comma - start);
            const auto first = candidate.find_first_not_of(" \t");
            const auto last = candidate.find_last_not_of(" \t");
            candidate = first == std::string::npos
                            ? std::string()
                            : candidate.substr(first, last - first + 1);
            if (candidate.rfind("W/", 0) == 0) {
                if (!allow_weak) {
                    if (comma == std::string::npos) break;
                    start = comma + 1;
                    continue;
                }
                candidate = candidate.substr(2);
            }
            if (candidate == selected_etag) return true;
            if (comma == std::string::npos) break;
            start = comma + 1;
        }
        return false;
    };
    if (!if_none_match_header.empty() &&
        etag_matches(std::string(if_none_match_header.begin(),
                                 if_none_match_header.end()),
                     true)) {
        StreamResponse not_modified;
        not_modified.status = http::status::not_modified;
        not_modified.content_type.clear();
        not_modified.headers.emplace_back("Accept-Ranges", "bytes");
        if (!selected_http_date.empty()) {
            not_modified.headers.emplace_back("Last-Modified",
                                              selected_http_date);
        }
        not_modified.headers.emplace_back("ETag", selected_etag);
        not_modified.headers.emplace_back("X-Model-Filename", selected.name);
        not_modified.headers.emplace_back("X-Model-SizeBytes",
                                          std::to_string(selected.size));
        not_modified.start = [](StreamWriter writer) { writer.finish(); };
        return not_modified;
    }
    bool honor_range = true;
    if (!range_header.empty() && !if_range_header.empty()) {
        bool matches = false;
        const std::string if_range_text(if_range_header.begin(),
                                       if_range_header.end());
        if (if_range_text.rfind("\"", 0) == 0 ||
            if_range_text.rfind("W/", 0) == 0) {
            matches = etag_matches(if_range_text, false);
        } else {
            std::time_t if_range_time = 0;
            matches =
                parse_http_date_value(if_range_text, if_range_time) &&
                selected_modified != 0 &&
                selected_modified <= if_range_time;
        }
        if (!matches) honor_range = false;
    }
    if (range_header.empty() && !if_modified_header.empty()) {
        std::time_t since = 0;
        if (parse_http_date_value(
                std::string(if_modified_header.begin(),
                            if_modified_header.end()),
                since) &&
            selected_modified != 0 && selected_modified <= since) {
            StreamResponse not_modified;
            not_modified.status = http::status::not_modified;
            not_modified.content_type.clear();
            not_modified.headers.emplace_back("Accept-Ranges", "bytes");
            if (!selected_http_date.empty()) {
                not_modified.headers.emplace_back("Last-Modified",
                                                  selected_http_date);
            }
            not_modified.headers.emplace_back("ETag", selected_etag);
            not_modified.headers.emplace_back("X-Model-Filename",
                                              selected.name);
            not_modified.headers.emplace_back(
                "X-Model-SizeBytes", std::to_string(selected.size));
            not_modified.start = [](StreamWriter writer) { writer.finish(); };
            return not_modified;
        }
    }
    std::uintmax_t range_start = 0;
    std::uintmax_t range_end = selected.size == 0 ? 0 : selected.size - 1;
    bool partial = false;
    const auto parse_uint = [](const std::string& text,
                               std::uintmax_t& value) {
        if (text.empty()) return false;
        try {
            std::size_t consumed = 0;
            value = std::stoull(text, &consumed, 10);
            return consumed == text.size();
        } catch (...) {
            return false;
        }
    };
    if (!range_header.empty() && honor_range) {
        const std::string range(range_header.begin(), range_header.end());
        const std::string prefix = "bytes=";
        if (range.rfind(prefix, 0) == 0 && range.find(',') == std::string::npos) {
            const std::string spec = range.substr(prefix.size());
            const std::size_t dash = spec.find('-');
            if (dash == std::string::npos) {
                return stream_json(
                    http::status::range_not_satisfiable,
                    json{{"error", "invalid Range header"}},
                    {{"Content-Range",
                      "bytes */" + std::to_string(selected.size)}});
            }
            const std::string left = spec.substr(0, dash);
            const std::string right = spec.substr(dash + 1);
            try {
                if (left.empty()) {
                    if (right.empty()) {
                        return stream_json(
                            http::status::range_not_satisfiable,
                            json{{"error", "invalid Range header"}});
                    }
                    std::uintmax_t suffix = 0;
                    if (!parse_uint(right, suffix)) {
                        return stream_json(
                            http::status::range_not_satisfiable,
                            json{{"error", "invalid Range header"}},
                            {{"Content-Range",
                              "bytes */" + std::to_string(selected.size)}});
                    }
                    if (suffix == 0 || selected.size == 0) {
                        return stream_json(
                            http::status::range_not_satisfiable,
                            json{{"error", "range not satisfiable"}},
                            {{"Content-Range",
                              "bytes */" + std::to_string(selected.size)}});
                    }
                    range_start =
                        suffix >= selected.size ? 0 : selected.size - suffix;
                    range_end = selected.size - 1;
                } else {
                    if (!parse_uint(left, range_start)) {
                        return stream_json(
                            http::status::range_not_satisfiable,
                            json{{"error", "invalid Range header"}},
                            {{"Content-Range",
                              "bytes */" + std::to_string(selected.size)}});
                    }
                    if (!right.empty() &&
                        !parse_uint(right, range_end)) {
                        return stream_json(
                            http::status::range_not_satisfiable,
                            json{{"error", "invalid Range header"}},
                            {{"Content-Range",
                              "bytes */" + std::to_string(selected.size)}});
                    }
                    if (range_start >= selected.size ||
                        range_end < range_start) {
                        return stream_json(
                            http::status::range_not_satisfiable,
                            json{{"error", "range not satisfiable"}},
                            {{"Content-Range",
                              "bytes */" + std::to_string(selected.size)}});
                    }
                    if (range_end >= selected.size) {
                        range_end = selected.size - 1;
                    }
                }
            } catch (...) {
                return stream_json(
                    http::status::range_not_satisfiable,
                    json{{"error", "invalid Range header"}},
                    {{"Content-Range",
                      "bytes */" + std::to_string(selected.size)}});
            }
            partial = true;
        } else {
            return stream_json(
                http::status::range_not_satisfiable,
                json{{"error", "unsupported Range header"}},
                {{"Content-Range",
                  "bytes */" + std::to_string(selected.size)}});
        }
    }
    const std::uintmax_t range_length =
        range_end >= range_start ? range_end - range_start + 1 : 0;
    StreamResponse response;
    response.status =
        partial ? http::status::partial_content : http::status::ok;
    response.content_type = "application/octet-stream";
    response.headers.emplace_back("Accept-Ranges", "bytes");
    response.headers.emplace_back("ETag", selected_etag);
    if (!selected_http_date.empty()) {
        response.headers.emplace_back("Last-Modified", selected_http_date);
    }
    response.headers.emplace_back("X-Model-Filename", selected.name);
    response.headers.emplace_back(
        "X-Model-SizeBytes", std::to_string(selected.size));
    if (partial) {
        response.headers.emplace_back(
            "Content-Range",
            "bytes " + std::to_string(range_start) + "-" +
                std::to_string(range_end) + "/" +
                std::to_string(selected.size));
    }
    if (split) {
        response.headers.emplace_back("X-Model-Part",
                                      std::to_string(selected.index));
        response.headers.emplace_back(
            "X-Model-Parts", std::to_string(parts.size()));
    }
    const std::filesystem::path selected_path = selected.path;
    response.start = [selected_path, range_start, range_length](
                         StreamWriter writer) {
        std::thread([selected_path, range_start, range_length,
                     writer = std::move(writer)]() mutable {
            std::ifstream input(selected_path, std::ios::binary);
            if (!input) {
                writer.finish();
                return;
            }
            input.seekg(static_cast<std::streamoff>(range_start),
                        std::ios::beg);
            std::uintmax_t remaining = range_length;
            std::vector<char> buffer(64 * 1024);
            while (!writer.closed() && remaining > 0) {
                const std::size_t to_read = static_cast<std::size_t>(
                    std::min<std::uintmax_t>(buffer.size(), remaining));
                input.read(buffer.data(),
                           static_cast<std::streamsize>(to_read));
                const std::streamsize count = input.gcount();
                if (count <= 0) break;
                writer.write(std::string(buffer.data(),
                                         static_cast<std::size_t>(count)));
                remaining -= static_cast<std::uintmax_t>(count);
            }
            writer.finish();
        }).detach();
    };
    return response;
}

Response CppWorkerAdapter::handle_export_head(
    const Request& request) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    std::string name;
    query_parameter(request, "name", name);
    if (name.empty()) {
        return error_response(http::status::bad_request,
                              "name query parameter is required");
    }
    const EngineModelListResult list = engine_service_->list_models();
    if (list.status != EngineServiceStatus::ok) {
        return engine_error_response(list.status, list.error,
                                     "failed to list models");
    }
    std::filesystem::path path;
    bool found = false;
    export_model_name(list, name, path, found);
    if (!found) {
        return error_response(http::status::not_found,
                              "model not found: " + name);
    }
    std::filesystem::path canonical;
    if (!export_path_is_managed(this, config_.engine.models_dir, path,
                                canonical)) {
        return error_response(
            http::status::forbidden,
            "model path escapes the models directory");
    }
    bool split = false;
    bool complete = true;
    std::uintmax_t total_bytes = 0;
    const std::vector<ExportPartInfo> parts =
        collect_export_parts(canonical, split, complete, total_bytes);
    if (split && !complete) {
        return error_response(http::status::conflict,
                              "split model is incomplete");
    }
    int chosen = 1;
    std::string part_text;
    if (query_parameter(request, "part", part_text) && !part_text.empty()) {
        if (!split) {
            return error_response(
                http::status::not_found,
                "this model is a single file: no parts to select");
        }
        try {
            std::size_t consumed = 0;
            chosen = std::stoi(part_text, &consumed, 10);
            if (consumed != part_text.size()) chosen = 0;
        } catch (...) {
            chosen = 0;
        }
        if (chosen < 1 || chosen > static_cast<int>(parts.size())) {
            return error_response(http::status::not_found,
                                  "part is out of range");
        }
    } else if (split) {
        return error_response(http::status::conflict,
                              "split model requires part=1..N");
    }
    const ExportPartInfo& selected =
        parts[static_cast<std::size_t>(chosen - 1)];
    if (!selected.exists) {
        return error_response(http::status::not_found,
                              "selected part is missing");
    }
    {
        std::ifstream probe(selected.path, std::ios::binary);
        if (!probe) {
            return error_response(http::status::not_found,
                                  "cannot open model file");
        }
    }
    Response response;
    response.version(11);
    response.result(http::status::ok);
    response.set(http::field::content_type, "application/octet-stream");
    response.set("Accept-Ranges", "bytes");
    response.set("X-Model-Filename", selected.name);
    response.set("X-Model-SizeBytes", std::to_string(selected.size));
    if (split) {
        response.set("X-Model-Part", std::to_string(selected.index));
        response.set("X-Model-Parts", std::to_string(parts.size()));
    }
    const std::time_t modified_at =
        file_modified_time(selected.path.string());
    if (modified_at != 0) {
        const std::string http_date = http_date_value(modified_at);
        if (!http_date.empty()) response.set("Last-Modified", http_date);
    }
    const std::string etag =
        "\"" + std::to_string(selected.size) + "-" +
        std::to_string(modified_at) + "\"";
    response.set("ETag", etag);
    const auto etag_matches = [&](const std::string& header,
                                  bool allow_weak) {
        if (header == "*") return true;
        std::size_t start = 0;
        while (start <= header.size()) {
            const std::size_t comma = header.find(',', start);
            std::string candidate =
                header.substr(start, comma == std::string::npos
                                        ? std::string::npos
                                        : comma - start);
            const auto first = candidate.find_first_not_of(" \t");
            const auto last = candidate.find_last_not_of(" \t");
            candidate = first == std::string::npos
                            ? std::string()
                            : candidate.substr(first, last - first + 1);
            if (candidate.rfind("W/", 0) == 0) {
                if (!allow_weak) {
                    if (comma == std::string::npos) break;
                    start = comma + 1;
                    continue;
                }
                candidate = candidate.substr(2);
            }
            if (candidate == etag) return true;
            if (comma == std::string::npos) break;
            start = comma + 1;
        }
        return false;
    };
    const auto not_modified = [&]() {
        Response result;
        result.version(11);
        result.result(http::status::not_modified);
        result.set("Accept-Ranges", "bytes");
        result.set("ETag", etag);
        if (modified_at != 0) {
            const std::string http_date = http_date_value(modified_at);
            if (!http_date.empty()) result.set("Last-Modified", http_date);
        }
        result.set("X-Model-Filename", selected.name);
        result.set("X-Model-SizeBytes", std::to_string(selected.size));
        return result;
    };
    const auto if_none_match = request["If-None-Match"];
    if (!if_none_match.empty() &&
        etag_matches(std::string(if_none_match.begin(),
                                 if_none_match.end()),
                     true)) {
        return not_modified();
    }
    const auto range_header = request["Range"];
    const auto if_modified = request["If-Modified-Since"];
    if (if_none_match.empty() && range_header.empty() && !if_modified.empty()) {
        std::time_t since = 0;
        if (parse_http_date_value(
                std::string(if_modified.begin(), if_modified.end()), since) &&
            modified_at != 0 && modified_at <= since) {
            return not_modified();
        }
    }
    std::uintmax_t range_start = 0;
    std::uintmax_t range_end = selected.size == 0 ? 0 : selected.size - 1;
    bool partial = false;
    if (!range_header.empty()) {
        bool honor_range = true;
        const auto if_range = request["If-Range"];
        if (!if_range.empty()) {
            bool matches = false;
            const std::string if_range_text(if_range.begin(), if_range.end());
            if (if_range_text.rfind("\"", 0) == 0 ||
                if_range_text.rfind("W/", 0) == 0) {
                matches = etag_matches(if_range_text, false);
            } else {
                std::time_t if_range_time = 0;
                matches = parse_http_date_value(if_range_text, if_range_time) &&
                          modified_at != 0 &&
                          modified_at <= if_range_time;
            }
            if (!matches) honor_range = false;
        }
        if (honor_range) {
            const auto invalid_range = [&]() {
                response.result(http::status::range_not_satisfiable);
                response.set("Content-Range",
                             "bytes */" + std::to_string(selected.size));
                response.content_length(0);
                response.body().clear();
                return response;
            };
            const auto parse_uint = [](const std::string& text,
                                       std::uintmax_t& value) {
                if (text.empty()) return false;
                try {
                    std::size_t consumed = 0;
                    value = std::stoull(text, &consumed, 10);
                    return consumed == text.size();
                } catch (...) {
                    return false;
                }
            };
            const std::string range(range_header.begin(), range_header.end());
            if (range.rfind("bytes=", 0) != 0 ||
                range.find(',') != std::string::npos) {
                return invalid_range();
            }
            const std::string spec = range.substr(6);
            const std::size_t dash = spec.find('-');
            if (dash == std::string::npos) return invalid_range();
            const std::string left = spec.substr(0, dash);
            const std::string right = spec.substr(dash + 1);
            if (left.empty()) {
                std::uintmax_t suffix = 0;
                if (!parse_uint(right, suffix) || suffix == 0 ||
                    selected.size == 0) {
                    return invalid_range();
                }
                range_start =
                    suffix >= selected.size ? 0 : selected.size - suffix;
                range_end = selected.size - 1;
            } else {
                if (!parse_uint(left, range_start)) return invalid_range();
                if (!right.empty() && !parse_uint(right, range_end)) {
                    return invalid_range();
                }
                if (range_start >= selected.size ||
                    range_end < range_start) {
                    return invalid_range();
                }
                if (range_end >= selected.size) {
                    range_end = selected.size - 1;
                }
            }
            partial = true;
        }
    }
    if (partial) {
        response.result(http::status::partial_content);
        response.set("Content-Range",
                     "bytes " + std::to_string(range_start) + "-" +
                         std::to_string(range_end) + "/" +
                         std::to_string(selected.size));
        response.content_length(range_end - range_start + 1);
    } else {
        response.content_length(selected.size);
    }
    response.body().clear();
    return response;
}

Response CppWorkerAdapter::handle_last_prompt(
    const Request&) const {
    LastPrompt snapshot;
    {
        std::lock_guard<std::mutex> lock(last_prompt_mutex_);
        snapshot = last_prompt_;
    }
    if (!snapshot.present) {
        return error_response(http::status::not_found,
                              "no inference requests recorded yet");
    }
    return ok_json(json{
        {"model", snapshot.model},
        {"endpoint", snapshot.endpoint},
        {"request_id", snapshot.request_id},
        {"prompt_chars", snapshot.prompt_chars},
        {"prompt_tokens", snapshot.prompt_tokens},
        {"generated_tokens", snapshot.generated_tokens},
        {"prompt_tokens_reused", snapshot.prompt_tokens_reused},
        {"n_ctx_loaded", snapshot.n_ctx_loaded},
        {"has_tools", snapshot.has_tools},
        {"status", snapshot.status},
        {"timestamp", snapshot.timestamp},
        {"error", snapshot.error},
        {"note", "native snapshot omits prompt text/head/tail and uses estimated prompt_chars"},
    });
}

Response CppWorkerAdapter::handle_debug_bundle(
    const Request& request) const {
    const Response info = handle_info(request);
    const Response flags = handle_flags(request);
    const Response last_prompt = handle_last_prompt(request);
    const Response identity = handle_version(request);
    const Response gpu = handle_gpu_info(request);
    const Response rpc_log = handle_rpc_server_log(request);
    const Response runtime_config = handle_runtime_config(request);
    std::string env_body = "{}";
    try {
        const json flags_json = json::parse(flags.body());
        if (flags_json.is_object() && flags_json.contains("env")) {
            env_body = flags_json.at("env").dump();
        }
    } catch (...) {
        env_body = "{}";
    }
    std::string rpc_log_body = rpc_log.body();
    if (rpc_server_) {
        try {
            json rpc_json = json::parse(rpc_log_body);
            const RpcServerLogSnapshot full =
                rpc_server_->log_snapshot(std::numeric_limits<std::size_t>::max());
            json lines = json::array();
            for (const auto& line : full.lines) lines.push_back(line);
            rpc_json["lines"] = std::move(lines);
            rpc_json["logLines"] = full.total_lines;
            rpc_json["logDropped"] = 0;
            rpc_log_body = rpc_json.dump();
        } catch (...) {
            rpc_log_body = rpc_log.body();
        }
    }
    const std::string last_body =
        last_prompt.result() == http::status::ok
            ? last_prompt.body()
            : json{{"available", false}}.dump();
    const EngineMtpStats mtp = engine_service_->mtp_stats();
    const std::string mtp_body = json{
        {"active", mtp.active},
        {"requests", mtp.requests},
        {"drafted", mtp.drafted},
        {"accepted", mtp.accepted},
        {"generated", mtp.generated},
    }.dump();
    std::vector<std::pair<std::string, std::string>> files{
        {"README.txt",
         "cppworker native debug bundle (R1218)\n"
         "Files: info.json, identity.json, flags.json, env.json, gpu.json, "
         "mtp.json, rpc-server-log.json, config.json, last-prompt.json, "
         "logs.txt.\n"
         "env.json is filtered/redacted by /api/v1/cppworker/flags.\n"
         "logs.txt is a bounded inference/startup event ring, not the Go log "
         "buffer; crash-evidence is not stored.\n"},
        {"info.json", info.body()},
        {"identity.json", identity.body()},
        {"flags.json", flags.body()},
        {"env.json", env_body},
        {"gpu.json", gpu.body()},
        {"mtp.json", mtp_body},
        {"rpc-server-log.json", rpc_log_body},
        {"config.json", runtime_config.body()},
        {"last-prompt.json", last_body},
        {"logs.txt", debug_log_text()},
    };
    Response response{http::status::ok, 11};
    response.set(http::field::content_type, "application/zip");
    response.set("Content-Disposition",
                 "attachment; filename=\"cppworker-debug-bundle.zip\"");
    response.body() = build_store_zip(files);
    return response;
}

Response CppWorkerAdapter::handle_link_bench(
    const Request& request) const {
    if (request.method() == http::verb::get) {
        return ok_json(json{
            {"usage", "POST a body; the response reports received bytes and throughput"},
            {"maxMb", 64},
            {"note", "native link-bench measures from the start of the request read to handler entry"},
        });
    }
    const std::uint64_t bytes = request.body().size();
    const auto started = ol::worker_runtime::current_request_started_at();
    auto elapsed = started == std::chrono::steady_clock::time_point{}
                       ? std::chrono::steady_clock::duration(
                             std::chrono::nanoseconds(1))
                       : std::chrono::steady_clock::now() - started;
    if (elapsed <= std::chrono::steady_clock::duration::zero()) {
        elapsed = std::chrono::nanoseconds(1);
    }
    const double seconds =
        std::chrono::duration_cast<std::chrono::duration<double>>(elapsed)
            .count();
    double mbps = static_cast<double>(bytes) / seconds / (1024.0 * 1024.0);
    mbps = std::round(mbps * 10.0) / 10.0;
    return ok_json(json{
        {"bytes", bytes},
        {"durationMs", std::chrono::duration_cast<std::chrono::milliseconds>(
                           elapsed)
                           .count()},
        {"mbps", mbps},
    });
}

Response CppWorkerAdapter::handle_hf_search(
    const Request& request) const {
    std::string query;
    if (!query_parameter(request, "query", query) || query.empty()) {
        return error_response(http::status::bad_request,
                              "query parameter is required");
    }
    int limit = 20;
    std::string limit_text;
    if (query_parameter(request, "limit", limit_text) &&
        !limit_text.empty()) {
        try {
            const int parsed = std::stoi(limit_text);
            if (parsed > 0 && parsed <= 100) limit = parsed;
        } catch (...) {
        }
    }
    std::string task;
    query_parameter(request, "task", task);
    const std::string token = hf_bearer_token(request);
    std::string url = hf_endpoint() + "/api/models?search=" +
                      hf_url_encode(query) +
                      "&sort=downloads&direction=-1&limit=" +
                      std::to_string(limit);
    if (!task.empty()) {
        url += "&task=" + hf_url_encode(task);
    } else {
        url += "&library=gguf";
    }
    const HfHttpResponse response = hf_http_get(url, token);
    if (!response.ok) {
        return error_response(
            http::status::internal_server_error,
            "search failed: " +
                (response.error.empty()
                     ? std::string("Hugging Face API error")
                     : response.error));
    }
    json repos;
    try {
        repos = json::parse(response.body);
    } catch (const std::exception& parse_error) {
        return error_response(
            http::status::internal_server_error,
            std::string("search failed: invalid HF response: ") +
                parse_error.what());
    }
    if (!repos.is_array()) {
        return error_response(http::status::internal_server_error,
                              "search failed: HF response is not an array");
    }
    json results = json::array();
    for (const auto& repo : repos) {
        if (!repo.is_object()) continue;
        const std::string id = repo.value("id", std::string{});
        if (id.empty()) continue;
        const std::size_t slash = id.find('/');
        const std::string author =
            slash == std::string::npos ? std::string{} : id.substr(0, slash);
        const std::string name =
            slash == std::string::npos ? id : id.substr(slash + 1);
        json files;
        std::uint64_t total_size = 0;
        bool has_gguf = false;
        std::string files_error;
        if (!hf_fetch_files(id, "main", token, files, total_size, has_gguf,
                            files_error)) {
            continue;
        }
        if (!files.is_array() || files.empty()) continue;
        const std::string recommended = hf_choose_recommended(files);
        results.push_back(json{
            {"id", id},
            {"name", name},
            {"author", author},
            {"lastUpdated", repo.value("lastModified", std::string{})},
            {"downloads", repo.value("downloads", std::int64_t{0})},
            {"likes", repo.value("likes", std::int64_t{0})},
            {"pipelineTag", repo.value("pipeline_tag", std::string{})},
            {"files", files},
            {"totalSize", total_size},
            {"hasGguf", has_gguf},
            {"recommended", recommended},
        });
    }
    return ok_json(json{{"results", results},
                        {"count", results.size()},
                        {"query", query}});
}

Response CppWorkerAdapter::handle_hf_files(
    const Request& request) const {
    std::string model_id;
    if (!query_parameter(request, "modelId", model_id) || model_id.empty()) {
        return error_response(http::status::bad_request,
                              "modelId parameter is required");
    }
    std::string revision;
    if (!query_parameter(request, "revision", revision) ||
        revision.empty()) {
        revision = "main";
    }
    std::string files_error;
    json files;
    std::uint64_t total_size = 0;
    bool has_gguf = false;
    if (!hf_fetch_files(model_id, revision, hf_bearer_token(request), files,
                        total_size, has_gguf, files_error)) {
        return error_response(
            http::status::internal_server_error,
            "list files failed: " +
                (files_error.empty() ? std::string("Hugging Face API error")
                                     : files_error));
    }
    return ok_json(json{{"files", files},
                        {"count", files.size()},
                        {"modelId", model_id},
                        {"revision", revision}});
}

Response CppWorkerAdapter::handle_hf_download(
    const Request& request) const {
    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!body.contains("modelId") || !body.at("modelId").is_string() ||
        body.at("modelId").get<std::string>().empty()) {
        return error_response(http::status::bad_request,
                              "modelId is required");
    }
    HfDownloadRequest download;
    download.model_id = body.at("modelId").get<std::string>();
    if (body.contains("filename") && !body.at("filename").is_string()) {
        return error_response(http::status::bad_request,
                              "filename must be a string");
    }
    if (body.contains("filename")) {
        download.filename = body.at("filename").get<std::string>();
    }
    if (body.contains("revision") && !body.at("revision").is_string()) {
        return error_response(http::status::bad_request,
                              "revision must be a string");
    }
    if (body.contains("revision")) {
        download.revision = body.at("revision").get<std::string>();
    }
    std::string quantization;
    if (body.contains("quantization") &&
        !body.at("quantization").is_string()) {
        return error_response(http::status::bad_request,
                              "quantization must be a string");
    }
    if (body.contains("quantization")) {
        quantization = body.at("quantization").get<std::string>();
    }
    if (body.contains("sizeBytes") && body.at("sizeBytes").is_number()) {
        try {
            download.expected_size =
                std::max<std::int64_t>(0, body.at("sizeBytes").get<std::int64_t>());
        } catch (...) {
            download.expected_size = 0;
        }
    }
    const std::string token = hf_bearer_token(request);
    download.token = token;
    if (download.filename.empty()) {
        json files;
        std::uint64_t total_size = 0;
        bool has_gguf = false;
        std::string files_error;
        if (!hf_fetch_files(download.model_id, download.revision, token, files,
                            total_size, has_gguf, files_error)) {
            return error_response(
                http::status::internal_server_error,
                "download failed: list files: " + files_error);
        }
        if (!files.is_array() || files.empty()) {
            return error_response(
                http::status::internal_server_error,
                "download failed: no model weight files found in " +
                    download.model_id);
        }
        if (!quantization.empty()) {
            json filtered = json::array();
            const std::string needle = lower_trim(quantization);
            for (const auto& file : files) {
                const std::string quant =
                    lower_trim(file.value("quantization", std::string{}));
                if (quant.find(needle) != std::string::npos) {
                    filtered.push_back(file);
                }
            }
            if (!filtered.empty()) files = std::move(filtered);
        }
        download.filename = hf_choose_recommended(files);
        if (download.filename.empty()) {
            return error_response(http::status::internal_server_error,
                                  "download failed: no file selected");
        }
        for (const auto& file : files) {
            if (file.value("path", std::string{}) == download.filename) {
                download.expected_size =
                    file.value("sizeBytes", std::int64_t{0});
                break;
            }
        }
    }
    HfDownloadProgress progress;
    if (!hf_downloads_->start(download, progress, error)) {
        return error_response(http::status::internal_server_error,
                              "download failed: " + error);
    }
    Response response = ok_json(
        json{{"status", "started"},
             {"progress", hf_progress_json(progress)}});
    response.result(http::status::accepted);
    return response;
}

Response CppWorkerAdapter::handle_hf_progress(
    const Request& request) const {
    std::string model_id;
    if (!query_parameter(request, "modelId", model_id) || model_id.empty()) {
        return error_response(http::status::bad_request,
                              "modelId is required");
    }
    std::string filename;
    query_parameter(request, "filename", filename);
    const auto progress = hf_downloads_->lookup(model_id, filename);
    if (!progress) {
        return error_response(http::status::not_found,
                              "no download found for " + model_id);
    }
    return ok_json(hf_progress_json(*progress));
}

Response CppWorkerAdapter::handle_hf_downloads(
    const Request&) const {
    json active = json::array();
    json history = json::array();
    json orphans = json::array();
    for (const auto& progress : hf_downloads_->active()) {
        active.push_back(hf_progress_json(progress));
    }
    for (const auto& progress : hf_downloads_->history()) {
        history.push_back(hf_progress_json(progress));
    }
    for (const auto& orphan : hf_downloads_->orphans()) {
        orphans.push_back(hf_orphan_json(orphan));
    }
    return ok_json(json{{"active", active},
                        {"history", history},
                        {"orphans", orphans}});
}

Response CppWorkerAdapter::handle_hf_cancel(
    const Request& request) const {
    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!body.contains("modelId") || !body.at("modelId").is_string() ||
        body.at("modelId").get<std::string>().empty()) {
        return error_response(http::status::bad_request,
                              "modelId is required");
    }
    const std::string model_id = body.at("modelId").get<std::string>();
    std::string filename;
    if (body.contains("filename")) {
        if (!body.at("filename").is_string()) {
            return error_response(http::status::bad_request,
                                  "filename must be a string");
        }
        filename = body.at("filename").get<std::string>();
    }
    if (!hf_downloads_->cancel(model_id, filename, error)) {
        return error_response(http::status::not_found, error);
    }
    return ok_json(json{{"status", "cancelled"}});
}

Response CppWorkerAdapter::handle_hf_cleanup(
    const Request& request) const {
    std::string model_id;
    std::string filename;
    query_parameter(request, "modelId", model_id);
    query_parameter(request, "filename", filename);
    const bool has_query = !model_id.empty() || !filename.empty();
    const bool is_post = request.method() == http::verb::post;
    if (is_post || !has_query) {
        json body;
        std::string error;
        if (!parse_json_object(request.body(), body, error)) {
            return error_response(http::status::bad_request, error);
        }
        if (model_id.empty() && body.contains("modelId") &&
            body.at("modelId").is_string()) {
            model_id = body.at("modelId").get<std::string>();
        }
        if (filename.empty() && body.contains("filename") &&
            body.at("filename").is_string()) {
            filename = body.at("filename").get<std::string>();
        }
    }
    if (filename.empty()) {
        return error_response(http::status::bad_request,
                              "filename is required (query param or body)");
    }
    HfCleanupResult result;
    std::string error;
    if (!hf_downloads_->cleanup(model_id, filename, result, error)) {
        return ok_json(json{{"status", "noop"}, {"message", error}});
    }
    if (result.final_deleted && engine_service_) {
        std::string model_name = result.filename;
        constexpr const char kGgufSuffix[] = ".gguf";
        if (model_name.size() > sizeof(kGgufSuffix) - 1 &&
            lower_trim(model_name.substr(
                model_name.size() - (sizeof(kGgufSuffix) - 1))) ==
                kGgufSuffix) {
            model_name.resize(model_name.size() - (sizeof(kGgufSuffix) - 1));
        }
        engine_service_->forget_model_file(model_name);
    }
    return ok_json(json{
        {"status", "deleted"},
        {"result",
         json{{"modelId", result.model_id},
              {"filename", result.filename},
              {"tempDeleted", result.temp_deleted},
              {"finalDeleted", result.final_deleted},
              {"bytesFreed", result.bytes_freed}}},
    });
}

Response CppWorkerAdapter::handle_crash_evidence(
    const Request&) const {
    return ok_json(json{
        {"enabled", false},
        {"note", "crash evidence file is not configured in the native worker"},
    });
}

Response CppWorkerAdapter::handle_reset_reload_counter(
    const Request& request) const {
    std::string model;
    if (!request.body().empty()) {
        json body;
        std::string error;
        if (!parse_json_object(request.body(), body, error)) {
            return error_response(http::status::bad_request, error);
        }
        if (body.contains("model") && !body.at("model").is_string()) {
            return error_response(http::status::bad_request,
                                  "model must be a string");
        }
        if (body.contains("model")) model = body.at("model").get<std::string>();
    }
    return ok_json(json{
        {"status", "ok"},
        {"model", model},
        {"resetCount", 0},
        {"message", "ramFallbackAttempts are not tracked by the native worker"},
    });
}

Response CppWorkerAdapter::handle_rpc_devices(
    const Request&) const {
    const bool enabled = config_.engine.rpc_enabled &&
                         !config_.engine.rpc_servers.empty();
    const EngineServiceHealth health = engine_service_->health();
    json servers = json::array();
    for (const auto& server : config_.engine.rpc_servers) {
        servers.push_back(server);
    }
    return ok_json(json{
        {"devices", json::array()},
        {"enabled", enabled},
        {"running", enabled && health.loaded},
        {"servers", std::move(servers)},
        {"note", "native worker is an RPC client; it has no local rpc-server child"},
    });
}

Response CppWorkerAdapter::handle_pull(
    const Request& request) const {
    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string name;
    if (body.contains("name") && body.at("name").is_string()) {
        name = body.at("name").get<std::string>();
    }
    if (name.empty() && body.contains("model") &&
        body.at("model").is_string()) {
        name = body.at("model").get<std::string>();
    }
    if (name.empty()) {
        return error_response(http::status::bad_request,
                              "name or model is required");
    }
    constexpr const char kPrefix[] = "hf:";
    std::string reference = name;
    if (reference.rfind(kPrefix, 0) == 0) {
        reference.erase(0, sizeof(kPrefix) - 1);
    }
    const std::size_t separator = reference.rfind('/');
    if (separator == std::string::npos) {
        return handle_unsupported_pull(request);
    }
    const std::string model_id = reference.substr(0, separator);
    const std::string filename = reference.substr(separator + 1);
    if (model_id.empty() || filename.empty()) {
        return error_response(http::status::bad_request,
                              "filename is required (expected hf:<repo>/<filename.gguf>)");
    }
    const std::string local_path =
        (std::filesystem::path(config_.engine.models_dir) / filename).string();
    std::error_code exists_error;
    if (!config_.engine.models_dir.empty() &&
        std::filesystem::exists(local_path, exists_error)) {
        return ok_json(json{{"status", "present"},
                            {"name", name},
                            {"modelId", model_id},
                            {"filename", filename},
                            {"localPath", local_path}});
    }
    HfDownloadRequest download;
    download.model_id = model_id;
    download.filename = filename;
    download.revision = "main";
    download.token = hf_bearer_token(request);
    HfDownloadProgress progress;
    if (!hf_downloads_->start(download, progress, error)) {
        return error_response(http::status::internal_server_error,
                              "pull failed: " + error);
    }
    Response response = ok_json(
        json{{"status", "pulling"},
             {"name", name},
             {"modelId", model_id},
             {"filename", filename},
             {"progress", hf_progress_json(progress)}});
    response.result(http::status::accepted);
    return response;
}

Response CppWorkerAdapter::handle_unsupported_pull(
    const Request&) const {
    return error_response(
        http::status::not_implemented,
        "Ollama registry pull is not supported for llama.cpp backends; no HF downloader is configured in the native worker");
}

Response CppWorkerAdapter::handle_unsupported_push(
    const Request&) const {
    return error_response(
        http::status::not_implemented,
        "Ollama registry push is not supported for llama.cpp backends");
}

struct RpcLinkSpeedResult {
    std::string endpoint;
    int mb = 0;
    std::int64_t duration_ms = 0;
    double mbps = 0.0;
    std::string error;
};

RpcLinkSpeedResult measure_rpc_link_speed(const std::string& endpoint,
                                          int megabytes) {
    RpcLinkSpeedResult result;
    result.endpoint = endpoint;
    result.mb = megabytes;
    if (megabytes <= 0) {
        result.error = "megabytes must be positive";
        return result;
    }
    if (megabytes > 512) megabytes = 512;
    result.mb = megabytes;
    const std::size_t bytes =
        static_cast<std::size_t>(megabytes) * 1024ull * 1024ull;
    ol::worker_runtime::HttpRequest request;
    request.method = boost::beast::http::verb::post;
    request.url = endpoint;
    request.body.resize(bytes);
    for (std::size_t i = 0; i < bytes; ++i) {
        request.body[i] = static_cast<char>(i * 7 + 13);
    }
    request.headers.emplace_back("Content-Type",
                                 "application/octet-stream");
    request.timeout = std::chrono::milliseconds(30000);
    const auto started = std::chrono::steady_clock::now();
    const ol::worker_runtime::HttpResponse response =
        ol::worker_runtime::HttpClient::send(request);
    const auto elapsed = std::chrono::duration_cast<std::chrono::milliseconds>(
        std::chrono::steady_clock::now() - started);
    result.duration_ms = elapsed.count();
    if (!response.ok) {
        result.error = response.error.empty()
                           ? "link bench request failed"
                           : response.error;
        return result;
    }
    if (response.status >= 400) {
        result.error = "receiver returned HTTP " +
                       std::to_string(response.status);
        return result;
    }
    if (elapsed.count() > 0) {
        result.mbps =
            static_cast<double>(megabytes) / (elapsed.count() / 1000.0);
        result.mbps = static_cast<double>(
                          static_cast<long long>(result.mbps * 10.0 + 0.5)) /
                      10.0;
    }
    return result;
}

Response CppWorkerAdapter::handle_rpc_peers(
    const Request& request) const {
    const bool enabled = config_.engine.rpc_enabled &&
                         !config_.engine.rpc_servers.empty();
    if (!enabled) {
        return ok_json(json{
            {"servers", json::array()},
            {"reachable", 0},
            {"total", 0},
            {"rpcEnabled", false},
            {"checkedAt", utc_timestamp()},
            {"probe", "none"},
            {"note", "RPC is not enabled or configured in the native worker"},
        });
    }
    json servers = json::array();
    int reachable_count = 0;
    for (const auto& endpoint : config_.engine.rpc_servers) {
        int latency_ms = 0;
        std::string error;
        const bool reachable =
            probe_rpc_endpoint(endpoint, 1500, latency_ms, error);
        if (reachable) ++reachable_count;
        servers.push_back(json{
            {"addr", endpoint},
            {"reachable", reachable},
            {"latencyMs", latency_ms},
            {"error", error},
        });
    }
    json response = {
        {"servers", std::move(servers)},
        {"reachable", reachable_count},
        {"total", config_.engine.rpc_servers.size()},
        {"rpcEnabled", true},
        {"checkedAt", utc_timestamp()},
        {"probe", "tcp"},
        {"note", "native RPC client endpoints; registration occurs on model load"},
    };
    std::string bench;
    if (query_parameter(request, "bench", bench)) {
        const std::string value = lower_trim(bench);
        if (value == "1" || value == "true" || value == "yes") {
            int megabytes = 8;
            std::string mb_text;
            if (query_parameter(request, "mb", mb_text)) {
                try {
                    const int parsed = std::stoi(lower_trim(mb_text));
                    if (parsed > 0) megabytes = std::min(parsed, 512);
                } catch (...) {
                }
            }
            int bench_port = 0;
            std::string port_text;
            if (query_parameter(request, "benchPort", port_text)) {
                try {
                    bench_port = std::stoi(lower_trim(port_text));
                } catch (...) {
                    bench_port = 0;
                }
            }
            if (bench_port <= 0) {
                try {
                    bench_port = std::stoi(rpc_http_port());
                } catch (...) {
                    bench_port = 18092;
                }
            }
            json speeds = json::array();
            for (const auto& endpoint : config_.engine.rpc_servers) {
                const std::string host = rpc_http_host(endpoint);
                if (host.empty()) continue;
                const std::string url = "http://" + host + ":" +
                                        std::to_string(bench_port) +
                                        "/api/v1/cppworker/link-bench";
                const RpcLinkSpeedResult speed =
                    measure_rpc_link_speed(url, megabytes);
                speeds.push_back(json{
                    {"endpoint", speed.endpoint},
                    {"mb", speed.mb},
                    {"durationMs", speed.duration_ms},
                    {"mbps", speed.mbps},
                    {"error", speed.error},
                });
            }
            response["linkSpeed"] = std::move(speeds);
            response["linkSpeedPort"] = bench_port;
            response["linkSpeedMb"] = megabytes;
        }
    }
    return ok_json(response);
}

nlohmann::json CppWorkerAdapter::rpc_server_status_json() const {
    if (!rpc_server_) {
        return json{{"configured", false},
                    {"enabled", false},
                    {"running", false},
                    {"listening", false},
                    {"state", "disabled"}};
    }
    const RpcServerStatus status = rpc_server_->status();
    json out = {
        {"configured", status.configured},
        {"enabled", status.enabled},
        {"running", status.running},
        {"listening", status.listening},
        {"state", status.state},
    };
    if (!status.binary.empty()) out["bin"] = status.binary;
    if (!status.bind.empty()) out["bind"] = status.bind;
    if (status.port != 0) {
        out["port"] = status.port;
        out["addr"] = status.bind + ":" + std::to_string(status.port);
    }
    if (status.pid != 0) out["pid"] = status.pid;
    if (!status.started_at.empty()) out["startedAt"] = status.started_at;
    if (!status.error.empty()) out["lastError"] = status.error;
    if (!status.log_path.empty()) out["logPath"] = status.log_path;
    if (!status.devices.empty()) out["devices"] = status.devices;
    if (status.restarts > 0) out["restarts"] = status.restarts;
    if (status.restarting) out["restarting"] = true;
    if (status.restart_in_ms > 0) out["restartInMs"] = status.restart_in_ms;
    if (!status.restart_enabled) out["restartEnabled"] = false;
    if (!status.last_exit.empty()) out["lastExit"] = status.last_exit;
    if (!status.last_exit_at.empty()) out["lastExitAt"] = status.last_exit_at;
    if (status.debug) out["debug"] = true;
    if (status.external) out["external"] = true;
    if (!status.addr.empty()) out["addr"] = status.addr;
    if (status.last_exit_pid != 0) out["lastExitPid"] = status.last_exit_pid;
    if (status.uptime_sec != 0) out["uptimeSec"] = status.uptime_sec;
    if (!status.notes.empty()) out["notes"] = status.notes;
    const RpcServerLogSnapshot log = rpc_server_->log_snapshot(5);
    out["logLines"] = log.total_lines;
    out["logDropped"] = log.dropped_lines;
    if (!log.lines.empty()) out["logTail"] = log.lines;
    return out;
}

Response CppWorkerAdapter::handle_rpc_server_log(
    const Request& request) const {
    if (!rpc_server_) {
        return ok_json(json{
            {"enabled", false},
            {"running", false},
            {"state", "disabled"},
            {"lines", json::array()},
            {"note", "rpc-server is not configured in the native worker"},
        });
    }
    std::size_t max_lines = 200;
    std::string lines_text;
    if (query_parameter(request, "lines", lines_text) && !lines_text.empty()) {
        try {
            const long long value = std::stoll(lines_text);
            if (value > 0 && value <= 2000) {
                max_lines = static_cast<std::size_t>(value);
            }
        } catch (...) {
        }
    }
    const RpcServerStatus status = rpc_server_->status();
    const RpcServerLogSnapshot snapshot =
        rpc_server_->log_snapshot(max_lines);
    json lines = json::array();
    for (const auto& line : snapshot.lines) lines.push_back(line);
    json out = {
        {"enabled", status.enabled},
        {"configured", status.configured},
        {"running", status.running},
        {"listening", status.listening},
        {"state", status.state},
        {"lines", std::move(lines)},
        {"logLines", snapshot.total_lines},
        {"logDropped", snapshot.dropped_lines},
        {"logPath", snapshot.log_path},
    };
    if (status.port != 0) out["port"] = status.port;
    if (!status.bind.empty()) out["bind"] = status.bind;
    if (!status.error.empty()) out["lastError"] = status.error;
    return ok_json(out);
}

Response CppWorkerAdapter::handle_copy_model(const Request& request) {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string source;
    bool has_source = false;
    if (!read_string_field(body, "source", has_source, source, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string destination;
    bool has_destination = false;
    if (!read_string_field(body, "destination", has_destination, destination,
                           error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!has_source || source.empty() || !has_destination ||
        destination.empty()) {
        return error_response(http::status::bad_request,
                              "source and destination are required");
    }
    const auto normalize_name = [](std::string value) {
        if (string_ends_with_ci(value, ".gguf")) {
            value.resize(value.size() - 5);
        }
        return value;
    };
    source = normalize_name(source);
    destination = normalize_name(destination);
    if (destination.empty() || destination == "." || destination == ".." ||
        destination.find('/') != std::string::npos ||
        destination.find('\\') != std::string::npos ||
        destination.find(':') != std::string::npos) {
        return error_response(http::status::bad_request,
                              "'destination' must be a plain model name");
    }
    if (config_.engine.models_dir.empty()) {
        return error_response(http::status::service_unavailable,
                              "models directory is not configured");
    }
    const EngineModelListResult list = engine_service_->list_models();
    if (list.status != EngineServiceStatus::ok) {
        return engine_error_response(list.status, list.error,
                                     "failed to list models");
    }
    const EngineModelInfo* source_model = nullptr;
    for (const auto& entry : list.models) {
        if (entry.name == source ||
            std::filesystem::path(entry.path).filename().string() == source ||
            std::filesystem::path(entry.path).filename().string() ==
                source + ".gguf") {
            source_model = &entry;
            break;
        }
    }
    if (source_model == nullptr) {
        return error_response(http::status::not_found,
                              "source model not found: " + source);
    }
    for (const auto& entry : list.models) {
        if (entry.name == destination) {
            return error_response(http::status::conflict,
                                  "model or alias already exists: " +
                                      destination);
        }
    }
    const std::string source_filename =
        std::filesystem::path(source_model->path).filename().string();
    std::string copy_split_base;
    int copy_split_part = 0;
    int copy_split_total = 0;
    if (parse_split_gguf_filename(source_filename, copy_split_base,
                                  copy_split_part, copy_split_total)) {
        const std::string prefix =
            source_filename.substr(0, source_filename.size() - 20);
        const auto pad5 = [](int value) {
            std::string text = std::to_string(value);
            return std::string(5 - text.size(), '0') + text;
        };
        std::vector<std::filesystem::path> source_parts;
        std::vector<std::filesystem::path> destination_parts;
        for (int part = 1; part <= copy_split_total; ++part) {
            const std::filesystem::path source_part =
                std::filesystem::path(source_model->path).parent_path() /
                (prefix + "-" + pad5(part) + "-of-" +
                 pad5(copy_split_total) + ".gguf");
            std::error_code part_error;
            if (!std::filesystem::is_regular_file(source_part, part_error)) {
                return error_response(http::status::conflict,
                                      "split GGUF source part is missing: " +
                                          source_part.filename().string());
            }
            source_parts.push_back(source_part);
            destination_parts.push_back(
                std::filesystem::path(config_.engine.models_dir) /
                (destination + "-" + pad5(part) + "-of-" +
                 pad5(copy_split_total) + ".gguf"));
        }
        const std::filesystem::path split_sidecar =
            std::filesystem::path(config_.engine.models_dir) /
            (destination + ".gguf.json");
        std::error_code split_exists_error;
        if (std::filesystem::exists(split_sidecar, split_exists_error)) {
            return error_response(http::status::conflict,
                                  "destination sidecar already exists: " +
                                      destination);
        }
        std::vector<std::filesystem::path> copied;
        for (std::size_t index = 0; index < source_parts.size(); ++index) {
            std::error_code copy_error;
            if (std::filesystem::exists(destination_parts[index],
                                        split_exists_error)) {
                for (const auto& file : copied) {
                    std::error_code cleanup_error;
                    std::filesystem::remove(file, cleanup_error);
                }
                return error_response(http::status::conflict,
                                      "destination file already exists: " +
                                          destination_parts[index]
                                              .filename()
                                              .string());
            }
            std::filesystem::copy_file(
                source_parts[index], destination_parts[index],
                std::filesystem::copy_options::none, copy_error);
            if (copy_error) {
                for (const auto& file : copied) {
                    std::error_code cleanup_error;
                    std::filesystem::remove(file, cleanup_error);
                }
                return error_response(
                    http::status::internal_server_error,
                    "failed to copy split model: " + copy_error.message());
            }
            copied.push_back(destination_parts[index]);
        }
        const json split_alias_json = {
            {"name", destination},
            {"source", destination_parts.front().filename().string()},
            {"created_at", utc_timestamp()},
        };
        {
            std::ofstream output(split_sidecar,
                                 std::ios::binary | std::ios::trunc);
            if (!output) {
                for (const auto& file : copied) {
                    std::error_code cleanup_error;
                    std::filesystem::remove(file, cleanup_error);
                }
                return error_response(http::status::internal_server_error,
                                      "failed to write copy sidecar");
            }
            output << split_alias_json.dump(2) << '\n';
            output.close();
            if (!output) {
                for (const auto& file : copied) {
                    std::error_code cleanup_error;
                    std::filesystem::remove(file, cleanup_error);
                }
                std::error_code cleanup_error;
                std::filesystem::remove(split_sidecar, cleanup_error);
                return error_response(http::status::internal_server_error,
                                      "failed to write copy sidecar");
            }
        }
        engine_service_->refresh_aliases();
        return ok_json(json{{"status", "copied"},
                            {"source", source},
                            {"destination", destination},
                            {"split", true},
                            {"filesCopied", destination_parts.size()}});
    }
    const std::filesystem::path destination_file =
        std::filesystem::path(config_.engine.models_dir) /
        (destination + ".gguf");
    const std::filesystem::path sidecar =
        std::filesystem::path(config_.engine.models_dir) /
        (destination + ".gguf.json");
    std::error_code exists_error;
    if (std::filesystem::exists(destination_file, exists_error) ||
        std::filesystem::exists(sidecar, exists_error)) {
        return error_response(http::status::conflict,
                              "destination file already exists: " + destination);
    }
    std::error_code copy_error;
    std::filesystem::copy_file(source_model->path, destination_file,
                               std::filesystem::copy_options::none, copy_error);
    if (copy_error) {
        return error_response(http::status::internal_server_error,
                              "failed to copy model: " + copy_error.message());
    }
    const json alias_json = {
        {"name", destination},
        {"source", destination + ".gguf"},
        {"created_at", utc_timestamp()},
    };
    {
        std::ofstream output(sidecar, std::ios::binary | std::ios::trunc);
        if (!output) {
            std::error_code remove_error;
            std::filesystem::remove(destination_file, remove_error);
            return error_response(http::status::internal_server_error,
                                  "failed to write copy sidecar");
        }
        output << alias_json.dump(2) << '\n';
        output.close();
        if (!output) {
            std::error_code remove_error;
            std::filesystem::remove(destination_file, remove_error);
            std::filesystem::remove(sidecar, remove_error);
            return error_response(http::status::internal_server_error,
                                  "failed to write copy sidecar");
        }
    }
    engine_service_->refresh_aliases();
    return ok_json(json{{"status", "copied"},
                        {"source", source},
                        {"destination", destination}});
}

Response CppWorkerAdapter::handle_delete_model(const Request& request) {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    std::string name;
    bool has_query_name = false;
    std::string error;
    if (!read_query_alias(request, name, has_query_name, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!request.body().empty()) {
        json body;
        if (!parse_json_object(request.body(), body, error)) {
            return error_response(http::status::bad_request, error);
        }
        std::string body_name;
        bool has_body_name = false;
        if (!read_json_alias(body, body_name, has_body_name, error)) {
            return error_response(http::status::bad_request, error);
        }
        if (has_body_name) {
            if (has_query_name && name != body_name) {
                return error_response(http::status::bad_request,
                                      "'name' and 'model' values must match");
            }
            name = body_name;
            has_query_name = true;
        }
    }
    if (!has_query_name || name.empty()) {
        return error_response(http::status::bad_request,
                              "name is required (JSON body or ?name= query)");
    }
    const std::vector<EngineAliasInfo> aliases = engine_service_->aliases();
    const EngineAliasInfo* found = nullptr;
    for (const auto& alias : aliases) {
        if (alias.name == name) {
            found = &alias;
            break;
        }
    }
    if (found == nullptr) {
        bool configured = false;
        const EngineModelListResult list = engine_service_->list_models();
        if (list.status == EngineServiceStatus::ok) {
            for (const auto& entry : list.models) {
                if (entry.name == name && entry.loaded) {
                    return error_response(
                        http::status::conflict,
                        "model is loaded; unload it before deleting: " + name);
                }
                if (entry.name == name) configured = true;
            }
        }
        if (configured) {
            if (name.find_first_of("/\\") != std::string::npos ||
                name == "." || name == "..") {
                return error_response(http::status::bad_request,
                                      "model name is not safe for deletion");
            }
            std::string configured_path;
            const EngineModelListResult configured_list =
                engine_service_->list_models();
            if (configured_list.status != EngineServiceStatus::ok) {
                return engine_error_response(configured_list.status,
                                             configured_list.error,
                                             "failed to list models");
            }
            for (const auto& entry : configured_list.models) {
                if (entry.name == name) {
                    configured_path = entry.path;
                    break;
                }
            }
            if (configured_path.empty() ||
                config_.engine.models_dir.empty()) {
                return error_response(
                    http::status::service_unavailable,
                    "configured model has no deletable models_dir path");
            }
            const EngineServiceHealth health = engine_service_->health();
            if (health.loaded) {
                for (const auto& alias : aliases) {
                    if (alias.name == health.loaded_model &&
                        (alias.source == name ||
                         alias.source_path == configured_path)) {
                        return error_response(
                            http::status::conflict,
                            "an alias of this model is loaded; unload it before deleting: " +
                                alias.name);
                    }
                }
            }
            std::error_code path_error;
            const std::filesystem::path models_dir =
                std::filesystem::weakly_canonical(
                    config_.engine.models_dir, path_error);
            const std::filesystem::path model_path =
                std::filesystem::weakly_canonical(configured_path, path_error);
            const std::filesystem::path relative =
                std::filesystem::relative(model_path, models_dir, path_error);
            if (path_error || relative.empty() ||
                relative.string().rfind("..", 0) == 0) {
                return error_response(
                    http::status::not_implemented,
                    "configured model is outside models_dir; only managed models can be deleted");
            }
            const std::string filename =
                std::filesystem::path(configured_path).filename().string();
            std::string split_base;
            int split_part = 0;
            int split_total = 0;
            std::vector<std::filesystem::path> deletion_files;
            const bool split =
                parse_split_gguf_filename(filename, split_base, split_part,
                                          split_total);
            if (split) {
                const std::string prefix =
                    filename.substr(0, filename.size() - 20);
                if (!prefix.empty()) {
                    const auto pad5 = [](int value) {
                        std::string text = std::to_string(value);
                        return std::string(5 - text.size(), '0') + text;
                    };
                    for (int part = 1; part <= split_total; ++part) {
                        const std::filesystem::path part_path =
                            model_path.parent_path() /
                            (prefix + "-" + pad5(part) + "-of-" +
                             pad5(split_total) + ".gguf");
                        std::error_code part_error;
                        if (!std::filesystem::is_regular_file(part_path,
                                                               part_error)) {
                            return error_response(
                                http::status::conflict,
                                "split GGUF part is missing: " +
                                    part_path.filename().string());
                        }
                        deletion_files.push_back(part_path);
                    }
                }
            }
            if (deletion_files.empty()) {
                std::error_code file_error;
                if (!std::filesystem::is_regular_file(model_path,
                                                       file_error)) {
                    return error_response(http::status::conflict,
                                          "configured model file is missing");
                }
                deletion_files.push_back(model_path);
            }
            for (const auto& deletion_file : deletion_files) {
                std::error_code file_error;
                std::filesystem::remove(deletion_file, file_error);
                if (file_error) {
                    return error_response(
                        http::status::internal_server_error,
                        "failed to delete configured model file: " +
                            deletion_file.filename().string());
                }
            }
            const std::filesystem::path marker =
                std::filesystem::path(config_.engine.models_dir) /
                (name + ".deleted.json");
            std::ofstream marker_file(marker, std::ios::binary |
                                                 std::ios::trunc);
            if (!marker_file) {
                return error_response(
                    http::status::internal_server_error,
                    "deleted model file but failed to write deletion marker");
            }
            marker_file << json{{"name", name},
                                {"path", model_path.generic_string()},
                                {"split", split},
                                {"deletedFiles", deletion_files.size()},
                                {"deletedAt", utc_timestamp()}}
                               .dump();
            marker_file.close();
            if (!marker_file) {
                return error_response(
                    http::status::internal_server_error,
                    "deleted model file but failed to finalize deletion marker");
            }
            if (!engine_service_->remove_model(name)) {
                return error_response(
                    http::status::internal_server_error,
                    "deleted model file but failed to update catalog");
            }
            return ok_json(json{{"status", "deleted"},
                                {"name", name},
                                {"alias", false},
                                {"source", configured_path},
                                {"deletedFile", true},
                                {"split", split},
                                {"filesDeleted", deletion_files.size()}});
        }
        return error_response(http::status::not_found,
                              "model or alias not found: " + name);
    }
    const EngineServiceHealth health = engine_service_->health();
    if (health.loaded && health.loaded_model == name) {
        return error_response(
            http::status::conflict,
            "model is loaded; unload it before deleting: " + name);
    }
    if (config_.engine.models_dir.empty()) {
        return error_response(http::status::service_unavailable,
                              "models directory is not configured");
    }
    const std::filesystem::path sidecar =
        std::filesystem::path(config_.engine.models_dir) /
        (name + ".gguf.json");
    std::error_code remove_error;
    std::filesystem::remove(sidecar, remove_error);
    if (remove_error) {
        return error_response(http::status::internal_server_error,
                              "failed to delete alias sidecar");
    }
    if (!engine_service_->remove_alias(name)) {
        return error_response(http::status::not_found,
                              "model or alias not found: " + name);
    }
    return ok_json(json{{"status", "deleted"},
                        {"name", name},
                        {"alias", true},
                        {"source", found->source}});
}

Response CppWorkerAdapter::handle_load_progress(
    const Request& request) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    std::string name;
    query_parameter(request, "model", name);
    const EngineLoadProgress progress = engine_service_->load_progress();
    const auto progress_json = [](const EngineLoadProgress& item) {
        json out = {
            {"name", item.name},
            {"state", item.state},
            {"loadingProgressPct", item.progress_pct},
        };
        if (item.loading_size_bytes != 0) {
            out["loadingSizeBytes"] = item.loading_size_bytes;
        }
        if (item.started_at_unix != 0) {
            out["loadingStartedAt"] = utc_timestamp_value(
                static_cast<std::time_t>(item.started_at_unix));
        }
        if (item.finished_at_unix != 0) {
            out["finishedAt"] = utc_timestamp_value(
                static_cast<std::time_t>(item.finished_at_unix));
        }
        if (item.started_at_unix != 0) {
            const std::uint64_t end =
                item.finished_at_unix != 0
                    ? item.finished_at_unix
                    : static_cast<std::uint64_t>(std::time(nullptr));
            const std::uint64_t elapsed =
                end > item.started_at_unix ? end - item.started_at_unix : 0;
            out["elapsedMs"] = elapsed * 1000;
        }
        if (!item.error.empty()) out["error"] = item.error;
        return out;
    };
    if (name.empty() || name == "*") {
        json models = json::array();
        if (progress.found) {
            models.push_back(progress_json(progress));
        }
        const std::size_t count = models.size();
        return ok_json(json{{"models", std::move(models)}, {"count", count}});
    }
    if (progress.found && progress.name == name) {
        return ok_json(progress_json(progress));
    }
    const EngineModelListResult list = engine_service_->list_models();
    if (list.status == EngineServiceStatus::ok) {
        for (const auto& entry : list.models) {
            if (entry.name == name && entry.loaded) {
                return ok_json(json{
                    {"name", name},
                    {"state", "loaded"},
                    {"loadingProgressPct", 100},
                });
            }
        }
    }
    return error_response(http::status::not_found,
                          "model not found and not loading: " + name);
}

StreamResponse CppWorkerAdapter::handle_load_progress_stream(
    const Request& request) {
    StreamResponse stream;
    stream.status = http::status::ok;
    stream.content_type = "text/event-stream";
    stream.headers = {
        {"Cache-Control", "no-cache"},
        {"X-Accel-Buffering", "no"},
    };
    std::string model;
    query_parameter(request, "model", model);
    stream.start = [this, model](StreamWriter writer) mutable {
        std::thread thread(
            [this, model, writer = std::move(writer)]() mutable {
                const auto write_event = [&writer](const json& event) {
                    if (writer.closed()) return false;
                    writer.write("data: " + event.dump() + "\n\n");
                    return !writer.closed();
                };
                auto last_keepalive = std::chrono::steady_clock::now();
                for (;;) {
                    if (stopping_.load() || writer.closed()) break;
                    const EngineLoadProgress progress =
                        engine_service_->load_progress();
                    if (model.empty() || model == "*") {
                        json items = json::array();
                        if (progress.found) {
                            items.push_back(json{
                                {"name", progress.name},
                                {"state", progress.state},
                                {"loadingProgressPct", progress.progress_pct},
                                {"loadingSizeBytes",
                                 progress.loading_size_bytes},
                            });
                        }
                        const std::size_t count = items.size();
                        if (!write_event(json{{"models", std::move(items)},
                                              {"count", count}})) {
                            break;
                        }
                    } else if (progress.found && progress.name == model) {
                        json event = {
                            {"name", progress.name},
                            {"state", progress.state},
                            {"loadingProgressPct", progress.progress_pct},
                            {"loadingSizeBytes",
                             progress.loading_size_bytes},
                        };
                        if (!progress.error.empty()) {
                            event["error"] = progress.error;
                        }
                        if (!write_event(event)) break;
                        if (progress.state == "loaded" ||
                            progress.state == "failed") {
                            break;
                        }
                    } else {
                        bool loaded = false;
                        const EngineModelListResult list =
                            engine_service_->list_models();
                        if (list.status == EngineServiceStatus::ok) {
                            for (const auto& entry : list.models) {
                                if (entry.name == model && entry.loaded) {
                                    loaded = true;
                                    break;
                                }
                            }
                        }
                        if (loaded) {
                            write_event(json{{"name", model},
                                             {"state", "loaded"},
                                             {"loadingProgressPct", 100}});
                            break;
                        }
                        if (!write_event(json{{"name", model},
                                              {"state", "not_found"},
                                              {"terminal", true}})) {
                            break;
                        }
                        break;
                    }
                    for (int i = 0; i < 25; ++i) {
                        if (stopping_.load() || writer.closed()) break;
                        std::this_thread::sleep_for(
                            std::chrono::milliseconds(10));
                    }
                    const auto now = std::chrono::steady_clock::now();
                    if (now - last_keepalive >= std::chrono::seconds(15)) {
                        if (writer.closed()) break;
                        writer.write(":keepalive\n\n");
                        last_keepalive = now;
                    }
                }
                writer.finish();
            });
        std::lock_guard<std::mutex> lock(load_threads_mutex_);
        load_threads_.push_back(std::move(thread));
    };
    return stream;
}

Response CppWorkerAdapter::handle_create_alias(
    const Request& request) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string name;
    bool has_name = false;
    if (!read_string_field(body, "name", has_name, name, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!has_name || name.empty()) {
        return error_response(http::status::bad_request,
                              "'name' is required and must not be empty");
    }
    if (string_ends_with_ci(name, ".gguf")) {
        name.resize(name.size() - 5);
    }
    if (name.empty() || name == "." || name == ".." ||
        name.find('/') != std::string::npos ||
        name.find('\\') != std::string::npos ||
        name.find(':') != std::string::npos) {
        return error_response(http::status::bad_request,
                              "'name' must be a plain alias name");
    }

    std::string from;
    bool has_from = false;
    if (!read_string_field(body, "from", has_from, from, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string modelfile;
    bool has_modelfile = false;
    if (!read_string_field(body, "modelfile", has_modelfile, modelfile,
                           error)) {
        return error_response(http::status::bad_request, error);
    }
    if (from.empty() && !modelfile.empty()) {
        std::istringstream lines(modelfile);
        std::string line;
        while (std::getline(lines, line)) {
            std::size_t begin = 0;
            while (begin < line.size() &&
                   std::isspace(static_cast<unsigned char>(line[begin]))) {
                ++begin;
            }
            if (line.size() - begin >= 5 &&
                lower_trim(line.substr(begin, 4)) == "from") {
                std::size_t value_begin = begin + 4;
                while (value_begin < line.size() &&
                       std::isspace(
                           static_cast<unsigned char>(line[value_begin]))) {
                    ++value_begin;
                }
                from = line.substr(value_begin);
                while (!from.empty() &&
                       std::isspace(static_cast<unsigned char>(from.back()))) {
                    from.pop_back();
                }
                break;
            }
        }
    }
    if (from.empty()) {
        return error_response(
            http::status::bad_request,
            "source model is required (from field or FROM line in modelfile)");
    }

    const EngineModelListResult list = engine_service_->list_models();
    if (list.status != EngineServiceStatus::ok) {
        return engine_error_response(list.status, list.error,
                                     "failed to list models");
    }
    std::string source_name;
    for (const auto& entry : list.models) {
        if (entry.name == from ||
            entry.path == from ||
            std::filesystem::path(entry.path).filename().string() == from ||
            std::filesystem::path(entry.path).filename().string() ==
                from + ".gguf") {
            source_name = entry.name;
            break;
        }
    }
    if (source_name.empty()) {
        return error_response(http::status::not_found,
                              "source model not found: " + from);
    }
    for (const auto& entry : list.models) {
        if (entry.name == name) {
            return error_response(http::status::conflict,
                                  "model or alias already exists: " + name);
        }
    }
    if (config_.engine.models_dir.empty()) {
        return error_response(http::status::service_unavailable,
                              "models directory is not configured");
    }
    const std::filesystem::path alias_path =
        std::filesystem::path(config_.engine.models_dir) /
        (name + ".gguf.json");
    std::error_code exists_error;
    if (std::filesystem::exists(alias_path, exists_error) && !exists_error) {
        return error_response(http::status::conflict,
                              "alias sidecar already exists: " + name);
    }
    const json sidecar = {
        {"name", name},
        {"source", source_name},
        {"created_at", utc_timestamp()},
        {"modelfile", modelfile},
    };
    const std::filesystem::path temp_path = alias_path.string() + ".tmp";
    {
        std::ofstream output(temp_path, std::ios::binary | std::ios::trunc);
        if (!output) {
            return error_response(http::status::internal_server_error,
                                  "failed to write alias sidecar");
        }
        output << sidecar.dump(2) << '\n';
        output.close();
        if (!output) {
            std::error_code remove_error;
            std::filesystem::remove(temp_path, remove_error);
            return error_response(http::status::internal_server_error,
                                  "failed to write alias sidecar");
        }
    }
    std::error_code rename_error;
    std::filesystem::rename(temp_path, alias_path, rename_error);
    if (rename_error) {
        std::error_code remove_error;
        std::filesystem::remove(temp_path, remove_error);
        return error_response(http::status::internal_server_error,
                              "failed to install alias sidecar");
    }
    const std::size_t added = engine_service_->refresh_aliases();
    if (added == 0) {
        return error_response(http::status::conflict,
                              "alias was not added (source or name conflict)");
    }
    return ok_json(json{{"status", "created"}, {"name", name}});
}

#if defined(OL_CPPWORKER_ENGINE_ENABLED)
void append_gguf_geometry_fields(json& item, const GgufCapabilities& caps) {
    if (caps.n_heads > 0) item["n_heads"] = caps.n_heads;
    if (caps.n_kv_heads > 0) item["n_kv_heads"] = caps.n_kv_heads;
    if (caps.key_length > 0) item["key_length"] = caps.key_length;
    if (caps.value_length > 0) item["value_length"] = caps.value_length;
    if (caps.expert_count > 0) item["expert_count"] = caps.expert_count;
    if (caps.expert_used_count > 0) {
        item["expert_used_count"] = caps.expert_used_count;
    }
    if (caps.nextn_predict_layers > 0) {
        item["nextn_predict_layers"] = caps.nextn_predict_layers;
    }
    if (caps.expert_tensor_bytes > 0) {
        item["expert_bytes"] = caps.expert_tensor_bytes;
    }
}

void append_flat_kv_plan_fields(json& item, const GgufCapabilities& caps,
                                std::uint32_t context,
                                const std::string& kv_type) {
    if (context == 0) return;
    const json plan = flat_kv_plan_json(caps, context, kv_type);
    if (!plan.is_null()) item["kvPlan"] = plan;
}
#endif

void append_split_fields(json& item, const EngineLoadOptions& options) {
    if (options.tensor_split) item["tensor_split"] = *options.tensor_split;
    if (options.split_mode) item["split_mode"] = *options.split_mode;
}

void append_slot_plan_fields(json& item, const EngineLoadOptions& options,
                             std::size_t active_slots = 1) {
    if (!options.slot_plan) return;
    const EngineSlotPlan& plan = *options.slot_plan;
    json classes = json::array();
    for (const auto& cls : plan.classes) {
        classes.push_back(json{{"name", cls.name},
                               {"count", cls.count},
                               {"ctx", cls.ctx}});
    }
    item["slot_plan"] = json{{"version", plan.version},
                             {"total_ctx", plan.total_ctx},
                             {"reserve", plan.reserve},
                             {"classes", classes}};
    if (!plan.policy.empty()) item["slot_plan"]["policy"] = plan.policy;
    item["slot_classes"] = std::move(classes);
    item["slot_plan_active_slots"] = active_slots;
    item["kv_unified"] = true;
}

void append_operator_load_fields(json& item, EngineService& engine_service) {
    const EngineLoadOptions loaded = engine_service.loaded_load_options();
    if (loaded.operator_load) {
        const json operator_json = operator_load_json(*loaded.operator_load);
        if (!operator_json.empty()) {
            item["operator_load"] = operator_json;
            item["operator_load_planned"] = operator_json;
            item["operator_load_applied"] = operator_json;
        }
    }
    const EngineMtpStats mtp = engine_service.mtp_stats();
    if (mtp.active) {
        item["mtp_stats"] = json{
            {"active", true},
            {"requests", mtp.requests},
            {"drafted", mtp.drafted},
            {"accepted", mtp.accepted},
            {"generated", mtp.generated},
        };
    }
}

Response CppWorkerAdapter::handle_model(const Request& request) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    std::string name;
    bool has_name = false;
    std::string error;
    if (!read_query_alias(request, name, has_name, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!has_name || name.empty()) {
        return error_response(http::status::bad_request,
                              "name query parameter is required");
    }
    const EngineModelListResult list = engine_service_->list_models();
    if (list.status != EngineServiceStatus::ok) {
        return engine_error_response(list.status, list.error,
                                     "failed to list models");
    }
    const EngineModelInfo* found = nullptr;
    for (const auto& entry : list.models) {
        if (entry.name == name && entry.loaded) {
            found = &entry;
            break;
        }
    }
    if (found == nullptr) {
        return error_response(http::status::not_found,
                              "model " + name + " not found");
    }
    json item = {
        {"name", found->name},
        {"model", found->name},
        {"state", native_model_state(found->loaded, found->unloading)},
        {"loaded", true},
        {"default", found->is_default},
        {"max_slots", engine_service_->slot_count()},
        {"batched_parallel", engine_service_->slot_count() > 1},
    };
    if (found->has_size) {
        item["size"] = found->size_bytes;
        item["size_bytes"] = found->size_bytes;
        item["size_vram"] = estimate_native_size_vram(
            *engine_service_, config_.engine, *found);
    }
    if (found->loaded_at_unix != 0) item["loaded_at"] = found->loaded_at_unix;
    const EngineShowResult show = engine_service_->show(found->name);
    if (show.status == EngineServiceStatus::ok && show.has_metadata) {
        const auto& meta = show.metadata;
        item["architecture"] = meta.architecture;
        item["n_layers"] = meta.n_layer;
        item["n_embd"] = meta.n_embd;
        item["n_vocab"] = meta.n_vocab;
        item["context_size"] = meta.n_ctx;
        item["gguf_context_length"] = meta.n_ctx_train;
        item["parallel"] = meta.n_seq_max;
        item["batch_size"] = meta.n_batch;
        item["context_per_seq"] =
            meta.n_seq_max == 0 ? 0 : meta.n_ctx / meta.n_seq_max;
    }
    if (found->has_size) {
        item["digest"] =
            model_digest(found->path, found->name, found->size_bytes);
    }
    {
        const std::time_t modified_at = file_modified_time(found->path);
        if (modified_at != 0) {
            item["modified_at"] = utc_timestamp_value(modified_at);
        }
        const std::string card_architecture =
            show.status == EngineServiceStatus::ok && show.has_metadata
                ? show.metadata.architecture
                : std::string("unknown");
        const std::string card_parameter =
            show.status == EngineServiceStatus::ok && show.has_metadata
                ? parameter_size_string(show.metadata.n_layer,
                                        show.metadata.n_embd)
                : std::string("unknown");
        const std::string card_quantization =
            quantization_from_path(found->path);
        item["details"] = json{
            {"format", "gguf"},
            {"family", card_architecture},
            {"families", json::array({card_architecture})},
            {"parameter_size", card_parameter},
            {"quantization_level", card_quantization.empty()
                                       ? std::string("unknown")
                                       : card_quantization},
        };
    }
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    const GgufCapabilities caps = read_gguf_capabilities(found->path);
    if (caps.has_capabilities) {
        item["capabilities"] = gguf_capabilities_json(caps);
        item["loadCapabilities"] = gguf_load_capabilities_json(caps);
        append_gguf_geometry_fields(item, caps);
        const EngineLoadOptions loaded =
            engine_service_->loaded_load_options();
        std::uint32_t context = 0;
        if (show.status == EngineServiceStatus::ok && show.has_metadata) {
            context = show.metadata.n_ctx;
        } else if (loaded.n_ctx) {
            context = *loaded.n_ctx;
        }
        append_flat_kv_plan_fields(
            item, caps, context,
            loaded.kv_cache_type.value_or(std::string("f16")));
    }
#endif
    append_operator_load_fields(item, *engine_service_);
    append_split_fields(item, engine_service_->loaded_load_options());
    append_slot_plan_fields(item, engine_service_->loaded_load_options(),
                            engine_service_->slot_count());
    return ok_json(item);
}

Response CppWorkerAdapter::handle_model_effective(
    const Request& request) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    std::string name;
    query_parameter(request, "model", name);
    if (name.empty()) {
        return error_response(http::status::bad_request,
                              "model query parameter is required");
    }
    std::uint32_t requested_ctx = 0;
    std::string requested_ctx_text;
    if (query_parameter(request, "ctx", requested_ctx_text) &&
        !requested_ctx_text.empty()) {
        try {
            std::size_t consumed = 0;
            const unsigned long value =
                std::stoul(requested_ctx_text, &consumed, 10);
            if (consumed != requested_ctx_text.size() || value == 0 ||
                value > std::numeric_limits<std::uint32_t>::max()) {
                return error_response(http::status::bad_request,
                                      "ctx must be a positive integer");
            }
            requested_ctx = static_cast<std::uint32_t>(value);
        } catch (...) {
            return error_response(http::status::bad_request,
                                  "ctx must be a positive integer");
        }
    }
    std::string requested_kv;
    query_parameter(request, "kvCacheType", requested_kv);
    bool requested_mmap = false;
    bool has_requested_mmap = false;
    std::string mmap_text;
    if (query_parameter(request, "useMmap", mmap_text) &&
        !mmap_text.empty()) {
        const std::string value = lower_trim(mmap_text);
        if (value == "1" || value == "true") {
            requested_mmap = true;
            has_requested_mmap = true;
        } else if (value == "0" || value == "false") {
            requested_mmap = false;
            has_requested_mmap = true;
        } else {
            return error_response(http::status::bad_request,
                                  "useMmap must be 0/1 or true/false");
        }
    }
    const std::uint32_t default_ctx = config_.engine.n_ctx;
    const std::int32_t default_gpu_layers = config_.engine.n_gpu_layers;
    const bool default_mmap = true;
    const std::uint32_t effective_ctx =
        requested_ctx > 0 ? requested_ctx : default_ctx;
    const std::string effective_kv = requested_kv;
    const bool effective_mmap =
        has_requested_mmap ? requested_mmap : default_mmap;
    json out = {
        {"model", name},
        {"request",
         json{{"ctx", requested_ctx}, {"kv_cache_type", requested_kv}}},
        {"profile", json::object()},
        {"default",
         json{{"ctx", default_ctx},
              {"gpu_layers", default_gpu_layers},
              {"kv_cache_type", ""}}},
        {"effective",
         json{{"ctx", effective_ctx},
              {"kv_cache_type", effective_kv},
              {"use_mmap", effective_mmap},
              {"sources",
               json{{"ctx", requested_ctx > 0 ? "request" : "default"},
                    {"kv_cache_type",
                     requested_kv.empty() ? "default" : "request"},
                    {"use_mmap",
                     has_requested_mmap ? "request" : "default"}}}}},
        {"memory", json{{"error", "native memory-fit planner unavailable"}}},
    };
    if (const std::optional<ModelProfile> profile = find_profile(name)) {
        json profile_json = {
            {"contextLength", profile->context_length},
            {"batchSize", profile->batch_size},
            {"numGpuLayers", profile->num_gpu_layers},
            {"parallel", profile->parallel},
            {"kvCacheType", profile->kv_cache_type},
            {"disabled", profile->disabled},
            {"ignoreDefaults", profile->ignore_defaults},
        };
        if (profile->flash_attn) profile_json["flashAttn"] = *profile->flash_attn;
        if (profile->use_mmap) profile_json["useMmap"] = *profile->use_mmap;
        if (profile->numa) profile_json["numa"] = *profile->numa;
        if (profile->enable_reasoning) {
            profile_json["enableReasoning"] = *profile->enable_reasoning;
        }
        out["profile"] = std::move(profile_json);
    }
    const EngineModelListResult list = engine_service_->list_models();
    if (list.status == EngineServiceStatus::ok) {
        for (const auto& entry : list.models) {
            if (!entry.loaded || entry.name != name) continue;
            const EngineLoadOptions loaded =
                engine_service_->loaded_load_options();
            const EngineShowResult show = engine_service_->show(name);
            std::uint32_t loaded_ctx = loaded.n_ctx.value_or(default_ctx);
            if (show.status == EngineServiceStatus::ok &&
                show.has_metadata) {
                loaded_ctx = show.metadata.n_ctx;
            }
            out["loaded"] = json{
                {"state", native_model_state(entry.loaded, entry.unloading)},
                {"ctx", loaded_ctx},
                {"gpu_layers",
                 loaded.n_gpu_layers.value_or(default_gpu_layers)},
                {"kv_cache_type",
                 loaded.kv_cache_type.value_or(std::string{})},
                {"use_mmap", loaded.use_mmap.value_or(default_mmap)},
                {"differs_from_effective",
                 loaded_ctx > 0 && effective_ctx > 0 &&
                     loaded_ctx != effective_ctx},
            };
            append_operator_load_fields(out["loaded"], *engine_service_);
            append_split_fields(out["loaded"], loaded);
            append_slot_plan_fields(out["loaded"], loaded,
                                    engine_service_->slot_count());
            break;
        }
    }
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    if (list.status == EngineServiceStatus::ok) {
        for (const auto& entry : list.models) {
            if (entry.name != name) continue;
            const GgufCapabilities caps = read_gguf_capabilities(entry.path);
            const json plan = flat_kv_plan_json(caps, effective_ctx,
                                                 effective_kv);
            if (!plan.is_null()) {
                out["kvPlan"] = plan;
                constexpr std::uint64_t kOverheadBytes =
                    1024ull * 1024ull * 1024ull;
                const std::uint64_t model_bytes =
                    entry.has_size ? entry.size_bytes : 0;
                const std::uint64_t kv_bytes = static_cast<std::uint64_t>(
                    std::ceil(plan.at("totalBytes").get<double>()));
                const std::uint64_t required_bytes =
                    model_bytes + kv_bytes + kOverheadBytes;
                const std::uint64_t free_ram = detect_free_ram_bytes();
                const std::uint64_t free_vram = detect_free_vram_bytes();
                out["memory"] = json{
                    {"estimated", true},
                    {"source", "flat"},
                    {"modelBytes", model_bytes},
                    {"kvBytes", kv_bytes},
                    {"overheadBytes", kOverheadBytes},
                    {"requiredBytes", required_bytes},
                    {"freeRamBytes", free_ram},
                    {"freeVramBytes", free_vram},
                    {"fitsRam", free_ram >= required_bytes},
                    {"fitsVram", free_vram >= required_bytes},
                    {"fits", free_ram >= required_bytes ||
                                 free_vram >= required_bytes},
                    {"note", "flat estimate only; Go memfit is unavailable"},
                };
            }
            break;
        }
    }
#endif
    return ok_json(out);
}

Response CppWorkerAdapter::handle_models(const Request&) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    const EngineModelListResult result = engine_service_->list_models();
    if (result.status != EngineServiceStatus::ok) {
        return engine_error_response(result.status, result.error,
                                     "failed to list models");
    }
    // Go /api/models reports loaded models; /api/tags reports the configured
    // catalog. Keep that split explicit.
    json models = json::array();
    for (const auto& entry : result.models) {
        if (!entry.loaded) continue;
        json item = {
            {"name", entry.name},
            {"model", entry.name},
            {"state", native_model_state(entry.loaded, entry.unloading)},
            {"loaded", true},
            {"default", entry.is_default},
            {"max_slots", engine_service_->slot_count()},
            {"batched_parallel", engine_service_->slot_count() > 1},
        };
        if (entry.has_size) {
            item["size"] = entry.size_bytes;
            item["size_bytes"] = entry.size_bytes;
            item["size_vram"] = estimate_native_size_vram(
                *engine_service_, config_.engine, entry);
        }
        if (entry.loaded_at_unix != 0) item["loaded_at"] = entry.loaded_at_unix;
        const EngineShowResult show = engine_service_->show(entry.name);
        if (show.status == EngineServiceStatus::ok && show.has_metadata) {
            const auto& meta = show.metadata;
            item["architecture"] = meta.architecture;
            item["n_layers"] = meta.n_layer;
            item["n_embd"] = meta.n_embd;
            item["n_vocab"] = meta.n_vocab;
            item["context_size"] = meta.n_ctx;
            item["gguf_context_length"] = meta.n_ctx_train;
            item["parallel"] = meta.n_seq_max;
            item["batch_size"] = meta.n_batch;
            item["context_per_seq"] =
                meta.n_seq_max == 0 ? 0 : meta.n_ctx / meta.n_seq_max;
        }
        if (entry.has_size) {
            item["digest"] =
                model_digest(entry.path, entry.name, entry.size_bytes);
        }
        const std::time_t modified_at = file_modified_time(entry.path);
        if (modified_at != 0) {
            item["modified_at"] = utc_timestamp_value(modified_at);
        }
        {
            const std::string card_architecture =
                show.status == EngineServiceStatus::ok &&
                        show.has_metadata
                    ? show.metadata.architecture
                    : std::string("unknown");
            const std::string card_parameter =
                show.status == EngineServiceStatus::ok &&
                        show.has_metadata
                    ? parameter_size_string(show.metadata.n_layer,
                                            show.metadata.n_embd)
                    : std::string("unknown");
            const std::string card_quantization =
                quantization_from_path(entry.path);
            item["details"] = json{
                {"format", "gguf"},
                {"family", card_architecture},
                {"families", json::array({card_architecture})},
                {"parameter_size", card_parameter},
                {"quantization_level", card_quantization.empty()
                                           ? std::string("unknown")
                                           : card_quantization},
            };
        }
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
        const GgufCapabilities caps = read_gguf_capabilities(entry.path);
        if (caps.has_capabilities) {
            item["capabilities"] = gguf_capabilities_json(caps);
            item["loadCapabilities"] = gguf_load_capabilities_json(caps);
            append_gguf_geometry_fields(item, caps);
            const EngineLoadOptions loaded =
                engine_service_->loaded_load_options();
            std::uint32_t context = 0;
            if (show.status == EngineServiceStatus::ok &&
                show.has_metadata) {
                context = show.metadata.n_ctx;
            } else if (loaded.n_ctx) {
                context = *loaded.n_ctx;
            }
            append_flat_kv_plan_fields(
                item, caps, context,
                loaded.kv_cache_type.value_or(std::string("f16")));
        }
#endif
        append_operator_load_fields(item, *engine_service_);
        append_split_fields(item, engine_service_->loaded_load_options());
        append_slot_plan_fields(item, engine_service_->loaded_load_options(),
                                engine_service_->slot_count());
        models.push_back(std::move(item));
    }
    const EngineLoadProgress progress = engine_service_->load_progress();
    if (progress.found &&
        (progress.state == "loading" || progress.state == "failed")) {
        bool loaded_entry = false;
        for (const auto& entry : result.models) {
            if (entry.loaded && entry.name == progress.name) {
                loaded_entry = true;
                break;
            }
        }
        if (!loaded_entry) {
            json item = {
                {"name", progress.name},
                {"model", progress.name},
                {"state", progress.state},
                {"loaded", false},
                {"default", progress.name == config_.engine.default_model},
                {"max_slots", 1},
                {"batched_parallel", false},
                {"loadingProgressPct", progress.progress_pct},
            };
            if (progress.loading_size_bytes != 0) {
                item["loadingSizeBytes"] = progress.loading_size_bytes;
            }
            if (!progress.error.empty()) item["error"] = progress.error;
            models.push_back(std::move(item));
        }
    }
    const bool rpc_active = config_.engine.rpc_enabled &&
                            engine_service_->health().loaded &&
                            !config_.engine.rpc_servers.empty();
    return ok_json(json{
        {"models", models},
        {"count", models.size()},
        {"rpc_enabled", config_.engine.rpc_enabled},
        {"rpc_servers_active", rpc_active ? json(config_.engine.rpc_servers)
                                          : json::array()},
        {"rpc_ready", rpc_active},
        {"rpc_server", rpc_server_status_json()},
    });
}

Response CppWorkerAdapter::handle_v1_models(const Request&) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    const EngineModelListResult result = engine_service_->list_models();
    if (result.status != EngineServiceStatus::ok) {
        return engine_error_response(result.status, result.error,
                                     "failed to list models");
    }
    json data = json::array();
    for (const auto& entry : result.models) {
        if (!entry.loaded) continue;
        data.push_back(json{
            {"id", entry.name},
            {"object", "model"},
            {"created", entry.loaded_at_unix},
            {"owned_by", "ollamalegion"},
            {"capabilities", json{{"vision", false}}},
        });
    }
    return ok_json(json{{"object", "list"}, {"data", data}});
}

Response CppWorkerAdapter::handle_ps(const Request&) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    const EngineModelListResult result = engine_service_->list_models();
    if (result.status != EngineServiceStatus::ok) {
        return engine_error_response(result.status, result.error,
                                     "failed to list models");
    }
    json models = json::array();
    for (const auto& entry : result.models) {
        if (!entry.loaded) continue;
        const EngineShowResult show = engine_service_->show(entry.name);
        const bool has_meta = show.status == EngineServiceStatus::ok &&
                              show.has_metadata;
        const std::string architecture =
            has_meta && !show.metadata.architecture.empty()
                ? show.metadata.architecture
                : std::string("unknown");
        const std::string quantization = quantization_from_path(entry.path);
        const std::uint64_t size_bytes = entry.has_size ? entry.size_bytes : 0;
        const std::uint64_t size_vram =
            estimate_native_size_vram(*engine_service_, config_.engine, entry);
        json ps_details = {
            {"format", "gguf"},
            {"family", architecture},
            {"families", json::array({architecture})},
            {"parameter_size",
             has_meta ? parameter_size_string(show.metadata.n_layer,
                                              show.metadata.n_embd)
                      : std::string("unknown")},
            {"quantization_level",
             quantization.empty() ? std::string("unknown") : quantization},
        };
        for (const auto& alias : engine_service_->aliases()) {
            if (alias.name != entry.name) continue;
            ps_details["parent_model"] =
                std::filesystem::path(alias.source).stem().string();
            break;
        }
        json item = {
            {"name", entry.name},
            {"model", entry.name},
            {"size", size_bytes},
            {"size_vram", size_vram},
            {"digest", model_digest(entry.path, entry.name, size_bytes)},
            {"expires_at", utc_timestamp_offset(300)},
            {"details", std::move(ps_details)},
        };
        models.push_back(std::move(item));
    }
    return ok_json(json{{"models", models}});
}

Response CppWorkerAdapter::handle_models_files(const Request&) const {
    const std::string& dir = config_.engine.models_dir;
    json out = {
        {"files", json::array()},
        {"dir", dir},
        {"count", 0},
        {"scannedAt", utc_timestamp()},
    };
    if (dir.empty()) {
        out["dirError"] = "models directory is not configured";
        return ok_json(out);
    }
    std::error_code directory_error;
    std::filesystem::directory_iterator iterator(dir, directory_error);
    if (directory_error) {
        out["dirError"] = directory_error.message();
        return ok_json(out);
    }
    struct Part {
        std::filesystem::path path;
        std::string filename;
        std::uintmax_t size = 0;
        bool has_size = false;
        bool has_modified = false;
        std::filesystem::file_time_type modified{};
        int part = 0;
        int total = 0;
    };
    struct Group {
        bool split = false;
        std::string canonical_name;
        std::vector<Part> parts;
    };
    std::map<std::string, Group> groups;
    for (const auto& entry : iterator) {
        std::error_code entry_error;
        if (!entry.is_regular_file(entry_error) || entry_error) continue;
        const std::string name = entry.path().filename().string();
        if (name.size() < 5) continue;
        std::string lower = name;
        std::transform(lower.begin(), lower.end(), lower.begin(),
                       [](unsigned char c) {
                           return static_cast<char>(std::tolower(c));
                       });
        if (lower.substr(lower.size() - 5) != ".gguf") continue;
        Part part;
        part.path = entry.path();
        part.filename = name;
        std::error_code size_error;
        part.size = entry.file_size(size_error);
        part.has_size = !size_error;
        std::error_code time_error;
        part.modified = entry.last_write_time(time_error);
        part.has_modified = !time_error;
        std::string base;
        int split_part = 0;
        int split_total = 0;
        if (parse_split_gguf_filename(name, base, split_part, split_total)) {
            part.part = split_part;
            part.total = split_total;
            const std::string key = "split:" + base;
            Group& group = groups[key];
            group.split = true;
            group.canonical_name = base;
            group.parts.push_back(std::move(part));
        } else {
            const std::string key = "single:" + name;
            Group& group = groups[key];
            group.split = false;
            group.canonical_name = name;
            group.parts.push_back(std::move(part));
        }
    }
    json files = json::array();
    for (auto& [key, group] : groups) {
        (void)key;
        std::sort(group.parts.begin(), group.parts.end(),
                  [](const Part& lhs, const Part& rhs) {
                      if (lhs.part != rhs.part) return lhs.part < rhs.part;
                      return lhs.filename < rhs.filename;
                  });
        const Part& first = group.parts.front();
        std::uintmax_t total_size = 0;
        bool has_size = false;
        bool has_modified = false;
        std::filesystem::file_time_type modified{};
        int total_parts = 0;
        std::vector<bool> present;
        std::vector<std::string> part_paths;
        for (const auto& part : group.parts) {
            if (part.has_size) {
                total_size += part.size;
                has_size = true;
            }
            if (part.has_modified && (!has_modified || part.modified > modified)) {
                modified = part.modified;
                has_modified = true;
            }
            if (group.split) {
                total_parts = std::max(total_parts, part.total);
                if (present.size() < static_cast<std::size_t>(part.total)) {
                    present.resize(static_cast<std::size_t>(part.total), false);
                }
                if (part.part >= 1) {
                    present[static_cast<std::size_t>(part.part - 1)] = true;
                }
                part_paths.push_back(part.path.string());
            }
        }
        std::string modified_at;
        if (has_modified) {
            const auto system_time =
                std::chrono::time_point_cast<std::chrono::system_clock::duration>(
                    modified - std::filesystem::file_time_type::clock::now() +
                    std::chrono::system_clock::now());
            modified_at = utc_timestamp_value(
                std::chrono::system_clock::to_time_t(system_time));
        }
        json item = {
            {"name", group.canonical_name},
            {"size", has_size ? total_size : 0},
            {"sizeBytes", has_size ? total_size : 0},
            {"quantization",
             quantization_from_path(group.canonical_name)},
        };
        if (!modified_at.empty()) item["modifiedAt"] = modified_at;
        if (group.split) {
            bool complete = total_parts > 0;
            for (std::size_t i = 0; i < present.size(); ++i) {
                if (!present[i]) {
                    complete = false;
                    break;
                }
            }
            item["splitParts"] = total_parts;
            item["splitPartsPresent"] = group.parts.size();
            item["splitComplete"] = complete;
            item["splitPartPaths"] = part_paths;
        }
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
        const GgufCapabilities caps = read_gguf_capabilities(first.path);
        if (!caps.size_label.empty()) item["sizeLabel"] = caps.size_label;
        if (caps.has_capabilities) {
            item["capabilities"] = gguf_capabilities_json(caps);
            item["loadCapabilities"] = gguf_load_capabilities_json(caps);
            if (caps.expert_count > 0) {
                item["expert_count"] = caps.expert_count;
                if (caps.expert_used_count > 0) {
                    item["expert_used_count"] = caps.expert_used_count;
                }
            }
            if (caps.nextn_predict_layers > 0) {
                item["nextn_predict_layers"] = caps.nextn_predict_layers;
            }
            append_gguf_geometry_fields(item, caps);
            if (caps.max_context > 0 &&
                caps.max_context <=
                    std::numeric_limits<std::uint32_t>::max()) {
                append_flat_kv_plan_fields(
                    item, caps,
                    static_cast<std::uint32_t>(caps.max_context), "f16");
            }
        }
#endif
        files.push_back(std::move(item));
    }
    std::sort(files.begin(), files.end(),
              [](const json& lhs, const json& rhs) {
                  return lhs.at("name").get<std::string>() <
                         rhs.at("name").get<std::string>();
              });
    out["count"] = files.size();
    out["files"] = std::move(files);
    json aliases = json::array();
    if (engine_service_) {
        for (const auto& alias : engine_service_->aliases()) {
            std::error_code size_error;
            const std::uintmax_t source_size =
                std::filesystem::file_size(alias.source_path, size_error);
            std::string parent = alias.source;
            if (parent.size() >= 5 && parent.substr(parent.size() - 5) == ".gguf") {
                parent.resize(parent.size() - 5);
            }
            aliases.push_back(json{
                {"name", alias.name},
                {"source", alias.source},
                {"sourceSizeBytes", size_error ? 0 : source_size},
                {"sourceExists", true},
                {"parentModel", parent},
            });
        }
    }
    out["aliases"] = aliases;
    out["aliasCount"] = aliases.size();
    return ok_json(out);
}

Response CppWorkerAdapter::handle_infer_active(const Request&) const {
    if (!generation_scheduler_) {
        return error_response(http::status::service_unavailable,
                              "generation worker is unavailable");
    }
    const auto snapshot = generation_scheduler_->activity_snapshot();
    json generations = json::array();
    for (const auto& activity : snapshot) {
        generations.push_back(json{
            {"request_id", activity.request_id},
            {"user_id", activity.user_id},
            {"model", activity.model},
            {"backend", "native"},
            {"active", activity.active},
        });
    }
    return ok_json(json{{"count", generations.size()},
                        {"generations", generations}});
}

Response CppWorkerAdapter::handle_infer_users(const Request&) const {
    if (!generation_scheduler_) {
        return error_response(http::status::service_unavailable,
                              "generation worker is unavailable");
    }
    std::map<std::string, std::uint64_t> counts;
    for (const auto& activity : generation_scheduler_->activity_snapshot()) {
        if (!activity.user_id.empty()) ++counts[activity.user_id];
    }
    json users = json::array();
    for (const auto& [user_id, current] : counts) {
        users.push_back(json{{"user_id", user_id}, {"current", current}});
    }
    return ok_json(json{{"users", users},
                        {"max_per_user", 0},
                        {"enabled", false}});
}

Response CppWorkerAdapter::handle_infer_metrics(const Request& request) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    if (!generation_scheduler_) {
        return error_response(http::status::service_unavailable,
                              "generation worker is unavailable");
    }
    const EngineMetricsSnapshot snapshot = engine_service_->metrics_snapshot();
    const auto activity = generation_scheduler_->activity_snapshot();
    const EngineModelListResult list = engine_service_->list_models();
    std::uint64_t active_models = 0;
    if (list.status == EngineServiceStatus::ok) {
        for (const auto& model : list.models) {
            if (model.loaded) ++active_models;
        }
    }
    const auto percentile = [](std::vector<std::uint64_t> values,
                               double quantile) -> std::uint64_t {
        if (values.empty()) return 0;
        std::sort(values.begin(), values.end());
        const double rank = std::ceil(quantile * values.size());
        std::size_t index = rank <= 1 ? 0
                                      : static_cast<std::size_t>(rank) - 1;
        if (index >= values.size()) index = values.size() - 1;
        return values[index];
    };
    std::uint64_t total_duration_ms = 0;
    json models = json::object();
    for (const auto& metric : snapshot.models) {
        total_duration_ms += metric.total_duration_ms;
        const double error_rate =
            metric.requests > 0
                ? static_cast<double>(metric.errors) / metric.requests
                : 0.0;
        json item = {
            {"name", metric.name},
            {"requests", metric.requests},
            {"errors", metric.errors},
            {"cancelled", metric.cancelled},
            {"error_rate", error_rate},
            {"tokens", metric.tokens},
            {"prompt_tokens_reused", metric.prompt_tokens_reused},
            {"avgDurationMs",
             metric.requests > 0 ? metric.total_duration_ms / metric.requests
                                 : 0},
            {"p50DurationMs",
             percentile(metric.duration_samples_ms, 0.50)},
            {"p95DurationMs",
             percentile(metric.duration_samples_ms, 0.95)},
            {"p99DurationMs",
             percentile(metric.duration_samples_ms, 0.99)},
        };
        if (metric.last_used_at_unix != 0) {
            item["lastUsedAt"] =
                utc_timestamp_value(static_cast<std::time_t>(
                    metric.last_used_at_unix));
        }
        models[metric.name] = std::move(item);
    }
    const double error_rate =
        snapshot.total_requests > 0
            ? static_cast<double>(snapshot.total_errors) /
                  snapshot.total_requests
            : 0.0;
    const double cancel_rate =
        snapshot.total_requests > 0
            ? static_cast<double>(snapshot.total_cancelled) /
                  snapshot.total_requests
            : 0.0;
    const auto uptime = std::chrono::duration_cast<std::chrono::seconds>(
        std::chrono::steady_clock::now() - started_at_);
    std::uint64_t gpu_memory_total_mb = 0;
    std::uint64_t gpu_memory_used_mb = 0;
    try {
        const Response gpu = handle_gpu_info(request);
        const json gpu_json = json::parse(gpu.body());
        for (const auto& device : gpu_json.at("devices")) {
            const std::uint64_t total =
                device.value("vramTotalMB", std::uint64_t{0});
            const std::uint64_t free =
                device.value("vramFreeMB", std::uint64_t{0});
            gpu_memory_total_mb += total;
            if (total > free) gpu_memory_used_mb += total - free;
        }
    } catch (...) {
    }
    const json totals = {
        {"requests", snapshot.total_requests},
        {"errors", snapshot.total_errors},
        {"tokens", snapshot.total_tokens},
        {"prompt_tokens_reused", snapshot.total_prompt_tokens_reused},
        {"cancelled", snapshot.total_cancelled},
        {"error_rate", error_rate},
        {"cancel_rate", cancel_rate},
        {"active_requests", activity.size()},
        {"active_models", active_models},
        {"models_loaded_total", snapshot.models_loaded_total},
        {"models_unloaded_total", snapshot.models_unloaded_total},
        {"token_latency_ms", 0},
        {"reasoning_auto_enables", 0},
        {"unload_timeouts", 0},
        {"uptime_seconds", uptime.count()},
        {"avg_duration_ms_global",
         snapshot.total_requests > 0
             ? total_duration_ms / snapshot.total_requests
             : 0},
        {"gpu_memory_used_mb", gpu_memory_used_mb},
        {"gpu_memory_total_mb", gpu_memory_total_mb},
    };
    return ok_json(json{{"uptime_seconds", uptime.count()},
                        {"totals", totals},
                        {"models", models}});
}

Response CppWorkerAdapter::handle_runtime_config(const Request&) const {
    const auto uptime = std::chrono::duration_cast<std::chrono::seconds>(
        std::chrono::steady_clock::now() - started_at_);
    json models = json::array();
    json loaded_models = json::array();
    const EngineLoadOptions loaded_options =
        engine_service_->loaded_load_options();
    const auto env_positive = [](const char* name, std::uint32_t fallback) {
        const char* raw = std::getenv(name);
        if (raw == nullptr) return fallback;
        try {
            std::string text(raw);
            const auto first = text.find_first_not_of(" \t\r\n");
            if (first == std::string::npos) return fallback;
            const auto last = text.find_last_not_of(" \t\r\n");
            text = text.substr(first, last - first + 1);
            std::size_t used = 0;
            const unsigned long value = std::stoul(text, &used, 10);
            if (used != text.size() || value == 0 ||
                value > std::numeric_limits<std::uint32_t>::max()) {
                return fallback;
            }
            return static_cast<std::uint32_t>(value);
        } catch (...) {
            return fallback;
        }
    };
    const std::uint32_t output_reasoning_default =
        env_positive("CPPWORKER_DEFAULT_N_PREDICT_REASONING", 8192);
    const std::uint32_t output_ceiling =
        env_positive("CPPWORKER_MAX_N_PREDICT", 16384);
    const char* reasoning_env =
        std::getenv("CPPWORKER_DEFAULT_N_PREDICT_REASONING");
    const char* ceiling_env = std::getenv("CPPWORKER_MAX_N_PREDICT");
    if (const auto list = engine_service_->list_models();
        list.status == EngineServiceStatus::ok) {
        for (const auto& entry : list.models) {
            models.push_back(entry.name);
            json card = {
                {"name", entry.name},
                {"path", entry.path},
                {"state", native_model_state(entry.loaded, entry.unloading)},
                {"loaded", entry.loaded},
            };
            const EngineShowResult shown = engine_service_->show(entry.name);
            if (shown.status == EngineServiceStatus::ok &&
                shown.has_metadata) {
                card["context_size"] = shown.metadata.n_ctx;
                card["parallel"] = shown.metadata.n_seq_max;
                card["context_per_seq"] =
                    shown.metadata.n_seq_max == 0
                        ? 0
                        : shown.metadata.n_ctx / shown.metadata.n_seq_max;
            }
            append_slot_plan_fields(card, loaded_options,
                                    engine_service_->slot_count());
            std::uint32_t model_default = config_.engine.default_max_tokens;
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
            const GgufCapabilities config_caps =
                read_gguf_capabilities(entry.path);
            if (config_caps.reasoning) {
                model_default = output_reasoning_default;
            }
#endif
            if (model_default > output_ceiling) model_default = output_ceiling;
            card["default_num_predict"] = model_default;
            card["output_budget_ceiling"] = output_ceiling;
            loaded_models.push_back(std::move(card));
        }
    }
    const json config = {
        {"modelsDir", config_.engine.models_dir},
        {"defaultModel", config_.engine.default_model},
        {"defaultCtxSize", config_.engine.n_ctx},
        {"defaultBatchSize", config_.engine.n_batch},
        {"defaultGpuLayers", config_.engine.n_gpu_layers},
        {"defaultNThreads", config_.engine.n_threads},
        {"defaultNParallel", config_.engine.n_seq_max},
        {"defaultKvCacheType", ""},
        {"defaultUseMmap", true},
        {"defaultFlashAttnType", -1},
        {"llamaBuild", config_.build_identity.llama_commit},
        {"rpcProto", config_.build_identity.rpc_proto},
        {"rpcEnabled", config_.engine.rpc_enabled},
        {"rpcServers", config_.engine.rpc_servers},
        {"rpcRole", "client"},
        {"rpcServer", rpc_server_status_json()},
    };
    return ok_json(json{
        {"config", config},
        {"models", models},
        {"loaded_models", loaded_models},
        {"count", loaded_models.size()},
        {"outputBudget",
         json{{"reasoningDefault", output_reasoning_default},
              {"reasoningDefaultSource",
               reasoning_env == nullptr ? "default" : "env"},
              {"reasoningDefaultEnv",
               reasoning_env == nullptr ? "" : reasoning_env},
              {"ceiling", output_ceiling},
              {"ceilingSource", ceiling_env == nullptr ? "default" : "env"},
              {"ceilingEnv", ceiling_env == nullptr ? "" : ceiling_env},
              {"upperBoundRaisesDefault", true},
              {"note",
               "num_predict without client value: reasoning model gets "
               "reasoningDefault; max_output_tokens may raise the budget to "
               "ceiling; explicit num_predict/max_tokens wins"}}},
        {"uptime", std::to_string(uptime.count()) + "s"},
    });
}

Response CppWorkerAdapter::handle_runtime_config_reload(
    const Request&) {
    if (config_.env_file.empty()) {
        return error_response(http::status::not_found,
                              "env file is not configured");
    }
    std::ifstream input(config_.env_file);
    if (!input) {
        return error_response(http::status::not_found,
                              "env file not found: " + config_.env_file);
    }
    json applied = json::array();
    std::string line;
    bool first_line = true;
    while (std::getline(input, line)) {
        if (first_line) {
            first_line = false;
            if (line.size() >= 3 &&
                static_cast<unsigned char>(line[0]) == 0xEF &&
                static_cast<unsigned char>(line[1]) == 0xBB &&
                static_cast<unsigned char>(line[2]) == 0xBF) {
                line.erase(0, 3);
            }
        }
        const auto first = line.find_first_not_of(" \t\r\n");
        if (first == std::string::npos) continue;
        if (line[first] == '#') continue;
        const auto last = line.find_last_not_of(" \t\r\n");
        std::string entry = line.substr(first, last - first + 1);
        const std::size_t eq = entry.find('=');
        if (eq == std::string::npos) continue;
        std::string key = entry.substr(0, eq);
        std::string value = entry.substr(eq + 1);
        const auto key_first = key.find_first_not_of(" \t");
        const auto key_last = key.find_last_not_of(" \t");
        if (key_first == std::string::npos) continue;
        key = key.substr(key_first, key_last - key_first + 1);
        const auto value_first = value.find_first_not_of(" \t\r\n");
        const auto value_last = value.find_last_not_of(" \t\r\n");
        value = value_first == std::string::npos
                    ? std::string{}
                    : value.substr(value_first, value_last - value_first + 1);
        if (value.size() >= 2 &&
            ((value.front() == '"' && value.back() == '"') ||
             (value.front() == '\'' && value.back() == '\''))) {
            value = value.substr(1, value.size() - 2);
        }
        if (key == "CPPWORKER_RPC_ENABLE") {
            const std::string lower = lower_trim(value);
            const bool enabled = lower == "1" || lower == "true" ||
                                 lower == "yes" || lower == "on";
            if (!set_process_env_value(key.c_str(), enabled ? "1" : "0")) continue;
            config_.engine.rpc_enabled = enabled;
            engine_service_->set_rpc_config(config_.engine.rpc_enabled,
                                            config_.engine.rpc_servers);
            applied.push_back(key);
            continue;
        }
        if (key == "CPPWORKER_RPC_SERVERS") {
            if (!set_process_env_value(key.c_str(), value)) continue;
            std::vector<std::string> servers;
            std::size_t start = 0;
            while (start <= value.size()) {
                const std::size_t comma = value.find(',', start);
                const std::string item = value.substr(
                    start, comma == std::string::npos ? std::string::npos
                                                      : comma - start);
                const auto item_first = item.find_first_not_of(" \t");
                const auto item_last = item.find_last_not_of(" \t");
                if (item_first != std::string::npos) {
                    servers.push_back(
                        item.substr(item_first, item_last - item_first + 1));
                }
                if (comma == std::string::npos) break;
                start = comma + 1;
            }
            config_.engine.rpc_servers = std::move(servers);
            engine_service_->set_rpc_config(config_.engine.rpc_enabled,
                                            config_.engine.rpc_servers);
            applied.push_back(key);
            continue;
        }
        const bool supported =
            key == "CPPWORKER_ENABLE_MTP" ||
            key == "CPPWORKER_ENABLE_MOE_CACHE" ||
            key == "CPPWORKER_ENABLE_N_CPU_MOE" ||
            key == "CPPWORKER_TOOLS_THINKING" ||
            key == "CPPWORKER_RPC_REQUIRE_VERSION" ||
            key == "CPPWORKER_OPERATOR_LOAD_SHADOW" ||
            key == "CPPWORKER_RPC_EXPECT_BUILD" ||
            key == "CPPWORKER_RPC_NODE_HTTP_PORT" ||
            key == "CPPWORKER_MAX_N_CTX" ||
            key == "CPPWORKER_MAX_N_PREDICT" ||
            key == "CPPWORKER_REASONING_TOKEN_BUDGET" ||
            key == "CPPWORKER_REASONING_BUDGET" ||
            key == "CPPWORKER_REASONING_BUDGET_MESSAGE" ||
            key == "CPPWORKER_HF_ENDPOINT" ||
            key == "CPPWORKER_CHAT_PARSE" ||
            key == "CPPWORKER_TOOLS_STREAM_CONTENT" ||
            key == "CPPWORKER_HISTORY_COMPACT" ||
            key == "CPPWORKER_DEFAULT_N_PREDICT_REASONING" ||
            key == "CPPWORKER_REASONING_MIN_N_PREDICT" ||
            key == "CPPWORKER_TOOL_LOOP_LIMIT" ||
            key == "CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING";
        if (!supported) continue;
        if (!set_process_env_value(key.c_str(), value)) continue;
        if (std::find(applied.begin(), applied.end(), key) == applied.end()) {
            applied.push_back(key);
        }
    }
    return ok_json(json{
        {"status", "reloaded"},
        {"applied", applied},
        {"reload_started", json::array()},
        {"reload_failed", json::array()},
        {"env_file", config_.env_file},
    });
}

Response CppWorkerAdapter::handle_runtime_config_update(
    const Request& request) {
    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }
    json applied = json::array();
    json validation_errors = json::array();
    for (auto it = body.begin(); it != body.end(); ++it) {
        const std::string key = it.key();
        const json& value = it.value();
        if (key == "enableMTP") {
            if (value.is_null()) continue;
            if (!value.is_boolean()) {
                validation_errors.push_back("enableMTP: expected boolean");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_ENABLE_MTP",
                                       value.get<bool>() ? "1" : "0")) {
                validation_errors.push_back("enableMTP: cannot update environment");
                continue;
            }
            applied.push_back("enableMTP");
        } else if (key == "reasoningTokenBudget") {
            if (value.is_null()) continue;
            if (!value.is_number_integer() || value.get<std::int64_t>() < 0 ||
                value.get<std::int64_t>() > 2147483647LL) {
                validation_errors.push_back(
                    "reasoningTokenBudget: expected non-negative 32-bit integer");
                continue;
            }
            if (!set_process_env_value(
                    "CPPWORKER_REASONING_TOKEN_BUDGET",
                    std::to_string(value.get<std::int64_t>()))) {
                validation_errors.push_back(
                    "reasoningTokenBudget: cannot update environment");
                continue;
            }
            applied.push_back("reasoningTokenBudget");
        } else if (key == "reasoningBudget") {
            if (value.is_null()) continue;
            if (!value.is_number_integer() || value.get<std::int64_t>() < 0 ||
                value.get<std::int64_t>() > 2147483647LL) {
                validation_errors.push_back(
                    "reasoningBudget: expected non-negative 32-bit integer");
                continue;
            }
            if (!set_process_env_value(
                    "CPPWORKER_REASONING_BUDGET",
                    std::to_string(value.get<std::int64_t>()))) {
                validation_errors.push_back(
                    "reasoningBudget: cannot update environment");
                continue;
            }
            applied.push_back("reasoningBudget");
        } else if (key == "enableMoECache") {
            if (value.is_null()) continue;
            if (!value.is_boolean()) {
                validation_errors.push_back("enableMoECache: expected boolean");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_ENABLE_MOE_CACHE",
                                       value.get<bool>() ? "1" : "0")) {
                validation_errors.push_back(
                    "enableMoECache: cannot update environment");
                continue;
            }
            applied.push_back("enableMoECache");
        } else if (key == "enableNCPUMoe") {
            if (value.is_null()) continue;
            if (!value.is_boolean()) {
                validation_errors.push_back("enableNCPUMoe: expected boolean");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_ENABLE_N_CPU_MOE",
                                       value.get<bool>() ? "1" : "0")) {
                validation_errors.push_back(
                    "enableNCPUMoe: cannot update environment");
                continue;
            }
            applied.push_back("enableNCPUMoe");
        } else if (key == "operatorLoadShadow") {
            if (value.is_null()) continue;
            if (!value.is_boolean()) {
                validation_errors.push_back(
                    "operatorLoadShadow: expected boolean");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_OPERATOR_LOAD_SHADOW",
                                       value.get<bool>() ? "1" : "0")) {
                validation_errors.push_back(
                    "operatorLoadShadow: cannot update environment");
                continue;
            }
            applied.push_back("operatorLoadShadow");
        } else if (key == "rpcServerEnabled") {
            if (value.is_null()) continue;
            if (!value.is_boolean()) {
                validation_errors.push_back(
                    "rpcServerEnabled: expected boolean");
                continue;
            }
            config_.engine.rpc_server_enabled = value.get<bool>();
            if (rpc_server_) {
                rpc_server_->reconfigure(config_.engine.rpc_server_enabled,
                                         config_.engine.rpc_server_port);
            }
            applied.push_back("rpcServerEnabled");
        } else if (key == "rpcServerPort") {
            if (value.is_null()) continue;
            if (!value.is_number_integer() || value.get<std::int64_t>() < 0 ||
                value.get<std::int64_t>() > 65535LL) {
                validation_errors.push_back(
                    "rpcServerPort: expected integer in [0,65535]");
                continue;
            }
            const std::uint16_t port =
                value.get<std::int64_t>() == 0
                    ? static_cast<std::uint16_t>(50052)
                    : static_cast<std::uint16_t>(value.get<std::int64_t>());
            config_.engine.rpc_server_port = port;
            if (rpc_server_) {
                rpc_server_->reconfigure(config_.engine.rpc_server_enabled,
                                         config_.engine.rpc_server_port);
            }
            applied.push_back("rpcServerPort");
        } else if (key == "rpcEnabled") {
            if (value.is_null()) continue;
            if (!value.is_boolean()) {
                validation_errors.push_back("rpcEnabled: expected boolean");
                continue;
            }
            config_.engine.rpc_enabled = value.get<bool>();
            engine_service_->set_rpc_config(config_.engine.rpc_enabled,
                                            config_.engine.rpc_servers);
            applied.push_back("rpcEnabled");
        } else if (key == "rpcRequireVersion") {
            if (value.is_null()) continue;
            if (!value.is_boolean()) {
                validation_errors.push_back(
                    "rpcRequireVersion: expected boolean");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_RPC_REQUIRE_VERSION",
                                       value.get<bool>() ? "1" : "0")) {
                validation_errors.push_back(
                    "rpcRequireVersion: cannot update environment");
                continue;
            }
            applied.push_back("rpcRequireVersion");
        } else if (key == "rpcExpectBuild") {
            if (value.is_null()) continue;
            if (!value.is_string()) {
                validation_errors.push_back("rpcExpectBuild: expected string");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_RPC_EXPECT_BUILD",
                                       value.get<std::string>())) {
                validation_errors.push_back(
                    "rpcExpectBuild: cannot update environment");
                continue;
            }
            applied.push_back("rpcExpectBuild");
        } else if (key == "rpcNodeHttpPort") {
            if (value.is_null()) continue;
            if (!value.is_number_integer() ||
                value.get<std::int64_t>() < 1 ||
                value.get<std::int64_t>() > 65535) {
                validation_errors.push_back(
                    "rpcNodeHttpPort: expected integer in [1,65535]");
                continue;
            }
            if (!set_process_env_value(
                    "CPPWORKER_RPC_NODE_HTTP_PORT",
                    std::to_string(value.get<std::int64_t>()))) {
                validation_errors.push_back(
                    "rpcNodeHttpPort: cannot update environment");
                continue;
            }
            applied.push_back("rpcNodeHttpPort");
        } else if (key == "rpcServers") {
            if (value.is_null()) continue;
            if (!value.is_array()) {
                validation_errors.push_back("rpcServers: expected array");
                continue;
            }
            std::vector<std::string> servers;
            bool valid = true;
            for (const auto& item : value) {
                if (!item.is_string() || item.get<std::string>().empty()) {
                    validation_errors.push_back(
                        "rpcServers: expected non-empty strings");
                    valid = false;
                    break;
                }
                servers.push_back(item.get<std::string>());
            }
            if (!valid) continue;
            config_.engine.rpc_servers = std::move(servers);
            engine_service_->set_rpc_config(config_.engine.rpc_enabled,
                                            config_.engine.rpc_servers);
            applied.push_back("rpcServers");
        } else if (key == "maxNCtx") {
            if (value.is_null()) continue;
            if (!value.is_number_integer() || value.get<std::int64_t>() < 0 ||
                value.get<std::int64_t>() > 0xffffffffLL) {
                validation_errors.push_back(
                    "maxNCtx: expected non-negative 32-bit integer");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_MAX_N_CTX",
                                       std::to_string(value.get<std::int64_t>()))) {
                validation_errors.push_back("maxNCtx: cannot update environment");
                continue;
            }
            applied.push_back("maxNCtx");
        } else if (key == "maxNPredict") {
            if (value.is_null()) continue;
            if (!value.is_number_integer() || value.get<std::int64_t>() < 1 ||
                value.get<std::int64_t>() > 1000000LL) {
                validation_errors.push_back(
                    "maxNPredict: expected integer in [1,1000000]");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_MAX_N_PREDICT",
                                       std::to_string(value.get<std::int64_t>()))) {
                validation_errors.push_back("maxNPredict: cannot update environment");
                continue;
            }
            applied.push_back("maxNPredict");
        } else if (key == "chatParseEnabled") {
            if (value.is_null()) continue;
            if (!value.is_boolean()) {
                validation_errors.push_back(
                    "chatParseEnabled: expected boolean");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_CHAT_PARSE",
                                       value.get<bool>() ? "1" : "0")) {
                validation_errors.push_back(
                    "chatParseEnabled: cannot update environment");
                continue;
            }
            applied.push_back("chatParseEnabled");
        } else if (key == "hfEndpoint") {
            if (value.is_null()) continue;
            if (!value.is_string()) {
                validation_errors.push_back("hfEndpoint: expected string");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_HF_ENDPOINT",
                                       value.get<std::string>())) {
                validation_errors.push_back(
                    "hfEndpoint: cannot update environment");
                continue;
            }
            applied.push_back("hfEndpoint");
        } else if (key == "toolsStreamContent") {
            if (value.is_null()) continue;
            if (!value.is_boolean()) {
                validation_errors.push_back(
                    "toolsStreamContent: expected boolean");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_TOOLS_STREAM_CONTENT",
                                       value.get<bool>() ? "1" : "0")) {
                validation_errors.push_back(
                    "toolsStreamContent: cannot update environment");
                continue;
            }
            applied.push_back("toolsStreamContent");
        } else if (key == "defaultNPredictReasoning") {
            if (value.is_null()) continue;
            if (!value.is_number_integer() || value.get<std::int64_t>() < 1 ||
                value.get<std::int64_t>() > 1000000LL) {
                validation_errors.push_back(
                    "defaultNPredictReasoning: expected integer in [1,1000000]");
                continue;
            }
            if (!set_process_env_value(
                    "CPPWORKER_DEFAULT_N_PREDICT_REASONING",
                    std::to_string(value.get<std::int64_t>()))) {
                validation_errors.push_back(
                    "defaultNPredictReasoning: cannot update environment");
                continue;
            }
            applied.push_back("defaultNPredictReasoning");
        } else if (key == "reasoningMinNPredict") {
            if (value.is_null()) continue;
            if (!value.is_number_integer() || value.get<std::int64_t>() < 0 ||
                value.get<std::int64_t>() > 1000000LL) {
                validation_errors.push_back(
                    "reasoningMinNPredict: expected integer in [0,1000000]");
                continue;
            }
            if (!set_process_env_value(
                    "CPPWORKER_REASONING_MIN_N_PREDICT",
                    std::to_string(value.get<std::int64_t>()))) {
                validation_errors.push_back(
                    "reasoningMinNPredict: cannot update environment");
                continue;
            }
            applied.push_back("reasoningMinNPredict");
        } else if (key == "toolLoopLimit") {
            if (value.is_null()) continue;
            if (!value.is_number_integer() || value.get<std::int64_t>() < 0 ||
                value.get<std::int64_t>() > 1000LL) {
                validation_errors.push_back(
                    "toolLoopLimit: expected integer in [0,1000]");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_TOOL_LOOP_LIMIT",
                                       std::to_string(value.get<std::int64_t>()))) {
                validation_errors.push_back(
                    "toolLoopLimit: cannot update environment");
                continue;
            }
            applied.push_back("toolLoopLimit");
        } else if (key == "reasoningFallbackWithoutThinking") {
            if (value.is_null()) continue;
            if (!value.is_boolean()) {
                validation_errors.push_back(
                    "reasoningFallbackWithoutThinking: expected boolean");
                continue;
            }
            if (!set_process_env_value(
                    "CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING",
                    value.get<bool>() ? "true" : "false")) {
                validation_errors.push_back(
                    "reasoningFallbackWithoutThinking: cannot update environment");
                continue;
            }
            applied.push_back("reasoningFallbackWithoutThinking");
        } else if (key == "historyCompact") {
            if (value.is_null()) continue;
            if (!value.is_string()) {
                validation_errors.push_back("historyCompact: expected string");
                continue;
            }
            const std::string mode = lower_trim(value.get<std::string>());
            if (mode != "auto" && mode != "on" && mode != "off") {
                validation_errors.push_back(
                    "historyCompact: expected auto, on or off");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_HISTORY_COMPACT", mode)) {
                validation_errors.push_back(
                    "historyCompact: cannot update environment");
                continue;
            }
            applied.push_back("historyCompact");
        } else if (key == "toolsThinking") {
            if (value.is_null()) continue;
            if (!value.is_string()) {
                validation_errors.push_back("toolsThinking: expected string");
                continue;
            }
            const std::string mode = lower_trim(value.get<std::string>());
            if (mode != "auto" && mode != "on" && mode != "off") {
                validation_errors.push_back(
                    "toolsThinking: expected auto, on or off");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_TOOLS_THINKING", mode)) {
                validation_errors.push_back(
                    "toolsThinking: cannot update environment");
                continue;
            }
            applied.push_back("toolsThinking");
        } else if (key == "reasoningBudgetMessage") {
            if (value.is_null()) continue;
            if (!value.is_string()) {
                validation_errors.push_back(
                    "reasoningBudgetMessage: expected string");
                continue;
            }
            if (!set_process_env_value("CPPWORKER_REASONING_BUDGET_MESSAGE",
                                       value.get<std::string>())) {
                validation_errors.push_back(
                    "reasoningBudgetMessage: cannot update environment");
                continue;
            }
            applied.push_back("reasoningBudgetMessage");
        } else {
            validation_errors.push_back(
                key + ": not supported by the native config update subset");
        }
    }
    json response = {
        {"status", "updated"},
        {"applied", applied},
        {"reload_started", json::array()},
        {"reload_failed", json::array()},
    };
    if (!validation_errors.empty()) {
        response["validation_errors"] = validation_errors;
    }
    return ok_json(response);
}

Response CppWorkerAdapter::handle_runtime_config_loaded(
    const Request&) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    json loaded_models = json::array();
    const EngineModelListResult list = engine_service_->list_models();
    if (list.status == EngineServiceStatus::ok) {
        for (const auto& entry : list.models) {
            if (!entry.loaded) continue;
            EngineLoadOptions options;
            const EngineShowResult shown = engine_service_->show(entry.name);
            if (shown.status == EngineServiceStatus::ok) {
                options = engine_service_->loaded_load_options();
            }
            json item = {
                {"name", entry.name},
                {"state", "loaded"},
                {"size_bytes", entry.size_bytes},
                {"loaded_at", entry.loaded_at_unix != 0
                                   ? utc_timestamp_value(static_cast<std::time_t>(
                                         entry.loaded_at_unix))
                                   : std::string()},
                {"gpu_layers", options.n_gpu_layers.value_or(
                                   config_.engine.n_gpu_layers)},
                {"batch_size",
                 options.n_batch.value_or(config_.engine.n_batch)},
                {"parallel",
                 options.n_seq_max.value_or(config_.engine.n_seq_max)},
                {"kv_cache_type", options.kv_cache_type.value_or(
                                      std::string())},
                {"use_mmap", options.use_mmap.value_or(true)},
                {"enable_reasoning", options.enable_reasoning},
            };
            if (shown.status == EngineServiceStatus::ok &&
                shown.has_metadata) {
                item["architecture"] = shown.metadata.architecture;
                item["n_layers"] = shown.metadata.n_layer;
                item["n_embd"] = shown.metadata.n_embd;
                item["n_vocab"] = shown.metadata.n_vocab;
                item["context_size"] = shown.metadata.n_ctx;
                item["context_per_seq"] = shown.metadata.n_ctx;
                item["gguf_context_length"] = shown.metadata.n_ctx_train;
            }
            append_operator_load_fields(item, *engine_service_);
            append_split_fields(item, options);
            append_slot_plan_fields(item, options, engine_service_->slot_count());
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
            const GgufCapabilities runtime_caps =
                read_gguf_capabilities(entry.path);
            if (runtime_caps.has_capabilities) {
                append_gguf_geometry_fields(item, runtime_caps);
                std::uint32_t runtime_ctx = 0;
                if (shown.status == EngineServiceStatus::ok &&
                    shown.has_metadata) {
                    runtime_ctx = shown.metadata.n_ctx;
                }
                append_flat_kv_plan_fields(
                    item, runtime_caps, runtime_ctx,
                    options.kv_cache_type.value_or(std::string("f16")));
            }
#endif
            loaded_models.push_back(std::move(item));
        }
    }
    return ok_json(json{{"loaded_models", loaded_models},
                        {"count", loaded_models.size()}});
}

Response CppWorkerAdapter::handle_operator_load_advice(
    const Request& request) const {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
#if !defined(OL_CPPWORKER_ENGINE_ENABLED)
    return error_response(http::status::service_unavailable,
                          "model metadata is unavailable");
#else
    std::string model;
    std::uint32_t context_size = 0;
    std::int32_t gpu_layers = 0;
    std::string kv_cache_type;
    auto read_field = [&](const json& source, const char* name,
                          std::string& out) {
        if (source.contains(name) && source.at(name).is_string()) {
            out = source.at(name).get<std::string>();
        }
    };
    auto read_number = [&](const json& source, const char* name,
                           std::uint32_t& out) {
        if (source.contains(name) && source.at(name).is_number_integer()) {
            const auto value = source.at(name).get<std::int64_t>();
            if (value >= 0 &&
                value <= static_cast<std::int64_t>(
                             std::numeric_limits<std::uint32_t>::max())) {
                out = static_cast<std::uint32_t>(value);
            }
        }
    };
    json body = json::object();
    if (request.method() == http::verb::post && !request.body().empty()) {
        std::string error;
        if (!parse_json_object(request.body(), body, error)) {
            return error_response(http::status::bad_request, error);
        }
    }
    read_field(body, "model", model);
    if (model.empty()) read_field(body, "name", model);
    if (model.empty()) {
        query_parameter(request, "model", model);
    }
    if (model.empty()) {
        query_parameter(request, "name", model);
    }
    if (model.empty()) {
        return error_response(http::status::bad_request, "model is required");
    }
    std::string context_text;
    if (body.contains("contextSize") && body.at("contextSize").is_number_integer()) {
        read_number(body, "contextSize", context_size);
    } else if (query_parameter(request, "contextSize", context_text) &&
               !context_text.empty()) {
        try {
            const unsigned long value = std::stoul(context_text, nullptr, 10);
            context_size = static_cast<std::uint32_t>(value);
        } catch (...) {
            return error_response(http::status::bad_request,
                                  "contextSize must be an integer");
        }
    }
    std::string gpu_text;
    if (body.contains("gpuLayers") && body.at("gpuLayers").is_number_integer()) {
        const auto value = body.at("gpuLayers").get<std::int64_t>();
        if (value < std::numeric_limits<std::int32_t>::min() ||
            value > std::numeric_limits<std::int32_t>::max()) {
            return error_response(http::status::bad_request,
                                  "gpuLayers is out of range");
        }
        gpu_layers = static_cast<std::int32_t>(value);
    } else if (query_parameter(request, "gpuLayers", gpu_text) &&
               !gpu_text.empty()) {
        try {
            gpu_layers = static_cast<std::int32_t>(std::stol(gpu_text));
        } catch (...) {
            return error_response(http::status::bad_request,
                                  "gpuLayers must be an integer");
        }
    }
    read_field(body, "kvCacheType", kv_cache_type);
    if (kv_cache_type.empty()) {
        query_parameter(request, "kvCacheType", kv_cache_type);
    }
    std::uint64_t free_vram_mb = 0;
    std::uint64_t free_ram_mb = 0;
    auto read_budget = [&](const char* name, std::uint64_t& out) {
        if (body.contains(name) && body.at(name).is_number_integer()) {
            const auto value = body.at(name).get<std::int64_t>();
            if (value >= 0) out = static_cast<std::uint64_t>(value);
            return;
        }
        std::string text;
        if (query_parameter(request, name, text) && !text.empty()) {
            try {
                const unsigned long long value = std::stoull(text, nullptr, 10);
                out = static_cast<std::uint64_t>(value);
            } catch (...) {
                out = 0;
            }
        }
    };
    read_budget("freeVramMb", free_vram_mb);
    read_budget("freeRamMb", free_ram_mb);
    constexpr std::uint64_t kAdvisorMiB = 1024ull * 1024ull;
    if (free_vram_mb == 0) {
        free_vram_mb = detect_free_vram_bytes() / kAdvisorMiB;
    }
    if (free_ram_mb == 0) {
        free_ram_mb = detect_free_ram_bytes() / kAdvisorMiB;
    }
    const EngineModelListResult list = engine_service_->list_models();
    const EngineModelInfo* found = nullptr;
    if (list.status == EngineServiceStatus::ok) {
        for (const auto& entry : list.models) {
            if (entry.name == model) {
                found = &entry;
                break;
            }
        }
    }
    if (found == nullptr) {
        return error_response(http::status::not_found,
                              "model metadata not found");
    }
    const GgufCapabilities caps = read_gguf_capabilities(found->path);
    if (!caps.has_capabilities) {
        return error_response(http::status::not_found,
                              "model metadata not found");
    }
    if (context_size == 0) context_size = config_.engine.n_ctx;
    if (gpu_layers == 0) gpu_layers = config_.engine.n_gpu_layers;
    const bool moe = caps.expert_count > 0;
    OperatorAdvisorModel advisor_model;
    advisor_model.moe = moe;
    advisor_model.size_bytes = found->size_bytes;
    advisor_model.n_layers = static_cast<std::uint32_t>(caps.n_layers);
    advisor_model.n_heads = static_cast<std::uint32_t>(caps.n_heads);
    advisor_model.n_kv_heads = static_cast<std::uint32_t>(caps.n_kv_heads);
    advisor_model.key_length = static_cast<std::uint32_t>(caps.key_length);
    advisor_model.value_length =
        static_cast<std::uint32_t>(caps.value_length);
    advisor_model.nextn_layers =
        static_cast<std::uint32_t>(caps.nextn_predict_layers);
    advisor_model.architecture = caps.architecture;
    constexpr std::uint64_t kMiB = 1024ull * 1024ull;
    OperatorAdvisorBudget advisor_budget;
    advisor_budget.free_vram_bytes = free_vram_mb * kMiB;
    advisor_budget.free_ram_bytes = free_ram_mb * kMiB;
    const OperatorAdvisorRecommendation advice =
        recommend_operator_load(advisor_model, advisor_budget, context_size,
                                kv_cache_type, gpu_layers);
    json out = {
        {"model", found->name},
        {"estimated", advice.estimated},
        {"moe", moe},
        {"contextSize", context_size},
        {"kvCacheType", kv_cache_type},
        {"baseGpuLayers", gpu_layers},
        {"recommendedGpuLayers", advice.recommended_gpu_layers},
        {"recommendedLoadMode", advice.recommended_load_mode},
        {"rpcRecommended", advice.rpc_recommended},
        {"estimatedFit", advice.local_fit},
    };
    if (caps.expert_count > 0) out["expertCount"] = caps.expert_count;
    if (!caps.architecture.empty()) out["archType"] = caps.architecture;
    if (!advice.reason.empty()) out["reason"] = advice.reason;
    if (!advice.fit_reason.empty()) out["fitReason"] = advice.fit_reason;
    if (!advice.warnings.empty()) out["warnings"] = advice.warnings;
    if (caps.nextn_predict_layers > 0) {
        out["mtpLayers"] = caps.nextn_predict_layers;
        json warnings = out.contains("warnings") && out.at("warnings").is_array()
                            ? out.at("warnings")
                            : json::array();
        warnings.push_back(
            "model has an MTP layer; MTP is not included in this recommendation "
            "and activates only with explicit operatorLoad.mtp");
        out["warnings"] = std::move(warnings);
    }
    if (!advice.budget.empty()) {
        json budget_json = json::object();
        for (const auto& [key, value] : advice.budget) {
            budget_json[key] = value;
        }
        out["budget"] = std::move(budget_json);
    }
    if (advice.n_cpu_moe || advice.moe_cache_mib) {
        json recommended = json::object();
        if (advice.n_cpu_moe) recommended["nCpuMoe"] = *advice.n_cpu_moe;
        if (advice.moe_cache_mib) {
            recommended["moeCacheMib"] = *advice.moe_cache_mib;
        }
        out["recommendedOperatorLoad"] = std::move(recommended);
    }
    if (moe && !advice.estimated) {
        out["reason"] =
            "memory-fit budget is unavailable (provide freeVramMb/freeRamMb); "
            "no operatorLoad recommendation";
    }
    return ok_json(out);
#endif
}

Response CppWorkerAdapter::handle_rpc_link_probe(
    const Request& request) const {
    constexpr std::size_t kDefaultBytes = 8u << 20;
    constexpr std::size_t kMinBytes = 64u << 10;
    constexpr std::size_t kMaxBytes = 64u << 20;
    std::size_t bytes = kDefaultBytes;
    std::string text;
    if (query_parameter(request, "bytes", text) && !text.empty()) {
        try {
            std::size_t consumed = 0;
            const unsigned long long parsed = std::stoull(text, &consumed, 10);
            if (consumed != text.size()) {
                return error_response(http::status::bad_request,
                                      "bytes must be an integer");
            }
            bytes = static_cast<std::size_t>(parsed);
        } catch (...) {
            return error_response(http::status::bad_request,
                                  "bytes must be an integer");
        }
    }
    if (bytes < kMinBytes) bytes = kMinBytes;
    if (bytes > kMaxBytes) bytes = kMaxBytes;
    std::string body;
    body.resize(bytes);
    std::uint32_t seed = 0x9e3779b9u;
    constexpr std::size_t kChunk = 64u << 10;
    for (std::size_t offset = 0; offset < bytes; ++offset) {
        if (offset % kChunk == 0) seed ^= 0x9e3779b9u;
        seed = seed * 1664525u + 1013904223u;
        body[offset] = static_cast<char>(seed >> 24);
    }
    Response response{http::status::ok, 11};
    response.set(http::field::content_type, "application/octet-stream");
    response.set(http::field::cache_control, "no-store");
    response.body() = std::move(body);
    response.prepare_payload();
    return response;
}

Response CppWorkerAdapter::handle_flags(const Request&) const {
    std::size_t env_count = 0;
    const json env = env_snapshot_json(&env_count);
    json version = json::object();
    const CppWorkerBuildIdentity& identity = config_.build_identity;
    const auto put = [&](const char* key, const std::string& value) {
        const std::string cleaned = clean_stamp(value);
        if (!cleaned.empty()) version[key] = cleaned;
    };
    put("service", identity.service);
    put("version", identity.version);
    put("image_tag", identity.image_tag);
    put("commit", identity.commit);
    put("commit_full", identity.commit_full);
    put("build_date", identity.build_date);
    put("llama_commit", identity.llama_commit);
    put("rpc_proto", identity.rpc_proto);
    put("build_identity_digest", identity.identity_digest);

    json env_effective = json::object();
    for (const char* key : {"CPPWORKER_TOOLS_THINKING", "CPPWORKER_RPC_ENABLE",
                            "CPPWORKER_RPC_SERVERS",
                            "CPPWORKER_RPC_REQUIRE_VERSION",
                            "CPPWORKER_RPC_EXPECT_BUILD",
                            "CPPWORKER_RPC_NODE_HTTP_PORT",
                            "CPPWORKER_RPC_SERVER_ENABLE",
                            "CPPWORKER_RPC_SERVER_BIN",
                            "CPPWORKER_RPC_SERVER_BIND",
                            "CPPWORKER_RPC_SERVER_PORT",
                            "CPPWORKER_RPC_SERVER_DEVICES",
                            "CPPWORKER_RPC_SERVER_RESTART",
                            "CPPWORKER_RPC_SERVER_DEBUG",
                            "CPPWORKER_RPC_SERVER_INCLUDE_CPU",
                            "CPPWORKER_RPC_EXTERNAL_ADDR",
                            "CPPWORKER_OPERATOR_LOAD_SHADOW",
                            "CPPWORKER_ENABLE_MOE_CACHE",
                            "CPPWORKER_ENABLE_N_CPU_MOE",
                            "CPPWORKER_ENABLE_MTP",
                            "CPPWORKER_REASONING_TOKEN_BUDGET",
                            "CPPWORKER_REASONING_BUDGET",
                            "CPPWORKER_REASONING_BUDGET_MESSAGE",
                            "CPPWORKER_MAX_N_CTX",
                            "CPPWORKER_MAX_N_PREDICT",
                            "CPPWORKER_HF_ENDPOINT",
                            "CPPWORKER_CHAT_PARSE",
                            "CPPWORKER_TOOLS_STREAM_CONTENT",
                            "CPPWORKER_HISTORY_COMPACT",
                            "CPPWORKER_DEFAULT_N_PREDICT_REASONING",
                            "CPPWORKER_REASONING_MIN_N_PREDICT",
                            "CPPWORKER_TOOL_LOOP_LIMIT",
                            "CPPWORKER_REASONING_FALLBACK_WITHOUT_THINKING",
                            "CPPWORKER_BATCHED_PREFILL_CHUNK"}) {
        const char* value = std::getenv(key);
        if (value != nullptr) env_effective[key] = value;
    }
    json effective = {
        {"default_ctx_size", config_.engine.n_ctx},
        {"default_batch_size", config_.engine.n_batch},
        {"default_gpu_layers", config_.engine.n_gpu_layers},
        {"default_n_parallel", config_.engine.n_seq_max},
        {"default_max_tokens", config_.engine.default_max_tokens},
        {"models_dir", config_.engine.models_dir},
        {"rpc_enabled", config_.engine.rpc_enabled},
        {"rpc_servers", config_.engine.rpc_servers},
        {"rpc_server_enabled", config_.engine.rpc_server_enabled},
        {"rpc_server_bin", config_.engine.rpc_server_bin},
        {"rpc_server_bind", config_.engine.rpc_server_bind},
        {"rpc_server_port", config_.engine.rpc_server_port},
        {"rpc_server_devices", config_.engine.rpc_server_devices},
        {"rpc_server_restart", config_.engine.rpc_server_restart},
        {"rpc_server_debug", config_.engine.rpc_server_debug},
        {"rpc_server_include_cpu", config_.engine.rpc_server_include_cpu},
        {"rpc_server_external_addr", config_.engine.rpc_server_external_addr},
        {"enable_moe_cache",
         native_env_flag_default_true("CPPWORKER_ENABLE_MOE_CACHE")},
        {"enable_n_cpu_moe",
         native_env_flag_default_true("CPPWORKER_ENABLE_N_CPU_MOE")},
        {"enable_mtp", native_mtp_feature_enabled()},
        {"operator_load_shadow", native_operator_load_shadow_enabled()},
        {"chat_parse_enabled", [] {
             const char* raw = std::getenv("CPPWORKER_CHAT_PARSE");
             if (raw == nullptr) return true;
             const std::string value = lower_trim(raw);
             return !(value == "0" || value == "off" || value == "false" ||
                      value == "no" || value == "legacy");
         }()},
        {"tools_stream_content", native_tools_stream_content_enabled()},
        {"history_compact", history_compact_mode()},
        {"default_n_predict_reasoning", [] {
             const char* raw = std::getenv("CPPWORKER_DEFAULT_N_PREDICT_REASONING");
             if (raw == nullptr) return 8192;
             try { return std::stoi(raw); } catch (...) { return 8192; }
         }()},
        {"reasoning_min_n_predict", [] {
             const char* raw = std::getenv("CPPWORKER_REASONING_MIN_N_PREDICT");
             if (raw == nullptr) return 1024;
             try { return std::stoi(raw); } catch (...) { return 1024; }
         }()},
        {"tool_loop_limit", native_tool_loop_limit()},
        {"reasoning_fallback_without_thinking",
         native_reasoning_fallback_enabled()},
        {"enable_batched_parallel", false},
        {"mtp_parallel",
         native_mtp_feature_enabled() && engine_service_ &&
             engine_service_->slot_count() > 1 &&
             engine_service_->mtp_stats().active},
        {"batched_prefill_chunk", [] {
             const char* raw = std::getenv("CPPWORKER_BATCHED_PREFILL_CHUNK");
             if (raw == nullptr || raw[0] == '\0') return 128;
             try { return std::stoi(raw); } catch (...) { return 128; }
         }()},
        {"max_n_ctx", native_max_n_ctx_cap()},
        {"env_effective", env_effective},
    };

    json models = json::array();
    if (const EngineModelListResult list = engine_service_->list_models();
        list.status == EngineServiceStatus::ok) {
        for (const auto& entry : list.models) {
            json item = {
                {"name", entry.name},
                {"state", native_model_state(entry.loaded, entry.unloading)},
                {"context_size", 0},
                {"gpu_layers", config_.engine.n_gpu_layers},
                {"parallel", config_.engine.n_seq_max},
                {"size_bytes", entry.has_size ? entry.size_bytes : 0},
                {"vision", false},
            };
            if (entry.loaded) {
                const EngineLoadOptions options =
                    engine_service_->loaded_load_options();
                item["gpu_layers"] =
                    options.n_gpu_layers.value_or(config_.engine.n_gpu_layers);
                item["parallel"] =
                    options.n_seq_max.value_or(config_.engine.n_seq_max);
                item["context_size"] = options.n_ctx.value_or(config_.engine.n_ctx);
                item["kv_cache_type"] = options.kv_cache_type.value_or("");
                item["use_mmap"] = options.use_mmap.value_or(true);
                item["reasoning_enabled"] = options.enable_reasoning.value_or(false);
                append_operator_load_fields(item, *engine_service_);
            }
            if (const EngineShowResult shown = engine_service_->show(entry.name);
                shown.status == EngineServiceStatus::ok && shown.has_metadata) {
                item["architecture"] = shown.metadata.architecture;
                item["n_layers"] = shown.metadata.n_layer;
                item["context_size"] = shown.metadata.n_ctx;
                item["gguf_context"] = shown.metadata.n_ctx_train;
            }
            models.push_back(std::move(item));
        }
    }
    return ok_json(json{
        {"generated_at", utc_timestamp()},
        {"version", version},
        {"env", env},
        {"env_count", env_count},
        {"effective", effective},
        {"models", models},
    });
}

Response CppWorkerAdapter::handle_prometheus_metrics(const Request& request) const {
    const EngineMetricsSnapshot snapshot = engine_service_->metrics_snapshot();
    const std::size_t active_requests =
        generation_scheduler_
            ? generation_scheduler_->activity_snapshot().size()
            : 0;
    std::uint64_t active_models = 0;
    const EngineModelListResult list = engine_service_->list_models();
    if (list.status == EngineServiceStatus::ok) {
        for (const auto& model : list.models) {
            if (model.loaded) ++active_models;
        }
    }
    const auto uptime = std::chrono::duration_cast<std::chrono::seconds>(
        std::chrono::steady_clock::now() - started_at_);
    std::uint64_t gpu_memory_total_mb = 0;
    std::uint64_t gpu_memory_used_mb = 0;
    try {
        const Response gpu = handle_gpu_info(request);
        const json gpu_json = json::parse(gpu.body());
        for (const auto& device : gpu_json.at("devices")) {
            const std::uint64_t total =
                device.value("vramTotalMB", std::uint64_t{0});
            const std::uint64_t free =
                device.value("vramFreeMB", std::uint64_t{0});
            gpu_memory_total_mb += total;
            if (total > free) gpu_memory_used_mb += total - free;
        }
    } catch (...) {
    }
    const auto label = [](const std::string& value) {
        std::string escaped;
        escaped.reserve(value.size());
        for (const char c : value) {
            if (c == '\\' || c == '"') escaped.push_back('\\');
            if (c == '\n') {
                escaped += "\\n";
                continue;
            }
            escaped.push_back(c);
        }
        return escaped;
    };
    const auto percentile = [](std::vector<std::uint64_t> values,
                               double quantile) -> std::uint64_t {
        if (values.empty()) return 0;
        std::sort(values.begin(), values.end());
        const double rank = std::ceil(quantile * values.size());
        std::size_t index =
            rank <= 1 ? 0 : static_cast<std::size_t>(rank) - 1;
        if (index >= values.size()) index = values.size() - 1;
        return values[index];
    };
    std::string body;
    const auto line = [&body](const std::string& text) {
        body += text;
        body.push_back('\n');
    };
    line("# HELP cppworker_requests_total Total completed engine requests");
    line("# TYPE cppworker_requests_total counter");
    line("# HELP cppworker_errors_total Total failed engine requests");
    line("# TYPE cppworker_errors_total counter");
    line("# HELP cppworker_tokens_total Total generated tokens");
    line("# TYPE cppworker_tokens_total counter");
    line("# HELP cppworker_prompt_tokens_reused_total Total reused prompt tokens");
    line("# TYPE cppworker_prompt_tokens_reused_total counter");
    line("# HELP cppworker_cancelled_total Total cancelled engine requests");
    line("# TYPE cppworker_cancelled_total counter");
    line("# HELP cppworker_active_requests Active plus queued requests");
    line("# TYPE cppworker_active_requests gauge");
    line("# HELP cppworker_active_models Loaded models");
    line("# TYPE cppworker_active_models gauge");
    line("# HELP cppworker_models_loaded_total Total model loads");
    line("# TYPE cppworker_models_loaded_total counter");
    line("# HELP cppworker_models_unloaded_total Total model unloads");
    line("# TYPE cppworker_models_unloaded_total counter");
    line("# HELP cppworker_gpu_memory_used_mb GPU memory in use (ggml devices)");
    line("# TYPE cppworker_gpu_memory_used_mb gauge");
    line("# HELP cppworker_gpu_memory_total_mb GPU memory total (ggml devices)");
    line("# TYPE cppworker_gpu_memory_total_mb gauge");
    line("# HELP cppworker_uptime_seconds Process uptime");
    line("# TYPE cppworker_uptime_seconds gauge");
    line("# HELP cppworker_request_duration_ms Completed request duration summary");
    line("# TYPE cppworker_request_duration_ms summary");
    line("cppworker_requests_total " +
         std::to_string(snapshot.total_requests));
    line("cppworker_errors_total " + std::to_string(snapshot.total_errors));
    line("cppworker_tokens_total " + std::to_string(snapshot.total_tokens));
    line("cppworker_prompt_tokens_reused_total " +
         std::to_string(snapshot.total_prompt_tokens_reused));
    line("cppworker_cancelled_total " +
         std::to_string(snapshot.total_cancelled));
    line("cppworker_active_requests " + std::to_string(active_requests));
    line("cppworker_active_models " + std::to_string(active_models));
    line("cppworker_models_loaded_total " +
         std::to_string(snapshot.models_loaded_total));
    line("cppworker_models_unloaded_total " +
         std::to_string(snapshot.models_unloaded_total));
    line("cppworker_gpu_memory_used_mb " +
         std::to_string(gpu_memory_used_mb));
    line("cppworker_gpu_memory_total_mb " +
         std::to_string(gpu_memory_total_mb));
    line("cppworker_uptime_seconds " + std::to_string(uptime.count()));
    for (const auto& metric : snapshot.models) {
        const std::string model = label(metric.name);
        line("cppworker_requests_total{model=\"" + model + "\"} " +
             std::to_string(metric.requests));
        line("cppworker_errors_total{model=\"" + model + "\"} " +
             std::to_string(metric.errors));
        line("cppworker_tokens_total{model=\"" + model + "\"} " +
             std::to_string(metric.tokens));
        line("cppworker_prompt_tokens_reused_total{model=\"" + model +
             "\"} " + std::to_string(metric.prompt_tokens_reused));
        line("cppworker_cancelled_total{model=\"" + model + "\"} " +
             std::to_string(metric.cancelled));
        line("cppworker_request_duration_ms{model=\"" + model +
             "\",quantile=\"0.5\"} " +
             std::to_string(percentile(metric.duration_samples_ms, 0.5)));
        line("cppworker_request_duration_ms{model=\"" + model +
             "\",quantile=\"0.95\"} " +
             std::to_string(percentile(metric.duration_samples_ms, 0.95)));
        line("cppworker_request_duration_ms{model=\"" + model +
             "\",quantile=\"0.99\"} " +
             std::to_string(percentile(metric.duration_samples_ms, 0.99)));
        line("cppworker_request_duration_ms_sum{model=\"" + model + "\"} " +
             std::to_string(metric.total_duration_ms));
        line("cppworker_request_duration_ms_count{model=\"" + model + "\"} " +
             std::to_string(metric.requests));
    }
    Response response{http::status::ok, 11};
    response.set(http::field::content_type,
                 "text/plain; version=0.0.4; charset=utf-8");
    response.body() = std::move(body);
    return response;
}

Response CppWorkerAdapter::handle_active_queries(const Request& request) const {
    if (!generation_scheduler_) {
        return error_response(http::status::service_unavailable,
                              "generation worker is unavailable");
    }
    std::string model;
    query_parameter(request, "model", model);
    const auto snapshot = generation_scheduler_->activity_snapshot();
    if (!model.empty()) {
        std::uint64_t count = 0;
        for (const auto& activity : snapshot) {
            if (activity.model == model) ++count;
        }
        return ok_json(json{{"model", model}, {"activeQueries", count}});
    }
    std::map<std::string, std::uint64_t> queries;
    for (const auto& activity : snapshot) {
        if (!activity.model.empty() && activity.model != model) {
            ++queries[activity.model];
        }
    }
    if (model.empty()) {
        // All models are included for the unfiltered snapshot.
        queries.clear();
        for (const auto& activity : snapshot) {
            if (!activity.model.empty()) ++queries[activity.model];
        }
    }
    json out_queries = json::object();
    for (const auto& [name, count] : queries) {
        if (count > 0) out_queries[name] = count;
    }
    return ok_json(json{{"queries", out_queries},
                        {"count", out_queries.size()},
                        {"total", snapshot.size()}});
}

Response CppWorkerAdapter::handle_gpu_info(const Request&) const {
    json devices = json::array();
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    for (std::size_t index = 0; index < ggml_backend_dev_count(); ++index) {
        ggml_backend_dev_t device = ggml_backend_dev_get(index);
        if (device == nullptr) continue;
        const auto dev_type = ggml_backend_dev_type(device);
        if (dev_type != GGML_BACKEND_DEVICE_TYPE_GPU &&
            dev_type != GGML_BACKEND_DEVICE_TYPE_IGPU) {
            continue;
        }
        const char* name = ggml_backend_dev_name(device);
        const char* description = ggml_backend_dev_description(device);
        std::size_t free_bytes = 0;
        std::size_t total_bytes = 0;
        ggml_backend_dev_memory(device, &free_bytes, &total_bytes);
        devices.push_back(json{
            {"index", devices.size()},
            {"name", name != nullptr ? name : ""},
            {"description", description != nullptr ? description : ""},
            {"type", dev_type == GGML_BACKEND_DEVICE_TYPE_IGPU ? "igpu" : "gpu"},
            {"vramTotalMB", total_bytes / (1024ull * 1024ull)},
            {"vramFreeMB", free_bytes / (1024ull * 1024ull)},
        });
    }
#endif
    return ok_json(json{{"gpuCount", devices.size()},
                        {"devices", std::move(devices)}});
}

Response CppWorkerAdapter::handle_info(const Request&) const {
    json out = build_identity_fields(config_.build_identity);
    out["version"] = reported_version();
    const EngineServiceHealth health = engine_service_->health();
    out["engine"] = json{
        {"available", health.available},
        {"loaded", health.loaded},
        {"state", health.state},
        {"loaded_model", health.loaded_model},
        {"version", health.version},
    };
    const EngineLoadProgress load_progress = engine_service_->load_progress();
    if (load_progress.found) {
        out["load_progress"] = json{
            {"model", load_progress.name},
            {"state", load_progress.state},
            {"progressPct", load_progress.progress_pct},
            {"error", load_progress.error},
        };
        if (load_progress.started_at_unix != 0) {
            out["load_progress"]["startedAt"] =
                utc_timestamp_value(static_cast<std::time_t>(
                    load_progress.started_at_unix));
        }
        if (load_progress.finished_at_unix != 0) {
            out["load_progress"]["finishedAt"] =
                utc_timestamp_value(static_cast<std::time_t>(
                    load_progress.finished_at_unix));
        }
        if (load_progress.state == "loading") {
            out["loading"] = true;
            const double age_sec =
                load_progress.started_at_unix == 0
                    ? 0.0
                    : static_cast<double>(std::max<std::time_t>(
                          0, std::time(nullptr) -
                                 static_cast<std::time_t>(
                                     load_progress.started_at_unix)));
            out["load_claims"] = json::array(
                {json{{"model", load_progress.name},
                      {"age_sec", age_sec},
                      {"requester", "native"},
                      {"loading_instance", true},
                      {"model_loaded", health.loaded}}});
            out["reload_pending"] = json{
                {"model", load_progress.name},
                {"startedAt", load_progress.started_at_unix == 0
                                  ? "" : utc_timestamp_value(static_cast<std::time_t>(
                                      load_progress.started_at_unix))},
                {"elapsedMs", load_progress.started_at_unix == 0
                                  ? 0
                                  : static_cast<std::int64_t>(std::max<std::time_t>(
                                        0, std::time(nullptr) -
                                           static_cast<std::time_t>(
                                               load_progress.started_at_unix))) *
                                        1000},
            };
        }
    }
    out["cancel_supported"] = generation_scheduler_ != nullptr;
    const double uptime =
        std::chrono::duration_cast<std::chrono::duration<double>>(
            std::chrono::steady_clock::now() - started_at_)
            .count();
    out["uptimeSeconds"] = uptime;
    out["totalModels"] = config_.engine.models.size();

    json models = json::array();
    std::size_t loaded_count = 0;
    if (health.available) {
        const EngineModelListResult list = engine_service_->list_models();
        if (list.status == EngineServiceStatus::ok) {
            for (const auto& entry : list.models) {
                if (!entry.loaded) continue;
                ++loaded_count;
                models.push_back(json{
                    {"name", entry.name},
                    {"model", entry.name},
                    {"state", native_model_state(entry.loaded, entry.unloading)},
                });
            }
        }
    }
    out["loadedModels"] = loaded_count;
    out["models"] = models;
    out["max_n_ctx"] = native_max_n_ctx_cap();
    if (generation_scheduler_) {
        out["scheduler_slots"] = generation_scheduler_->max_active_slots();
        json in_flight = json::object();
        json in_flight_age = json::object();
        std::uint32_t queue_depth = 0;
        double oldest_age = 0.0;
        std::string oldest_model;
        for (const auto& activity : generation_scheduler_->activity_snapshot()) {
            ++queue_depth;
            const std::string& model = activity.model;
            if (!model.empty()) {
                const std::uint32_t current =
                    in_flight.value(model, std::uint32_t{0});
                in_flight[model] = current + 1;
                const double previous =
                    in_flight_age.value(model, 0.0);
                if (activity.age_sec > previous) {
                    in_flight_age[model] = activity.age_sec;
                }
                if (activity.age_sec > oldest_age) {
                    oldest_age = activity.age_sec;
                    oldest_model = model;
                }
            }
        }
        out["in_flight_requests"] = std::move(in_flight);
        out["queue_depth"] = queue_depth;
        if (!in_flight_age.empty()) {
            out["in_flight_age_sec"] = std::move(in_flight_age);
            out["in_flight_oldest_model"] = oldest_model;
            out["in_flight_oldest_sec"] = oldest_age;
        }
    }
    if (health.loaded && !health.loaded_model.empty()) {
        const EngineLoadOptions loaded = engine_service_->loaded_load_options();
        if (loaded.slot_plan) {
            const EngineSlotPlan& plan = *loaded.slot_plan;
            json classes = json::array();
            for (const auto& cls : plan.classes) {
                classes.push_back(json{{"name", cls.name},
                                       {"count", cls.count},
                                       {"ctx", cls.ctx}});
            }
            json plan_json = json{{"version", plan.version},
                                  {"total_ctx", plan.total_ctx},
                                  {"reserve", plan.reserve},
                                  {"classes", classes}};
            if (!plan.policy.empty()) plan_json["policy"] = plan.policy;
            out["slot_plans"] = json{{health.loaded_model,
                                      json{{"plan", plan_json},
                                           {"classes", classes},
                                           {"total_ctx", plan.total_ctx},
                                           {"reserve", plan.reserve},
                                           {"kv_unified", true}}}};
        }
    }
    out["rpc"] = json{
        {"enabled", config_.engine.rpc_enabled},
        {"servers", config_.engine.rpc_servers},
        {"role", "client"},
        {"rpcServer", rpc_server_status_json()},
    };
    return ok_json(out);
}

bool CppWorkerAdapter::consume_capacity_plan(const std::string& plan_id,
                                              const std::string& model,
                                              int& status_code,
                                              std::string& error) {
    if (plan_id.empty()) return true;
    std::lock_guard<std::mutex> lock(capacity_mutex_);
    const auto now = std::chrono::steady_clock::now();
    for (auto it = capacity_leases_.begin(); it != capacity_leases_.end();) {
        if (it->second.expires <= now) {
            it = capacity_leases_.erase(it);
        } else {
            ++it;
        }
    }
    auto it = capacity_leases_.find(plan_id);
    if (it == capacity_leases_.end()) {
        status_code = static_cast<int>(http::status::conflict);
        error = "capacity plan is unknown or expired: " + plan_id;
        return false;
    }
    if (!it->second.model.empty() && it->second.model != model) {
        status_code = static_cast<int>(http::status::conflict);
        error = "capacity plan was issued for model " + it->second.model;
        return false;
    }
    capacity_leases_.erase(it);
    return true;
}

void CppWorkerAdapter::ensure_profiles() {
    {
        std::lock_guard<std::mutex> lock(profiles_mutex_);
        const auto now = std::chrono::steady_clock::now();
        if (profiles_fetched_ &&
            now - profiles_fetched_at_ < std::chrono::seconds(30)) {
            return;
        }
        if (config_.registration.balancer_url.empty()) {
            profiles_fetched_ = true;
            profiles_fetched_at_ = now;
            return;
        }
    }
    std::string base = config_.registration.balancer_url;
    while (!base.empty() && base.back() == '/') base.pop_back();
    ol::worker_runtime::HttpRequest request;
    request.method = http::verb::get;
    request.url = base + "/api/v1/cppworker/model-profiles";
    request.timeout = config_.registration.timeout;
    if (!config_.registration.api_token.empty()) {
        request.headers.emplace_back("X-API-Token",
                                     config_.registration.api_token);
    }
    const ol::worker_runtime::HttpResponse response =
        ol::worker_runtime::HttpClient::send(request);
    if (!response.ok || response.status != 200) return;
    json body;
    try {
        body = json::parse(response.body);
    } catch (...) {
        return;
    }
    if (!body.is_object() || !body.contains("models") ||
        !body.at("models").is_object()) {
        return;
    }
    std::map<std::string, ModelProfile> parsed;
    for (const auto& [name, value] : body.at("models").items()) {
        if (!value.is_object()) continue;
        ModelProfile profile;
        auto read_int = [&](const char* field, int& out) {
            if (!value.contains(field) || !value.at(field).is_number_integer()) {
                return;
            }
            const auto raw = value.at(field).get<std::int64_t>();
            if (raw >= std::numeric_limits<int>::min() &&
                raw <= std::numeric_limits<int>::max()) {
                out = static_cast<int>(raw);
            }
        };
        read_int("contextLength", profile.context_length);
        read_int("batchSize", profile.batch_size);
        read_int("numGpuLayers", profile.num_gpu_layers);
        read_int("parallel", profile.parallel);
        if (value.contains("flashAttn") && value.at("flashAttn").is_boolean()) {
            profile.flash_attn = value.at("flashAttn").get<bool>();
        }
        if (value.contains("useMmap") && value.at("useMmap").is_boolean()) {
            profile.use_mmap = value.at("useMmap").get<bool>();
        }
        if (value.contains("numa") && value.at("numa").is_boolean()) {
            profile.numa = value.at("numa").get<bool>();
        }
        if (value.contains("enableReasoning") &&
            value.at("enableReasoning").is_boolean()) {
            profile.enable_reasoning = value.at("enableReasoning").get<bool>();
        }
        if (value.contains("operatorLoad") &&
            value.at("operatorLoad").is_object()) {
            json wrapped = {{"operatorLoad", value.at("operatorLoad")}};
            EngineLoadOptions parsed_profile_options;
            std::string profile_error;
            if (read_operator_load_options(wrapped, parsed_profile_options,
                                           profile_error) &&
                parsed_profile_options.operator_load) {
                profile.has_operator_load = true;
                profile.operator_n_cpu_moe =
                    parsed_profile_options.operator_load->n_cpu_moe;
                profile.operator_moe_cache_mib =
                    parsed_profile_options.operator_load->moe_cache_mib;
                profile.operator_moe_cache_cpu_share =
                    parsed_profile_options.operator_load->moe_cache_cpu_share;
                profile.operator_mtp =
                    parsed_profile_options.operator_load->mtp;
            }
        }
        if (value.contains("slotPlan") && value.at("slotPlan").is_object()) {
            EngineLoadOptions slot_plan_options;
            std::string slot_plan_error;
            const json wrapped = {{"slotPlan", value.at("slotPlan")}};
            if (read_slot_plan_options(wrapped, slot_plan_options,
                                       slot_plan_error) &&
                slot_plan_options.n_ctx) {
                profile.slot_plan_ctx = *slot_plan_options.n_ctx;
                profile.slot_plan_json = value.at("slotPlan");
            }
        }
        if (value.contains("kvCacheType") &&
            value.at("kvCacheType").is_string()) {
            profile.kv_cache_type = value.at("kvCacheType").get<std::string>();
        }
        if (value.contains("disabled") && value.at("disabled").is_boolean()) {
            profile.disabled = value.at("disabled").get<bool>();
        }
        if (value.contains("ignoreDefaults") &&
            value.at("ignoreDefaults").is_boolean()) {
            profile.ignore_defaults = value.at("ignoreDefaults").get<bool>();
        }
        parsed[name] = std::move(profile);
    }
    {
        std::lock_guard<std::mutex> lock(profiles_mutex_);
        profiles_ = std::move(parsed);
        profiles_fetched_ = true;
        profiles_fetched_at_ = std::chrono::steady_clock::now();
    }
}

std::optional<CppWorkerAdapter::ModelProfile>
CppWorkerAdapter::find_profile(const std::string& name) const {
    std::lock_guard<std::mutex> lock(profiles_mutex_);
    auto lookup = [&](const std::string& key)
        -> std::optional<ModelProfile> {
        auto it = profiles_.find(key);
        if (it != profiles_.end()) return it->second;
        return std::nullopt;
    };
    if (auto found = lookup(name)) return found;
    if (name.size() > 5 && name.compare(name.size() - 5, 5, ".gguf") == 0) {
        if (auto found = lookup(name.substr(0, name.size() - 5))) return found;
    }
    if (!engine_service_) return std::nullopt;
    const EngineModelListResult list = engine_service_->list_models();
    if (list.status == EngineServiceStatus::ok) {
        for (const auto& entry : list.models) {
            if (entry.name != name) continue;
            const std::string stem =
                std::filesystem::path(entry.path).stem().string();
            if (auto found = lookup(stem)) return found;
        }
    }
    for (const auto& alias : engine_service_->aliases()) {
        if (alias.name != name) continue;
        const std::string stem =
            std::filesystem::path(alias.source_path).stem().string();
        if (auto found = lookup(stem)) return found;
        if (alias.source.size() > 5 &&
            alias.source.compare(alias.source.size() - 5, 5, ".gguf") == 0) {
            if (auto found =
                    lookup(alias.source.substr(0, alias.source.size() - 5))) {
                return found;
            }
        }
    }
    return std::nullopt;
}

bool CppWorkerAdapter::apply_profile_defaults(const std::string& name,
                                               EngineLoadOptions& options,
                                               int& status_code,
                                               std::string& error) {
    ensure_profiles();
    const std::optional<ModelProfile> found = find_profile(name);
    if (!found) return true;
    const ModelProfile& profile = *found;
    if (profile.disabled) {
        status_code = static_cast<int>(http::status::forbidden);
        error = "model " + name + " is disabled by profile";
        return false;
    }
    if (!options.slot_plan && !profile.slot_plan_json.is_null()) {
        EngineLoadOptions slot_plan_options;
        std::string slot_plan_error;
        const json wrapped = {{"slotPlan", profile.slot_plan_json}};
        if (read_slot_plan_options(wrapped, slot_plan_options,
                                   slot_plan_error) &&
            slot_plan_options.slot_plan) {
            options.slot_plan = slot_plan_options.slot_plan;
            if (!options.n_ctx && slot_plan_options.n_ctx) {
                options.n_ctx = slot_plan_options.n_ctx;
            }
            if (!options.n_seq_max && slot_plan_options.n_seq_max) {
                options.n_seq_max = slot_plan_options.n_seq_max;
            }
        }
    }
    if (profile.ignore_defaults) return true;
    if (profile.slot_plan_ctx && !options.n_ctx && !options.n_seq_max) {
        options.n_ctx = *profile.slot_plan_ctx;
        options.n_seq_max = 1;
    }
    if (!options.n_ctx && profile.context_length > 0) {
        options.n_ctx = static_cast<std::uint32_t>(profile.context_length);
    }
    if (!options.n_batch && profile.batch_size > 0) {
        options.n_batch = static_cast<std::uint32_t>(profile.batch_size);
    }
    if (!options.n_gpu_layers && profile.num_gpu_layers != 0) {
        options.n_gpu_layers = profile.num_gpu_layers;
    }
    if (!options.n_seq_max && profile.parallel > 0) {
        options.n_seq_max = static_cast<std::uint32_t>(profile.parallel);
    }
    if (profile.flash_attn && !options.flash_attn_type) {
        options.flash_attn_type = *profile.flash_attn ? 1 : 0;
    }
    if (profile.use_mmap && !options.use_mmap) {
        options.use_mmap = *profile.use_mmap;
    }
    if (profile.numa && !options.numa) {
        options.numa = *profile.numa;
    }
    if (profile.enable_reasoning && !options.enable_reasoning) {
        options.enable_reasoning = *profile.enable_reasoning;
    }
    if (!options.operator_load && profile.has_operator_load) {
        EngineOperatorLoadOptions operator_options;
        operator_options.n_cpu_moe = profile.operator_n_cpu_moe;
        operator_options.moe_cache_mib = profile.operator_moe_cache_mib;
        operator_options.moe_cache_cpu_share =
            profile.operator_moe_cache_cpu_share;
        operator_options.mtp = profile.operator_mtp;
        options.operator_load = std::move(operator_options);
    }
    if (!options.kv_cache_type && !profile.kv_cache_type.empty()) {
        options.kv_cache_type = profile.kv_cache_type;
    }
    (void)status_code;
    (void)error;
    return true;
}

bool CppWorkerAdapter::check_mtp_draft_reserve(
    const std::string& name, const std::string& path,
    const EngineLoadOptions& options, std::string& error) const {
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    if (!native_mtp_feature_enabled()) return true;
    GgufCapabilities caps;
    if (!find_model_capabilities(*engine_service_, name, path, caps)) {
        return true;
    }
    if (caps.nextn_predict_layers <= 0) return true;
    if (options.n_seq_max.value_or(config_.engine.n_seq_max) != 1) return true;
    bool mtp = true;
    if (options.operator_load && options.operator_load->mtp.has_value()) {
        mtp = *options.operator_load->mtp;
    }
    if (!mtp) return true;
    std::uint64_t slots = 1;
    if (options.slot_plan) {
        slots = 0;
        for (const auto& cls : options.slot_plan->classes) {
            slots += cls.count;
        }
        if (slots == 0) slots = 1;
    }
    constexpr std::uint64_t kReservePerSlot = 256ull * 1024ull * 1024ull;
    if (slots > std::numeric_limits<std::uint64_t>::max() /
                    kReservePerSlot) {
        error = "MTP draft reserve overflow";
        return false;
    }
    const std::uint64_t reserve = kReservePerSlot * slots;
    const std::uint64_t ram = detect_free_ram_bytes();
    const std::uint64_t vram = detect_free_vram_bytes();
    if ((ram != 0 && ram < reserve) ||
        (vram != 0 && vram < reserve)) {
        error = "MTP draft reserve requires at least " +
                std::to_string(slots) +
                " x 256 MiB free RAM and VRAM";
        return false;
    }
#endif
    (void)name;
    (void)path;
    (void)options;
    (void)error;
    return true;
}

AsyncResponse CppWorkerAdapter::make_async_model_operation(
    Request request,
    std::function<Response(const Request&)> operation) {
    bool wait = true;
    {
        std::string wait_text;
        if (query_parameter(request, "wait", wait_text) &&
            !wait_text.empty()) {
            const std::string value = lower_trim(wait_text);
            wait = !(value == "0" || value == "false");
        }
    }
    std::string progress_name;
    if (!request.body().empty()) {
        json body;
        std::string error;
        if (parse_json_object(request.body(), body, error)) {
            std::string value;
            bool present = false;
            if (read_json_alias(body, value, present, error) && present) {
                progress_name = value;
            }
        }
    }
    if (progress_name.empty()) {
        progress_name = config_.engine.default_model;
    }
    const std::string progress_url =
        "/api/models/load/progress?model=" + progress_name;
    std::uint64_t estimated_ms = 0;
    if (engine_service_ && !progress_name.empty()) {
        const EngineModelListResult list = engine_service_->list_models();
        if (list.status == EngineServiceStatus::ok) {
            for (const auto& entry : list.models) {
                if (entry.name != progress_name || !entry.has_size) continue;
                const std::uint64_t size = entry.size_bytes;
                estimated_ms = 1000;
                estimated_ms = std::max<std::uint64_t>(
                    estimated_ms, size / (100ull * 1024ull * 1024ull) * 1000ull);
                estimated_ms +=
                    (static_cast<std::uint64_t>(config_.engine.n_ctx) /
                     4096ull) *
                    500ull;
                estimated_ms += 2000;
                break;
            }
        }
    }
    return AsyncResponse{
        [this, request = std::move(request),
         operation = std::move(operation), wait, progress_name, progress_url,
         estimated_ms](ResponseCompletion done) mutable {
            std::thread thread(
                [this, request = std::move(request),
                 operation = std::move(operation), wait, progress_name,
                 progress_url, estimated_ms,
                 done = std::move(done)]() mutable {
                    if (!wait) {
                        Response accepted{http::status::accepted, 11};
                        accepted.set(http::field::content_type,
                                     "application/json");
                        accepted.set(http::field::location, progress_url);
                        accepted.body() = json{
                            {"status", "loading"},
                            {"name", progress_name},
                            {"model", progress_name},
                            {"progressUrl", progress_url},
                            {"location", progress_url},
                            {"estimatedLoadTimeMs", estimated_ms},
                        }.dump();
                        accepted.prepare_payload();
                        done(std::move(accepted));
                    }
                    try {
                        Response response = operation(request);
                        if (wait) {
                            done(std::move(response));
                        } else if (response.result() >=
                                       http::status::bad_request &&
                                   engine_service_ && !progress_name.empty()) {
                            std::string message = "model load failed";
                            try {
                                const json body = json::parse(response.body());
                                if (body.contains("error") &&
                                    body.at("error").is_string()) {
                                    message = body.at("error").get<std::string>();
                                }
                            } catch (...) {
                            }
                            engine_service_->record_load_failure(progress_name,
                                                                 message);
                        }
                    } catch (const std::exception& error) {
                        if (wait) {
                            done(error_response(http::status::internal_server_error,
                                                std::string("model operation failed: ") +
                                                    error.what()));
                        }
                    } catch (...) {
                        if (wait) {
                            done(error_response(http::status::internal_server_error,
                                                "model operation failed"));
                        }
                    }
                });
            std::lock_guard<std::mutex> lock(load_threads_mutex_);
            load_threads_.push_back(std::move(thread));
        },
        {}};
}

Response CppWorkerAdapter::handle_load_model(const Request& request) {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }

    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }

    std::string name;
    bool has_name = false;
    if (!read_json_alias(body, name, has_name, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string path;
    bool has_path = false;
    if (!read_string_field(body, "path", has_path, path, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (has_path && path.empty()) {
        return error_response(http::status::bad_request,
                              "'path' must not be empty");
    }

    EngineLoadOptions options;
    if (!read_load_options_body(body, options, error)) {
        if (error.find("operatorLoad") != std::string::npos) {
            return operator_load_error_response(error);
        }
        return error_response(http::status::bad_request, error);
    }
    {
        int profile_status = 200;
        if (!apply_profile_defaults(name, options, profile_status, error)) {
            return error_response(static_cast<http::status>(profile_status),
                                  error);
        }
    }
    apply_max_n_ctx_cap(options, config_.engine);
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    if (options.n_gpu_layers && *options.n_gpu_layers == -2) {
        const std::int32_t n_cpu_moe =
            options.operator_load && options.operator_load->n_cpu_moe
                ? *options.operator_load->n_cpu_moe
                : 0;
        options.n_gpu_layers = native_auto_gpu_layers(
            *engine_service_, config_.engine, name, path,
            options.n_ctx.value_or(config_.engine.n_ctx),
            options.kv_cache_type.value_or(std::string("f16")), n_cpu_moe);
    }
#endif
    if (!check_mtp_draft_reserve(name, path, options, error)) {
        return error_response(http::status::service_unavailable, error);
    }
    if (!check_native_ram_fit(config_.engine, *engine_service_, name, path,
                              options, error)) {
        return error_response(http::status::service_unavailable, error);
    }
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    if (options.operator_load) {
        GgufCapabilities caps;
        if (find_model_capabilities(*engine_service_, name, path, caps)) {
            std::string validation_error;
            if (!validate_operator_load_caps(*options.operator_load, caps,
                                             validation_error)) {
                return operator_load_error_response(validation_error);
            }
        }
    }
#endif
    if (native_operator_load_shadow_enabled()) options.operator_load.reset();

    if (!generation_scheduler_) {
        return error_response(http::status::service_unavailable,
                              "generation worker is unavailable");
    }
    if (engine_service_->is_unloading()) {
        return model_unloading_conflict_response(name);
    }
    switch (generation_scheduler_->try_begin_admin()) {
        case GenerationAdminStatus::acquired:
            break;
        case GenerationAdminStatus::busy:
            return error_response(
                http::status::conflict,
                "engine is busy with a queued or running generation or another model operation; retry later");
        case GenerationAdminStatus::stopping:
            return error_response(http::status::service_unavailable,
                                  "worker is stopping");
    }
    AdminOperationGuard admin_guard(*generation_scheduler_);
    {
        std::string plan_id;
        bool has_plan_id = false;
        if (!read_string_field(body, "plan_id", has_plan_id, plan_id, error)) {
            return error_response(http::status::bad_request, error);
        }
        int plan_status = 200;
        if (!consume_capacity_plan(has_plan_id ? plan_id : std::string{},
                                   name, plan_status, error)) {
            return error_response(static_cast<http::status>(plan_status),
                                  error);
        }
    }

    const EngineOperationResult result =
        engine_service_->load(name, path, options);
    if (result.status != EngineServiceStatus::ok) {
        return engine_error_response(result.status, result.error,
                                     "failed to load model");
    }
    sync_generation_slots();
    json applied = json::object();
    if (options.n_ctx) applied["contextSize"] = *options.n_ctx;
    if (options.n_batch) applied["batchSize"] = *options.n_batch;
    if (options.n_seq_max) applied["parallel"] = *options.n_seq_max;
    if (options.n_gpu_layers) applied["gpuLayers"] = *options.n_gpu_layers;
    if (options.n_threads) applied["nThreads"] = *options.n_threads;
    if (options.use_mmap) applied["useMmap"] = *options.use_mmap;
    if (options.numa) applied["numa"] = *options.numa;
    if (options.enable_reasoning) {
        applied["enableReasoning"] = *options.enable_reasoning;
    }
    if (options.flash_attn_type) {
        applied["flashAttn"] = *options.flash_attn_type;
    }
    if (options.kv_cache_type) {
        applied["kvCacheType"] = *options.kv_cache_type;
    }
    if (options.tensor_split) {
        applied["tensorSplit"] = *options.tensor_split;
    }
    if (options.split_mode) {
        applied["splitMode"] = *options.split_mode;
    }
    if (options.operator_load) {
        const json operator_json = operator_load_json(*options.operator_load);
        if (!operator_json.empty()) applied["operatorLoad"] = operator_json;
    }
    return ok_json(json{
        {"status", result.already_loaded ? "already_loaded" : "loaded"},
        {"name", result.name},
        {"model", result.name},
        {"applied", applied},
    });
}

Response CppWorkerAdapter::handle_cancel(const Request& request) {
    if (!generation_scheduler_) {
        return error_response(http::status::service_unavailable,
                              "generation worker is unavailable");
    }
    json body = json::object();
    std::string error;
    if (!request.body().empty()) {
        if (!parse_json_object(request.body(), body, error)) {
            return error_response(http::status::bad_request, error);
        }
    }
    std::string request_id;
    bool request_id_present = false;
    if (!read_string_field(body, "request_id", request_id_present,
                           request_id, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string user_id;
    bool user_id_present = false;
    if (!read_string_field(body, "user_id", user_id_present, user_id, error)) {
        return error_response(http::status::bad_request, error);
    }
    bool cancel_load = false;
    if (body.contains("cancel_load") && !body.at("cancel_load").is_null()) {
        if (!body.at("cancel_load").is_boolean()) {
            return error_response(http::status::bad_request,
                                  "'cancel_load' must be a boolean");
        }
        cancel_load = body.at("cancel_load").get<bool>();
    }
    std::string model;
    bool has_model = false;
    if (!read_string_field(body, "model", has_model, model, error)) {
        return error_response(http::status::bad_request, error);
    }
    const std::size_t cancelled =
        [&]() {
            if (request_id_present && !request_id.empty()) {
                return generation_scheduler_->cancel_by_id(request_id);
            }
            if (!model.empty()) {
                return generation_scheduler_->cancel_scope(user_id, model);
            }
            if (!user_id.empty()) {
                return generation_scheduler_->cancel_scope(user_id, "");
            }
            return generation_scheduler_->cancel_scope("", "");
        }();
    if (request_id_present && !request_id.empty() && cancelled == 0) {
        return error_response(http::status::not_found,
                              "request_id not found: " + request_id);
    }
    if (cancel_load && cancelled == 0 && !model.empty() && engine_service_) {
        const bool requested = engine_service_->cancel_load();
        return ok_json(json{
            {"cancelled", 0},
            {"by", "load"},
            {"status", requested ? "cancel_requested" : "no_active_load"},
            {"model", model},
            {"cancel_load", true},
            {"supported", true},
        });
    }
    const char* by = "all";
    if (request_id_present && !request_id.empty()) {
        by = "id";
    } else if (!model.empty()) {
        by = "model";
    } else if (!user_id.empty()) {
        by = "user";
    }
    return ok_json(json{{"cancelled", cancelled}, {"by", by}});
}

Response CppWorkerAdapter::handle_tokenize(const Request& request) {
    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string model;
    bool has_model = false;
    if (!read_string_field(body, "model", has_model, model, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!has_model || model.empty()) {
        return error_response(http::status::bad_request,
                              "'model' is required and must not be empty");
    }
    std::string text;
    bool has_text = false;
    if (!read_string_field(body, "text", has_text, text, error)) {
        return error_response(http::status::bad_request, error);
    }

    struct InputMessage {
        std::string role;
        std::string content;
    };
    std::vector<InputMessage> messages;
    if (body.contains("messages")) {
        if (!body.at("messages").is_array()) {
            return error_response(http::status::bad_request,
                                  "'messages' must be an array");
        }
        for (std::size_t i = 0; i < body.at("messages").size(); ++i) {
            const auto& item = body.at("messages").at(i);
            if (!item.is_object()) {
                return error_response(http::status::bad_request,
                                      "messages[" + std::to_string(i) +
                                          "] must be an object");
            }
            std::string role;
            std::string content;
            if (item.contains("role")) {
                if (!item.at("role").is_string()) {
                    return error_response(http::status::bad_request,
                                          "messages[" + std::to_string(i) +
                                              "].role must be a string");
                }
                role = item.at("role").get<std::string>();
            }
            if (item.contains("content")) {
                if (!item.at("content").is_string()) {
                    return error_response(http::status::bad_request,
                                          "messages[" + std::to_string(i) +
                                              "].content must be a string");
                }
                content = item.at("content").get<std::string>();
            }
            messages.push_back(InputMessage{std::move(role), std::move(content)});
        }
    }
    if ((!has_text || text.empty()) && messages.empty()) {
        return error_response(
            http::status::bad_request,
            "nothing to tokenize: pass \"text\" or \"messages\"");
    }

    const EngineServiceHealth health = engine_service_->health();
    const bool model_loaded =
        health.available && health.loaded && health.loaded_model == model;
    bool exact_all = true;
    const auto count_one = [&](const std::string& value) -> TextStats {
        if (value.empty()) return TextStats{};
        TextStats stats = estimate_text_stats(value);
        if (model_loaded) {
            const EngineTokenizeResult tokenized =
                engine_service_->tokenize(model, value);
            if (tokenized.status == EngineServiceStatus::ok &&
                tokenized.token_count > 0) {
                stats.tokens = tokenized.token_count;
                return stats;
            }
            exact_all = false;
            return stats;
        }
        exact_all = false;
        return stats;
    };

    TextStats total;
    if (has_text && !text.empty()) {
        total = count_one(text);
    }
    json message_results = json::array();
    if (!messages.empty()) {
        TextStats aggregate;
        for (const auto& message : messages) {
            const TextStats stats = count_one(message.content);
            aggregate.chars += stats.chars;
            aggregate.tokens += stats.tokens;
            message_results.push_back(json{{"role", message.role},
                                            {"tokens", stats.tokens},
                                            {"chars", stats.chars}});
        }
        total = aggregate;
    }

    std::string notice =
        "chat template, tools[] and the system preamble are NOT applied — "
        "these are the tokens of the given strings only";
    if (!exact_all) {
        const char* why =
            model_loaded
                ? "tokenizer returned no usable count (multilingual or broken vocab): "
                  "this is a conservative heuristic, not the model tokenizer"
                : "model is not loaded: the real tokenizer is unavailable, this is "
                  "a conservative heuristic (load the model first via POST /api/models/load)";
        notice += "; ";
        notice += why;
    }
    json out = {
        {"model", model},
        {"tokens", total.tokens},
        {"chars", total.chars},
        {"model_loaded", model_loaded},
        {"source", exact_all ? "tokenizer" : "estimate"},
        {"notice", notice},
    };
    if (!messages.empty()) out["messages"] = message_results;
    return ok_json(out);
}

Response CppWorkerAdapter::handle_reload_model(const Request& request) {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }

    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string name;
    bool has_name = false;
    if (!read_json_alias(body, name, has_name, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!has_name || name.empty()) {
        return error_response(http::status::bad_request,
                              "'name' is required and must not be empty");
    }
    bool force = false;
    {
        std::string force_text;
        if (query_parameter(request, "force", force_text) &&
            !force_text.empty()) {
            const std::string value = lower_trim(force_text);
            if (value == "1" || value == "true") {
                force = true;
            } else if (value != "0" && value != "false") {
                return error_response(http::status::bad_request,
                                      "force must be 0/1 or true/false");
            }
        }
        if (body.contains("force") && !body.at("force").is_null()) {
            if (!body.at("force").is_boolean()) {
                return error_response(http::status::bad_request,
                                      "'force' must be a boolean");
            }
            force = force || body.at("force").get<bool>();
        }
    }

    const std::vector<std::string> unsupported_fields = {
        "path", "plan_id",
        "placementPolicy", "overrideTensor",
        "overrideTensors", "overrideTensorBufts", "enableBatchedParallel",
        "mmprojPath", "advanced"};
    for (const auto& field : unsupported_fields) {
        if (body.contains(field) && !body.at(field).is_null()) {
            return error_response(
                http::status::not_implemented,
                "reload field '" + field +
                    "' is not implemented by the native worker yet");
        }
    }

    EngineLoadOptions requested;
    if (body.contains("gpuLayers")) {
        const auto& value = body.at("gpuLayers");
        if (!value.is_number_integer()) {
            return error_response(http::status::bad_request,
                                  "'gpuLayers' must be an integer");
        }
        const std::int64_t value64 = value.get<std::int64_t>();
        if (value64 < std::numeric_limits<std::int32_t>::min() ||
            value64 > std::numeric_limits<std::int32_t>::max()) {
            return error_response(http::status::bad_request,
                                  "'gpuLayers' is out of range");
        }
        requested.n_gpu_layers = static_cast<std::int32_t>(value64);
    }
    const auto read_positive_option = [&](const char* field,
                                          std::optional<std::uint32_t>& out) {
        if (!body.contains(field)) return true;
        std::uint32_t value = 0;
        if (!parse_positive_u32(body.at(field), field, value, error)) {
            return false;
        }
        out = value;
        return true;
    };
    if (!read_positive_option("contextSize", requested.n_ctx) ||
        !read_positive_option("contextPerSeq", requested.n_ctx) ||
        !read_positive_option("batchSize", requested.n_batch) ||
        !read_positive_option("parallel", requested.n_seq_max)) {
        return error_response(http::status::bad_request, error);
    }
    if (body.contains("contextSize") && body.contains("contextPerSeq")) {
        return error_response(http::status::bad_request,
                              "'contextSize' and 'contextPerSeq' are mutually exclusive");
    }
    if (body.contains("contextPerSeq")) {
        const std::uint64_t parallel =
            body.contains("parallel") ? requested.n_seq_max.value_or(1) : 1;
        const std::uint64_t product =
            static_cast<std::uint64_t>(*requested.n_ctx) * parallel;
        const std::uint64_t padded = ((product + 255) / 256) * 256;
        if (padded > std::numeric_limits<std::uint32_t>::max()) {
            return error_response(http::status::bad_request,
                                  "contextPerSeq * parallel is out of range");
        }
        requested.n_ctx = static_cast<std::uint32_t>(padded);
    }
    if (body.contains("nThreads")) {
        const auto& value = body.at("nThreads");
        if (!value.is_number_integer()) {
            return error_response(http::status::bad_request,
                                  "'nThreads' must be an integer");
        }
        const std::int64_t value64 = value.get<std::int64_t>();
        if (value64 < 0 ||
            value64 > std::numeric_limits<std::int32_t>::max()) {
            return error_response(http::status::bad_request,
                                  "'nThreads' must be a non-negative 32-bit integer");
        }
        requested.n_threads = static_cast<std::int32_t>(value64);
    }
    if (!read_engine_runtime_options(body, requested, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!read_operator_load_options(body, requested, error)) {
        return operator_load_error_response(error);
    }
    if (!read_slot_plan_options(body, requested, error)) {
        return error_response(http::status::bad_request, error);
    }
    {
        int profile_status = 200;
        if (!apply_profile_defaults(name, requested, profile_status, error)) {
            return error_response(static_cast<http::status>(profile_status),
                                  error);
        }
    }
    apply_max_n_ctx_cap(requested, config_.engine);
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    if (requested.n_gpu_layers && *requested.n_gpu_layers == -2) {
        const std::int32_t n_cpu_moe =
            requested.operator_load && requested.operator_load->n_cpu_moe
                ? *requested.operator_load->n_cpu_moe
                : 0;
        requested.n_gpu_layers = native_auto_gpu_layers(
            *engine_service_, config_.engine, name, std::string(),
            requested.n_ctx.value_or(config_.engine.n_ctx),
            requested.kv_cache_type.value_or(std::string("f16")), n_cpu_moe);
    }
#endif
    if (!check_mtp_draft_reserve(name, "", requested, error)) {
        return error_response(http::status::service_unavailable, error);
    }
    if (!check_native_ram_fit(config_.engine, *engine_service_, name, "",
                              requested, error)) {
        return error_response(http::status::service_unavailable, error);
    }

    if (!generation_scheduler_) {
        return error_response(http::status::service_unavailable,
                              "generation worker is unavailable");
    }
    if (engine_service_->is_unloading()) {
        return model_unloading_conflict_response(name);
    }
    std::size_t force_cancelled = 0;
    if (force) {
        force_cancelled = generation_scheduler_->cancel_scope("", name);
        if (engine_service_) engine_service_->cancel_load();
    }
    const GenerationAdminStatus admin_status =
        force ? generation_scheduler_->begin_admin_wait(
                    std::chrono::milliseconds(5000))
              : generation_scheduler_->try_begin_admin();
    switch (admin_status) {
        case GenerationAdminStatus::acquired:
            break;
        case GenerationAdminStatus::busy:
            return error_response(
                http::status::conflict,
                force
                    ? "engine is still busy after force-cancelling the model's generations; retry later"
                    : "engine is busy with a queued or running generation or another model operation; retry later");
        case GenerationAdminStatus::stopping:
            return error_response(http::status::service_unavailable,
                                  "worker is stopping");
    }
    AdminOperationGuard admin_guard(*generation_scheduler_);
    {
        std::string plan_id;
        bool has_plan_id = false;
        if (!read_string_field(body, "plan_id", has_plan_id, plan_id, error)) {
            return error_response(http::status::bad_request, error);
        }
        int plan_status = 200;
        if (!consume_capacity_plan(has_plan_id ? plan_id : std::string{},
                                   name, plan_status, error)) {
            return error_response(static_cast<http::status>(plan_status),
                                  error);
        }
    }

    const EngineServiceHealth health = engine_service_->health();
    if (!health.loaded || health.loaded_model != name) {
        return error_response(
            http::status::not_found,
            "model is not currently loaded: " +
                (name.empty() ? std::string("(none)") : name) +
                "; use /api/models/load to load it first");
    }
    EngineLoadOptions effective = engine_service_->loaded_load_options();
    if (requested.n_gpu_layers) effective.n_gpu_layers = *requested.n_gpu_layers;
    if (requested.n_ctx) effective.n_ctx = *requested.n_ctx;
    if (requested.n_batch) effective.n_batch = *requested.n_batch;
    if (requested.n_seq_max) effective.n_seq_max = *requested.n_seq_max;
    if (requested.n_threads) effective.n_threads = *requested.n_threads;
    if (requested.use_mmap) effective.use_mmap = *requested.use_mmap;
    if (requested.flash_attn_type) {
        effective.flash_attn_type = *requested.flash_attn_type;
    }
    if (requested.kv_cache_type) {
        effective.kv_cache_type = *requested.kv_cache_type;
    }
    if (requested.tensor_split) {
        effective.tensor_split = *requested.tensor_split;
    }
    if (requested.split_mode) {
        effective.split_mode = *requested.split_mode;
    }
    if (requested.operator_load) {
        if (!effective.operator_load) {
            effective.operator_load = EngineOperatorLoadOptions{};
        }
        merge_operator_load_options(*effective.operator_load,
                                    *requested.operator_load);
    }
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    if (effective.operator_load) {
        GgufCapabilities caps;
        if (find_model_capabilities(*engine_service_, name, "", caps)) {
            std::string validation_error;
            if (!validate_operator_load_caps(*effective.operator_load, caps,
                                             validation_error)) {
                return operator_load_error_response(validation_error);
            }
        }
    }
#endif
    if (native_operator_load_shadow_enabled()) effective.operator_load.reset();

    const EngineOperationResult unloaded = engine_service_->unload(name);
    if (unloaded.status != EngineServiceStatus::ok) {
        return engine_error_response(unloaded.status, unloaded.error,
                                     "failed to reload model");
    }
    sync_generation_slots();
    const EngineOperationResult loaded = engine_service_->load(name, "", effective);
    if (loaded.status != EngineServiceStatus::ok) {
        return engine_error_response(loaded.status, loaded.error,
                                     "failed to reload model");
    }
    sync_generation_slots();
    json applied = json::object();
    if (effective.n_ctx) applied["contextSize"] = *effective.n_ctx;
    if (effective.n_batch) applied["batchSize"] = *effective.n_batch;
    if (effective.n_seq_max) applied["parallel"] = *effective.n_seq_max;
    if (effective.n_gpu_layers) applied["gpuLayers"] = *effective.n_gpu_layers;
    if (effective.n_threads) applied["nThreads"] = *effective.n_threads;
    if (effective.use_mmap) applied["useMmap"] = *effective.use_mmap;
    if (effective.numa) applied["numa"] = *effective.numa;
    if (effective.enable_reasoning) {
        applied["enableReasoning"] = *effective.enable_reasoning;
    }
    if (effective.flash_attn_type) {
        applied["flashAttn"] = *effective.flash_attn_type;
    }
    if (effective.kv_cache_type) {
        applied["kvCacheType"] = *effective.kv_cache_type;
    }
    if (effective.tensor_split) {
        applied["tensorSplit"] = *effective.tensor_split;
    }
    if (effective.split_mode) {
        applied["splitMode"] = *effective.split_mode;
    }
    if (effective.operator_load) {
        const json operator_json = operator_load_json(*effective.operator_load);
        if (!operator_json.empty()) applied["operatorLoad"] = operator_json;
    }
    json response = {{"status", "loaded"},
                     {"name", loaded.name},
                     {"model", loaded.name},
                     {"applied", applied}};
    if (force) {
        response["force"] = true;
        response["cancelled"] = force_cancelled;
    }
    return ok_json(response);
}

Response CppWorkerAdapter::handle_load_with_params(const Request& request) {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }

    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }

    std::string name;
    bool has_name = false;
    if (!read_json_alias(body, name, has_name, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!has_name || name.empty()) {
        return error_response(http::status::bad_request,
                              "'name' is required and must not be empty");
    }
    std::string path;
    bool has_path = false;
    if (!read_string_field(body, "path", has_path, path, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (has_path && path.empty()) {
        return error_response(http::status::bad_request,
                              "'path' must not be empty");
    }

    const std::vector<std::string> unsupported_fields = {
        "plan_id",
        "placementPolicy", "overrideTensor",
        "overrideTensors", "overrideTensorBufts", "enableBatchedParallel",
        "mmprojPath", "advanced"};
    for (const auto& field : unsupported_fields) {
        if (body.contains(field) && !body.at(field).is_null()) {
            return error_response(
                http::status::not_implemented,
                "load-with-params field '" + field +
                    "' is not implemented by the native worker yet");
        }
    }

    EngineLoadOptions options;
    if (!read_load_options_body(body, options, error)) {
        if (error.find("operatorLoad") != std::string::npos) {
            return operator_load_error_response(error);
        }
        return error_response(http::status::bad_request, error);
    }
    {
        int profile_status = 200;
        if (!apply_profile_defaults(name, options, profile_status, error)) {
            return error_response(static_cast<http::status>(profile_status),
                                  error);
        }
    }
    apply_max_n_ctx_cap(options, config_.engine);
    if (!check_mtp_draft_reserve(name, path, options, error)) {
        return error_response(http::status::service_unavailable, error);
    }
    if (!check_native_ram_fit(config_.engine, *engine_service_, name, path,
                              options, error)) {
        return error_response(http::status::service_unavailable, error);
    }
#if defined(OL_CPPWORKER_ENGINE_ENABLED)
    if (options.operator_load) {
        GgufCapabilities caps;
        if (find_model_capabilities(*engine_service_, name, path, caps)) {
            std::string validation_error;
            if (!validate_operator_load_caps(*options.operator_load, caps,
                                             validation_error)) {
                return operator_load_error_response(validation_error);
            }
        }
    }
#endif
    if (native_operator_load_shadow_enabled()) options.operator_load.reset();

    if (!generation_scheduler_) {
        return error_response(http::status::service_unavailable,
                              "generation worker is unavailable");
    }
    if (engine_service_->is_unloading()) {
        return model_unloading_conflict_response(name);
    }
    switch (generation_scheduler_->try_begin_admin()) {
        case GenerationAdminStatus::acquired:
            break;
        case GenerationAdminStatus::busy:
            return error_response(
                http::status::conflict,
                "engine is busy with a queued or running generation or another model operation; retry later");
        case GenerationAdminStatus::stopping:
            return error_response(http::status::service_unavailable,
                                  "worker is stopping");
    }
    AdminOperationGuard admin_guard(*generation_scheduler_);
    {
        std::string plan_id;
        bool has_plan_id = false;
        if (!read_string_field(body, "plan_id", has_plan_id, plan_id, error)) {
            return error_response(http::status::bad_request, error);
        }
        int plan_status = 200;
        if (!consume_capacity_plan(has_plan_id ? plan_id : std::string{},
                                   name, plan_status, error)) {
            return error_response(static_cast<http::status>(plan_status),
                                  error);
        }
    }

    const EngineOperationResult result =
        engine_service_->load(name, path, options);
    if (result.status != EngineServiceStatus::ok) {
        return engine_error_response(result.status, result.error,
                                     "failed to load model");
    }
    sync_generation_slots();
    json applied = json::object();
    if (options.n_ctx) applied["contextSize"] = *options.n_ctx;
    if (options.n_batch) applied["batchSize"] = *options.n_batch;
    if (options.n_seq_max) applied["parallel"] = *options.n_seq_max;
    if (options.n_gpu_layers) applied["gpuLayers"] = *options.n_gpu_layers;
    if (options.n_threads) applied["nThreads"] = *options.n_threads;
    if (options.use_mmap) applied["useMmap"] = *options.use_mmap;
    if (options.numa) applied["numa"] = *options.numa;
    if (options.enable_reasoning) {
        applied["enableReasoning"] = *options.enable_reasoning;
    }
    if (options.flash_attn_type) {
        applied["flashAttn"] = *options.flash_attn_type;
    }
    if (options.kv_cache_type) {
        applied["kvCacheType"] = *options.kv_cache_type;
    }
    if (options.tensor_split) {
        applied["tensorSplit"] = *options.tensor_split;
    }
    if (options.split_mode) {
        applied["splitMode"] = *options.split_mode;
    }
    if (options.operator_load) {
        const json operator_json = operator_load_json(*options.operator_load);
        if (!operator_json.empty()) applied["operatorLoad"] = operator_json;
    }
    return ok_json(json{
        {"status", result.already_loaded ? "already_loaded" : "loaded"},
        {"name", result.name},
        {"model", result.name},
        {"applied", applied},
    });
}

Response CppWorkerAdapter::handle_unload_model(const Request& request) {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }

    std::string error;
    std::string name;
    bool has_query_name = false;
    if (!read_query_alias(request, name, has_query_name, error)) {
        return error_response(http::status::bad_request, error);
    }

    bool force = false;
    {
        std::string force_text;
        if (query_parameter(request, "force", force_text) &&
            !force_text.empty()) {
            const std::string value = lower_trim(force_text);
            if (value == "1" || value == "true") {
                force = true;
            } else if (value != "0" && value != "false") {
                return error_response(http::status::bad_request,
                                      "force must be 0/1 or true/false");
            }
        }
    }
    if (!request.body().empty()) {
        json body;
        if (!parse_json_object(request.body(), body, error)) {
            return error_response(http::status::bad_request, error);
        }
        std::string body_name;
        bool has_body_name = false;
        if (!read_json_alias(body, body_name, has_body_name, error)) {
            return error_response(http::status::bad_request, error);
        }
        if (has_body_name) {
            if (has_query_name && name != body_name) {
                return error_response(http::status::bad_request,
                                      "'name' and 'model' values must match");
            }
            name = body_name;
            has_query_name = true;
        }
        if (body.contains("force") && !body.at("force").is_null()) {
            if (!body.at("force").is_boolean()) {
                return error_response(http::status::bad_request,
                                      "'force' must be a boolean");
            }
            force = force || body.at("force").get<bool>();
        }
    }

    if (!generation_scheduler_) {
        return error_response(http::status::service_unavailable,
                              "generation worker is unavailable");
    }
    if (engine_service_->is_unloading()) {
        return model_unloading_conflict_response(name);
    }
    if (force) {
        generation_scheduler_->cancel_scope("", name);
        if (engine_service_) engine_service_->cancel_load();
    }
    const GenerationAdminStatus admin_status =
        force ? generation_scheduler_->begin_admin_wait(
                    std::chrono::milliseconds(5000))
              : generation_scheduler_->try_begin_admin();
    switch (admin_status) {
        case GenerationAdminStatus::acquired:
            break;
        case GenerationAdminStatus::busy:
            return error_response(
                http::status::conflict,
                force
                    ? "engine is still busy after force-cancelling the model's generations; retry later"
                    : "engine is busy with a queued or running generation or another model operation; retry later");
        case GenerationAdminStatus::stopping:
            return error_response(http::status::service_unavailable,
                                  "worker is stopping");
    }
    AdminOperationGuard admin_guard(*generation_scheduler_);

    const EngineOperationResult result = engine_service_->unload(name);
    if (result.status != EngineServiceStatus::ok) {
        return engine_error_response(result.status, result.error,
                                     "failed to unload model");
    }
    sync_generation_slots();
    return ok_json(json{
        {"status", "unloaded"},
        {"name", result.name},
    });
}

DispatchResult CppWorkerAdapter::handle_embeddings_request(
    const Request& request, int surface) {
    const bool openai = surface == 2;
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    if (!generation_scheduler_) {
        return openai ? openai_error_response(
                            http::status::service_unavailable,
                            "generation worker is unavailable",
                            "service_unavailable")
                      : error_response(http::status::service_unavailable,
                                       "generation worker is unavailable");
    }
    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return openai ? openai_error_response(http::status::bad_request, error)
                      : error_response(http::status::bad_request, error);
    }
    std::string model;
    bool has_model = false;
    if (!read_string_field(body, "model", has_model, model, error)) {
        return openai ? openai_error_response(http::status::bad_request, error)
                      : error_response(http::status::bad_request, error);
    }
    if (!has_model || model.empty()) {
        return openai ? openai_error_response(
                            http::status::bad_request,
                            "'model' is required and must not be empty",
                            "invalid_request_error")
                      : error_response(
                            http::status::bad_request,
                            "'model' is required and must not be empty");
    }
    std::vector<std::string> inputs;
    if (!read_embedding_inputs(body, surface == 1, inputs, error)) {
        return openai ? openai_error_response(http::status::bad_request, error,
                                              "invalid_request_error")
                      : error_response(http::status::bad_request, error);
    }
    {
        int load_status = 0;
        std::string load_error;
        if (!ensure_model_loaded_for_generation(model, load_status,
                                                load_error)) {
            return openai ? openai_error_response(
                                static_cast<http::status>(load_status), load_error,
                                load_status >= 500 ? "server_error"
                                                   : "invalid_request_error")
                          : error_response(static_cast<http::status>(load_status),
                                           load_error);
        }
    }
    EngineGenerateRequest engine_request;
    engine_request.model = model;
    engine_request.embedding_inputs = std::move(inputs);
    engine_request.response_kind =
        surface == 0
            ? EngineResponseKind::embedding_ollama
            : (surface == 1 ? EngineResponseKind::embedding_legacy
                            : EngineResponseKind::embedding_openai);
    const EngineGenerateResult validation =
        engine_service_->validate_generate(engine_request);
    if (validation.status != EngineServiceStatus::ok) {
        if (openai) {
            return openai_error_response(engine_status_to_http(validation.status),
                                         validation.error, "server_error");
        }
        return engine_error_response(validation.status, validation.error,
                                     "embedding failed");
    }
    engine_request.model = validation.model;
    const auto cancel_flag = engine_request.cancelled;
    return AsyncResponse{
        [this, engine_request = std::move(engine_request)](
            ResponseCompletion done) mutable {
            if (!generation_scheduler_) {
                done(error_response(http::status::service_unavailable,
                                    "generation worker is unavailable"));
                return;
            }
            const GenerationSubmitStatus submitted =
                generation_scheduler_->submit(std::move(engine_request), done);
            if (submitted == GenerationSubmitStatus::accepted) {
                return;
            }
            done(scheduler_error_response(submitted));
        },
        std::move(cancel_flag)};
}

Response CppWorkerAdapter::make_embeddings_response(
    const EngineGenerateRequest& request) {
    const bool openai =
        request.response_kind == EngineResponseKind::embedding_openai;
    const EngineEmbeddingResult result =
        engine_service_->embed(request.model, request.embedding_inputs);
    if (result.status != EngineServiceStatus::ok) {
        if (openai) {
            return openai_error_response(engine_status_to_http(result.status),
                                         result.error.empty()
                                             ? "embedding failed"
                                             : result.error,
                                         "server_error");
        }
        return engine_error_response(result.status, result.error,
                                     "embedding failed");
    }
    const std::string model = result.model.empty() ? request.model : result.model;
    if (request.response_kind == EngineResponseKind::embedding_legacy) {
        if (result.embeddings.empty()) {
            return error_response(http::status::internal_server_error,
                                  "embedding failed");
        }
        return ok_json(json{{"embedding", result.embeddings[0]}});
    }
    if (request.response_kind == EngineResponseKind::embedding_ollama) {
        return ok_json(json{{"model", model},
                            {"embeddings", result.embeddings},
                            {"prompt_eval_count", result.prompt_token_count}});
    }
    json data = json::array();
    for (std::size_t i = 0; i < result.embeddings.size(); ++i) {
        data.push_back(json{{"object", "embedding"},
                            {"index", i},
                            {"embedding", result.embeddings[i]}});
    }
    return ok_json(json{
        {"object", "list"},
        {"data", data},
        {"model", model},
        {"usage", json{{"prompt_tokens", result.prompt_token_count},
                       {"total_tokens", result.prompt_token_count}}},
    });
}

DispatchResult CppWorkerAdapter::handle_generate_dispatch(
    const Request& request) {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    if (!generation_scheduler_) {
        return error_response(http::status::service_unavailable,
                              "generation worker is unavailable");
    }

    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }

    bool stream_requested = false;
    if (body.contains("stream")) {
        const auto& stream = body.at("stream");
        if (!stream.is_boolean()) {
            return error_response(http::status::bad_request,
                                  "'stream' must be a boolean");
        }
        stream_requested = stream.get<bool>();
    }
    std::string model;
    bool has_model = false;
    if (!read_string_field(body, "model", has_model, model, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (has_model && model.empty()) {
        return error_response(http::status::bad_request,
                              "'model' must not be empty");
    }

    std::string prompt;
    bool has_prompt = false;
    if (!read_string_field(body, "prompt", has_prompt, prompt, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string generate_system;
    bool has_generate_system = false;
    if (!read_string_field(body, "system", has_generate_system,
                           generate_system, error)) {
        return error_response(http::status::bad_request, error);
    }
    bool generate_raw = false;
    if (body.contains("raw") && !body.at("raw").is_null()) {
        if (!body.at("raw").is_boolean()) {
            return error_response(http::status::bad_request,
                                  "'raw' must be a boolean");
        }
        generate_raw = body.at("raw").get<bool>();
    }
    std::string generate_template;
    bool has_generate_template = false;
    if (!read_string_field(body, "template", has_generate_template,
                           generate_template, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string format_schema;
    if (!read_ollama_format_schema(body, format_schema, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string grammar;
    bool has_grammar = false;
    if (!read_string_field(body, "grammar", has_grammar, grammar, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::vector<std::pair<std::int32_t, double>> logit_bias;
    if (!read_logit_bias(body, logit_bias, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (!has_prompt || prompt.empty()) {
        return error_response(http::status::bad_request,
                              "'prompt' is required and must not be empty");
    }
    std::vector<std::int32_t> context_tokens;
    if (body.contains("context") && !body.at("context").is_null()) {
        if (!body.at("context").is_array()) {
            return error_response(http::status::bad_request,
                                  "'context' must be an array of token ids");
        }
        context_tokens.reserve(body.at("context").size());
        for (const auto& value : body.at("context")) {
            if (!value.is_number_integer() ||
                value.get<std::int64_t>() < 0 ||
                value.get<std::int64_t>() >
                    std::numeric_limits<std::int32_t>::max()) {
                return error_response(
                    http::status::bad_request,
                    "'context' must be an array of non-negative token ids");
            }
            context_tokens.push_back(value.get<std::int32_t>());
        }
    }

    std::optional<std::uint32_t> max_tokens;
    if (!read_generate_max_tokens(body, max_tokens, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::vector<std::string> stop_strings;
    if (!read_ollama_stop(body, stop_strings, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::optional<double> temperature;
    std::int32_t top_k = 0;
    std::optional<double> top_p;
    std::optional<std::uint32_t> seed;
    SamplingPenalties penalties;
    if (!read_ollama_sampling(body, temperature, top_k, top_p, seed, penalties,
                              error)) {
        return error_response(http::status::bad_request, error);
    }

    {
        int load_status = 0;
        std::string load_error;
        if (!ensure_model_loaded_for_generation(model, load_status,
                                                load_error)) {
            return error_response(static_cast<http::status>(load_status),
                                  load_error);
        }
    }
    EngineGenerateRequest engine_request;
    engine_request.prompt_opens_reasoning =
        std::make_shared<std::atomic<bool>>(false);
    engine_request.model = model;
    engine_request.request_id = request_id_for(request, "gen");
    engine_request.user_id = request_header_value(request, "X-User-Id");
    engine_request.session_id = request_header_value(request, "X-Session-ID");
    engine_request.prompt = prompt;
    engine_request.generate_system = generate_system;
    engine_request.generate_raw = generate_raw;
    engine_request.context_tokens = std::move(context_tokens);
    engine_request.chat_template = generate_template;
    engine_request.grammar = grammar;
    engine_request.response_schema = std::move(format_schema);
    engine_request.logit_bias = std::move(logit_bias);
    engine_request.max_tokens = max_tokens;
    engine_request.stop_strings = std::move(stop_strings);
    engine_request.temperature = temperature;
    engine_request.top_k = top_k;
    engine_request.top_p = top_p;
    engine_request.seed = seed;
    engine_request.repeat_penalty = penalties.repeat_penalty;
    engine_request.frequency_penalty = penalties.frequency_penalty;
    engine_request.presence_penalty = penalties.presence_penalty;
    engine_request.repeat_last_n = penalties.repeat_last_n;
    engine_request.min_p = penalties.min_p;
    engine_request.typical_p = penalties.typical_p;
    engine_request.mirostat = penalties.mirostat;
    engine_request.mirostat_tau = penalties.mirostat_tau;
    engine_request.mirostat_eta = penalties.mirostat_eta;
    engine_request.min_keep = penalties.min_keep;
    engine_request.top_n_sigma = penalties.top_n_sigma;
    engine_request.xtc_probability = penalties.xtc_probability;
    engine_request.xtc_threshold = penalties.xtc_threshold;
    engine_request.dry_multiplier = penalties.dry_multiplier;
    engine_request.dry_base = penalties.dry_base;
    engine_request.dry_allowed_length = penalties.dry_allowed_length;
    engine_request.dry_penalty_last_n = penalties.dry_penalty_last_n;
    engine_request.dry_sequence_breakers = penalties.dry_sequence_breakers;
    const EngineGenerateResult validation =
        engine_service_->validate_generate(engine_request);
    if (validation.status != EngineServiceStatus::ok) {
        return engine_error_response(validation.status, validation.error,
                                     "generation failed");
    }
    engine_request.model = validation.model;

    engine_request.cancelled =
        std::make_shared<std::atomic<bool>>(false);
    if (stream_requested) {
        GenerationScheduler::StreamReservationResult reserved =
            generation_scheduler_->reserve_stream();
        if (reserved.status != GenerationSubmitStatus::accepted ||
            !reserved.reservation) {
            if (reserved.status == GenerationSubmitStatus::accepted) {
                return error_response(http::status::service_unavailable,
                                      "generation worker is unavailable");
            }
            return scheduler_error_response(reserved.status);
        }

        StreamResponse stream;
        stream.status = http::status::ok;
        stream.content_type = "application/x-ndjson";
        stream.headers.emplace_back("X-Request-Id", engine_request.request_id);
        stream.start =
            [reservation = std::move(reserved.reservation),
             engine_request = std::move(engine_request)](
                StreamWriter writer) mutable {
                reservation->enqueue(std::move(engine_request),
                                     std::move(writer));
            };
        return stream;
    }

    const auto cancel_flag = engine_request.cancelled;
    return AsyncResponse{
        [this, engine_request = std::move(engine_request)](
            ResponseCompletion done) mutable {
            if (!generation_scheduler_) {
                done(error_response(http::status::service_unavailable,
                                    "generation worker is unavailable"));
                return;
            }
            const GenerationSubmitStatus submitted =
                generation_scheduler_->submit(std::move(engine_request), done);
            if (submitted == GenerationSubmitStatus::accepted) {
                return;
            }
            done(scheduler_error_response(submitted));
        },
        std::move(cancel_flag)};
}

DispatchResult CppWorkerAdapter::handle_chat_dispatch(
    const Request& request) {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    if (!generation_scheduler_) {
        return error_response(http::status::service_unavailable,
                              "generation worker is unavailable");
    }

    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return error_response(http::status::bad_request, error);
    }

    const auto unsupported = [&](const char* field) {
        if (!body.contains(field) || body.at(field).is_null()) return false;
        if (body.at(field).is_array() && body.at(field).empty()) return false;
        return true;
    };
    if (unsupported("raw")) {
        return error_response(
            http::status::not_implemented,
            "raw is not implemented by the "
            "native /api/chat surface yet");
    }

    bool stream_requested = false;
    if (body.contains("stream")) {
        const auto& stream = body.at("stream");
        if (!stream.is_boolean()) {
            return error_response(http::status::bad_request,
                                  "'stream' must be a boolean");
        }
        stream_requested = stream.get<bool>();
    }

    std::string model;
    bool has_model = false;
    if (!read_string_field(body, "model", has_model, model, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (has_model && model.empty()) {
        return error_response(http::status::bad_request,
                              "'model' must not be empty");
    }

    std::vector<EngineChatMessage> messages;
    if (!read_chat_messages(body, messages, error)) {
        return error_response(http::status::bad_request, error);
    }

    std::string system;
    bool has_system = false;
    if (!read_string_field(body, "system", has_system, system, error)) {
        return error_response(http::status::bad_request, error);
    }
    if (has_system && !system.empty()) {
        messages.insert(messages.begin(), EngineChatMessage{"system", system});
    }

    std::string chat_template;
    bool has_chat_template = false;
    if (!read_string_field(body, "template", has_chat_template, chat_template,
                           error)) {
        return error_response(http::status::bad_request, error);
    }

    std::optional<std::uint32_t> max_tokens;
    if (!read_generate_max_tokens(body, max_tokens, error)) {
        return error_response(http::status::bad_request, error);
    }
    bool include_reasoning = false;
    if (body.contains("think")) {
        think_enabled_from_value(body.at("think"), include_reasoning);
    }
    std::optional<int> reasoning_budget;
    if (!read_reasoning_budget(body, reasoning_budget, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::vector<std::string> stop_strings;
    if (!read_ollama_stop(body, stop_strings, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::optional<double> temperature;
    std::int32_t top_k = 0;
    std::optional<double> top_p;
    std::optional<std::uint32_t> seed;
    SamplingPenalties penalties;
    if (!read_ollama_sampling(body, temperature, top_k, top_p, seed, penalties,
                              error)) {
        return error_response(http::status::bad_request, error);
    }
    std::vector<EngineChatTool> tools;
    int tool_choice_mode = 0;
    std::string tool_choice_name;
    bool parallel_tool_calls = false;
    if (!read_chat_tools(body, tools, tool_choice_mode, tool_choice_name,
                         parallel_tool_calls, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string format_schema;
    if (!read_ollama_format_schema(body, format_schema, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::string grammar;
    bool has_grammar = false;
    if (!read_string_field(body, "grammar", has_grammar, grammar, error)) {
        return error_response(http::status::bad_request, error);
    }
    std::vector<std::pair<std::int32_t, double>> logit_bias;
    if (!read_logit_bias(body, logit_bias, error)) {
        return error_response(http::status::bad_request, error);
    }
    {
        int load_status = 0;
        std::string load_error;
        if (!ensure_model_loaded_for_generation(model, load_status,
                                                load_error)) {
            return error_response(static_cast<http::status>(load_status),
                                  load_error);
        }
    }
    if (!body.contains("think")) {
        const EngineLoadOptions loaded = engine_service_->loaded_load_options();
        if (loaded.enable_reasoning) {
            include_reasoning = *loaded.enable_reasoning;
        }
    }
    if (!tools.empty()) {
        include_reasoning = native_tools_thinking_echo(include_reasoning);
    }
    EngineGenerateRequest engine_request;
    engine_request.prompt_opens_reasoning =
        std::make_shared<std::atomic<bool>>(false);
    engine_request.model = model;
    engine_request.request_id = request_id_for(request, "chat");
    engine_request.user_id = request_header_value(request, "X-User-Id");
    engine_request.session_id = request_header_value(request, "X-Session-ID");
    apply_history_compaction(messages);
    engine_request.chat_messages = std::move(messages);
    engine_request.chat_template = chat_template;
    engine_request.grammar = grammar;
    engine_request.response_schema = std::move(format_schema);
    engine_request.logit_bias = std::move(logit_bias);
    engine_request.max_tokens = max_tokens;
    engine_request.include_reasoning = include_reasoning;
    engine_request.reasoning_budget = reasoning_budget;
    engine_request.stop_strings = std::move(stop_strings);
    engine_request.temperature = temperature;
    engine_request.top_k = top_k;
    engine_request.top_p = top_p;
    engine_request.seed = seed;
    engine_request.repeat_penalty = penalties.repeat_penalty;
    engine_request.frequency_penalty = penalties.frequency_penalty;
    engine_request.presence_penalty = penalties.presence_penalty;
    engine_request.repeat_last_n = penalties.repeat_last_n;
    engine_request.min_p = penalties.min_p;
    engine_request.typical_p = penalties.typical_p;
    engine_request.mirostat = penalties.mirostat;
    engine_request.mirostat_tau = penalties.mirostat_tau;
    engine_request.mirostat_eta = penalties.mirostat_eta;
    engine_request.min_keep = penalties.min_keep;
    engine_request.top_n_sigma = penalties.top_n_sigma;
    engine_request.xtc_probability = penalties.xtc_probability;
    engine_request.xtc_threshold = penalties.xtc_threshold;
    engine_request.dry_multiplier = penalties.dry_multiplier;
    engine_request.dry_base = penalties.dry_base;
    engine_request.dry_allowed_length = penalties.dry_allowed_length;
    engine_request.dry_penalty_last_n = penalties.dry_penalty_last_n;
    engine_request.dry_sequence_breakers = penalties.dry_sequence_breakers;
    engine_request.tools = std::move(tools);
    engine_request.tool_choice_mode = tool_choice_mode;
    engine_request.tool_choice_name = std::move(tool_choice_name);
    engine_request.parallel_tool_calls = parallel_tool_calls;
    engine_request.response_kind = EngineResponseKind::chat;
    const EngineGenerateResult validation =
        engine_service_->validate_generate(engine_request);
    if (validation.status != EngineServiceStatus::ok) {
        return engine_error_response(validation.status, validation.error,
                                     "chat failed");
    }
    engine_request.model = validation.model;

    engine_request.cancelled =
        std::make_shared<std::atomic<bool>>(false);
    if (stream_requested) {
        GenerationScheduler::StreamReservationResult reserved =
            generation_scheduler_->reserve_stream();
        if (reserved.status != GenerationSubmitStatus::accepted ||
            !reserved.reservation) {
            if (reserved.status == GenerationSubmitStatus::accepted) {
                return error_response(http::status::service_unavailable,
                                      "generation worker is unavailable");
            }
            return scheduler_error_response(reserved.status);
        }

        StreamResponse stream;
        stream.status = http::status::ok;
        stream.content_type = "application/x-ndjson";
        stream.headers.emplace_back("X-Request-Id", engine_request.request_id);
        stream.start =
            [reservation = std::move(reserved.reservation),
             engine_request = std::move(engine_request)](
                StreamWriter writer) mutable {
                reservation->enqueue(std::move(engine_request),
                                     std::move(writer));
            };
        return stream;
    }

    const auto cancel_flag = engine_request.cancelled;
    return AsyncResponse{
        [this, engine_request = std::move(engine_request)](
            ResponseCompletion done) mutable {
            if (!generation_scheduler_) {
                done(error_response(http::status::service_unavailable,
                                    "generation worker is unavailable"));
                return;
            }
            const GenerationSubmitStatus submitted =
                generation_scheduler_->submit(std::move(engine_request), done);
            if (submitted == GenerationSubmitStatus::accepted) {
                return;
            }
            done(scheduler_error_response(submitted));
        },
        std::move(cancel_flag)};
}

DispatchResult CppWorkerAdapter::handle_openai_chat_dispatch(
    const Request& request) {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    if (!generation_scheduler_) {
        return openai_error_response(http::status::service_unavailable,
                                     "generation worker is unavailable",
                                     "service_unavailable");
    }

    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    const auto unsupported = [&](const char* field) {
        if (!body.contains(field) || body.at(field).is_null()) return false;
        if (body.at(field).is_array() && body.at(field).empty()) return false;
        return true;
    };
    if (unsupported("functions") || unsupported("function_call")) {
        return openai_error_response(
            http::status::not_implemented,
            "structured output are not implemented by the native OpenAI chat "
            "surface yet",
            "not_implemented");
    }
    std::string response_schema;
    if (!read_openai_response_schema(body, response_schema, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    std::vector<std::pair<std::int32_t, double>> logit_bias;
    if (!read_logit_bias(body, logit_bias, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    if (body.contains("n") && !body.at("n").is_null()) {
        if (!body.at("n").is_number_integer() || body.at("n").get<int>() != 1) {
            return openai_error_response(
                http::status::not_implemented,
                "n != 1 is not implemented by the native OpenAI chat surface",
                "not_implemented");
        }
    }

    bool stream_requested = false;
    if (body.contains("stream")) {
        const auto& stream = body.at("stream");
        if (!stream.is_boolean()) {
            return openai_error_response(http::status::bad_request,
                                         "'stream' must be a boolean");
        }
        stream_requested = stream.get<bool>();
    }

    std::string model;
    bool has_model = false;
    if (!read_string_field(body, "model", has_model, model, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    if (!has_model || model.empty()) {
        return openai_error_response(http::status::bad_request,
                                     "'model' is required and must not be empty");
    }

    std::vector<EngineChatMessage> messages;
    if (!read_chat_messages(body, messages, error)) {
        return openai_error_response(http::status::bad_request, error);
    }

    std::optional<std::uint32_t> max_tokens;
    if (!read_openai_max_tokens(body, max_tokens, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    bool include_reasoning = false;
    if (!openai_include_reasoning(body, include_reasoning, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    std::optional<int> reasoning_budget;
    if (!read_reasoning_budget(body, reasoning_budget, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    bool include_usage = true;
    if (!read_openai_stream_usage(body, include_usage, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    std::vector<std::string> stop_strings;
    if (body.contains("stop") &&
        !read_stop_sequences(body.at("stop"), stop_strings, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    std::optional<double> temperature;
    std::int32_t top_k = 0;
    std::optional<double> top_p;
    std::optional<std::uint32_t> seed;
    SamplingPenalties penalties;
    if (!read_openai_sampling(body, temperature, top_k, top_p, seed, penalties,
                              error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    std::vector<EngineChatTool> tools;
    int tool_choice_mode = 0;
    std::string tool_choice_name;
    bool parallel_tool_calls = false;
    if (!read_chat_tools(body, tools, tool_choice_mode, tool_choice_name,
                         parallel_tool_calls, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    if (!response_schema.empty() && !tools.empty()) {
        return openai_error_response(
            http::status::not_implemented,
            "response_format with tools is not implemented by the native "
            "worker yet",
            "not_implemented");
    }
    {
        int load_status = 0;
        std::string load_error;
        if (!ensure_model_loaded_for_generation(model, load_status,
                                                load_error)) {
            return openai_error_response(
                static_cast<http::status>(load_status), load_error,
                load_status >= 500 ? "server_error" : "invalid_request_error");
        }
    }
    {
        bool reasoning_explicit = body.contains("think") ||
                                  body.contains("reasoning_effort");
        if (body.contains("chat_template_kwargs") &&
            body.at("chat_template_kwargs").is_object() &&
            body.at("chat_template_kwargs").contains("enable_thinking")) {
            reasoning_explicit = true;
        }
        if (!reasoning_explicit) {
            const EngineLoadOptions loaded =
                engine_service_->loaded_load_options();
            if (loaded.enable_reasoning) {
                include_reasoning = *loaded.enable_reasoning;
            }
        }
    }
    if (!tools.empty()) {
        include_reasoning = native_tools_thinking_echo(include_reasoning);
    }
    EngineGenerateRequest engine_request;
    engine_request.prompt_opens_reasoning =
        std::make_shared<std::atomic<bool>>(false);
    engine_request.model = model;
    engine_request.request_id = request_id_for(request, "oai");
    engine_request.user_id = request_header_value(request, "X-User-Id");
    engine_request.session_id = request_header_value(request, "X-Session-ID");
    apply_history_compaction(messages);
    engine_request.chat_messages = std::move(messages);
    engine_request.max_tokens = max_tokens;
    engine_request.include_reasoning = include_reasoning;
    engine_request.reasoning_budget = reasoning_budget;
    engine_request.include_usage = include_usage;
    engine_request.stop_strings = std::move(stop_strings);
    engine_request.response_schema = std::move(response_schema);
    engine_request.logit_bias = std::move(logit_bias);
    engine_request.temperature = temperature;
    engine_request.top_k = top_k;
    engine_request.top_p = top_p;
    engine_request.seed = seed;
    engine_request.repeat_penalty = penalties.repeat_penalty;
    engine_request.frequency_penalty = penalties.frequency_penalty;
    engine_request.presence_penalty = penalties.presence_penalty;
    engine_request.repeat_last_n = penalties.repeat_last_n;
    engine_request.min_p = penalties.min_p;
    engine_request.typical_p = penalties.typical_p;
    engine_request.mirostat = penalties.mirostat;
    engine_request.mirostat_tau = penalties.mirostat_tau;
    engine_request.mirostat_eta = penalties.mirostat_eta;
    engine_request.min_keep = penalties.min_keep;
    engine_request.top_n_sigma = penalties.top_n_sigma;
    engine_request.xtc_probability = penalties.xtc_probability;
    engine_request.xtc_threshold = penalties.xtc_threshold;
    engine_request.dry_multiplier = penalties.dry_multiplier;
    engine_request.dry_base = penalties.dry_base;
    engine_request.dry_allowed_length = penalties.dry_allowed_length;
    engine_request.dry_penalty_last_n = penalties.dry_penalty_last_n;
    engine_request.dry_sequence_breakers = penalties.dry_sequence_breakers;
    engine_request.tools = std::move(tools);
    engine_request.tool_choice_mode = tool_choice_mode;
    engine_request.tool_choice_name = std::move(tool_choice_name);
    engine_request.parallel_tool_calls = parallel_tool_calls;
    engine_request.response_kind = EngineResponseKind::openai_chat;
    const EngineGenerateResult validation =
        engine_service_->validate_generate(engine_request);
    if (validation.status != EngineServiceStatus::ok) {
        return engine_error_response(validation.status, validation.error,
                                     "chat failed");
    }
    engine_request.model = validation.model;

    engine_request.cancelled =
        std::make_shared<std::atomic<bool>>(false);
    if (stream_requested) {
        GenerationScheduler::StreamReservationResult reserved =
            generation_scheduler_->reserve_stream();
        if (reserved.status != GenerationSubmitStatus::accepted ||
            !reserved.reservation) {
            if (reserved.status == GenerationSubmitStatus::accepted) {
                return openai_error_response(http::status::service_unavailable,
                                             "generation worker is unavailable",
                                             "service_unavailable");
            }
            return openai_error_response(
                scheduler_status_to_http(reserved.status),
                "generation queue rejected the request", "server_error");
        }
        StreamResponse stream;
        stream.status = http::status::ok;
        stream.content_type = "text/event-stream";
        stream.headers.emplace_back("X-Request-Id", engine_request.request_id);
        stream.start =
            [reservation = std::move(reserved.reservation),
             engine_request = std::move(engine_request)](
                StreamWriter writer) mutable {
                reservation->enqueue(std::move(engine_request),
                                     std::move(writer));
            };
        return stream;
    }

    const auto cancel_flag = engine_request.cancelled;
    return AsyncResponse{
        [this, engine_request = std::move(engine_request)](
            ResponseCompletion done) mutable {
            if (!generation_scheduler_) {
                done(openai_error_response(
                    http::status::service_unavailable,
                    "generation worker is unavailable", "service_unavailable"));
                return;
            }
            const GenerationSubmitStatus submitted =
                generation_scheduler_->submit(std::move(engine_request), done);
            if (submitted == GenerationSubmitStatus::accepted) return;
            done(openai_error_response(
                scheduler_status_to_http(submitted),
                "generation queue rejected the request", "server_error"));
        },
        std::move(cancel_flag)};
}

DispatchResult CppWorkerAdapter::handle_openai_completions_dispatch(
    const Request& request) {
    Response unavailable;
    if (!require_engine(*engine_service_, unavailable)) {
        return unavailable;
    }
    if (!generation_scheduler_) {
        return openai_error_response(http::status::service_unavailable,
                                     "generation worker is unavailable",
                                     "service_unavailable");
    }

    json body;
    std::string error;
    if (!parse_json_object(request.body(), body, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    const auto unsupported = [&](const char* field) {
        if (!body.contains(field) || body.at(field).is_null()) return false;
        if (body.at(field).is_array() && body.at(field).empty()) return false;
        return true;
    };
    if (unsupported("best_of") || unsupported("suffix")) {
        return openai_error_response(
            http::status::not_implemented,
            "best_of/suffix are not implemented by the "
            "native OpenAI completions surface yet",
            "not_implemented");
    }
    int logprobs_top = 0;
    if (body.contains("logprobs") && !body.at("logprobs").is_null()) {
        if (!body.at("logprobs").is_number_integer()) {
            return openai_error_response(
                http::status::bad_request, "'logprobs' must be an integer");
        }
        const int value = body.at("logprobs").get<int>();
        if (value < 0 || value > 5) {
            return openai_error_response(
                http::status::bad_request, "'logprobs' must be in [0,5]");
        }
        logprobs_top = value;
    }
    bool echo = false;
    if (body.contains("echo") && !body.at("echo").is_null()) {
        if (!body.at("echo").is_boolean()) {
            return openai_error_response(
                http::status::bad_request, "'echo' must be a boolean");
        }
        echo = body.at("echo").get<bool>();
    }
    std::string response_schema;
    if (!read_openai_response_schema(body, response_schema, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    std::vector<std::pair<std::int32_t, double>> logit_bias;
    if (!read_logit_bias(body, logit_bias, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    if (body.contains("n") && !body.at("n").is_null()) {
        if (!body.at("n").is_number_integer() || body.at("n").get<int>() != 1) {
            return openai_error_response(
                http::status::not_implemented,
                "n != 1 is not implemented by the native OpenAI completions surface",
                "not_implemented");
        }
    }

    bool stream_requested = false;
    if (body.contains("stream")) {
        const auto& stream = body.at("stream");
        if (!stream.is_boolean()) {
            return openai_error_response(http::status::bad_request,
                                         "'stream' must be a boolean");
        }
        stream_requested = stream.get<bool>();
    }


    std::string model;
    bool has_model = false;
    if (!read_string_field(body, "model", has_model, model, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    if (!has_model || model.empty()) {
        return openai_error_response(http::status::bad_request,
                                     "'model' is required and must not be empty");
    }

    std::string prompt;
    bool has_prompt = false;
    if (!read_string_field(body, "prompt", has_prompt, prompt, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    if (!has_prompt || prompt.empty()) {
        return openai_error_response(
            http::status::bad_request,
            "'prompt' is required and must be a non-empty string");
    }

    std::optional<std::uint32_t> max_tokens;
    if (!read_openai_max_tokens(body, max_tokens, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    bool include_usage = true;
    if (!read_openai_stream_usage(body, include_usage, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    std::vector<std::string> stop_strings;
    if (body.contains("stop") &&
        !read_stop_sequences(body.at("stop"), stop_strings, error)) {
        return openai_error_response(http::status::bad_request, error);
    }
    std::optional<double> temperature;
    std::int32_t top_k = 0;
    std::optional<double> top_p;
    std::optional<std::uint32_t> seed;
    SamplingPenalties penalties;
    if (!read_openai_sampling(body, temperature, top_k, top_p, seed, penalties,
                              error)) {
        return openai_error_response(http::status::bad_request, error);
    }

    {
        int load_status = 0;
        std::string load_error;
        if (!ensure_model_loaded_for_generation(model, load_status,
                                                load_error)) {
            return openai_error_response(
                static_cast<http::status>(load_status), load_error,
                load_status >= 500 ? "server_error" : "invalid_request_error");
        }
    }
    EngineGenerateRequest engine_request;
    engine_request.prompt_opens_reasoning =
        std::make_shared<std::atomic<bool>>(false);
    engine_request.model = model;
    engine_request.request_id = request_id_for(request, "oai-cmpl");
    engine_request.user_id = request_header_value(request, "X-User-Id");
    engine_request.session_id = request_header_value(request, "X-Session-ID");
    engine_request.prompt = prompt;
    engine_request.max_tokens = max_tokens;
    engine_request.include_usage = include_usage;
    engine_request.stop_strings = std::move(stop_strings);
    engine_request.response_schema = std::move(response_schema);
    engine_request.logit_bias = std::move(logit_bias);
    engine_request.temperature = temperature;
    engine_request.top_k = top_k;
    engine_request.top_p = top_p;
    engine_request.seed = seed;
    engine_request.repeat_penalty = penalties.repeat_penalty;
    engine_request.frequency_penalty = penalties.frequency_penalty;
    engine_request.presence_penalty = penalties.presence_penalty;
    engine_request.repeat_last_n = penalties.repeat_last_n;
    engine_request.min_p = penalties.min_p;
    engine_request.typical_p = penalties.typical_p;
    engine_request.mirostat = penalties.mirostat;
    engine_request.mirostat_tau = penalties.mirostat_tau;
    engine_request.mirostat_eta = penalties.mirostat_eta;
    engine_request.min_keep = penalties.min_keep;
    engine_request.top_n_sigma = penalties.top_n_sigma;
    engine_request.xtc_probability = penalties.xtc_probability;
    engine_request.xtc_threshold = penalties.xtc_threshold;
    engine_request.dry_multiplier = penalties.dry_multiplier;
    engine_request.dry_base = penalties.dry_base;
    engine_request.dry_allowed_length = penalties.dry_allowed_length;
    engine_request.dry_penalty_last_n = penalties.dry_penalty_last_n;
    engine_request.dry_sequence_breakers = penalties.dry_sequence_breakers;
    engine_request.response_kind = EngineResponseKind::openai_completions;
    engine_request.echo = echo;
    engine_request.logprobs_top = logprobs_top;
    const EngineGenerateResult validation =
        engine_service_->validate_generate(engine_request);
    if (validation.status != EngineServiceStatus::ok) {
        return openai_error_response(
            engine_status_to_http(validation.status),
            validation.error.empty() ? "completion failed" : validation.error,
            "server_error");
    }
    engine_request.model = validation.model;

    engine_request.cancelled =
        std::make_shared<std::atomic<bool>>(false);
    if (stream_requested) {
        GenerationScheduler::StreamReservationResult reserved =
            generation_scheduler_->reserve_stream();
        if (reserved.status != GenerationSubmitStatus::accepted ||
            !reserved.reservation) {
            if (reserved.status == GenerationSubmitStatus::accepted) {
                return openai_error_response(http::status::service_unavailable,
                                             "generation worker is unavailable",
                                             "service_unavailable");
            }
            return openai_error_response(
                scheduler_status_to_http(reserved.status),
                "generation queue rejected the request", "server_error");
        }
        StreamResponse stream;
        stream.status = http::status::ok;
        stream.content_type = "text/event-stream";
        stream.headers.emplace_back("X-Request-Id", engine_request.request_id);
        stream.start =
            [reservation = std::move(reserved.reservation),
             engine_request = std::move(engine_request)](
                StreamWriter writer) mutable {
                reservation->enqueue(std::move(engine_request),
                                     std::move(writer));
            };
        return stream;
    }

    const auto cancel_flag = engine_request.cancelled;
    return AsyncResponse{
        [this, engine_request = std::move(engine_request)](
            ResponseCompletion done) mutable {
            if (!generation_scheduler_) {
                done(openai_error_response(
                    http::status::service_unavailable,
                    "generation worker is unavailable", "service_unavailable"));
                return;
            }
            const GenerationSubmitStatus submitted =
                generation_scheduler_->submit(std::move(engine_request), done);
            if (submitted == GenerationSubmitStatus::accepted) return;
            done(openai_error_response(
                scheduler_status_to_http(submitted),
                "generation queue rejected the request", "server_error"));
        },
        std::move(cancel_flag)};
}

Response CppWorkerAdapter::make_openai_completions_response(
    const EngineGenerateRequest& request) {
    const auto started = std::chrono::steady_clock::now();
    EngineGenerateResult result = engine_service_->generate(request);
    record_last_prompt(request, result, "/v1/completions");
    if (result.status != EngineServiceStatus::ok) {
        return openai_error_response(
            engine_status_to_http(result.status),
            result.error.empty() ? "completion failed" : result.error,
            "server_error");
    }
    const auto duration_ms =
        std::chrono::duration_cast<std::chrono::milliseconds>(
            std::chrono::steady_clock::now() - started)
            .count();
    const std::uint32_t prompt_tokens = result.prompt_token_count;
    const std::uint32_t completion_tokens = result.generated_token_count;
    const ReasoningSplit parsed =
        result.prompt_opens_reasoning
            ? split_reasoning_content_implied(result.text)
            : split_reasoning_content(result.text);
    json choice = {
        {"text", request.echo ? request.prompt + parsed.content
                               : parsed.content},
        {"index", 0},
        {"finish_reason", openai_finish_reason(result.done_reason)},
    };
    if (request.logprobs_top > 0) {
        json tokens = json::array();
        json token_logprobs = json::array();
        json top_logprobs = json::array();
        json text_offset = json::array();
        std::size_t offset = 0;
        for (const auto& entry : result.logprobs) {
            tokens.push_back(entry.text);
            token_logprobs.push_back(entry.logprob);
            json top = json::object();
            for (const auto& [text, logprob] : entry.top_logprobs) {
                top[text] = logprob;
            }
            top_logprobs.push_back(std::move(top));
            text_offset.push_back(offset);
            offset += entry.text.size();
        }
        choice["logprobs"] = json{{"tokens", std::move(tokens)},
                                  {"token_logprobs",
                                   std::move(token_logprobs)},
                                  {"top_logprobs", std::move(top_logprobs)},
                                  {"text_offset", std::move(text_offset)}};
    }
    json response = {
        {"id", openai_text_completion_id()},
        {"object", "text_completion"},
        {"created", unix_seconds_now()},
        {"model", result.model},
        {"choices", json::array({choice})},
        {"usage", json{{"prompt_tokens", prompt_tokens},
                       {"completion_tokens", completion_tokens},
                       {"total_tokens", prompt_tokens + completion_tokens}}},
        {"duration_ms", duration_ms},
    };
    if (!parsed.reasoning.empty()) {
        response["reasoning_content"] = parsed.reasoning;
    }
    return add_request_id_header(ok_json(response), request);
}

Response CppWorkerAdapter::make_openai_chat_response(
    const EngineGenerateRequest& request) {
    const auto started = std::chrono::steady_clock::now();
    EngineGenerateResult result = engine_service_->generate(request);
    record_last_prompt(request, result, "/v1/chat/completions");
    if (result.status != EngineServiceStatus::ok) {
        return openai_error_response(
            engine_status_to_http(result.status),
            result.error.empty() ? "chat failed" : result.error,
            "server_error");
    }
    const auto duration_ms =
        std::chrono::duration_cast<std::chrono::milliseconds>(
            std::chrono::steady_clock::now() - started)
            .count();
    const std::uint32_t prompt_tokens = result.prompt_token_count;
    const std::uint32_t completion_tokens = result.generated_token_count;
    if (!request.tools.empty()) apply_fallback_tool_calls(result);
    apply_nested_tool_argument_coercion(result, request.tools);
    result.text = strip_leading_chat_markers(std::move(result.text));
    result = retry_reasoning_without_thinking(*engine_service_, request,
                                               std::move(result));
    result.text = strip_leading_chat_markers(std::move(result.text));
    const ReasoningSplit parsed = parsed_chat_reasoning(result);
    std::string visible_content = parsed.content;
    if (!result.tool_calls.empty() &&
        trim_ascii(visible_content).empty()) {
        visible_content.clear();
    }
    json message = {{"role", "assistant"},
                    {"content", visible_content.empty() &&
                                        !result.tool_calls.empty()
                                    ? json(nullptr)
                                    : json(visible_content)}};
    if (!result.tool_calls.empty()) {
        message["tool_calls"] = openai_tool_calls_json(result.tool_calls);
    }
    if (request.include_reasoning && !parsed.reasoning.empty()) {
        message["reasoning_content"] = parsed.reasoning;
    }
    json response = json{
        {"id", openai_completion_id()},
        {"object", "chat.completion"},
        {"created", unix_seconds_now()},
        {"model", result.model},
        {"choices",
         json::array({json{
             {"index", 0},
             {"message", message},
             {"finish_reason", openai_finish_reason(result.done_reason)}}})},
        {"usage", json{{"prompt_tokens", prompt_tokens},
                       {"completion_tokens", completion_tokens},
                       {"total_tokens", prompt_tokens + completion_tokens}}},
        {"duration_ms", duration_ms},
    };
    return add_request_id_header(ok_json(response), request);
}

Response CppWorkerAdapter::make_chat_response(
    const EngineGenerateRequest& request) {
    const auto started = std::chrono::steady_clock::now();
    EngineGenerateResult result = engine_service_->generate(request);
    record_last_prompt(request, result, "/api/chat");
    if (result.status != EngineServiceStatus::ok) {
        return engine_error_response(result.status, result.error,
                                     "chat failed");
    }
    const auto duration =
        std::chrono::duration_cast<std::chrono::nanoseconds>(
            std::chrono::steady_clock::now() - started)
            .count();
    if (!request.tools.empty()) apply_fallback_tool_calls(result);
    apply_nested_tool_argument_coercion(result, request.tools);
    result.text = strip_leading_chat_markers(std::move(result.text));
    result = retry_reasoning_without_thinking(*engine_service_, request,
                                               std::move(result));
    result.text = strip_leading_chat_markers(std::move(result.text));
    const ReasoningSplit parsed = parsed_chat_reasoning(result);
    std::string visible_content = parsed.content;
    if (!result.tool_calls.empty() &&
        trim_ascii(visible_content).empty()) {
        visible_content.clear();
    }
    json message = {{"role", "assistant"}, {"content", visible_content}};
    if (!result.tool_calls.empty()) {
        message["tool_calls"] = ollama_tool_calls_json(result.tool_calls);
    }
    if (request.include_reasoning && !parsed.reasoning.empty()) {
        message["reasoning"] = parsed.reasoning;
        message["thinking"] = parsed.reasoning;
    }
    json response = json{
        {"model", result.model},
        {"created_at", utc_timestamp()},
        {"message", message},
        {"done", true},
        {"done_reason",
         result.done_reason.empty() ? std::string("stop") : result.done_reason},
        {"prompt_eval_count", result.prompt_token_count},
        {"eval_count", result.generated_token_count},
        {"total_duration", duration},
    };
    return add_request_id_header(ok_json(response), request);
}

Response CppWorkerAdapter::make_generate_response(
    const EngineGenerateRequest& request) {
    const auto started = std::chrono::steady_clock::now();
    const EngineGenerateResult result = engine_service_->generate(request);
    record_last_prompt(request, result, "/api/generate");
    if (result.status != EngineServiceStatus::ok) {
        return engine_error_response(result.status, result.error,
                                     "generation failed");
    }
    const auto duration_ms =
        std::chrono::duration_cast<std::chrono::milliseconds>(
            std::chrono::steady_clock::now() - started)
            .count();
    const double tokens_per_sec =
        duration_ms > 0
            ? static_cast<double>(result.generated_token_count) /
                  (static_cast<double>(duration_ms) / 1000.0)
            : 0.0;

    const ReasoningSplit parsed =
        split_reasoning_content_from_prompt(request.prompt, result.text);
    json response = {
        {"model", result.model},
        {"created_at", utc_timestamp()},
        {"response", parsed.content},
        {"done", true},
        {"done_reason",
         result.done_reason.empty() ? std::string("stop") : result.done_reason},
        {"context", generate_context_json(result)},
        {"tokens", result.generated_token_count},
        {"durationMs", duration_ms},
        {"tokensPerSec", tokens_per_sec},
        {"prompt_eval_count", result.prompt_token_count},
        {"eval_count", result.generated_token_count},
    };
    if (!parsed.reasoning.empty()) response["thinking"] = parsed.reasoning;
    return add_request_id_header(ok_json(response), request);
}

} // namespace ol::adapters::cppworker
