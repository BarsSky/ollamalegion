#include "ol/adapters/mediaworker/mediaworker_adapter.hpp"

#include "ol/adapters/mediaworker/media_artifact.hpp"

#include <boost/beast/http.hpp>
#include <nlohmann/json.hpp>

#include <cctype>
#include <filesystem>
#include <fstream>
#include <string_view>
#include <utility>

namespace ol::adapters::mediaworker {

namespace {

using json = nlohmann::json;
using ol::worker_runtime::Artifact;
using ol::worker_runtime::CancelResult;
using ol::worker_runtime::Job;
using ol::worker_runtime::JobStats;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
namespace http = boost::beast::http;
namespace fs = std::filesystem;

Response json_response(http::status status, const json& body) {
    Response response{status, 11};
    // genapi.writeJSON sets charset=utf-8; keep the worker JSON contract equal.
    response.set(http::field::content_type, "application/json; charset=utf-8");
    response.body() = body.dump();
    return response;
}

Response ok_json(const json& body) {
    return json_response(http::status::ok, body);
}

Response error_json(http::status status,
                    const std::string& code,
                    const std::string& message) {
    return json_response(status, json{
        {"error", {{"code", code}, {"message", message}}},
    });
}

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

std::string request_path(const Request& request) {
    const auto target = request.target();
    const auto query = target.find('?');
    const auto part = target.substr(0, query);
    return std::string{part.data(), part.size()};
}

std::string trim_slashes(std::string text) {
    std::size_t begin = 0;
    while (begin < text.size() && text[begin] == '/') {
        ++begin;
    }
    std::size_t end = text.size();
    while (end > begin && text[end - 1] == '/') {
        --end;
    }
    return text.substr(begin, end - begin);
}

int hex_value(char value) {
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

bool percent_decode(const std::string& input, std::string& output) {
    output.clear();
    output.reserve(input.size());
    for (std::size_t i = 0; i < input.size(); ++i) {
        const char current = input[i];
        if (current != '%') {
            output.push_back(current);
            continue;
        }
        if (i + 2 >= input.size()) {
            return false;
        }
        const int high = hex_value(input[i + 1]);
        const int low = hex_value(input[i + 2]);
        if (high < 0 || low < 0) {
            return false;
        }
        output.push_back(static_cast<char>((high << 4) | low));
        i += 2;
    }
    return true;
}

std::unique_ptr<ol::worker_runtime::RegistrationSession>
make_registration_session(const MediaWorkerConfig& config) {
    const MediaWorkerRegistrationConfig& reg = config.registration;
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
    // Go mediaworker always advertises the name "mediaworker" (unlike sdworker,
    // which uses the backend id) and publishes its own mediaPort field.
    session.registration.name = "mediaworker";
    session.registration.host = advertise_host;
    session.registration.port = reg.advertise_port;
    session.registration.port_field = "mediaPort";
    session.registration.backend_type = "media_gen";
    session.registration.api_style = "openai-compatible";
    session.registration.labels = reg.labels;
    session.registration.extra = reg.extra.is_object() ? reg.extra
                                                       : json::object();

    session.schedule.retry_interval = reg.retry_interval;
    session.schedule.heartbeat_interval = reg.heartbeat_interval;
    session.schedule.max_attempts = reg.max_attempts;

    // Go mediaworker policy: 409 means the record already exists and is an
    // idempotent success; a worker never removes its backend on shutdown
    // (liveness is the balancer's own /health polling).
    session.treat_conflict_as_done = true;
    session.unregister_on_stop = false;
    return std::make_unique<ol::worker_runtime::RegistrationSession>(
        std::move(session));
}

bool parse_job_id(const std::string& path, std::string& id) {
    constexpr char prefix[] = "/api/media/jobs/";
    const std::string_view prefix_view(prefix, sizeof(prefix) - 1);
    if (path.compare(0, prefix_view.size(), prefix_view.data(),
                     prefix_view.size()) != 0) {
        return false;
    }
    const std::string rest =
        trim_slashes(path.substr(prefix_view.size()));
    if (rest.empty() || rest.find('/') != std::string::npos) {
        return false;
    }
    id = rest;
    return true;
}

struct ParsedArtifactPath {
    bool ok = false;
    std::string job_id;
    std::string name;
    http::status error_status = http::status::not_found;
    std::string error_code;
    std::string error_message;
};

ParsedArtifactPath parse_artifact_path(const std::string& path) {
    ParsedArtifactPath out;
    constexpr char prefix[] = "/api/media/artifacts/";
    const std::string_view prefix_view(prefix, sizeof(prefix) - 1);
    if (path.compare(0, prefix_view.size(), prefix_view.data(),
                     prefix_view.size()) != 0) {
        out.error_status = http::status::not_found;
        out.error_code = "not_found";
        out.error_message = "unknown path";
        return out;
    }

    const std::string rest =
        trim_slashes(path.substr(prefix_view.size()));
    const auto slash = rest.find('/');
    if (slash == std::string::npos) {
        out.error_status = http::status::not_found;
        out.error_code = "not_found";
        out.error_message = "need /artifacts/{job}/{name}";
        return out;
    }

    const std::string raw_job = rest.substr(0, slash);
    const std::string raw_name = rest.substr(slash + 1);
    if (raw_job.empty() || raw_name.empty()) {
        out.error_status = http::status::not_found;
        out.error_code = "not_found";
        out.error_message = "need /artifacts/{job}/{name}";
        return out;
    }
    if (!percent_decode(raw_job, out.job_id) ||
        !percent_decode(raw_name, out.name)) {
        out.error_status = http::status::bad_request;
        out.error_code = "bad_artifact_name";
        out.error_message = "invalid percent-encoding in artifact path";
        return out;
    }
    // Go: path.Base(parts[1]) != parts[1] => 400 bad_artifact_name. Reject
    // decoded separators, dot segments and NUL as well; the actual filesystem
    // path is always taken from the job's artifact record, never from the URL.
    if (out.name.empty() || out.name == "." || out.name == ".." ||
        out.name.find('/') != std::string::npos ||
        out.name.find('\\') != std::string::npos ||
        out.name.find('\0') != std::string::npos) {
        out.error_status = http::status::bad_request;
        out.error_code = "bad_artifact_name";
        out.error_message = "artifact name must not contain a path";
        return out;
    }
    if (out.job_id.empty() || out.job_id == "." || out.job_id == ".." ||
        out.job_id.find('/') != std::string::npos ||
        out.job_id.find('\\') != std::string::npos ||
        out.job_id.find('\0') != std::string::npos) {
        out.error_status = http::status::not_found;
        out.error_code = "job_not_found";
        out.error_message = "job not found";
        return out;
    }
    out.ok = true;
    return out;
}

Response read_artifact_response(const Artifact& artifact) {
    std::error_code error;
    const fs::path path{artifact.path};
    if (!fs::is_regular_file(path, error)) {
        return error_json(http::status::gone, "artifact_missing",
                          "artifact file is missing");
    }
    const auto size = fs::file_size(path, error);
    if (error) {
        return error_json(http::status::gone, "artifact_missing",
                          "artifact file is missing");
    }
    std::ifstream input(path, std::ios::binary);
    if (!input) {
        return error_json(http::status::gone, "artifact_missing",
                          "artifact file is missing");
    }
    std::string body(static_cast<std::size_t>(size), '\0');
    if (size > 0) {
        input.read(body.data(), static_cast<std::streamsize>(size));
        if (!input) {
            return error_json(http::status::internal_server_error,
                              "artifact_read_failed",
                              "artifact file could not be read");
        }
    }
    Response response{http::status::ok, 11};
    response.set(http::field::content_type,
                 media_artifact_content_type(artifact.format));
    response.body() = std::move(body);
    return response;
}

} // namespace

MediaWorkerAdapter::MediaWorkerAdapter(MediaWorkerConfig config)
    : config_(std::move(config)),
      jobs_(std::make_unique<MediaJobService>(config_.jobs)) {
    registration_ = make_registration_session(config_);
}

std::string MediaWorkerAdapter::name() const {
    return "mediaworker";
}

void MediaWorkerAdapter::register_routes(ol::worker_runtime::Router& router,
                                         const ol::worker_runtime::ApiAuth& auth) {
    // genapi returns the nested envelope for unknown paths and unsupported
    // methods; adapter-owned errors already use the same shape.
    router.set_error_format(ol::worker_runtime::RouterErrorFormat::genapi);
    // /health stays public: the balancer and Docker HEALTHCHECK probe it
    // without the worker secret, matching genapi.ServeHTTP.
    router.add_any("/health", [this](const Request& request) {
        return handle_health(request);
    });

    router.add_any("/api/version", auth.wrap([this](const Request& request) {
        return handle_version(request);
    }));
    router.add_any("/api/media/capabilities", auth.wrap([this](const Request& request) {
        return handle_capabilities(request);
    }));

    router.get("/api/media/jobs", auth.wrap([this](const Request& request) {
        return handle_list_jobs(request);
    }));
    router.post("/api/media/jobs", auth.wrap([this](const Request& request) {
        return handle_create_job(request);
    }));
    router.add_prefix(http::verb::get, "/api/media/jobs/",
                      auth.wrap([this](const Request& request) {
                          return handle_get_job(request);
                      }));
    router.add_prefix(http::verb::delete_, "/api/media/jobs/",
                      auth.wrap([this](const Request& request) {
                          return handle_cancel_job(request);
                      }));
    router.add_prefix(http::verb::get, "/api/media/artifacts/",
                      auth.wrap([this](const Request& request) {
                          return handle_artifact(request);
                      }));
}

void MediaWorkerAdapter::start() {
    jobs_->start();
    if (registration_) {
        registration_->start();
    }
}

void MediaWorkerAdapter::stop() noexcept {
    jobs_->stop();
    if (registration_) {
        registration_->stop();
    }
}

const MediaWorkerConfig& MediaWorkerAdapter::config() const noexcept {
    return config_;
}

MediaWorkerState MediaWorkerAdapter::snapshot() const {
    MediaWorkerState state;
    state.active_jobs = static_cast<std::int64_t>(jobs_->active());
    return state;
}

MediaWorkerCapabilities MediaWorkerAdapter::capabilities() const {
    MediaWorkerCapabilities caps;
    caps.surface = kSurface;
    caps.kind = kKind;
    caps.version = config_.version;
    caps.source = kBuiltinSource;
    caps.cancel = "queued+running";
    caps.max_active = jobs_->max_active();
    caps.formats = builtin_media_enabled_formats();
    caps.vram_estimate_mb = builtin_media_max_vram_estimate_mb();
    caps.engines = builtin_media_engines_json();
    caps.format_table = media_kind_formats_json();
    return caps;
}

Response MediaWorkerAdapter::handle_health(const Request&) const {
    const MediaWorkerState state = snapshot();
    // genapi: {"status":"ok","active":Store.Active()}. Active counts queued +
    // running jobs from the common JobStore.
    return ok_json(json{
        {"status", "ok"},
        {"active", state.active_jobs},
    });
}

Response MediaWorkerAdapter::handle_version(const Request&) const {
    // Mirror genapi.handleVersion: start with pkg/version.About.Fields(), then
    // add "service" from About.Service when it is not already present. With
    // only service/version configured the honest Go-shaped response is
    // service, build_service, build_version and build. Commit/build-date and
    // other identity fields are omitted because no identity loader exists yet;
    // empty values are omitted instead of being reported as "unknown".
    json fields = json::object();
    if (!config_.service.empty()) {
        fields["service"] = config_.service;
        fields["build_service"] = config_.service;
    }
    if (!config_.version.empty()) {
        fields["build_version"] = config_.version;
        fields["build"] = config_.version;
    }
    return ok_json(fields);
}

Response MediaWorkerAdapter::handle_capabilities(const Request&) const {
    // cmd/mediaworker adds surface/kind/version/cancel/limits and spreads
    // registry.Capabilities() (source, engines, formats). The built-in engine
    // table is the only registry in this increment.
    const MediaWorkerCapabilities caps = capabilities();
    return ok_json(json{
        {"surface", caps.surface},
        {"kind", caps.kind},
        {"version", caps.version},
        {"source", caps.source},
        {"cancel", caps.cancel},
        {"engines", caps.engines},
        {"formats", caps.format_table},
        {"limits", json{
            {"maxActive", caps.max_active},
            {"formats", caps.formats},
            {"vramEstimateMb", caps.vram_estimate_mb},
        }},
    });
}

Response MediaWorkerAdapter::handle_create_job(const Request& request) {
    const MediaJobSubmitResult result = jobs_->submit(request.body());
    switch (result.error) {
        case MediaJobSubmitError::none: {
            Response response =
                json_response(http::status::accepted, job_to_json(result.job));
            response.set(http::field::location,
                         std::string(kSurface) + "/jobs/" + result.job.id);
            return response;
        }
        case MediaJobSubmitError::bad_json:
            return error_json(http::status::bad_request, "bad_json", result.message);
        case MediaJobSubmitError::bad_request:
            return error_json(http::status::bad_request, "bad_request", result.message);
        case MediaJobSubmitError::queue_full:
            return error_json(http::status::too_many_requests, "queue_full",
                              result.message);
        case MediaJobSubmitError::internal:
            return error_json(http::status::internal_server_error, "create_failed",
                              result.message);
    }
    return error_json(http::status::internal_server_error, "create_failed",
                      "unknown job submission error");
}

Response MediaWorkerAdapter::handle_list_jobs(const Request&) const {
    json jobs = json::array();
    for (const auto& job : jobs_->list()) {
        jobs.push_back(job_to_json(job));
    }
    const std::size_t count = jobs.size();
    const JobStats stats = jobs_->stats();
    const json stats_json{
        {"total", stats.total},
        {"queued", stats.queued},
        {"running", stats.running},
        {"completed", stats.completed},
        {"failed", stats.failed},
        {"canceled", stats.canceled},
    };
    return ok_json(json{
        {"jobs", std::move(jobs)},
        {"count", count},
        {"stats", stats_json},
    });
}

Response MediaWorkerAdapter::handle_get_job(const Request& request) const {
    std::string id;
    if (!parse_job_id(request_path(request), id)) {
        return error_json(http::status::not_found, "not_found",
                          "need /jobs/{id}");
    }
    const auto job = jobs_->get(id);
    if (!job) {
        return error_json(http::status::not_found, "job_not_found",
                          "job not found");
    }
    return ok_json(job_to_json(*job));
}

Response MediaWorkerAdapter::handle_cancel_job(const Request& request) {
    std::string id;
    if (!parse_job_id(request_path(request), id)) {
        return error_json(http::status::not_found, "not_found",
                          "need /jobs/{id}");
    }
    const CancelResult result = jobs_->cancel(id);
    switch (result) {
        case CancelResult::not_found:
            return error_json(http::status::not_found, "job_not_found",
                              "job not found");
        case CancelResult::already_finished:
            return error_json(http::status::conflict, "job_finished",
                              "job is already finished");
        case CancelResult::canceled:
        case CancelResult::cancel_requested: {
            const auto job = jobs_->get(id);
            if (!job) {
                return error_json(http::status::not_found, "job_not_found",
                                  "job not found");
            }
            return ok_json(job_to_json(*job));
        }
    }
    return error_json(http::status::internal_server_error, "cancel_failed",
                      "failed to cancel job");
}

Response MediaWorkerAdapter::handle_artifact(const Request& request) const {
    const ParsedArtifactPath parsed = parse_artifact_path(request_path(request));
    if (!parsed.ok) {
        return error_json(parsed.error_status, parsed.error_code,
                          parsed.error_message);
    }

    const MediaArtifactLookup lookup =
        jobs_->lookup_artifact(parsed.job_id, parsed.name);
    switch (lookup.status) {
        case MediaArtifactLookup::Status::job_not_found:
            return error_json(http::status::not_found, "job_not_found",
                              "job not found");
        case MediaArtifactLookup::Status::not_found:
            return error_json(http::status::not_found, "artifact_not_found",
                              "artifact not found in job");
        case MediaArtifactLookup::Status::found:
            return read_artifact_response(lookup.artifact);
    }
    return error_json(http::status::internal_server_error, "artifact_failed",
                      "unknown artifact lookup status");
}

} // namespace ol::adapters::mediaworker
