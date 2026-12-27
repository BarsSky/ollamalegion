#include "ol/adapters/sdworker/sd_engine_client.hpp"

#include "ol/worker_runtime/http_client.hpp"

#include <cctype>
#include <stdexcept>
#include <string_view>
#include <utility>

namespace ol::adapters::sdworker {

namespace {

using json = nlohmann::json;
using ol::worker_runtime::HttpClient;
using ol::worker_runtime::HttpRequest;
using ol::worker_runtime::HttpResponse;
namespace http = boost::beast::http;

class ParseError : public std::runtime_error {
public:
    using std::runtime_error::runtime_error;
};

std::string field_error(const char* key, const char* expected) {
    return std::string{"capabilities field '"} + key + "' must be " + expected;
}

std::string field_error_for(const char* context,
                            const char* key,
                            const char* expected) {
    if (context == nullptr) {
        return field_error(key, expected);
    }
    return std::string{context} + " field '" + key + "' must be " + expected;
}

const json* optional_member(const json& object, const char* key) {
    const auto it = object.find(key);
    if (it == object.end() || it->is_null()) {
        return nullptr;
    }
    return &*it;
}

std::string string_field(const json& object,
                         const char* key,
                         const char* context = nullptr) {
    const json* value = optional_member(object, key);
    if (value == nullptr) {
        return {};
    }
    if (!value->is_string()) {
        throw ParseError(field_error_for(context, key, "a string"));
    }
    return value->get<std::string>();
}

int int_field(const json& object,
              const char* key,
              const char* context = nullptr) {
    const json* value = optional_member(object, key);
    if (value == nullptr) {
        return 0;
    }
    if (!value->is_number_integer()) {
        throw ParseError(field_error_for(context, key, "an integer"));
    }
    try {
        return value->get<int>();
    } catch (const std::exception&) {
        throw ParseError(field_error_for(context, key, "an integer in range"));
    }
}

std::int64_t int64_field(const json& object,
                         const char* key,
                         const char* context = nullptr) {
    const json* value = optional_member(object, key);
    if (value == nullptr) {
        return 0;
    }
    if (!value->is_number_integer()) {
        throw ParseError(field_error_for(context, key, "an integer"));
    }
    try {
        return value->get<std::int64_t>();
    } catch (const std::exception&) {
        throw ParseError(field_error_for(context, key, "an integer in range"));
    }
}

std::optional<std::int64_t> optional_int64_field(
    const json& object,
    const char* key,
    const char* context = nullptr) {
    const json* value = optional_member(object, key);
    if (value == nullptr) {
        return std::nullopt;
    }
    if (!value->is_number_integer()) {
        throw ParseError(field_error_for(context, key, "an integer"));
    }
    try {
        return value->get<std::int64_t>();
    } catch (const std::exception&) {
        throw ParseError(field_error_for(context, key, "an integer in range"));
    }
}

bool bool_field(const json& object, const char* key) {
    const json* value = optional_member(object, key);
    if (value == nullptr) {
        return false;
    }
    if (!value->is_boolean()) {
        throw ParseError(field_error(key, "a boolean"));
    }
    return value->get<bool>();
}

std::vector<std::string> string_array_field(const json& object, const char* key) {
    const json* value = optional_member(object, key);
    if (value == nullptr) {
        return {};
    }
    if (!value->is_array()) {
        throw ParseError(field_error(key, "an array of strings"));
    }
    std::vector<std::string> out;
    out.reserve(value->size());
    for (const auto& item : *value) {
        if (item.is_null()) {
            out.emplace_back();
            continue;
        }
        if (!item.is_string()) {
            throw ParseError(field_error(key, "an array of strings"));
        }
        out.push_back(item.get<std::string>());
    }
    return out;
}

json object_field(const json& object, const char* key) {
    const json* value = optional_member(object, key);
    if (value == nullptr) {
        return json::object();
    }
    if (!value->is_object()) {
        throw ParseError(field_error(key, "an object"));
    }
    return *value;
}

std::map<std::string, std::vector<std::string>> string_array_map_field(
    const json& object,
    const char* key) {
    const json* value = optional_member(object, key);
    if (value == nullptr) {
        return {};
    }
    if (!value->is_object()) {
        throw ParseError(field_error(key, "an object of string arrays"));
    }
    std::map<std::string, std::vector<std::string>> out;
    for (auto it = value->begin(); it != value->end(); ++it) {
        std::vector<std::string> items;
        if (!it.value().is_null()) {
            if (!it.value().is_array()) {
                throw ParseError(field_error(key, "an object of string arrays"));
            }
            for (const auto& item : it.value()) {
                if (item.is_null()) {
                    items.emplace_back();
                    continue;
                }
                if (!item.is_string()) {
                    throw ParseError(field_error(key, "an object of string arrays"));
                }
                items.push_back(item.get<std::string>());
            }
        }
        out.emplace(it.key(), std::move(items));
    }
    return out;
}

std::map<std::string, std::map<std::string, bool>> bool_map_map_field(
    const json& object,
    const char* key) {
    const json* value = optional_member(object, key);
    if (value == nullptr) {
        return {};
    }
    if (!value->is_object()) {
        throw ParseError(field_error(key, "an object of boolean maps"));
    }
    std::map<std::string, std::map<std::string, bool>> out;
    for (auto mode_it = value->begin(); mode_it != value->end(); ++mode_it) {
        std::map<std::string, bool> features;
        if (!mode_it.value().is_null()) {
            if (!mode_it.value().is_object()) {
                throw ParseError(field_error(key, "an object of boolean maps"));
            }
            for (auto feature_it = mode_it.value().begin();
                 feature_it != mode_it.value().end(); ++feature_it) {
                if (feature_it.value().is_null()) {
                    features.emplace(feature_it.key(), false);
                    continue;
                }
                if (!feature_it.value().is_boolean()) {
                    throw ParseError(field_error(key, "an object of boolean maps"));
                }
                features.emplace(feature_it.key(), feature_it.value().get<bool>());
            }
        }
        out.emplace(mode_it.key(), std::move(features));
    }
    return out;
}

SdEngineModelInfo parse_model(const json& root) {
    const json* value = optional_member(root, "model");
    if (value == nullptr) {
        return {};
    }
    if (!value->is_object()) {
        throw ParseError(field_error("model", "an object"));
    }
    return SdEngineModelInfo{
        string_field(*value, "name"),
        string_field(*value, "stem"),
        string_field(*value, "path"),
    };
}

std::vector<SdEngineLora> parse_loras(const json& root) {
    const json* value = optional_member(root, "loras");
    if (value == nullptr) {
        return {};
    }
    if (!value->is_array()) {
        throw ParseError(field_error("loras", "an array of objects"));
    }
    std::vector<SdEngineLora> out;
    out.reserve(value->size());
    for (const auto& item : *value) {
        if (item.is_null()) {
            out.push_back(SdEngineLora{});
            continue;
        }
        if (!item.is_object()) {
            throw ParseError(field_error("loras", "an array of objects"));
        }
        out.push_back(SdEngineLora{
            string_field(item, "name"),
            string_field(item, "path"),
        });
    }
    return out;
}

std::vector<SdEngineUpscaler> parse_upscalers(const json& root) {
    const json* value = optional_member(root, "upscalers");
    if (value == nullptr) {
        return {};
    }
    if (!value->is_array()) {
        throw ParseError(field_error("upscalers", "an array of objects"));
    }
    std::vector<SdEngineUpscaler> out;
    out.reserve(value->size());
    for (const auto& item : *value) {
        if (item.is_null()) {
            out.push_back(SdEngineUpscaler{});
            continue;
        }
        if (!item.is_object()) {
            throw ParseError(field_error("upscalers", "an array of objects"));
        }
        out.push_back(SdEngineUpscaler{
            string_field(item, "name"),
            bool_field(item, "model"),
            bool_field(item, "image_upscale"),
        });
    }
    return out;
}

SdEngineLimits parse_limits(const json& root) {
    const json* value = optional_member(root, "limits");
    if (value == nullptr) {
        return {};
    }
    if (!value->is_object()) {
        throw ParseError(field_error("limits", "an object"));
    }
    SdEngineLimits limits;
    limits.min_width = int_field(*value, "min_width");
    limits.max_width = int_field(*value, "max_width");
    limits.min_height = int_field(*value, "min_height");
    limits.max_height = int_field(*value, "max_height");
    limits.max_batch_count = int_field(*value, "max_batch_count");
    limits.max_queue_size = int_field(*value, "max_queue_size");
    limits.max_upscale_width = int_field(*value, "max_upscale_width");
    limits.max_upscale_height = int_field(*value, "max_upscale_height");
    return limits;
}

SdEngineCapabilities parse_capabilities(const json& root) {
    SdEngineCapabilities caps;
    caps.model = parse_model(root);
    caps.current_mode = string_field(root, "current_mode");
    caps.supported_modes = string_array_field(root, "supported_modes");
    caps.defaults = object_field(root, "defaults");
    caps.defaults_by_mode = object_field(root, "defaults_by_mode");
    caps.output_formats = string_array_field(root, "output_formats");
    caps.output_formats_by_mode = string_array_map_field(root, "output_formats_by_mode");
    caps.features = object_field(root, "features");
    caps.features_by_mode = bool_map_map_field(root, "features_by_mode");
    caps.samplers = string_array_field(root, "samplers");
    caps.schedulers = string_array_field(root, "schedulers");
    caps.loras = parse_loras(root);
    caps.upscalers = parse_upscalers(root);
    caps.upscale = bool_field(root, "upscale");
    caps.limits = parse_limits(root);
    caps.raw = root;
    return caps;
}

SdSubmitImgGenResponse parse_submit_response(const json& root) {
    if (!root.is_object()) {
        throw ParseError("img_gen response must be a JSON object");
    }
    SdSubmitImgGenResponse response;
    response.id = string_field(root, "id", "img_gen response");
    response.kind = string_field(root, "kind", "img_gen response");
    response.status = string_field(root, "status", "img_gen response");
    response.created = int64_field(root, "created", "img_gen response");
    response.poll_url = string_field(root, "poll_url", "img_gen response");
    if (response.id.empty()) {
        throw ParseError("img_gen response has no job id");
    }
    return response;
}

std::vector<SdEngineJobImage> parse_job_images(const json& result) {
    const json* value = optional_member(result, "images");
    if (value == nullptr) {
        return {};
    }
    if (!value->is_array()) {
        throw ParseError(field_error_for("job result", "images", "an array of objects"));
    }
    std::vector<SdEngineJobImage> out;
    out.reserve(value->size());
    for (const auto& item : *value) {
        if (item.is_null()) {
            out.push_back(SdEngineJobImage{});
            continue;
        }
        if (!item.is_object()) {
            throw ParseError(
                field_error_for("job result", "images", "an array of objects"));
        }
        out.push_back(SdEngineJobImage{
            int_field(item, "index", "job image"),
            string_field(item, "b64_json", "job image"),
        });
    }
    return out;
}

std::optional<SdEngineJobResult> parse_job_result(const json& job) {
    const json* value = optional_member(job, "result");
    if (value == nullptr) {
        return std::nullopt;
    }
    if (!value->is_object()) {
        throw ParseError(field_error_for("job", "result", "an object"));
    }
    SdEngineJobResult result;
    result.output_format = string_field(*value, "output_format", "job result");
    result.images = parse_job_images(*value);
    result.b64_json = string_field(*value, "b64_json", "job result");
    result.mime_type = string_field(*value, "mime_type", "job result");
    result.frame_count = int_field(*value, "frame_count", "job result");
    return result;
}

std::optional<SdEngineJobError> parse_job_error(const json& job) {
    const json* value = optional_member(job, "error");
    if (value == nullptr) {
        return std::nullopt;
    }
    if (!value->is_object()) {
        throw ParseError(field_error_for("job", "error", "an object"));
    }
    SdEngineJobError error;
    error.code = string_field(*value, "code", "job error");
    error.message = string_field(*value, "message", "job error");
    return error;
}

SdEngineJob parse_job(const json& root) {
    if (!root.is_object()) {
        throw ParseError("job response must be a JSON object");
    }
    SdEngineJob job;
    job.id = string_field(root, "id", "job");
    job.kind = string_field(root, "kind", "job");
    job.status = string_field(root, "status", "job");
    job.created = int64_field(root, "created", "job");
    job.started = optional_int64_field(root, "started", "job");
    job.completed = optional_int64_field(root, "completed", "job");
    job.queue_position = int_field(root, "queue_position", "job");
    job.result = parse_job_result(root);
    job.error = parse_job_error(root);
    job.raw = root;
    return job;
}

std::string trim_copy(std::string_view text) {
    std::size_t begin = 0;
    while (begin < text.size() &&
           std::isspace(static_cast<unsigned char>(text[begin])) != 0) {
        ++begin;
    }
    std::size_t end = text.size();
    while (end > begin &&
           std::isspace(static_cast<unsigned char>(text[end - 1])) != 0) {
        --end;
    }
    return std::string{text.substr(begin, end - begin)};
}

std::string truncate_body(const std::string& body, std::size_t limit = 200) {
    if (body.size() <= limit) {
        return body;
    }
    return body.substr(0, limit) + "...";
}

// Mirrors Go's upstreamError(): keep the engine status/code/message from
// {"error":"..."} or {"error":{"code","message"}}.
void fill_upstream_error(const std::string& body, SdEngineError& error) {
    std::string parsed_message;
    std::string parsed_code;
    try {
        const json parsed = json::parse(body);
        if (parsed.is_object()) {
            const auto code_it = parsed.find("code");
            if (code_it != parsed.end() && code_it->is_string()) {
                parsed_code = code_it->get<std::string>();
            }
            const auto error_it = parsed.find("error");
            if (error_it != parsed.end()) {
                if (error_it->is_string()) {
                    parsed_message = error_it->get<std::string>();
                } else if (error_it->is_object()) {
                    const auto inner_code = error_it->find("code");
                    if (inner_code != error_it->end() && inner_code->is_string()) {
                        const auto code = inner_code->get<std::string>();
                        if (!code.empty()) {
                            parsed_code = code;
                        }
                    }
                    const auto inner_message = error_it->find("message");
                    if (inner_message != error_it->end() && inner_message->is_string()) {
                        parsed_message = inner_message->get<std::string>();
                    }
                }
            }
        }
    } catch (const std::exception&) {
        // Non-JSON error body: fall back to the trimmed body below.
    }

    std::string message = parsed_message;
    if (message.empty()) {
        message = trim_copy(body);
    }

    error.code = parsed_code;
    error.message = "sd-server HTTP " + std::to_string(error.http_status);
    if (!parsed_code.empty()) {
        error.message += " (" + parsed_code + ")";
    }
    if (!message.empty()) {
        error.message += ": " + message;
    }
}

std::string normalize_base_url(std::string url) {
    while (!url.empty() && url.back() == '/') {
        url.pop_back();
    }
    return url;
}

std::string escape_path_segment(const std::string& value) {
    static constexpr char kHex[] = "0123456789ABCDEF";
    std::string out;
    out.reserve(value.size());
    for (const unsigned char byte : value) {
        const bool unreserved =
            (byte >= 'A' && byte <= 'Z') || (byte >= 'a' && byte <= 'z') ||
            (byte >= '0' && byte <= '9') || byte == '-' || byte == '.' ||
            byte == '_' || byte == '~';
        if (unreserved) {
            out.push_back(static_cast<char>(byte));
        } else {
            out.push_back('%');
            out.push_back(kHex[(byte >> 4) & 0x0F]);
            out.push_back(kHex[byte & 0x0F]);
        }
    }
    return out;
}

bool validate_config(const SdEngineClientConfig& config,
                     const std::string& base_url,
                     SdEngineError& error) {
    if (base_url.empty()) {
        error.kind = SdEngineErrorKind::invalid_config;
        error.message = "sd-server base URL is empty";
        return false;
    }
    if (base_url.rfind("http://", 0) != 0) {
        error.kind = SdEngineErrorKind::invalid_config;
        error.message = "sd-server base URL must start with http://";
        return false;
    }
    if (config.timeout.count() <= 0) {
        error.kind = SdEngineErrorKind::invalid_config;
        error.message = "sd-server request timeout must be positive";
        return false;
    }
    return true;
}

std::string method_name(http::verb method) {
    const auto text = http::to_string(method);
    return std::string{text.data(), text.size()};
}

HttpRequest make_request(http::verb method,
                         std::string url,
                         std::chrono::milliseconds timeout,
                         std::string body = {}) {
    HttpRequest request;
    request.method = method;
    request.url = std::move(url);
    request.timeout = timeout;
    request.headers.emplace_back("Accept", "application/json");
    if (!body.empty()) {
        request.headers.emplace_back("Content-Type", "application/json");
    }
    request.body = std::move(body);
    return request;
}

SdEngineError transport_error(const HttpRequest& request,
                              const HttpResponse& response) {
    SdEngineError error;
    error.kind = SdEngineErrorKind::transport;
    error.message = "sd-server request " + method_name(request.method) + " " +
                    request.url + " failed: " + response.error;
    return error;
}

SdEngineError status_error(const HttpResponse& response) {
    SdEngineError error;
    error.kind = SdEngineErrorKind::status;
    error.http_status = response.status;
    error.body_excerpt = truncate_body(response.body);
    fill_upstream_error(response.body, error);
    return error;
}

SdEngineError parse_error(const HttpResponse& response,
                          const std::string& context,
                          const std::string& detail) {
    SdEngineError error;
    error.kind = SdEngineErrorKind::parse;
    error.http_status = response.status;
    error.message = context + ": " + detail;
    error.body_excerpt = truncate_body(response.body);
    return error;
}

json serialize_guidance_json(const SdImgGenGuidance& guidance) {
    json out = json::object();
    if (guidance.txt_cfg.has_value()) {
        out["txt_cfg"] = guidance.txt_cfg.value();
    }
    if (guidance.img_cfg.has_value()) {
        out["img_cfg"] = guidance.img_cfg.value();
    }
    return out;
}

json serialize_sample_params_json(const SdImgGenSampleParams& params) {
    json out = json::object();
    if (!params.scheduler.empty()) {
        out["scheduler"] = params.scheduler;
    }
    if (!params.sample_method.empty()) {
        out["sample_method"] = params.sample_method;
    }
    if (params.sample_steps != 0) {
        out["sample_steps"] = params.sample_steps;
    }
    if (params.eta.has_value()) {
        out["eta"] = params.eta.value();
    }
    if (params.shifted_timestep != 0) {
        out["shifted_timestep"] = params.shifted_timestep;
    }
    if (params.flow_shift.has_value()) {
        out["flow_shift"] = params.flow_shift.value();
    }
    if (params.guidance.has_value()) {
        out["guidance"] = serialize_guidance_json(params.guidance.value());
    }
    return out;
}

json serialize_lora_json(const SdImgGenLoraRef& lora) {
    json out = json::object();
    out["path"] = lora.path;
    if (lora.multiplier != 0.0) {
        out["multiplier"] = lora.multiplier;
    }
    if (lora.is_high_noise) {
        out["is_high_noise"] = true;
    }
    return out;
}

} // namespace

std::string to_string(SdEngineErrorKind kind) {
    switch (kind) {
    case SdEngineErrorKind::none:
        return "none";
    case SdEngineErrorKind::invalid_config:
        return "invalid_config";
    case SdEngineErrorKind::transport:
        return "transport";
    case SdEngineErrorKind::status:
        return "status";
    case SdEngineErrorKind::parse:
        return "parse";
    }
    return "unknown";
}

std::string to_string(SdCancelJobOutcome outcome) {
    switch (outcome) {
    case SdCancelJobOutcome::accepted:
        return "accepted";
    case SdCancelJobOutcome::not_found:
        return "not_found";
    case SdCancelJobOutcome::conflict:
        return "conflict";
    case SdCancelJobOutcome::gone:
        return "gone";
    case SdCancelJobOutcome::other_status:
        return "other_status";
    case SdCancelJobOutcome::transport_error:
        return "transport_error";
    case SdCancelJobOutcome::invalid_config:
        return "invalid_config";
    }
    return "unknown";
}

std::string serialize_img_gen_request(const SdImgGenRequest& request) {
    json body = json::object();
    // prompt and seed are the two Go ImgGenRequest fields without omitempty.
    body["prompt"] = request.prompt;
    if (!request.negative_prompt.empty()) {
        body["negative_prompt"] = request.negative_prompt;
    }
    if (request.clip_skip.has_value()) {
        body["clip_skip"] = request.clip_skip.value();
    }
    if (request.width != 0) {
        body["width"] = request.width;
    }
    if (request.height != 0) {
        body["height"] = request.height;
    }
    body["seed"] = request.seed;
    if (request.batch_count != 0) {
        body["batch_count"] = request.batch_count;
    }
    if (request.sample_params.has_value()) {
        body["sample_params"] = serialize_sample_params_json(request.sample_params.value());
    }
    if (!request.lora.empty()) {
        json loras = json::array();
        for (const auto& lora : request.lora) {
            loras.push_back(serialize_lora_json(lora));
        }
        body["lora"] = std::move(loras);
    }
    if (!request.output_format.empty()) {
        body["output_format"] = request.output_format;
    }
    if (request.output_compression.has_value()) {
        body["output_compression"] = request.output_compression.value();
    }
    if (!request.init_image.empty()) {
        body["init_image"] = request.init_image;
    }
    if (!request.mask_image.empty()) {
        body["mask_image"] = request.mask_image;
    }
    if (request.strength.has_value()) {
        body["strength"] = request.strength.value();
    }
    return body.dump(-1, ' ', false, json::error_handler_t::replace);
}

SdEngineClient::SdEngineClient(SdEngineClientConfig config)
    : config_(std::move(config)),
      base_url_(normalize_base_url(config_.base_url)) {}

const SdEngineClientConfig& SdEngineClient::config() const noexcept {
    return config_;
}

std::string SdEngineClient::capabilities_url() const {
    return base_url_ + "/sdcpp/v1/capabilities";
}

SdEngineProbeResult SdEngineClient::probe_capabilities() const {
    SdEngineProbeResult result;
    if (!validate_config(config_, base_url_, result.error)) {
        return result;
    }

    const HttpRequest request =
        make_request(http::verb::get, capabilities_url(), config_.timeout);
    const HttpResponse response = HttpClient::send(request);
    if (!response.ok) {
        result.error = transport_error(request, response);
        return result;
    }
    if (response.status != 200) {
        result.error = status_error(response);
        return result;
    }

    try {
        const json parsed = json::parse(response.body);
        if (!parsed.is_object()) {
            throw ParseError("capabilities response must be a JSON object");
        }
        result.capabilities = parse_capabilities(parsed);
        result.ok = true;
    } catch (const std::exception& error) {
        result.error = parse_error(response, "parse capabilities", error.what());
    }
    return result;
}

SdSubmitImgGenResult SdEngineClient::submit_img_gen(
    const SdImgGenRequest& img_request) const {
    SdSubmitImgGenResult result;
    if (!validate_config(config_, base_url_, result.error)) {
        return result;
    }

    const std::string body = serialize_img_gen_request(img_request);
    const HttpRequest request = make_request(
        http::verb::post,
        base_url_ + "/sdcpp/v1/img_gen",
        config_.timeout,
        body);
    const HttpResponse response = HttpClient::send(request);
    result.http_status = response.ok ? response.status : 0;
    if (!response.ok) {
        result.error = transport_error(request, response);
        return result;
    }
    if (response.status != 202 && response.status != 200) {
        result.error = status_error(response);
        return result;
    }

    try {
        const json parsed = json::parse(response.body);
        result.response = parse_submit_response(parsed);
        result.ok = true;
    } catch (const std::exception& error) {
        result.error = parse_error(response, "parse img_gen response", error.what());
    }
    return result;
}

SdEngineJobFetchResult SdEngineClient::get_job(
    const std::string& engine_job_id) const {
    SdEngineJobFetchResult result;
    if (!validate_config(config_, base_url_, result.error)) {
        return result;
    }
    if (engine_job_id.empty()) {
        result.error.kind = SdEngineErrorKind::invalid_config;
        result.error.message = "engine job id is empty";
        return result;
    }

    const HttpRequest request = make_request(
        http::verb::get,
        base_url_ + "/sdcpp/v1/jobs/" + escape_path_segment(engine_job_id),
        config_.timeout);
    const HttpResponse response = HttpClient::send(request);
    result.http_status = response.ok ? response.status : 0;
    if (!response.ok) {
        result.error = transport_error(request, response);
        return result;
    }
    if (response.status != 200) {
        result.error = status_error(response);
        return result;
    }

    try {
        const json parsed = json::parse(response.body);
        result.job = parse_job(parsed);
        result.ok = true;
    } catch (const std::exception& error) {
        result.error =
            parse_error(response, "parse job " + engine_job_id, error.what());
    }
    return result;
}

SdCancelJobResult SdEngineClient::cancel_job(
    const std::string& engine_job_id) const {
    SdCancelJobResult result;
    if (!validate_config(config_, base_url_, result.error)) {
        result.outcome = SdCancelJobOutcome::invalid_config;
        return result;
    }
    if (engine_job_id.empty()) {
        result.outcome = SdCancelJobOutcome::invalid_config;
        result.error.kind = SdEngineErrorKind::invalid_config;
        result.error.message = "engine job id is empty";
        return result;
    }

    const HttpRequest request = make_request(
        http::verb::post,
        base_url_ + "/sdcpp/v1/jobs/" + escape_path_segment(engine_job_id) +
            "/cancel",
        config_.timeout);
    const HttpResponse response = HttpClient::send(request);
    result.http_status = response.ok ? response.status : 0;
    if (!response.ok) {
        result.outcome = SdCancelJobOutcome::transport_error;
        result.error = transport_error(request, response);
        return result;
    }
    if (response.status >= 200 && response.status < 300) {
        result.ok = true;
        result.outcome = SdCancelJobOutcome::accepted;
        return result;
    }

    result.error = status_error(response);
    switch (response.status) {
    case 404:
        result.outcome = SdCancelJobOutcome::not_found;
        break;
    case 409:
        result.outcome = SdCancelJobOutcome::conflict;
        break;
    case 410:
        result.outcome = SdCancelJobOutcome::gone;
        break;
    default:
        result.outcome = SdCancelJobOutcome::other_status;
        break;
    }
    return result;
}

} // namespace ol::adapters::sdworker
