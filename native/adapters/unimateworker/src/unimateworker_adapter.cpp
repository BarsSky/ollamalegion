#include "ol/adapters/unimateworker/unimateworker_adapter.hpp"

#include "asset_http.hpp"
#include "job_http.hpp"

#include "ol/adapters/unimateworker/unimate_builtin_engine.hpp"

#include <boost/beast/http.hpp>

#include <string>
#include <string_view>
#include <utility>
#include <vector>

namespace ol::adapters::unimateworker {

namespace {

using json = nlohmann::json;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
namespace http = boost::beast::http;

bool ascii_space(char ch) {
    return ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' || ch == '\v' ||
           ch == '\f';
}

std::string trim_copy(std::string_view value) {
    std::size_t first = 0;
    while (first < value.size() && ascii_space(value[first])) {
        ++first;
    }
    std::size_t last = value.size();
    while (last > first && ascii_space(value[last - 1])) {
        --last;
    }
    return std::string{value.substr(first, last - first)};
}

bool equals_unknown_ignoring_case(std::string_view value) {
    constexpr std::string_view kUnknown = "unknown";
    if (value.size() != kUnknown.size()) {
        return false;
    }
    for (std::size_t i = 0; i < value.size(); ++i) {
        const auto ch = static_cast<unsigned char>(value[i]);
        const auto lower =
            (ch >= 'A' && ch <= 'Z') ? static_cast<unsigned char>(ch + ('a' - 'A')) : ch;
        if (lower != static_cast<unsigned char>(kUnknown[i])) {
            return false;
        }
    }
    return true;
}

// Go pkg/version.cleanStampR486: trim, and treat "unknown" as absent.
std::string clean_stamp(std::string value) {
    std::string trimmed = trim_copy(value);
    if (equals_unknown_ignoring_case(trimmed)) {
        return {};
    }
    return trimmed;
}

Response ok_json(const json& body) {
    Response response{http::status::ok, 11};
    response.set(http::field::content_type, "application/json; charset=utf-8");
    response.body() = body.dump();
    return response;
}

std::unique_ptr<ol::worker_runtime::RegistrationSession>
make_registration_session(const UnimateWorkerConfig& config) {
    const UnimateWorkerRegistrationConfig& reg = config.registration;
    const std::string base_url = trim_copy(reg.balancer_url);
    const std::string backend_id = trim_copy(reg.backend_id);
    const std::string advertise_host = trim_copy(reg.advertise_host);
    if (!reg.enabled || base_url.empty() || backend_id.empty() ||
        advertise_host.empty() || reg.advertise_port == 0) {
        return nullptr;
    }

    ol::worker_runtime::RegistrationSessionConfig session;
    session.endpoint.base_url = base_url;
    session.endpoint.api_token = reg.api_token;
    session.endpoint.timeout = reg.timeout;

    session.registration.id = backend_id;
    // Go cmd/unimateworker/registration.go sends the fixed service name, not
    // the backend id.
    session.registration.name = kWorkerName;
    session.registration.host = advertise_host;
    session.registration.port = reg.advertise_port;
    session.registration.port_field = "unimatePort";
    session.registration.backend_type = "unimate";
    session.registration.api_style = "openai-compatible";
    session.registration.labels = reg.labels;
    session.registration.extra =
        reg.extra.is_object() ? reg.extra : json::object();

    session.schedule.retry_interval = reg.retry_interval;
    session.schedule.max_attempts = reg.max_attempts;
    session.schedule.heartbeat_interval = reg.heartbeat_interval;

    // Go unimateworker: 409 is an idempotent success (the record already exists
    // or is auto-registered) and the worker never deletes its backend on stop.
    session.treat_conflict_as_done = true;
    session.unregister_on_stop = false;

    return std::make_unique<ol::worker_runtime::RegistrationSession>(
        std::move(session));
}

} // namespace

std::string UnimateWorkerVersion::build() const {
    const std::string clean_version = clean_stamp(version);
    const std::string clean_commit = clean_stamp(commit);
    const std::string clean_build_date = clean_stamp(build_date);

    std::vector<std::string> parts;
    if (!clean_commit.empty()) {
        parts.push_back("commit " + clean_commit);
    }
    if (!clean_build_date.empty()) {
        parts.push_back(clean_build_date);
    }

    const std::string label = clean_version.empty() ? std::string{"unknown"} : clean_version;
    if (parts.empty()) {
        return label;
    }
    std::string suffix;
    for (const auto& part : parts) {
        if (!suffix.empty()) {
            suffix += ", ";
        }
        suffix += part;
    }
    return label + " (" + suffix + ")";
}

json UnimateWorkerVersion::fields() const {
    json out = json::object();

    const std::string clean_commit = clean_stamp(commit);
    const std::string clean_build_date = clean_stamp(build_date);
    const std::string clean_version = clean_stamp(version);
    const std::string clean_commit_full = clean_stamp(commit_full);
    const std::string clean_commit_date = clean_stamp(commit_date);
    const std::string clean_author = clean_stamp(author);
    const std::string clean_image_tag = clean_stamp(image_tag);
    const std::string clean_service = clean_stamp(service);
    const std::string clean_llama_commit = clean_stamp(llama_commit);
    const std::string clean_llama_date = clean_stamp(llama_date);
    const std::string clean_rpc_proto = clean_stamp(rpc_proto);

    if (!clean_commit.empty()) {
        out["build_commit"] = clean_commit;
    }
    if (!clean_build_date.empty()) {
        out["build_date"] = clean_build_date;
    }
    if (!clean_version.empty()) {
        out["build_version"] = clean_version;
    }
    const std::string build_text = build();
    if (!build_text.empty() && build_text != "unknown") {
        out["build"] = build_text;
    }
    if (!clean_commit_full.empty()) {
        out["build_commit_full"] = clean_commit_full;
    }
    if (!clean_commit_date.empty()) {
        out["build_commit_date"] = clean_commit_date;
    }
    if (!clean_author.empty()) {
        out["build_author"] = clean_author;
    }
    if (!clean_image_tag.empty()) {
        out["build_image_tag"] = clean_image_tag;
    }
    if (!clean_service.empty()) {
        out["build_service"] = clean_service;
    }
    if (!clean_llama_commit.empty()) {
        out["llama_commit"] = clean_llama_commit;
    }
    if (!clean_llama_date.empty()) {
        out["llama_date"] = clean_llama_date;
    }
    if (!clean_rpc_proto.empty()) {
        out["rpc_proto"] = clean_rpc_proto;
    }
    // genapi.handleVersion adds "service" when About.Fields() did not have it.
    // Fields() never emits "service", so the cleaned service name is added
    // whenever it is non-empty.
    if (!clean_service.empty()) {
        out["service"] = clean_service;
    }
    return out;
}

UnimateWorkerAdapter::UnimateWorkerAdapter(UnimateWorkerConfig config)
    : config_(std::move(config)),
      assets_(config_.assets),
      jobs_(std::make_unique<UnimateJobService>(config_.jobs, assets_)) {
    registration_ = make_registration_session(config_);
}

UnimateWorkerAdapter::UnimateWorkerAdapter(UnimateWorkerConfig config,
                                           UnimateWorkerState) 
    : UnimateWorkerAdapter(std::move(config)) {}

std::string UnimateWorkerAdapter::name() const {
    return kWorkerName;
}

void UnimateWorkerAdapter::start() {
    assets_.start();
    jobs_->start();
    if (registration_) {
        registration_->start();
    }
}

void UnimateWorkerAdapter::stop() noexcept {
    if (registration_) {
        registration_->stop();
    }
    jobs_->stop();
    assets_.stop();
}

void UnimateWorkerAdapter::register_routes(ol::worker_runtime::Router& router,
                                           const ol::worker_runtime::ApiAuth& auth) {
    // genapi returns the nested envelope for unknown paths and unsupported
    // methods.
    router.set_error_format(ol::worker_runtime::RouterErrorFormat::genapi);
    // /health is public, matching genapi's pre-routing exception. The other
    // routes use the common ApiAuth wrapper, so an empty runtime token allows
    // requests exactly like the Go genapi dev mode.
    router.add_any("/health", [this](const Request& request) {
        return handle_health(request);
    });
    router.add_any("/api/version", auth.wrap([this](const Request& request) {
        return handle_version(request);
    }));
    router.add_any(config_.surface + "/capabilities", auth.wrap([this](const Request& request) {
        return handle_capabilities(request);
    }));

    // Rig asset surface, mounted like cmd/unimateworker's
    // mux.Handle("/api/unimate/assets", ...). Exact collection routes win over
    // the item prefix; the query string is ignored by the common router.
    const std::string assets_base = config_.surface + "/assets";
    const std::string assets_item_prefix = assets_base + "/";
    router.get(assets_base, auth.wrap([this](const Request& request) {
        return detail::handle_assets_collection(assets_, request);
    }));
    router.post(assets_base, auth.wrap([this](const Request& request) {
        return detail::handle_assets_collection(assets_, request);
    }));
    router.add_prefix(http::verb::get, assets_item_prefix,
                      auth.wrap([this, assets_base](const Request& request) {
                          return detail::handle_assets_get(assets_, assets_base, request);
                      }));
    router.add_prefix(http::verb::head, assets_item_prefix,
                      auth.wrap([this, assets_base](const Request& request) {
                          return detail::handle_assets_head(assets_, assets_base, request);
                      }));
    router.add_prefix(http::verb::post, assets_item_prefix,
                      auth.wrap([this, assets_base](const Request& request) {
                          return detail::handle_assets_post(assets_, assets_base, request);
                      }));
    router.add_prefix(http::verb::delete_, assets_item_prefix,
                      auth.wrap([this, assets_base](const Request& request) {
                          return detail::handle_assets_delete(assets_, assets_base, request);
                      }));

    // Built-in synthetic job surface, mounted like cmd/unimateworker's genapi
    // handler (/api/unimate/jobs) plus the artifact download surface.
    const std::string jobs_base = config_.surface + "/jobs";
    const std::string jobs_item_prefix = jobs_base + "/";
    const std::string artifacts_base = config_.surface + "/artifacts";
    const std::string artifacts_prefix = artifacts_base + "/";
    router.get(jobs_base, auth.wrap([this, jobs_base](const Request& request) {
        return detail::handle_jobs_collection(*jobs_, jobs_base, request);
    }));
    router.post(jobs_base, auth.wrap([this, jobs_base](const Request& request) {
        return detail::handle_jobs_collection(*jobs_, jobs_base, request);
    }));
    router.add_prefix(http::verb::get, jobs_item_prefix,
                      auth.wrap([this, jobs_base](const Request& request) {
                          return detail::handle_job_item_get(*jobs_, jobs_base,
                                                              request);
                      }));
    router.add_prefix(http::verb::delete_, jobs_item_prefix,
                      auth.wrap([this, jobs_base](const Request& request) {
                          return detail::handle_job_item_delete(*jobs_, jobs_base,
                                                                 request);
                      }));
    router.add_prefix(http::verb::get, artifacts_prefix,
                      auth.wrap([this, artifacts_base](const Request& request) {
                          return detail::handle_artifact_get(*jobs_, artifacts_base,
                                                              request);
                      }));
}

const UnimateWorkerConfig& UnimateWorkerAdapter::config() const noexcept {
    return config_;
}

UnimateWorkerCapabilities UnimateWorkerAdapter::capabilities() const {
    UnimateWorkerCapabilities caps;
    caps.surface = config_.surface;
    caps.kind = config_.kind;
    // Go main.go sets caps["version"] = version.Get().String().
    caps.version = config_.version.build();
    caps.source = kBuiltinUnimateSource;
    caps.cancel = "queued+running";
    caps.assets_count = static_cast<std::int64_t>(assets_.count());
    caps.max_assets = assets_.max_assets();
    caps.max_asset_mb = assets_.max_bytes() / (1024 * 1024);
    caps.max_active = jobs_->max_active();
    caps.vram_estimate_mb = builtin_unimate_max_vram_estimate_mb();
    caps.max_prompt_chars = jobs_->max_prompt_chars();
    caps.max_repetitions = jobs_->max_repetitions();
    caps.max_joint_count = jobs_->max_joint_count();
    caps.engines = builtin_unimate_engine_json();
    caps.formats = builtin_unimate_formats_json();
    return caps;
}

UnimateWorkerState UnimateWorkerAdapter::snapshot() const {
    UnimateWorkerState state;
    state.active_jobs = static_cast<std::int64_t>(jobs_->active());
    return state;
}

Response UnimateWorkerAdapter::handle_health(const Request&) const {
    // Go genapi: {"status":"ok","active": store.Active()}.
    return ok_json(json{
        {"status", "ok"},
        {"active", snapshot().active_jobs},
    });
}

Response UnimateWorkerAdapter::handle_version(const Request&) const {
    return ok_json(config_.version.fields());
}

Response UnimateWorkerAdapter::handle_capabilities(const Request&) const {
    const UnimateWorkerCapabilities caps = capabilities();
    // Mirror genapi.handleCapabilities plus Go main.go's surface/version/
    // cancel/limits and Registry.Capabilities() (built-in engine only).
    return ok_json(json{
        {"surface", caps.surface},
        {"kind", caps.kind},
        {"version", caps.version},
        {"source", caps.source},
        {"cancel", caps.cancel},
        {"engines", caps.engines},
        {"formats", caps.formats},
        {"assets", json{{"count", caps.assets_count}}},
        {"limits", json{
            {"maxActive", caps.max_active},
            {"vramEstimateMb", caps.vram_estimate_mb},
            {"maxPromptChars", caps.max_prompt_chars},
            {"maxAssetMb", caps.max_asset_mb},
            {"maxAssets", caps.max_assets},
            {"maxRepetitions", caps.max_repetitions},
            {"maxJointCount", caps.max_joint_count},
        }},
    });
}

} // namespace ol::adapters::unimateworker
