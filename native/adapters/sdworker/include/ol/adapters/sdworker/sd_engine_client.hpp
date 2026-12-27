#pragma once

#include <nlohmann/json.hpp>

#include <chrono>
#include <cstdint>
#include <map>
#include <optional>
#include <string>
#include <vector>

namespace ol::adapters::sdworker {

// Parsed fields of GET /sdcpp/v1/capabilities, mirrored from the Go image
// worker contract (internal/sdbackend/client.go). Unknown fields remain
// available in SdEngineCapabilities::raw.

struct SdEngineModelInfo {
    std::string name;
    std::string stem;
    std::string path;
};

struct SdEngineLora {
    std::string name;
    std::string path;
};

struct SdEngineUpscaler {
    std::string name;
    bool model = false;
    bool image_upscale = false;
};

// Engine-reported bounds. The Go worker treats these as the source of truth
// for normalization and readiness, so they are parsed explicitly.
struct SdEngineLimits {
    int min_width = 0;
    int max_width = 0;
    int min_height = 0;
    int max_height = 0;
    int max_batch_count = 0;
    int max_queue_size = 0;
    int max_upscale_width = 0;
    int max_upscale_height = 0;
};

struct SdEngineCapabilities {
    SdEngineModelInfo model;
    std::string current_mode;
    std::vector<std::string> supported_modes;
    nlohmann::json defaults = nlohmann::json::object();
    nlohmann::json defaults_by_mode = nlohmann::json::object();
    std::vector<std::string> output_formats;
    std::map<std::string, std::vector<std::string>> output_formats_by_mode;
    nlohmann::json features = nlohmann::json::object();
    std::map<std::string, std::map<std::string, bool>> features_by_mode;
    std::vector<std::string> samplers;
    std::vector<std::string> schedulers;
    std::vector<SdEngineLora> loras;
    std::vector<SdEngineUpscaler> upscalers;
    bool upscale = false;
    SdEngineLimits limits;
    // The untouched response object, for aggregation into future
    // /api/image/capabilities responses without dropping unknown fields.
    nlohmann::json raw = nlohmann::json::object();
};

struct SdEngineClientConfig {
    // Loopback default mirrors the Go worker's --sd-server-port 18094. This is
    // only an endpoint default; no process is spawned by this client.
    std::string base_url = "http://127.0.0.1:18094";
    // Per-call deadline, matching Go's sdcppRequestTimeout (30 s). Enforced by
    // the common HttpClient for connect/write/read after synchronous resolve.
    std::chrono::milliseconds timeout{30000};
};

enum class SdEngineErrorKind {
    none,
    invalid_config,
    transport,
    status,
    parse,
};

std::string to_string(SdEngineErrorKind kind);

struct SdEngineError {
    SdEngineErrorKind kind = SdEngineErrorKind::none;
    // Set for status errors; also set for parse errors when an HTTP response
    // was received. Zero when the request never completed.
    int http_status = 0;
    // Error code from the engine body, when present.
    std::string code;
    std::string message;
    // Truncated response body for diagnostics (empty for transport failures).
    std::string body_excerpt;
};

struct SdEngineProbeResult {
    bool ok = false;
    SdEngineCapabilities capabilities;
    SdEngineError error;
};

// ---------------------------------------------------------------------------
// Native sd-server job protocol
//   POST /sdcpp/v1/img_gen
//   GET  /sdcpp/v1/jobs/{id}
//   POST /sdcpp/v1/jobs/{id}/cancel
// Mirrored from the Go image worker (internal/sdbackend/client.go and
// internal/sdbackend/jobs.go).
// ---------------------------------------------------------------------------

inline constexpr char kEngineJobStatusQueued[] = "queued";
inline constexpr char kEngineJobStatusGenerating[] = "generating";
inline constexpr char kEngineJobStatusCompleted[] = "completed";
inline constexpr char kEngineJobStatusFailed[] = "failed";
inline constexpr char kEngineJobStatusCancelled[] = "cancelled";

struct SdImgGenGuidance {
    std::optional<double> txt_cfg;
    std::optional<double> img_cfg;
};

struct SdImgGenSampleParams {
    std::string scheduler;
    std::string sample_method;
    int sample_steps = 0;
    std::optional<double> eta;
    int shifted_timestep = 0;
    std::optional<double> flow_shift;
    std::optional<SdImgGenGuidance> guidance;
};

struct SdImgGenLoraRef {
    // Path is always serialized when the LoRA entry is present (Go has no
    // omitempty on Path). multiplier and is_high_noise follow Go omitempty.
    std::string path;
    double multiplier = 0.0;
    bool is_high_noise = false;
};

// Typed POST /sdcpp/v1/img_gen body. Optional fields mirror Go's pointer
// fields and omitempty semantics: width/height/batch_count omit zero, while
// prompt and seed are always emitted.
struct SdImgGenRequest {
    std::string prompt;
    std::string negative_prompt;
    std::optional<int> clip_skip;
    int width = 0;
    int height = 0;
    std::int64_t seed = 0;
    int batch_count = 0;
    std::optional<SdImgGenSampleParams> sample_params;
    std::vector<SdImgGenLoraRef> lora;
    std::string output_format;
    std::optional<int> output_compression;
    std::string init_image;
    std::string mask_image;
    std::optional<double> strength;
};

// Deterministic native-API JSON body. Emits only fields that Go's
// ImgGenRequest would emit for the same values.
std::string serialize_img_gen_request(const SdImgGenRequest& request);

struct SdSubmitImgGenResponse {
    std::string id;
    std::string kind;
    std::string status;
    std::int64_t created = 0;
    std::string poll_url;
};

struct SdSubmitImgGenResult {
    bool ok = false;
    int http_status = 0;
    SdSubmitImgGenResponse response;
    SdEngineError error;
};

struct SdEngineJobImage {
    int index = 0;
    std::string b64_json;
};

struct SdEngineJobResult {
    std::string output_format;
    std::vector<SdEngineJobImage> images;
    // vid_gen compatibility fields present in Go's JobResult; parsed when
    // present and left empty/zero for ordinary image results.
    std::string b64_json;
    std::string mime_type;
    int frame_count = 0;
};

struct SdEngineJobError {
    std::string code;
    std::string message;
};

struct SdEngineJob {
    std::string id;
    std::string kind;
    std::string status;
    std::int64_t created = 0;
    std::optional<std::int64_t> started;
    std::optional<std::int64_t> completed;
    int queue_position = 0;
    std::optional<SdEngineJobResult> result;
    std::optional<SdEngineJobError> error;
    // Untouched GET /sdcpp/v1/jobs/{id} object, for unknown fields.
    nlohmann::json raw = nlohmann::json::object();
};

struct SdEngineJobFetchResult {
    bool ok = false;
    int http_status = 0;
    SdEngineJob job;
    SdEngineError error;
};

enum class SdCancelJobOutcome {
    accepted,
    not_found,
    conflict,
    gone,
    other_status,
    transport_error,
    invalid_config,
};

std::string to_string(SdCancelJobOutcome outcome);

struct SdCancelJobResult {
    bool ok = false;
    int http_status = 0;
    SdCancelJobOutcome outcome = SdCancelJobOutcome::transport_error;
    SdEngineError error;
};

// Synchronous client for the native sd-server API. This increment covers
// capabilities probing and the native job protocol; model loading and process
// spawning/supervision remain later increments.
class SdEngineClient {
public:
    explicit SdEngineClient(SdEngineClientConfig config = {});

    // Performs GET /sdcpp/v1/capabilities. Transport, HTTP-status and JSON
    // parse failures are reported through result.error; this method does not
    // throw for those cases.
    SdEngineProbeResult probe_capabilities() const;

    // POST /sdcpp/v1/img_gen. Accepts 202 and 200, mirroring Go, and requires
    // a non-empty job id in the response.
    SdSubmitImgGenResult submit_img_gen(const SdImgGenRequest& request) const;

    // GET /sdcpp/v1/jobs/{id}. Returns the current engine job snapshot; the
    // caller polls this method until a terminal status.
    SdEngineJobFetchResult get_job(const std::string& engine_job_id) const;

    // POST /sdcpp/v1/jobs/{id}/cancel. Any 2xx is accepted; 404/409/410 are
    // classified explicitly. Transport/status failures do not throw.
    SdCancelJobResult cancel_job(const std::string& engine_job_id) const;

    const SdEngineClientConfig& config() const noexcept;
    // Normalized endpoint used by probe_capabilities().
    std::string capabilities_url() const;

private:
    SdEngineClientConfig config_;
    std::string base_url_;
};

} // namespace ol::adapters::sdworker
