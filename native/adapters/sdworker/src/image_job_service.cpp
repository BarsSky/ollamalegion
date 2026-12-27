#include "ol/adapters/sdworker/image_job_service.hpp"

#include <algorithm>
#include <cctype>
#include <chrono>
#include <cstdint>
#include <filesystem>
#include <fstream>
#include <limits>
#include <random>
#include <stdexcept>
#include <string_view>
#include <utility>

namespace ol::adapters::sdworker {

namespace {

using json = nlohmann::json;
using ol::worker_runtime::Artifact;
using ol::worker_runtime::CancelResult;
using ol::worker_runtime::Job;
using ol::worker_runtime::JobError;
using ol::worker_runtime::JobErrorCode;
using ol::worker_runtime::JobState;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
namespace http = boost::beast::http;

constexpr int kMinImageSide = 64;
constexpr int kMaxImageSide = 4096;
constexpr int kSizeMultiple = 64;
constexpr int kMaxBatchCount = 8;
constexpr int kMaxSteps = 100;
constexpr int kMinSteps = 1;
constexpr double kMaxCfgScale = 30.0;
constexpr int kDefaultSide = 512;
constexpr int kDefaultSteps = 20;
constexpr double kDefaultCfgScale = 7.0;
constexpr std::int64_t kMinRandomSeed = 256;
constexpr std::int64_t kMaxRandomSeed = 2147483646; // Go math.MaxInt32 - 1
constexpr char kJobKind[] = "image";

class RequestError : public std::runtime_error {
public:
    using std::runtime_error::runtime_error;
};

class NotImplementedError : public std::runtime_error {
public:
    using std::runtime_error::runtime_error;
};

struct PreparedGenerate {
    SdImgGenRequest engine_request;
    std::string model;
    std::string prompt;
    std::string negative_prompt;
    int width = 0;
    int height = 0;
    int steps = 0;
    double cfg = 0.0;
    std::int64_t seed = 0;
    int batch_count = 0;
    std::string sampler;
    std::string scheduler;
    int clip_skip = 0;
    std::string output_format;
    json notes = json::array();
};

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

std::string lower_copy(std::string text) {
    std::transform(text.begin(), text.end(), text.begin(), [](unsigned char c) {
        return static_cast<char>(std::tolower(c));
    });
    return text;
}

const json* request_member(const json& object, const char* key) {
    const auto it = object.find(key);
    if (it == object.end() || it->is_null()) {
        return nullptr;
    }
    return &*it;
}

std::string request_string(const json& object, const char* key) {
    const json* value = request_member(object, key);
    if (value == nullptr) {
        return {};
    }
    if (!value->is_string()) {
        throw RequestError(std::string{"invalid JSON body: field '"} + key +
                           "' must be a string");
    }
    return value->get<std::string>();
}

int request_int(const json& object, const char* key) {
    const json* value = request_member(object, key);
    if (value == nullptr) {
        return 0;
    }
    if (!value->is_number_integer()) {
        throw RequestError(std::string{"invalid JSON body: field '"} + key +
                           "' must be an integer");
    }
    try {
        return value->get<int>();
    } catch (const std::exception&) {
        throw RequestError(std::string{"invalid JSON body: field '"} + key +
                           "' must be an integer in range");
    }
}

double request_number(const json& object, const char* key) {
    const json* value = request_member(object, key);
    if (value == nullptr) {
        return 0.0;
    }
    if (!value->is_number()) {
        throw RequestError(std::string{"invalid JSON body: field '"} + key +
                           "' must be a number");
    }
    return value->get<double>();
}

bool request_bool(const json& object, const char* key) {
    const json* value = request_member(object, key);
    if (value == nullptr) {
        return false;
    }
    if (!value->is_boolean()) {
        throw RequestError(std::string{"invalid JSON body: field '"} + key +
                           "' must be a boolean");
    }
    return value->get<bool>();
}

std::optional<int> request_optional_int(const json& object, const char* key) {
    const json* value = request_member(object, key);
    if (value == nullptr) {
        return std::nullopt;
    }
    if (!value->is_number_integer()) {
        throw RequestError(std::string{"invalid JSON body: field '"} + key +
                           "' must be an integer");
    }
    try {
        return value->get<int>();
    } catch (const std::exception&) {
        throw RequestError(std::string{"invalid JSON body: field '"} + key +
                           "' must be an integer in range");
    }
}

std::optional<std::int64_t> request_optional_int64(const json& object,
                                                   const char* key) {
    const json* value = request_member(object, key);
    if (value == nullptr) {
        return std::nullopt;
    }
    if (!value->is_number_integer()) {
        throw RequestError(std::string{"invalid JSON body: field '"} + key +
                           "' must be an integer");
    }
    try {
        return value->get<std::int64_t>();
    } catch (const std::exception&) {
        throw RequestError(std::string{"invalid JSON body: field '"} + key +
                           "' must be an integer in range");
    }
}

std::vector<SdImgGenLoraRef> request_lora(const json& root) {
    const json* value = request_member(root, "lora");
    if (value == nullptr) {
        return {};
    }
    if (!value->is_array()) {
        throw RequestError("invalid JSON body: field 'lora' must be an array");
    }
    std::vector<SdImgGenLoraRef> out;
    out.reserve(value->size());
    for (const auto& item : *value) {
        SdImgGenLoraRef ref;
        if (item.is_null()) {
            out.push_back(std::move(ref));
            continue;
        }
        if (!item.is_object()) {
            throw RequestError(
                "invalid JSON body: field 'lora' must be an array of objects");
        }
        ref.path = request_string(item, "path");
        ref.multiplier = request_number(item, "multiplier");
        ref.is_high_noise = request_bool(item, "is_high_noise");
        out.push_back(std::move(ref));
    }
    return out;
}

std::pair<int, int> parse_size_request(const std::string& raw) {
    const std::string normalized = lower_copy(trim_copy(raw));
    if (normalized.empty() || normalized == "auto") {
        return {0, 0};
    }
    const char separator =
        normalized.find('*') != std::string::npos ? '*' : 'x';
    const std::size_t first = normalized.find(separator);
    if (first == std::string::npos ||
        normalized.find(separator, first + 1) != std::string::npos) {
        throw RequestError("invalid size \"" + raw +
                           "\": expected WxH, \"auto\" or empty");
    }
    const std::string width_text = trim_copy(normalized.substr(0, first));
    const std::string height_text = trim_copy(normalized.substr(first + 1));
    if (width_text.empty() || height_text.empty()) {
        throw RequestError("invalid size \"" + raw +
                           "\": expected WxH, \"auto\" or empty");
    }
    const auto parse_dimension = [&](const std::string& text,
                                     const char* which) -> int {
        try {
            std::size_t used = 0;
            const long long value = std::stoll(text, &used, 10);
            if (used != text.size()) {
                throw std::invalid_argument("trailing characters");
            }
            if (value < std::numeric_limits<int>::min() ||
                value > std::numeric_limits<int>::max()) {
                throw std::out_of_range("integer range");
            }
            return static_cast<int>(value);
        } catch (const std::exception&) {
            throw RequestError("invalid size \"" + raw + "\": " + which +
                               " is not a number");
        }
    };
    const int width = parse_dimension(width_text, "width");
    const int height = parse_dimension(height_text, "height");
    if (width <= 0 || height <= 0) {
        throw RequestError("invalid size \"" + raw +
                           "\": dimensions must be positive");
    }
    return {width, height};
}

int clamp_round_side(int value, int min_side, int max_side) {
    if (value <= 0) {
        return 0;
    }
    if (value < min_side) {
        value = min_side;
    }
    if (value > max_side) {
        value = max_side;
    }
    const int remainder = value % kSizeMultiple;
    if (remainder != 0) {
        value -= remainder;
        if (value < min_side) {
            value += kSizeMultiple;
        }
    }
    if (value > max_side) {
        value -= kSizeMultiple;
    }
    if (value < min_side) {
        value = min_side;
    }
    return value;
}

std::string normalize_output_format(const std::string& raw) {
    const std::string format = lower_copy(trim_copy(raw));
    if (format.empty() || format == "png") {
        return "png";
    }
    if (format == "jpeg" || format == "jpg") {
        return "jpeg";
    }
    if (format == "webp") {
        return "webp";
    }
    if (format == "webm" || format == "avi") {
        throw RequestError("output_format \"" + raw +
                           "\" is not supported by this worker (image generation only)");
    }
    throw RequestError("unsupported output_format \"" + raw +
                       "\" (allowed: png, jpeg, webp)");
}

std::int64_t random_seed() {
    static std::mutex mutex;
    static std::mt19937_64 engine([] {
        std::random_device device;
        const std::uint64_t high = static_cast<std::uint64_t>(device()) << 32;
        const std::uint64_t low = static_cast<std::uint64_t>(device());
        const auto clock = static_cast<std::uint64_t>(
            std::chrono::steady_clock::now().time_since_epoch().count());
        return high ^ low ^ clock;
    }());
    std::lock_guard<std::mutex> lock(mutex);
    std::uniform_int_distribution<std::int64_t> distribution(kMinRandomSeed,
                                                             kMaxRandomSeed);
    return distribution(engine);
}

PreparedGenerate parse_generate_request(const json& root) {
    if (!root.is_object()) {
        throw RequestError("invalid JSON body: expected an object");
    }

    PreparedGenerate prepared;
    prepared.model = trim_copy(request_string(root, "model"));
    prepared.prompt = request_string(root, "prompt");
    prepared.negative_prompt = request_string(root, "negativePrompt");
    if (trim_copy(prepared.prompt).empty()) {
        throw RequestError("prompt is required");
    }
    if (request_bool(root, "sync")) {
        throw NotImplementedError(
            "sync generation is not implemented in this native job increment");
    }
    if (lower_copy(trim_copy(request_string(root, "responseFormat"))) == "url") {
        throw NotImplementedError(
            "responseFormat \"url\" is not implemented in this native job increment");
    }

    int width = request_int(root, "width");
    int height = request_int(root, "height");
    const std::string size = request_string(root, "size");
    if (!size.empty()) {
        const auto parsed_size = parse_size_request(size);
        if (parsed_size.first > 0) {
            width = parsed_size.first;
            height = parsed_size.second;
        }
    }
    width = clamp_round_side(width, kMinImageSide, kMaxImageSide);
    height = clamp_round_side(height, kMinImageSide, kMaxImageSide);
    if (width == 0) {
        width = kDefaultSide;
    }
    if (height == 0) {
        height = kDefaultSide;
    }

    int steps = request_int(root, "steps");
    if (steps <= 0) {
        steps = kDefaultSteps;
    }
    if (steps > kMaxSteps) {
        prepared.notes.push_back("steps clamped to 100");
        steps = kMaxSteps;
    }
    if (steps < kMinSteps) {
        steps = kMinSteps;
    }

    int batch = request_int(root, "batch");
    if (batch <= 0) {
        batch = request_int(root, "n");
    }
    if (batch <= 0) {
        batch = 1;
    }
    if (batch > kMaxBatchCount) {
        prepared.notes.push_back("n/batch clamped to 8");
        batch = kMaxBatchCount;
    }

    double cfg = request_number(root, "cfg");
    if (cfg <= 0.0) {
        cfg = kDefaultCfgScale;
    }
    if (cfg > kMaxCfgScale) {
        prepared.notes.push_back("cfg clamped to 30.0");
        cfg = kMaxCfgScale;
    }

    const std::string sampler = request_string(root, "sampler");
    const std::string scheduler = request_string(root, "scheduler");
    const int clip_skip = request_int(root, "clipSkip");
    const std::string output_format =
        normalize_output_format(request_string(root, "outputFormat"));

    std::optional<int> output_compression =
        request_optional_int(root, "outputCompression");
    if (output_compression.has_value()) {
        output_compression = std::clamp(output_compression.value(), 0, 100);
    }

    const std::vector<SdImgGenLoraRef> lora = request_lora(root);
    const std::optional<std::int64_t> requested_seed =
        request_optional_int64(root, "seed");
    const std::int64_t seed =
        requested_seed.has_value() && requested_seed.value() > 0
            ? requested_seed.value()
            : random_seed();

    prepared.width = width;
    prepared.height = height;
    prepared.steps = steps;
    prepared.cfg = cfg;
    prepared.seed = seed;
    prepared.batch_count = batch;
    prepared.sampler = sampler;
    prepared.scheduler = scheduler;
    prepared.clip_skip = clip_skip;
    prepared.output_format = output_format;

    SdImgGenRequest engine;
    engine.prompt = prepared.prompt;
    engine.negative_prompt = prepared.negative_prompt;
    engine.width = width;
    engine.height = height;
    engine.seed = seed;
    engine.batch_count = batch;
    engine.lora = lora;
    engine.output_format = output_format;
    if (output_compression.has_value()) {
        engine.output_compression = output_compression.value();
    }
    if (clip_skip > 1) {
        engine.clip_skip = clip_skip;
    }
    engine.sample_params = SdImgGenSampleParams{};
    engine.sample_params->sample_method = sampler;
    engine.sample_params->scheduler = scheduler;
    engine.sample_params->sample_steps = steps;
    SdImgGenGuidance guidance;
    guidance.txt_cfg = cfg;
    engine.sample_params->guidance = guidance;
    prepared.engine_request = std::move(engine);
    return prepared;
}

Response json_response(http::status status, const json& body) {
    Response response{status, 11};
    response.set(http::field::content_type, "application/json");
    response.body() =
        body.dump(-1, ' ', false, json::error_handler_t::replace);
    return response;
}

Response error_response(http::status status,
                        const std::string& message,
                        const std::string& code = {}) {
    json body{{"error", message}};
    if (!code.empty()) {
        body["code"] = code;
    }
    return json_response(status, body);
}

std::string target_path(std::string_view target) {
    const std::size_t query = target.find('?');
    const std::string_view path = target.substr(0, query);
    return std::string{path};
}

enum class JobPathKind {
    empty_id,
    job,
    cancel,
    unknown,
};

struct ParsedJobPath {
    JobPathKind kind = JobPathKind::unknown;
    std::string id;
};

ParsedJobPath parse_job_path(std::string_view target) {
    const std::string path = target_path(target);
    const std::string prefix = "/api/image/jobs/";
    if (path.compare(0, prefix.size(), prefix) != 0) {
        return {};
    }
    std::string rest = path.substr(prefix.size());
    while (!rest.empty() && rest.front() == '/') {
        rest.erase(rest.begin());
    }
    while (!rest.empty() && rest.back() == '/') {
        rest.pop_back();
    }
    if (rest.empty()) {
        return {JobPathKind::empty_id, {}};
    }
    const std::size_t slash = rest.find('/');
    if (slash == std::string::npos) {
        return {JobPathKind::job, rest};
    }
    const std::string id = rest.substr(0, slash);
    const std::string suffix = rest.substr(slash + 1);
    if (id.empty()) {
        return {JobPathKind::empty_id, {}};
    }
    if (suffix == "cancel") {
        return {JobPathKind::cancel, id};
    }
    return {};
}

std::int64_t unix_seconds(std::chrono::system_clock::time_point point) {
    return std::chrono::duration_cast<std::chrono::seconds>(
               point.time_since_epoch())
        .count();
}

std::string engine_error_code(const SdEngineError& error) {
    switch (error.kind) {
    case SdEngineErrorKind::invalid_config:
        return "engine_not_configured";
    case SdEngineErrorKind::transport:
        return "engine_unavailable";
    case SdEngineErrorKind::parse:
        return "engine_response_invalid";
    case SdEngineErrorKind::status:
        switch (error.http_status) {
        case 429:
            return "engine_queue_full";
        case 400:
            return "invalid_generation_params";
        case 404:
            return "job_not_found";
        case 409:
            return "cannot_cancel_generating";
        case 410:
            return "job_gone";
        default:
            return error.code.empty() ? "engine_error" : error.code;
        }
    case SdEngineErrorKind::none:
        return "engine_error";
    }
    return "engine_error";
}

Response cancel_error_response(const SdCancelJobResult& result) {
    const std::string fallback = "engine cancel failed";
    const std::string message =
        result.error.message.empty() ? fallback : result.error.message;
    switch (result.outcome) {
    case SdCancelJobOutcome::conflict:
        return error_response(http::status::conflict, message,
                              "cannot_cancel_generating");
    case SdCancelJobOutcome::not_found:
        return error_response(http::status::not_found, message, "job_not_found");
    case SdCancelJobOutcome::gone:
        return error_response(http::status::not_found, message, "job_gone");
    case SdCancelJobOutcome::other_status:
        return error_response(http::status::bad_gateway, message, "engine_error");
    case SdCancelJobOutcome::transport_error:
        return error_response(http::status::service_unavailable, message,
                              "engine_unavailable");
    case SdCancelJobOutcome::invalid_config:
        return error_response(http::status::service_unavailable, message,
                              "engine_not_configured");
    case SdCancelJobOutcome::accepted:
        break;
    }
    return error_response(http::status::internal_server_error,
                          "unexpected engine cancel result", "internal_error");
}

bool decode_base64(const std::string& input,
                   std::string& output,
                   std::string& error) {
    std::string clean;
    clean.reserve(input.size());
    for (const unsigned char byte : input) {
        if (byte == ' ' || byte == '\n' || byte == '\r' || byte == '\t') {
            continue;
        }
        if (byte == '-') {
            clean.push_back('+');
        } else if (byte == '_') {
            clean.push_back('/');
        } else {
            clean.push_back(static_cast<char>(byte));
        }
    }
    std::size_t padding = 0;
    while (!clean.empty() && clean.back() == '=') {
        clean.pop_back();
        ++padding;
    }
    if (clean.find('=') != std::string::npos) {
        error = "unexpected '=' inside base64 payload";
        return false;
    }
    if (padding > 2) {
        error = "too much base64 padding";
        return false;
    }
    if (clean.size() % 4 == 1) {
        error = "invalid base64 length";
        return false;
    }

    const auto value_of = [](char c) -> int {
        if (c >= 'A' && c <= 'Z') {
            return c - 'A';
        }
        if (c >= 'a' && c <= 'z') {
            return c - 'a' + 26;
        }
        if (c >= '0' && c <= '9') {
            return c - '0' + 52;
        }
        if (c == '+') {
            return 62;
        }
        if (c == '/') {
            return 63;
        }
        return -1;
    };

    output.clear();
    output.reserve(clean.size() / 4 * 3 + 2);
    for (std::size_t i = 0; i < clean.size(); i += 4) {
        const std::size_t remaining = clean.size() - i;
        const int a = value_of(clean[i]);
        const int b = remaining > 1 ? value_of(clean[i + 1]) : -1;
        const int c = remaining > 2 ? value_of(clean[i + 2]) : -1;
        const int d = remaining > 3 ? value_of(clean[i + 3]) : -1;
        if (a < 0 || b < 0 || (remaining > 2 && c < 0) ||
            (remaining > 3 && d < 0)) {
            error = "invalid base64 character";
            return false;
        }
        output.push_back(static_cast<char>((a << 2) | (b >> 4)));
        if (remaining > 2) {
            output.push_back(static_cast<char>(((b & 0x0F) << 4) | (c >> 2)));
        }
        if (remaining > 3) {
            output.push_back(static_cast<char>(((c & 0x03) << 6) | d));
        }
    }
    return true;
}

std::string artifact_format(const std::string& result_format,
                            const std::string& requested_format) {
    std::string format = lower_copy(trim_copy(result_format));
    if (format == "jpg") {
        format = "jpeg";
    }
    if (format != "png" && format != "jpeg" && format != "webp") {
        format = lower_copy(trim_copy(requested_format));
    }
    if (format == "jpg") {
        format = "jpeg";
    }
    if (format != "png" && format != "jpeg" && format != "webp") {
        format = "png";
    }
    return format;
}

std::string artifact_extension(const std::string& format) {
    if (format == "jpeg") {
        return "jpg";
    }
    if (format == "webp") {
        return "webp";
    }
    return "png";
}

bool write_binary_file(const std::filesystem::path& path,
                       const std::string& bytes,
                       std::string& error) {
    std::ofstream output(path, std::ios::binary | std::ios::trunc);
    if (!output) {
        error = "cannot open artifact file: " + path.string();
        return false;
    }
    output.write(bytes.data(), static_cast<std::streamsize>(bytes.size()));
    output.flush();
    if (!output) {
        error = "cannot write artifact file: " + path.string();
        return false;
    }
    output.close();
    if (output.fail()) {
        error = "cannot close artifact file: " + path.string();
        return false;
    }
    return true;
}

} // namespace

ImageJobService::ImageJobService(SdImageJobConfig config)
    : config_(std::move(config)),
      store_(config_.max_active_jobs),
      engine_(config_.engine) {
    if (config_.poll_interval.count() <= 0) {
        config_.poll_interval = std::chrono::milliseconds{500};
    }
}

ImageJobService::~ImageJobService() {
    stop();
}

void ImageJobService::start() {
    std::lock_guard<std::mutex> lock(lifecycle_mutex_);
    if (started_.load() || stopped_.load()) {
        return;
    }
    started_.store(true);
    stopping_.store(false);
    worker_thread_ = std::thread([this] { worker_loop(); });
}

void ImageJobService::stop() noexcept {
    // Keep the lifecycle lock through join so a concurrent stop/destructor
    // cannot destroy members while the worker thread is still running.
    std::lock_guard<std::mutex> lock(lifecycle_mutex_);
    if (stopped_.load()) {
        return;
    }
    stopped_.store(true);
    stopping_.store(true);
    queue_cv_.notify_all();
    interrupt_cv_.notify_all();

    std::deque<PendingJob> pending;
    {
        std::lock_guard<std::mutex> queue_lock(queue_mutex_);
        pending.swap(queue_);
    }
    for (const auto& item : pending) {
        store_.cancel(item.job_id);
    }
    if (worker_thread_.joinable()) {
        worker_thread_.join();
    }
}

void ImageJobService::register_routes(ol::worker_runtime::Router& router,
                                      const ol::worker_runtime::ApiAuth& auth) {
    // The Go sdworker exposes its HTTP surface without an inbound token
    // middleware; worker tokens are outbound registration credentials.
    (void)auth;
    router.post("/api/image/generate", [this](const Request& request) {
        return handle_generate(request);
    });
    router.get("/api/image/jobs", [this](const Request& request) {
        return handle_list_jobs(request);
    });
    router.add_prefix(http::verb::get, "/api/image/jobs/",
                      [this](const Request& request) {
                          return handle_get_job(request);
                      });
    router.add_prefix(http::verb::post, "/api/image/jobs/",
                      [this](const Request& request) {
                          return handle_cancel_job(request);
                      });
}

ol::worker_runtime::JobStats ImageJobService::stats() const {
    return store_.stats();
}

const SdImageJobConfig& ImageJobService::config() const noexcept {
    return config_;
}

bool ImageJobService::enqueue(PendingJob pending) {
    {
        std::lock_guard<std::mutex> lock(queue_mutex_);
        if (stopping_.load()) {
            return false;
        }
        queue_.push_back(std::move(pending));
    }
    queue_cv_.notify_one();
    return true;
}

bool ImageJobService::interruptible_sleep(std::chrono::milliseconds duration) {
    std::unique_lock<std::mutex> lock(interrupt_mutex_);
    return interrupt_cv_.wait_for(lock, duration, [this] {
        return stopping_.load();
    });
}

void ImageJobService::worker_loop() {
    while (true) {
        PendingJob pending;
        {
            std::unique_lock<std::mutex> lock(queue_mutex_);
            queue_cv_.wait(lock, [this] {
                return stopping_.load() || !queue_.empty();
            });
            if (stopping_.load()) {
                break;
            }
            pending = std::move(queue_.front());
            queue_.pop_front();
        }
        run_job(std::move(pending));
    }
}

void ImageJobService::run_job(PendingJob pending) {
    if (stopping_.load()) {
        const auto job = store_.get(pending.job_id);
        if (job && job->state == JobState::queued) {
            store_.cancel(pending.job_id);
        }
        return;
    }
    if (!store_.mark_running(pending.job_id)) {
        return;
    }
    if (stopping_.load()) {
        store_.fail(pending.job_id, "worker stopped", "worker_stopped");
        return;
    }

    const SdSubmitImgGenResult submitted =
        engine_.submit_img_gen(pending.engine_request);
    if (!submitted.ok) {
        store_.fail(pending.job_id, submitted.error.message,
                    engine_error_code(submitted.error));
        return;
    }

    const std::string engine_job_id = submitted.response.id;
    set_engine_job_id(pending.job_id, engine_job_id);
    set_engine_status(pending.job_id, submitted.response.status);

    while (true) {
        if (stopping_.load()) {
            store_.fail(pending.job_id, "worker stopped", "worker_stopped");
            return;
        }

        const SdEngineJobFetchResult fetched = engine_.get_job(engine_job_id);
        if (!fetched.ok) {
            store_.fail(pending.job_id, fetched.error.message,
                        engine_error_code(fetched.error));
            return;
        }

        const SdEngineJob& engine_job = fetched.job;
        const std::string& status = engine_job.status;
        set_engine_status(pending.job_id, status);

        if (status == kEngineJobStatusQueued ||
            status == kEngineJobStatusGenerating) {
            store_.set_progress(pending.job_id, 0, status);
            if (interruptible_sleep(config_.poll_interval)) {
                store_.fail(pending.job_id, "worker stopped", "worker_stopped");
                return;
            }
            continue;
        }
        if (status == kEngineJobStatusCompleted) {
            if (!engine_job.result.has_value()) {
                store_.fail(pending.job_id, "sd-server returned no result",
                            "generation_failed");
                return;
            }
            std::vector<Artifact> artifacts;
            std::string error;
            std::string error_code;
            if (!extract_artifacts(pending.job_id, engine_job.result.value(),
                                   pending.engine_request.output_format,
                                   artifacts, error, error_code)) {
                store_.fail(pending.job_id, error, error_code);
                return;
            }
            if (artifacts.empty()) {
                store_.fail(pending.job_id, "sd-server returned no images",
                            "generation_failed");
                return;
            }
            store_.complete(pending.job_id, std::move(artifacts));
            return;
        }
        if (status == kEngineJobStatusFailed) {
            std::string code = "generation_failed";
            std::string message = "sd-server reported status failed";
            if (engine_job.error.has_value()) {
                code = engine_job.error->code.empty()
                           ? "generation_failed"
                           : engine_job.error->code;
                message = engine_job.error->message.empty()
                              ? "sd-server reported status failed"
                              : engine_job.error->message;
            }
            store_.fail(pending.job_id, message, code);
            return;
        }
        if (status == kEngineJobStatusCancelled) {
            store_.mark_canceled(pending.job_id);
            return;
        }

        store_.set_progress(pending.job_id, 0,
                            status.empty() ? "engine_unknown" : status);
        if (interruptible_sleep(config_.poll_interval)) {
            store_.fail(pending.job_id, "worker stopped", "worker_stopped");
            return;
        }
    }
}

void ImageJobService::set_engine_job_id(const std::string& job_id,
                                        std::string engine_job_id) {
    std::lock_guard<std::mutex> lock(runtime_mutex_);
    RuntimeInfo& info = runtime_[job_id];
    info.engine_job_id = std::move(engine_job_id);
}

void ImageJobService::set_engine_status(const std::string& job_id,
                                        std::string engine_status) {
    std::lock_guard<std::mutex> lock(runtime_mutex_);
    RuntimeInfo& info = runtime_[job_id];
    info.engine_status = std::move(engine_status);
}

ImageJobService::RuntimeInfo ImageJobService::runtime_info(
    const std::string& job_id) const {
    std::lock_guard<std::mutex> lock(runtime_mutex_);
    const auto it = runtime_.find(job_id);
    if (it == runtime_.end()) {
        return {};
    }
    return it->second;
}

json ImageJobService::job_json(const Job& job) const {
    json out = ol::worker_runtime::job_to_json(job);
    if (job.params.is_object()) {
        static const char* const keys[] = {
            "prompt", "negative_prompt", "width", "height", "steps", "cfg",
            "seed", "batch_count", "sampler", "scheduler", "clip_skip",
            "output_format", "notes",
        };
        for (const char* key : keys) {
            const auto it = job.params.find(key);
            if (it != job.params.end()) {
                out[key] = *it;
            }
        }
    }
    const RuntimeInfo info = runtime_info(job.id);
    if (!info.engine_job_id.empty()) {
        out["engine_job_id"] = info.engine_job_id;
    }
    if (!info.engine_status.empty()) {
        out["engine_status"] = info.engine_status;
    }
    return out;
}

bool ImageJobService::prepare_artifacts_dir(std::string& error) {
    std::lock_guard<std::mutex> lock(artifacts_mutex_);
    if (artifacts_prepared_) {
        return true;
    }
    if (config_.artifacts_dir.empty()) {
        artifacts_error_ = "artifacts directory is empty";
        error = artifacts_error_;
        return false;
    }
    std::error_code ec;
    std::filesystem::create_directories(config_.artifacts_dir, ec);
    if (ec) {
        artifacts_error_ = "cannot create artifacts directory '" +
                           config_.artifacts_dir + "': " + ec.message();
        error = artifacts_error_;
        return false;
    }
    artifacts_prepared_ = true;
    artifacts_error_.clear();
    return true;
}

bool ImageJobService::extract_artifacts(
    const std::string& worker_job_id,
    const SdEngineJobResult& result,
    const std::string& requested_format,
    std::vector<Artifact>& artifacts,
    std::string& error,
    std::string& error_code) {
    artifacts.clear();
    if (result.images.empty()) {
        error = "sd-server returned no images";
        error_code = "generation_failed";
        return false;
    }
    if (!prepare_artifacts_dir(error)) {
        error_code = "artifacts_unavailable";
        return false;
    }

    const std::string format =
        artifact_format(result.output_format, requested_format);
    const std::string extension = artifact_extension(format);
    const std::filesystem::path directory{config_.artifacts_dir};

    const auto cleanup = [&artifacts]() {
        std::error_code ignored;
        for (const auto& artifact : artifacts) {
            std::filesystem::remove(artifact.path, ignored);
        }
        artifacts.clear();
    };

    for (std::size_t index = 0; index < result.images.size(); ++index) {
        const SdEngineJobImage& image = result.images[index];
        if (image.b64_json.empty()) {
            cleanup();
            error = "sd-server returned an empty image payload at index " +
                    std::to_string(index);
            error_code = "invalid_image_base64";
            return false;
        }
        std::string bytes;
        std::string decode_error;
        if (!decode_base64(image.b64_json, bytes, decode_error)) {
            cleanup();
            error = "decode image " + std::to_string(index) + ": " +
                    decode_error;
            error_code = "invalid_image_base64";
            return false;
        }
        const std::string name =
            worker_job_id + "-" + std::to_string(index) + "." + extension;
        const std::filesystem::path path = directory / name;
        std::string write_error;
        if (!write_binary_file(path, bytes, write_error)) {
            std::error_code ignored;
            std::filesystem::remove(path, ignored);
            cleanup();
            error = write_error;
            error_code = "artifact_write_failed";
            return false;
        }
        Artifact artifact;
        artifact.name = name;
        artifact.format = format;
        artifact.size = static_cast<std::int64_t>(bytes.size());
        artifact.path = path.string();
        artifacts.push_back(std::move(artifact));
    }
    return true;
}

Response ImageJobService::handle_generate(const Request& request) {
    if (stopping_.load()) {
        return error_response(http::status::service_unavailable,
                              "job service is stopping", "service_stopping");
    }

    json parsed;
    try {
        parsed = json::parse(request.body());
    } catch (const std::exception& error) {
        return error_response(http::status::bad_request,
                              std::string{"invalid JSON body: "} + error.what());
    }

    PreparedGenerate prepared;
    try {
        prepared = parse_generate_request(parsed);
    } catch (const NotImplementedError& error) {
        return error_response(http::status::not_implemented, error.what(),
                              "not_implemented");
    } catch (const RequestError& error) {
        return error_response(http::status::bad_request, error.what());
    }

    std::string artifacts_error;
    if (!prepare_artifacts_dir(artifacts_error)) {
        return error_response(http::status::service_unavailable,
                              artifacts_error, "artifacts_unavailable");
    }
    if (stopping_.load()) {
        return error_response(http::status::service_unavailable,
                              "job service is stopping", "service_stopping");
    }

    json params = json::object();
    params["prompt"] = prepared.prompt;
    params["negative_prompt"] = prepared.negative_prompt;
    params["width"] = prepared.width;
    params["height"] = prepared.height;
    params["steps"] = prepared.steps;
    params["cfg"] = prepared.cfg;
    params["seed"] = prepared.seed;
    params["batch_count"] = prepared.batch_count;
    params["sampler"] = prepared.sampler;
    params["scheduler"] = prepared.scheduler;
    params["clip_skip"] = prepared.clip_skip;
    params["output_format"] = prepared.output_format;
    params["notes"] = prepared.notes;

    std::string job_id;
    try {
        job_id = store_.create(kJobKind, prepared.model, params);
    } catch (const JobError& error) {
        if (error.code() == JobErrorCode::queue_full) {
            Response response = error_response(
                http::status::too_many_requests, error.what(), "queue_full");
            response.set("Retry-After", "5");
            return response;
        }
        return error_response(http::status::internal_server_error,
                              error.what(), "job_create_failed");
    }

    const auto snapshot = store_.get(job_id);
    if (!enqueue(PendingJob{job_id, std::move(prepared.engine_request)})) {
        store_.cancel(job_id);
        return error_response(http::status::service_unavailable,
                              "job service is stopping", "service_stopping");
    }

    const std::chrono::system_clock::time_point created =
        snapshot.has_value() ? snapshot->created_at
                             : std::chrono::system_clock::now();
    json body{
        {"id", job_id},
        {"state", snapshot.has_value()
                      ? ol::worker_runtime::to_string(snapshot->state)
                      : "queued"},
        {"model", prepared.model},
        {"queue_position", 0},
        {"created", unix_seconds(created)},
        {"seed", prepared.seed},
        {"width", prepared.width},
        {"height", prepared.height},
        {"steps", prepared.steps},
        {"batch", prepared.batch_count},
        {"notes", prepared.notes},
        {"poll_url", "/api/image/jobs/" + job_id},
    };
    return json_response(http::status::accepted, body);
}

Response ImageJobService::handle_list_jobs(const Request&) const {
    const std::vector<Job> jobs = store_.list();
    json items = json::array();
    for (const Job& job : jobs) {
        items.push_back(job_json(job));
    }
    json body{
        {"jobs", std::move(items)},
        {"count", jobs.size()},
    };
    return json_response(http::status::ok, body);
}

Response ImageJobService::handle_get_job(const Request& request) const {
    const ParsedJobPath path = parse_job_path(request.target());
    if (path.kind == JobPathKind::empty_id) {
        return error_response(http::status::bad_request, "job id is required");
    }
    if (path.kind == JobPathKind::cancel) {
        Response response = error_response(http::status::method_not_allowed,
                                           "use POST");
        response.set(http::field::allow, "POST");
        return response;
    }
    if (path.kind != JobPathKind::job) {
        return error_response(http::status::not_found, "not found", "not_found");
    }
    const auto job = store_.get(path.id);
    if (!job.has_value()) {
        return error_response(http::status::not_found,
                              "job not found: " + path.id, "job_not_found");
    }
    return json_response(http::status::ok, json{{"job", job_json(*job)}});
}

Response ImageJobService::handle_cancel_job(const Request& request) {
    const ParsedJobPath path = parse_job_path(request.target());
    if (path.kind == JobPathKind::empty_id) {
        return error_response(http::status::bad_request, "job id is required");
    }
    if (path.kind == JobPathKind::job) {
        Response response = error_response(http::status::method_not_allowed,
                                           "use GET");
        response.set(http::field::allow, "GET");
        return response;
    }
    if (path.kind != JobPathKind::cancel) {
        return error_response(http::status::not_found, "not found", "not_found");
    }

    auto job = store_.get(path.id);
    if (!job.has_value()) {
        return error_response(http::status::not_found,
                              "job not found: " + path.id, "job_not_found");
    }

    if (job->state == JobState::queued) {
        const CancelResult local = store_.cancel(path.id);
        if (local == CancelResult::canceled) {
            const auto updated = store_.get(path.id);
            if (!updated.has_value()) {
                return error_response(http::status::not_found,
                                      "job not found: " + path.id,
                                      "job_not_found");
            }
            return json_response(http::status::ok,
                                 json{{"status", "cancelled"},
                                      {"job", job_json(*updated)}});
        }
        if (local == CancelResult::not_found) {
            return error_response(http::status::not_found,
                                  "job not found: " + path.id, "job_not_found");
        }
        if (local == CancelResult::already_finished) {
            return error_response(http::status::conflict, "job already finished",
                                  "job_already_finished");
        }
        // cancel_requested: the executor picked the job up concurrently; fall
        // through to the running-job engine cancellation path.
        job = store_.get(path.id);
        if (!job.has_value()) {
            return error_response(http::status::not_found,
                                  "job not found: " + path.id, "job_not_found");
        }
    }

    if (job->state != JobState::running) {
        return error_response(http::status::conflict, "job already finished",
                              "job_already_finished");
    }

    const RuntimeInfo info = runtime_info(path.id);
    if (info.engine_job_id.empty()) {
        return error_response(
            http::status::conflict,
            "job is running but its engine job is not available to cancel yet",
            "cannot_cancel_generating");
    }

    const SdCancelJobResult cancel = engine_.cancel_job(info.engine_job_id);
    if (cancel.outcome != SdCancelJobOutcome::accepted) {
        return cancel_error_response(cancel);
    }

    const CancelResult marked = store_.cancel(path.id);
    if (marked == CancelResult::cancel_requested) {
        const auto updated = store_.get(path.id);
        if (!updated.has_value()) {
            return error_response(http::status::not_found,
                                  "job not found: " + path.id, "job_not_found");
        }
        return json_response(http::status::ok,
                             json{{"status", "canceling"},
                                  {"job", job_json(*updated)}});
    }
    if (marked == CancelResult::canceled) {
        const auto updated = store_.get(path.id);
        if (!updated.has_value()) {
            return error_response(http::status::not_found,
                                  "job not found: " + path.id, "job_not_found");
        }
        return json_response(http::status::ok,
                             json{{"status", "cancelled"},
                                  {"job", job_json(*updated)}});
    }
    if (marked == CancelResult::not_found) {
        return error_response(http::status::not_found,
                              "job not found: " + path.id, "job_not_found");
    }
    return error_response(http::status::conflict, "job already finished",
                          "job_already_finished");
}

} // namespace ol::adapters::sdworker
