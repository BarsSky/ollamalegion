#include "ol/adapters/unimateworker/unimate_job_service.hpp"

#include "ol/adapters/unimateworker/unimate_builtin_engine.hpp"

#include <algorithm>
#include <cctype>
#include <cerrno>
#include <climits>
#include <cmath>
#include <cstdlib>
#include <ctime>
#include <filesystem>
#include <fstream>
#include <limits>
#include <map>
#include <string_view>
#include <system_error>
#include <utility>

namespace ol::adapters::unimateworker {

namespace {

namespace fs = std::filesystem;
using json = nlohmann::json;
using ol::worker_runtime::Artifact;
using ol::worker_runtime::CancelResult;
using ol::worker_runtime::Job;
using ol::worker_runtime::JobState;

std::string trim_ascii(std::string_view text) {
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

std::string lower_ascii(std::string_view text) {
    std::string out;
    out.reserve(text.size());
    for (const char ch : text) {
        const auto byte = static_cast<unsigned char>(ch);
        out.push_back(static_cast<char>(
            (byte >= 'A' && byte <= 'Z') ? byte + ('a' - 'A') : byte));
    }
    return out;
}

std::string join(const std::vector<std::string>& items,
                 const std::string& separator) {
    std::string out;
    for (const auto& item : items) {
        if (!out.empty()) {
            out += separator;
        }
        out += item;
    }
    return out;
}

std::string string_field(const json& body, const char* key) {
    if (!body.is_object()) {
        return {};
    }
    const auto it = body.find(key);
    if (it == body.end() || !it->is_string()) {
        return {};
    }
    return it->get<std::string>();
}

std::size_t utf8_rune_count(std::string_view text) {
    std::size_t count = 0;
    for (std::size_t i = 0; i < text.size();) {
        const auto lead = static_cast<unsigned char>(text[i]);
        std::size_t sequence = 0;
        if (lead < 0x80) {
            sequence = 1;
        } else if ((lead & 0xE0) == 0xC0) {
            sequence = 2;
        } else if ((lead & 0xF0) == 0xE0) {
            sequence = 3;
        } else if ((lead & 0xF8) == 0xF0) {
            sequence = 4;
        }
        if (sequence == 0 || i + sequence > text.size()) {
            ++count;
            ++i;
            continue;
        }
        bool valid = true;
        for (std::size_t j = 1; j < sequence; ++j) {
            if ((static_cast<unsigned char>(text[i + j]) & 0xC0) != 0x80) {
                valid = false;
                break;
            }
        }
        if (!valid) {
            ++count;
            ++i;
            continue;
        }
        ++count;
        i += sequence;
    }
    return count;
}

const json* option_value(const json& body, const json& nested, const char* key) {
    const auto top = body.find(key);
    if (top != body.end()) {
        return &*top;
    }
    const auto nested_it = nested.find(key);
    if (nested_it != nested.end()) {
        return &*nested_it;
    }
    return nullptr;
}

bool parse_int64_value(const json& value, std::int64_t& out) {
    if (value.is_number_unsigned()) {
        const auto unsigned_value = value.get<std::uint64_t>();
        if (unsigned_value >
            static_cast<std::uint64_t>(std::numeric_limits<std::int64_t>::max())) {
            return false;
        }
        out = static_cast<std::int64_t>(unsigned_value);
        return true;
    }
    if (value.is_number_integer()) {
        out = value.get<std::int64_t>();
        return true;
    }
    if (value.is_number_float()) {
        const double number = value.get<double>();
        if (!std::isfinite(number) || number != std::trunc(number) ||
            number < -9223372036854775808.0 ||
            number >= 9223372036854775808.0) {
            return false;
        }
        out = static_cast<std::int64_t>(number);
        return true;
    }
    if (value.is_string()) {
        const std::string text = trim_ascii(value.get_ref<const std::string&>());
        if (text.empty()) {
            return false;
        }
        errno = 0;
        char* end = nullptr;
        const long long parsed = std::strtoll(text.c_str(), &end, 10);
        if (end == text.c_str() || errno == ERANGE) {
            return false;
        }
        out = static_cast<std::int64_t>(parsed);
        return true;
    }
    return false;
}

bool parse_double_value(const json& value, double& out) {
    if (value.is_number_unsigned()) {
        out = static_cast<double>(value.get<std::uint64_t>());
        return true;
    }
    if (value.is_number_integer()) {
        out = static_cast<double>(value.get<std::int64_t>());
        return true;
    }
    if (value.is_number_float()) {
        out = value.get<double>();
        return true;
    }
    if (value.is_string()) {
        const std::string text = trim_ascii(value.get_ref<const std::string&>());
        if (text.empty()) {
            return false;
        }
        errno = 0;
        char* end = nullptr;
        const double parsed = std::strtod(text.c_str(), &end);
        if (end == text.c_str() || errno == ERANGE) {
            return false;
        }
        out = parsed;
        return true;
    }
    return false;
}

std::string format_time(std::chrono::system_clock::time_point point) {
    const std::time_t time = std::chrono::system_clock::to_time_t(point);
    std::tm tm{};
#if defined(_WIN32)
    gmtime_s(&tm, &time);
#else
    gmtime_r(&time, &tm);
#endif
    char buffer[32] = {};
    std::strftime(buffer, sizeof(buffer), "%Y-%m-%dT%H:%M:%SZ", &tm);
    return buffer;
}

bool starts_with(std::string_view value, std::string_view prefix) {
    return value.size() >= prefix.size() &&
           value.compare(0, prefix.size(), prefix) == 0;
}

bool contains(std::string_view value, std::string_view needle) {
    return value.find(needle) != std::string_view::npos;
}

std::uint32_t read_u32_le(std::string_view data, std::size_t offset) {
    const auto b0 = static_cast<unsigned char>(data[offset]);
    const auto b1 = static_cast<unsigned char>(data[offset + 1]);
    const auto b2 = static_cast<unsigned char>(data[offset + 2]);
    const auto b3 = static_cast<unsigned char>(data[offset + 3]);
    return static_cast<std::uint32_t>(b0) |
           (static_cast<std::uint32_t>(b1) << 8) |
           (static_cast<std::uint32_t>(b2) << 16) |
           (static_cast<std::uint32_t>(b3) << 24);
}

std::string prompt_slug(std::string_view prompt) {
    const std::string lower = lower_ascii(prompt);
    std::vector<std::string> words;
    for (std::size_t i = 0; i < lower.size();) {
        const auto byte = static_cast<unsigned char>(lower[i]);
        if (!((byte >= 'a' && byte <= 'z') || (byte >= '0' && byte <= '9'))) {
            ++i;
            continue;
        }
        const std::size_t start = i;
        while (i < lower.size()) {
            const auto current = static_cast<unsigned char>(lower[i]);
            if (!((current >= 'a' && current <= 'z') ||
                  (current >= '0' && current <= '9'))) {
                break;
            }
            ++i;
        }
        words.push_back(lower.substr(start, i - start));
    }
    if (words.size() >= 2 &&
        (words[0] == "an" || words[0] == "a") && words[1] == "object") {
        words.erase(words.begin(), words.begin() + 2);
    }
    if (words.size() > 4) {
        words.resize(4);
    }
    std::string slug = join(words, "-");
    if (slug.size() > 48) {
        slug.resize(48);
        while (!slug.empty() && slug.back() == '-') {
            slug.pop_back();
        }
    }
    if (slug.empty()) {
        slug = "animation";
    }
    return slug;
}

std::string artifact_base(const std::string& asset_name, const std::string& prompt,
                          int repetition, int repetitions) {
    std::string base = unimate_safe_name(asset_name);
    if (base.empty()) {
        base = "asset";
    }
    base += "-" + prompt_slug(prompt);
    if (repetitions > 1) {
        base += "-rep" + std::to_string(repetition + 1);
    }
    return base;
}

std::string make_mock_fbx() {
    return R"(; FBX 7.4.0 project file
FBXHeaderExtension:  {
    FBXHeaderVersion: 1003
    FBXVersion: 7400
    Creator: "OllamaLegion synthetic unimate artifact"
}
GlobalSettings:  {
    Version: 1000
    Properties70:  {
        P: "UpAxis", "int", "Integer", "",1
        P: "UpAxisSign", "int", "Integer", "",1
        P: "FrontAxis", "int", "Integer", "",2
        P: "FrontAxisSign", "int", "Integer", "",1
        P: "CoordAxis", "int", "Integer", "",0
        P: "CoordAxisSign", "int", "Integer", "",1
        P: "UnitScaleFactor", "double", "Number", "",1
    }
}
Objects:  {
}
Connections:  {
}
)";
}

bool write_string_file(const fs::path& path, std::string_view data,
                       std::string& error) {
    std::ofstream out(path, std::ios::binary | std::ios::trunc);
    if (!out) {
        error = "cannot open artifact for writing: " + path.string();
        return false;
    }
    out.write(data.data(), static_cast<std::streamsize>(data.size()));
    out.close();
    if (!out) {
        error = "cannot write artifact: " + path.string();
        return false;
    }
    return true;
}

bool check_glb_basic(const fs::path& path, std::string& error) {
    constexpr std::uint32_t kGlbMagic = 0x46546C67u;
    constexpr std::uint32_t kJsonChunk = 0x4E4F534Au;
    std::error_code size_ec;
    const auto size = fs::file_size(path, size_ec);
    if (size_ec || size < 20) {
        error = "GLB is shorter than its header";
        return false;
    }
    std::ifstream in(path, std::ios::binary);
    if (!in) {
        error = "GLB cannot be opened";
        return false;
    }
    char header[12] = {};
    in.read(header, sizeof(header));
    if (!in) {
        error = "GLB header cannot be read";
        return false;
    }
    const std::string_view header_view(header, sizeof(header));
    if (read_u32_le(header_view, 0) != kGlbMagic) {
        error = "not a GLB file (bad magic)";
        return false;
    }
    if (read_u32_le(header_view, 4) != 2) {
        error = "GLB version is not 2";
        return false;
    }
    const std::uint64_t total = read_u32_le(header_view, 8);
    if (total < 20 || total > size) {
        error = "GLB length does not match the file";
        return false;
    }
    std::uint64_t offset = 12;
    bool found_json = false;
    std::string json_chunk;
    while (offset + 8 <= total) {
        if (!in.seekg(static_cast<std::streamoff>(offset), std::ios::beg)) {
            error = "GLB chunk header cannot be read";
            return false;
        }
        char chunk_header[8] = {};
        in.read(chunk_header, sizeof(chunk_header));
        if (!in) {
            error = "GLB chunk header cannot be read";
            return false;
        }
        const std::string_view chunk_view(chunk_header, sizeof(chunk_header));
        const std::uint32_t chunk_length = read_u32_le(chunk_view, 0);
        const std::uint32_t chunk_type = read_u32_le(chunk_view, 4);
        offset += 8;
        if (offset + chunk_length > total) {
            error = "GLB chunk exceeds the file";
            return false;
        }
        if (chunk_type == kJsonChunk && !found_json) {
            json_chunk.resize(chunk_length);
            if (chunk_length > 0) {
                in.read(json_chunk.data(),
                        static_cast<std::streamsize>(chunk_length));
                if (!in) {
                    error = "GLB JSON chunk cannot be read";
                    return false;
                }
            }
            found_json = true;
        }
        offset += chunk_length;
    }
    if (!found_json) {
        error = "GLB has no JSON chunk";
        return false;
    }
    try {
        const json document = json::parse(json_chunk);
        if (!document.is_object()) {
            error = "GLB JSON chunk must be an object";
            return false;
        }
        const auto asset = document.find("asset");
        if (asset == document.end() || !asset->is_object()) {
            error = "glTF asset.version is missing";
            return false;
        }
        const auto version = asset->find("version");
        if (version == asset->end() || !version->is_string() ||
            !starts_with(version->get_ref<const std::string&>(), "2.")) {
            error = "glTF asset.version is not 2.x";
            return false;
        }
    } catch (const std::exception& ex) {
        error = std::string{"GLB JSON chunk: "} + ex.what();
        return false;
    }
    return true;
}

bool check_png_basic(const fs::path& path, std::string& error) {
    std::ifstream in(path, std::ios::binary);
    if (!in) {
        error = "PNG cannot be opened";
        return false;
    }
    char signature[8] = {};
    in.read(signature, sizeof(signature));
    if (!in) {
        error = "PNG signature cannot be read";
        return false;
    }
    constexpr unsigned char expected[8] = {0x89, 'P', 'N', 'G',
                                            0x0D, 0x0A, 0x1A, 0x0A};
    for (std::size_t i = 0; i < 8; ++i) {
        if (static_cast<unsigned char>(signature[i]) != expected[i]) {
            error = "PNG signature is invalid";
            return false;
        }
    }
    return true;
}

bool check_fbx_basic(const fs::path& path, std::string& error) {
    std::ifstream in(path, std::ios::binary);
    if (!in) {
        error = "FBX cannot be opened";
        return false;
    }
    char head[1024] = {};
    in.read(head, sizeof(head));
    const auto count = in.gcount();
    const std::string_view view(head, static_cast<std::size_t>(count));
    if (view.size() < 12 ||
        (!contains(view, "Kaydara FBX Binary") && !starts_with(view, "; FBX") &&
         !contains(view, "FBXHeaderExtension"))) {
        error = "file does not look like FBX";
        return false;
    }
    return true;
}

bool validate_generated_artifacts(const fs::path& out_dir,
                                  const std::vector<std::string>& needed,
                                  std::vector<Artifact>& artifacts,
                                  std::string& error) {
    std::map<std::string, int> counts;
    for (auto& artifact : artifacts) {
        if (artifact.name.empty() ||
            artifact.name.find('/') != std::string::npos ||
            artifact.name.find('\\') != std::string::npos ||
            artifact.name.find("..") != std::string::npos) {
            error = "bad artifact name";
            return false;
        }
        fs::path path = artifact.path.empty() ? out_dir / artifact.name
                                              : fs::path(artifact.path);
        std::error_code ec;
        if (!fs::is_regular_file(path, ec) || ec) {
            error = "artifact file is missing: " + artifact.name;
            return false;
        }
        const auto clean_out = fs::weakly_canonical(out_dir, ec);
        if (ec) {
            error = "artifact directory cannot be resolved";
            return false;
        }
        const auto clean_path = fs::weakly_canonical(path, ec);
        if (ec) {
            error = "artifact path cannot be resolved: " + artifact.name;
            return false;
        }
        const auto relative = clean_path.lexically_relative(clean_out);
        if (relative.empty() || *relative.begin() == fs::path("..")) {
            error = "artifact lies outside the job directory";
            return false;
        }
        const auto size = fs::file_size(path, ec);
        if (ec) {
            error = "artifact size cannot be read: " + artifact.name;
            return false;
        }
        artifact.path = path.string();
        artifact.size = static_cast<std::int64_t>(size);
        std::string format = lower_ascii(artifact.format);
        if (format.empty()) {
            format = lower_ascii(path.extension().string());
            if (!format.empty() && format.front() == '.') {
                format.erase(format.begin());
            }
        }
        artifact.format = format;
        if (format == "glb") {
            if (!check_glb_basic(path, error)) {
                return false;
            }
        } else if (format == "png") {
            if (!check_png_basic(path, error)) {
                return false;
            }
        } else if (format == "fbx") {
            if (!check_fbx_basic(path, error)) {
                return false;
            }
        }
        ++counts[format];
    }
    for (const auto& format : needed) {
        if (counts[format] == 0) {
            error = "required artifact is missing: " + format;
            return false;
        }
    }
    if (counts["png"] == 0) {
        error = "PNG preview artifact is missing";
        return false;
    }
    return true;
}

std::size_t effective_worker_threads(std::size_t requested,
                                     std::size_t max_active) {
    if (requested == 0) {
        return max_active;
    }
    return std::min(requested, max_active);
}

} // namespace

std::string unimate_job_status_name(JobState state) {
    switch (state) {
        case JobState::queued: return "queued";
        case JobState::running: return "running";
        case JobState::completed: return "done";
        case JobState::failed: return "failed";
        case JobState::canceled: return "cancelled";
    }
    return "failed";
}

bool unimate_job_matches_status(const Job& job, const std::string& status) {
    const std::string want = lower_ascii(trim_ascii(status));
    if (want.empty()) {
        return true;
    }
    return unimate_job_status_name(job.state) == want;
}

nlohmann::json unimate_job_view(const Job& job) {
    using json = nlohmann::json;
    const json& params = job.params;
    json params_view = json::object();
    if (params.is_object()) {
        const auto nested = params.find("params");
        if (nested != params.end() && nested->is_object()) {
            params_view = *nested;
        } else {
            for (const char* key : {"numRepetitions", "seed", "cfgScale", "format"}) {
                const auto it = params.find(key);
                if (it != params.end()) {
                    params_view[key] = *it;
                }
            }
        }
    }

    json artifacts = json::array();
    for (const auto& artifact : job.artifacts) {
        artifacts.push_back(json{
            {"name", artifact.name},
            {"format", artifact.format},
            {"bytes", artifact.size},
        });
    }

    json started_at = nullptr;
    json finished_at = nullptr;
    json duration_ms = nullptr;
    if (job.started_at.has_value()) {
        started_at = format_time(*job.started_at);
    }
    if (job.finished_at.has_value()) {
        finished_at = format_time(*job.finished_at);
    }
    if (job.started_at.has_value() && job.finished_at.has_value() &&
        !(*job.finished_at < *job.started_at)) {
        duration_ms = std::chrono::duration_cast<std::chrono::milliseconds>(
                          *job.finished_at - *job.started_at)
                          .count();
    }

    json error = nullptr;
    if (job.state == JobState::failed && !job.error.empty()) {
        error = json{{"code", job.error_code.empty() ? "job_failed" : job.error_code},
                     {"message", job.error}};
    }

    std::string stage = job.stage;
    if (job.state == JobState::completed) {
        stage = "animating";
    }

    return json{
        {"id", job.id},
        {"status", unimate_job_status_name(job.state)},
        {"stage", stage},
        {"progress", job.progress},
        {"assetId", string_field(params, "assetId")},
        {"assetName", string_field(params, "assetName")},
        {"model", job.model},
        {"engine", string_field(params, "engine")},
        {"prompt", string_field(params, "prompt")},
        {"params", std::move(params_view)},
        {"createdAt", format_time(job.created_at)},
        {"startedAt", std::move(started_at)},
        {"finishedAt", std::move(finished_at)},
        {"durationMs", std::move(duration_ms)},
        {"error", std::move(error)},
        {"artifacts", std::move(artifacts)},
    };
}

std::string unimate_artifact_content_type(const std::string& format) {
    const std::string lowered = lower_ascii(format);
    if (lowered == "glb") {
        return "model/gltf-binary";
    }
    if (lowered == "png") {
        return "image/png";
    }
    if (lowered == "fbx") {
        return "application/octet-stream";
    }
    return "application/octet-stream";
}

UnimateJobService::UnimateJobService(UnimateJobConfig config,
                                     UnimateAssetStore& assets)
    : config_(std::move(config)),
      max_active_(config_.max_active == 0 ? kDefaultUnimateMaxActiveJobs
                                         : config_.max_active),
      worker_threads_(effective_worker_threads(config_.worker_threads, max_active_)),
      mock_steps_(config_.mock_steps > 0 ? config_.mock_steps
                                        : kDefaultUnimateMockSteps),
      mock_delay_(config_.mock_delay.count() > 0
                      ? config_.mock_delay
                      : std::chrono::milliseconds{40}),
      artifacts_dir_(trim_ascii(config_.artifacts_dir).empty()
                         ? std::string{kDefaultUnimateArtifactsDir}
                         : trim_ascii(config_.artifacts_dir)),
      max_prompt_chars_(config_.max_prompt_chars > 0
                            ? config_.max_prompt_chars
                            : kDefaultUnimateMaxPromptChars),
      max_repetitions_(config_.max_repetitions > 0
                           ? config_.max_repetitions
                           : kDefaultUnimateMaxRepetitions),
      max_joint_count_(config_.max_joint_count > 0
                           ? config_.max_joint_count
                           : kDefaultUnimateMaxJointCount),
      assets_(assets),
      store_(max_active_) {}

UnimateJobService::~UnimateJobService() {
    stop();
}

void UnimateJobService::start() {
    std::lock_guard<std::mutex> lock(lifecycle_mutex_);
    if (started_ || stopped_) {
        return;
    }
    start_locked();
}

void UnimateJobService::start_locked() {
    workers_.reserve(worker_threads_);
    try {
        for (std::size_t i = 0; i < worker_threads_; ++i) {
            workers_.emplace_back([this] { worker_loop(); });
        }
    } catch (...) {
        stopping_.store(true);
        queue_cv_.notify_all();
        for (auto& worker : workers_) {
            if (worker.joinable()) {
                worker.join();
            }
        }
        workers_.clear();
        stopping_.store(false);
        throw;
    }
    started_ = true;
}

void UnimateJobService::stop() noexcept {
    std::lock_guard<std::mutex> lock(lifecycle_mutex_);
    if (stopped_) {
        return;
    }
    stopped_ = true;
    stopping_.store(true);
    queue_cv_.notify_all();
    try {
        for (const auto& job : store_.list()) {
            if (job.state == JobState::queued || job.state == JobState::running) {
                (void)store_.cancel(job.id);
            }
        }
    } catch (...) {
    }
    for (auto& worker : workers_) {
        if (worker.joinable()) {
            worker.join();
        }
    }
    workers_.clear();
    {
        std::lock_guard<std::mutex> queue_lock(queue_mutex_);
        pending_.clear();
    }
}

UnimateJobSubmitResult UnimateJobService::submit(const std::string& body_text) {
    auto failure = [](int status, std::string code, std::string message,
                      std::string hint = {},
                      nlohmann::json fields = nlohmann::json::object()) {
        UnimateJobSubmitResult result;
        result.ok = false;
        result.status = status;
        result.code = std::move(code);
        result.message = std::move(message);
        result.hint = std::move(hint);
        result.fields = std::move(fields);
        return result;
    };

    json body;
    try {
        body = json::parse(body_text);
    } catch (const std::exception& error) {
        return failure(400, "bad_json",
                       std::string{"body must be a JSON object: "} + error.what());
    }
    if (!body.is_object()) {
        return failure(400, "bad_json", "body must be a JSON object");
    }

    std::string prompt = trim_ascii(string_field(body, "prompt"));
    if (prompt.empty()) {
        return failure(400, "prompt_required", "prompt is required");
    }
    if (utf8_rune_count(prompt) >
        static_cast<std::size_t>(max_prompt_chars_)) {
        return failure(400, "prompt_too_long",
                       "prompt must be at most " + std::to_string(max_prompt_chars_) +
                           " characters");
    }

    json nested = json::object();
    if (const auto params_it = body.find("params");
        params_it != body.end() && params_it->is_object()) {
        nested = *params_it;
    }

    int repetitions = 1;
    if (const json* raw = option_value(body, nested, "numRepetitions");
        raw != nullptr) {
        std::int64_t parsed = 0;
        if (!parse_int64_value(*raw, parsed) || parsed < INT_MIN ||
            parsed > INT_MAX) {
            return failure(400, "bad_num_repetitions",
                           "numRepetitions must be an integer");
        }
        repetitions = static_cast<int>(parsed);
    }
    if (repetitions < 1 || repetitions > max_repetitions_) {
        return failure(400, "bad_num_repetitions",
                       "numRepetitions must be between 1 and " +
                           std::to_string(max_repetitions_));
    }

    std::int64_t seed = 0;
    if (const json* raw = option_value(body, nested, "seed"); raw != nullptr) {
        if (!parse_int64_value(*raw, seed)) {
            return failure(400, "bad_seed", "seed must be an integer");
        }
    }

    double cfg_scale = 3.0;
    if (const json* raw = option_value(body, nested, "cfgScale"); raw != nullptr) {
        if (!parse_double_value(*raw, cfg_scale) || !std::isfinite(cfg_scale)) {
            return failure(400, "bad_cfg_scale", "cfgScale must be a number");
        }
    }
    if (cfg_scale < 1.0 || cfg_scale > 10.0) {
        return failure(400, "bad_cfg_scale", "cfgScale must be between 1 and 10");
    }

    const std::string raw_format = string_field(body, "format");
    std::string resolve_error;
    std::string resolve_code;
    std::string resolve_hint;
    const auto resolved = resolve_builtin_unimate_job(
        raw_format, string_field(body, "model"), resolve_error, resolve_code,
        resolve_hint);
    if (!resolved.has_value()) {
        return failure(400, resolve_code.empty() ? "bad_request" : resolve_code,
                       resolve_error, resolve_hint);
    }

    const auto engine_it = body.find("engine");
    if (engine_it != body.end() && !engine_it->is_null()) {
        if (!engine_it->is_string()) {
            return failure(400, "bad_request", "engine must be a string");
        }
        const std::string explicit_engine =
            trim_ascii(engine_it->get_ref<const std::string&>());
        if (!explicit_engine.empty() &&
            explicit_engine != builtin_unimate_engine().id) {
            return failure(
                400, "engine_not_found",
                "engine \"" + explicit_engine +
                    "\" is not declared or enabled (available: " +
                    builtin_unimate_engine().id + ")");
        }
    }

    const std::string asset_id = trim_ascii(string_field(body, "assetId"));
    if (asset_id.empty()) {
        return failure(400, "asset_required", "assetId is required");
    }

    std::optional<UnimateAsset> asset;
    try {
        asset = assets_.get(asset_id);
    } catch (const UnimateAssetError& error) {
        return failure(error.status(), error.code(), error.what(), error.hint());
    } catch (const std::exception& error) {
        return failure(500, "internal", error.what());
    }
    if (!asset.has_value()) {
        json available = json::array();
        try {
            for (const auto& item : assets_.list()) {
                available.push_back(item.id);
            }
        } catch (...) {
        }
        return failure(400, "asset_not_found",
                       "asset \"" + asset_id + "\" was not found", {},
                       json{{"available", std::move(available)}});
    }

    bool auto_preprocess = false;
    if (const auto auto_it = body.find("autoPreprocess");
        auto_it != body.end() && auto_it->is_boolean()) {
        auto_preprocess = auto_it->get<bool>();
    }
    if (asset->status != kAssetPreprocessed) {
        if (asset->status == kAssetPreprocessing) {
            return failure(
                409, "asset_busy",
                "asset \"" + asset_id + "\" is currently being preprocessed",
                "wait for the current preprocess to finish or retry later",
                json{{"assetId", asset_id}, {"assetStatus", asset->status}});
        }
        if (!auto_preprocess ||
            (asset->status != kAssetUploaded && asset->status != kAssetFailed)) {
            return failure(
                409, "asset_not_preprocessed",
                "asset \"" + asset_id + "\" is not preprocessed (status: " +
                    asset->status + ")",
                "run POST /api/unimate/assets/{id}/preprocess or pass "
                "autoPreprocess=true",
                json{{"assetId", asset_id}, {"assetStatus", asset->status}});
        }
    }

    const std::string format = resolved->format;
    const json known = json::object({
        {"assetId", true},        {"assetName", true},
        {"assetRigName", true},   {"autoPreprocess", true},
        {"model", true},          {"engine", true},
        {"prompt", true},         {"seed", true},
        {"cfgScale", true},       {"numRepetitions", true},
        {"format", true},         {"params", true},
    });
    for (const auto& item : body.items()) {
        if (known.contains(item.key())) {
            continue;
        }
        if (!nested.contains(item.key())) {
            nested[item.key()] = item.value();
        }
    }
    nested["numRepetitions"] = repetitions;
    nested["seed"] = seed;
    nested["cfgScale"] = cfg_scale;
    nested["format"] = format;

    body["assetId"] = asset_id;
    body["assetName"] = asset->name;
    body["assetRigName"] = asset->rig_name;
    body["engine"] = resolved->engine_id;
    body["model"] = resolved->model_id;
    body["prompt"] = prompt;
    body["seed"] = seed;
    body["cfgScale"] = cfg_scale;
    body["numRepetitions"] = repetitions;
    body["format"] = format;
    body["params"] = nested;

    PendingJob pending;
    pending.plan.asset_id = asset_id;
    pending.plan.prompt = prompt;
    pending.plan.format = format;
    pending.plan.needed_formats = resolved->needed_formats;
    pending.plan.engine_id = resolved->engine_id;
    pending.plan.model_id = resolved->model_id;
    pending.plan.seed = seed;
    pending.plan.cfg_scale = cfg_scale;
    pending.plan.num_repetitions = repetitions;
    pending.plan.auto_preprocess = auto_preprocess;

    std::lock_guard<std::mutex> lifecycle_lock(lifecycle_mutex_);
    if (stopped_) {
        return failure(503, "service_unavailable", "job service is stopped");
    }
    if (!started_) {
        try {
            start_locked();
        } catch (const std::exception& error) {
            return failure(500, "create_failed",
                           std::string{"failed to start job workers: "} +
                               error.what());
        }
    }

    std::string job_id;
    std::optional<Job> created;
    try {
        job_id = store_.create(kUnimateJobKind, resolved->model_id, body);
        created = store_.get(job_id);
    } catch (const ol::worker_runtime::JobError& error) {
        if (error.code() == ol::worker_runtime::JobErrorCode::queue_full) {
            return failure(409, "queue_full", "job queue is full, retry later");
        }
        return failure(500, "create_failed",
                       std::string{"failed to create job: "} + error.what());
    } catch (const std::exception& error) {
        return failure(500, "create_failed",
                       std::string{"failed to create job: "} + error.what());
    }
    if (!created.has_value()) {
        if (!job_id.empty()) {
            (void)store_.cancel(job_id);
        }
        return failure(500, "create_failed", "job was not found after creation");
    }

    pending.id = job_id;
    {
        std::lock_guard<std::mutex> queue_lock(queue_mutex_);
        try {
            pending_.push_back(std::move(pending));
        } catch (const std::exception& error) {
            (void)store_.cancel(job_id);
            return failure(500, "create_failed",
                           std::string{"failed to queue job: "} + error.what());
        }
    }
    queue_cv_.notify_one();

    UnimateJobSubmitResult result;
    result.ok = true;
    result.job = *created;
    return result;
}

std::optional<Job> UnimateJobService::get(const std::string& id) const {
    return store_.get(id);
}

std::vector<Job> UnimateJobService::list() const {
    return store_.list();
}

ol::worker_runtime::JobStats UnimateJobService::stats() const {
    return store_.stats();
}

std::size_t UnimateJobService::active() const {
    return store_.active();
}

CancelResult UnimateJobService::cancel(const std::string& id) {
    const auto result = store_.cancel(id);
    if (result == CancelResult::canceled) {
        std::lock_guard<std::mutex> lock(queue_mutex_);
        pending_.erase(
            std::remove_if(pending_.begin(), pending_.end(),
                           [&id](const PendingJob& pending) {
                               return pending.id == id;
                           }),
            pending_.end());
    }
    return result;
}

const UnimateJobConfig& UnimateJobService::config() const noexcept {
    return config_;
}

std::size_t UnimateJobService::max_active() const noexcept {
    return max_active_;
}

std::size_t UnimateJobService::worker_threads() const noexcept {
    return worker_threads_;
}

int UnimateJobService::mock_steps() const noexcept {
    return mock_steps_;
}

std::chrono::milliseconds UnimateJobService::mock_delay() const noexcept {
    return mock_delay_;
}

const std::string& UnimateJobService::artifacts_dir() const noexcept {
    return artifacts_dir_;
}

int UnimateJobService::max_prompt_chars() const noexcept {
    return max_prompt_chars_;
}

int UnimateJobService::max_repetitions() const noexcept {
    return max_repetitions_;
}

int UnimateJobService::max_joint_count() const noexcept {
    return max_joint_count_;
}

void UnimateJobService::worker_loop() {
    for (;;) {
        PendingJob pending;
        {
            std::unique_lock<std::mutex> lock(queue_mutex_);
            queue_cv_.wait(lock, [this] {
                return stopping_.load() || !pending_.empty();
            });
            if (stopping_.load()) {
                return;
            }
            pending = std::move(pending_.front());
            pending_.pop_front();
        }

        const auto job = store_.get(pending.id);
        if (!job || job->state != JobState::queued) {
            continue;
        }
        if (!store_.mark_running(pending.id)) {
            continue;
        }
        auto cancel = store_.cancellation_flag(pending.id);
        run_job(std::move(pending), std::move(cancel));
        if (stopping_.load()) {
            return;
        }
    }
}

bool UnimateJobService::wait_for_step(
    const std::shared_ptr<std::atomic<bool>>& cancel,
    std::chrono::milliseconds duration) const {
    if (duration.count() <= 0) {
        return !(stopping_.load() || (cancel && cancel->load()));
    }
    const auto deadline = std::chrono::steady_clock::now() + duration;
    for (;;) {
        if (stopping_.load() || (cancel && cancel->load())) {
            return false;
        }
        const auto now = std::chrono::steady_clock::now();
        if (now >= deadline) {
            return true;
        }
        const auto remaining = deadline - now;
        const auto slice = std::min(
            remaining,
            std::chrono::duration_cast<std::chrono::steady_clock::duration>(
                std::chrono::milliseconds{5}));
        std::this_thread::sleep_for(slice);
    }
}

void UnimateJobService::run_job(PendingJob pending,
                                std::shared_ptr<std::atomic<bool>> cancel) {
    const auto is_cancelled = [this, &cancel] {
        return stopping_.load() || (cancel && cancel->load());
    };
    const auto mark_canceled = [this, &pending] {
        (void)store_.mark_canceled(pending.id);
    };
    const auto fail_job = [this, &pending, &is_cancelled, &mark_canceled](
                              const std::string& code,
                              const std::string& message) {
        if (is_cancelled()) {
            mark_canceled();
            return;
        }
        (void)store_.fail(pending.id, message, code);
    };

    if (is_cancelled()) {
        mark_canceled();
        return;
    }

    std::optional<UnimateAsset> asset;
    try {
        asset = assets_.get(pending.plan.asset_id);
    } catch (const UnimateAssetError& error) {
        fail_job(error.code(), error.what());
        return;
    } catch (const std::exception& error) {
        fail_job("asset_not_found", error.what());
        return;
    }
    if (!asset.has_value()) {
        fail_job("asset_not_found",
                 "asset \"" + pending.plan.asset_id + "\" was deleted");
        return;
    }

    if (asset->status != kAssetPreprocessed) {
        if (!pending.plan.auto_preprocess) {
            fail_job("asset_changed",
                     "asset \"" + pending.plan.asset_id +
                         "\" is no longer preprocessed (status: " +
                         asset->status + ")");
            return;
        }
        (void)store_.set_progress(pending.id, 1, "preprocess");
        if (is_cancelled()) {
            mark_canceled();
            return;
        }
        try {
            UnimatePreprocessOptions options;
            options.engine = pending.plan.engine_id;
            options.no_review = true;
            const UnimateAsset processed =
                assets_.preprocess(pending.plan.asset_id, options);
            if (is_cancelled()) {
                mark_canceled();
                return;
            }
            if (processed.status != kAssetPreprocessed) {
                const std::string code =
                    processed.error.has_value() && !processed.error->code.empty()
                        ? processed.error->code
                        : std::string{"preprocess_failed"};
                const std::string message =
                    processed.error.has_value() && !processed.error->message.empty()
                        ? processed.error->message
                        : std::string{"asset is still not preprocessed"};
                fail_job(code, message);
                return;
            }
        } catch (const UnimateAssetError& error) {
            fail_job(error.code(), error.what());
            return;
        } catch (const std::exception& error) {
            fail_job("preprocess_failed", error.what());
            return;
        }
        try {
            asset = assets_.get(pending.plan.asset_id);
        } catch (const std::exception& error) {
            fail_job("preprocess_failed", error.what());
            return;
        }
        if (!asset.has_value() ||
            asset->status != kAssetPreprocessed) {
            fail_job("preprocess_failed",
                     "asset is still not preprocessed after autoPreprocess");
            return;
        }
        (void)store_.set_progress(pending.id, 15, "sampling");
    } else {
        (void)store_.set_progress(pending.id, 5, "sampling");
    }

    if (is_cancelled()) {
        mark_canceled();
        return;
    }

    const std::string rig_name =
        !asset->rig_name.empty() ? asset->rig_name : asset->name;
    const fs::path asset_dir = assets_.dir(asset->id);
    const fs::path source_glb = asset_dir / (rig_name + ".glb");
    const fs::path source_preview = asset_dir / "preview.png";
    std::error_code ec;
    if (!fs::is_regular_file(source_glb, ec) || ec) {
        fail_job("export_failed",
                 "preprocessed rig is missing: " + source_glb.string());
        return;
    }
    if (!fs::is_regular_file(source_preview, ec) || ec) {
        fail_job("export_failed",
                 "preprocessed preview is missing: " + source_preview.string());
        return;
    }

    const fs::path out_dir = fs::path(artifacts_dir_) / pending.id;
    fs::create_directories(out_dir, ec);
    if (ec) {
        fail_job("export_failed",
                 "failed to create artifacts directory: " + ec.message());
        return;
    }

    const int steps = mock_steps_ > 0 ? mock_steps_ : kDefaultUnimateMockSteps;
    for (int step = 1; step <= steps; ++step) {
        if (!wait_for_step(cancel, mock_delay_)) {
            mark_canceled();
            return;
        }
        const int stage_percent = step * 100 / steps;
        const int progress = step * 85 / steps;
        const std::string stage =
            stage_percent > 55 ? "animating" : "sampling";
        (void)store_.set_progress(pending.id, progress, stage);
        if (is_cancelled()) {
            mark_canceled();
            return;
        }
    }

    std::vector<Artifact> artifacts;
    const int repetitions = pending.plan.num_repetitions;
    for (int repetition = 0; repetition < repetitions; ++repetition) {
        if (is_cancelled()) {
            mark_canceled();
            return;
        }
        const std::string base = artifact_base(
            rig_name, pending.plan.prompt, repetition, repetitions);

        const fs::path glb_path = out_dir / (base + ".glb");
        fs::copy_file(source_glb, glb_path, fs::copy_options::overwrite_existing,
                      ec);
        if (ec) {
            fail_job("export_failed",
                     "failed to write " + glb_path.string() + ": " +
                         ec.message());
            return;
        }
        Artifact glb;
        glb.name = base + ".glb";
        glb.format = "glb";
        glb.path = glb_path.string();
        artifacts.push_back(std::move(glb));

        if (std::find(pending.plan.needed_formats.begin(),
                      pending.plan.needed_formats.end(), "fbx") !=
            pending.plan.needed_formats.end()) {
            const fs::path fbx_path = out_dir / (base + ".fbx");
            std::string write_error;
            if (!write_string_file(fbx_path, make_mock_fbx(), write_error)) {
                fail_job("export_failed", write_error);
                return;
            }
            Artifact fbx;
            fbx.name = base + ".fbx";
            fbx.format = "fbx";
            fbx.path = fbx_path.string();
            artifacts.push_back(std::move(fbx));
        }

        const fs::path png_path = out_dir / (base + ".png");
        fs::copy_file(source_preview, png_path,
                      fs::copy_options::overwrite_existing, ec);
        if (ec) {
            fail_job("export_failed",
                     "failed to write " + png_path.string() + ": " +
                         ec.message());
            return;
        }
        Artifact png;
        png.name = base + ".png";
        png.format = "png";
        png.path = png_path.string();
        artifacts.push_back(std::move(png));
    }

    if (is_cancelled()) {
        mark_canceled();
        return;
    }

    std::string validation_error;
    if (!validate_generated_artifacts(out_dir, pending.plan.needed_formats,
                                      artifacts, validation_error)) {
        fail_job("artifact_contract_violation", validation_error);
        return;
    }
    if (is_cancelled()) {
        mark_canceled();
        return;
    }
    if (!store_.complete(pending.id, std::move(artifacts))) {
        const auto current = store_.get(pending.id);
        if (current.has_value() && current->state == JobState::running) {
            mark_canceled();
        }
    }
}

} // namespace ol::adapters::unimateworker
