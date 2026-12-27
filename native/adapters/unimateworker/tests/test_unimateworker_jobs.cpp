#include "ol/adapters/unimateworker/unimateworker_adapter.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

#include <algorithm>
#include <atomic>
#include <chrono>
#include <cstdint>
#include <cstdlib>
#include <filesystem>
#include <fstream>
#include <functional>
#include <iostream>
#include <memory>
#include <random>
#include <string>
#include <string_view>
#include <thread>
#include <utility>
#include <vector>

namespace asio = boost::asio;
namespace beast = boost::beast;
namespace http = beast::http;
using tcp = asio::ip::tcp;

namespace {

using json = nlohmann::json;

using ol::adapters::unimateworker::UnimateJobConfig;
using ol::adapters::unimateworker::UnimateWorkerAdapter;
using ol::adapters::unimateworker::UnimateWorkerConfig;
using ol::adapters::unimateworker::make_api_auth;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::WorkerRuntime;

constexpr char kToken[] = "jobs-secret-token";
constexpr char kBoundary[] = "----OlUnimateJobsBoundary7MA4YWxkTrZu0gW";

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

void check(bool condition, const std::string& why) {
    if (!condition) {
        fail(why);
    }
}

bool wait_until(const std::function<bool()>& condition,
                std::chrono::milliseconds timeout =
                    std::chrono::milliseconds{10000}) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    while (std::chrono::steady_clock::now() < deadline) {
        if (condition()) {
            return true;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{3});
    }
    return condition();
}

class TempDir {
public:
    TempDir() {
        std::error_code ec;
        auto base = std::filesystem::temp_directory_path(ec);
        if (ec) {
            base = std::filesystem::current_path();
        }
        const auto stamp =
            std::chrono::steady_clock::now().time_since_epoch().count();
        path_ = base / ("ol_unimateworker_jobs_test_" +
                        std::to_string(std::random_device{}()) + "_" +
                        std::to_string(stamp));
    }

    ~TempDir() {
        std::error_code ignored;
        std::filesystem::remove_all(path_, ignored);
    }

    TempDir(const TempDir&) = delete;
    TempDir& operator=(const TempDir&) = delete;

    const std::filesystem::path& path() const noexcept {
        return path_;
    }

private:
    std::filesystem::path path_;
};

json parse_json(const Response& response, const std::string& what) {
    try {
        return json::parse(response.body());
    } catch (const std::exception& error) {
        fail(what + ": response body is not valid JSON: " + error.what());
    }
}

Response client_request(
    std::uint16_t port,
    http::verb method,
    const std::string& target,
    const std::vector<std::pair<std::string, std::string>>& headers = {},
    const std::string& body = {}) {
    asio::io_context io;
    tcp::resolver resolver(io);
    tcp::socket socket(io);
    const auto endpoints = resolver.resolve("127.0.0.1", std::to_string(port));
    asio::connect(socket, endpoints);

    http::request<http::string_body> request{method, target, 11};
    request.set(http::field::host, "127.0.0.1");
    for (const auto& header : headers) {
        request.set(header.first, header.second);
    }
    if (!body.empty()) {
        request.body() = body;
        request.prepare_payload();
    }
    request.keep_alive(false);
    http::write(socket, request);

    beast::flat_buffer buffer;
    http::response<http::string_body> response;
    http::read(socket, buffer, response);
    boost::system::error_code ignored;
    socket.shutdown(tcp::socket::shutdown_both, ignored);
    return response;
}

void append_u32_le(std::string& out, std::uint32_t value) {
    out.push_back(static_cast<char>(value & 0xFF));
    out.push_back(static_cast<char>((value >> 8) & 0xFF));
    out.push_back(static_cast<char>((value >> 16) & 0xFF));
    out.push_back(static_cast<char>((value >> 24) & 0xFF));
}

json rig_document() {
    return json::parse(R"json({
        "asset": {"version": "2.0"},
        "scene": 0,
        "scenes": [{"nodes": [0, 1]}],
        "nodes": [{"name": "Left Thigh"}, {"name": "Right Thigh"}],
        "skins": [{"joints": [0, 1]}]
    })json");
}

std::string make_glb(const json& document) {
    std::string json_text = document.dump();
    while (json_text.size() % 4 != 0) {
        json_text.push_back(' ');
    }
    std::string out;
    append_u32_le(out, 0x46546C67u);
    append_u32_le(out, 2);
    append_u32_le(out, static_cast<std::uint32_t>(12 + 8 + json_text.size()));
    append_u32_le(out, static_cast<std::uint32_t>(json_text.size()));
    append_u32_le(out, 0x4E4F534Au);
    out += json_text;
    return out;
}

std::string multipart_body(const std::string& filename, std::string_view data) {
    std::string body = "--" + std::string{kBoundary} + "\r\n";
    body += "Content-Disposition: form-data; name=\"file\"; filename=\"" +
            filename + "\"\r\n";
    body += "Content-Type: application/octet-stream\r\n\r\n";
    body.append(data.data(), data.size());
    body += "\r\n--" + std::string{kBoundary} + "--\r\n";
    return body;
}

std::string multipart_content_type() {
    return std::string{"multipart/form-data; boundary="} + kBoundary;
}

Response upload_file(std::uint16_t port, const std::string& filename,
                     std::string_view data) {
    return client_request(
        port, http::verb::post, "/api/unimate/assets",
        {{"X-API-Token", kToken}, {"Content-Type", multipart_content_type()}},
        multipart_body(filename, data));
}

Response preprocess_asset(std::uint16_t port, const std::string& id) {
    return client_request(
        port, http::verb::post, "/api/unimate/assets/" + id + "/preprocess",
        {{"X-API-Token", kToken}, {"Content-Type", "application/json"}}, "{}");
}

class RunningRuntime {
public:
    explicit RunningRuntime(const UnimateWorkerConfig& config)
        : adapter_(std::make_unique<UnimateWorkerAdapter>(config)),
          adapter_ptr_(adapter_.get()),
          runtime_(io_, HttpServerOptions{"127.0.0.1", 0, 8 * 1024 * 1024},
                   make_api_auth(kToken), std::move(adapter_)) {
        runtime_.start();
        port_ = runtime_.port();
        thread_ = std::thread([this] { io_.run(); });
    }

    ~RunningRuntime() {
        stop();
    }

    RunningRuntime(const RunningRuntime&) = delete;
    RunningRuntime& operator=(const RunningRuntime&) = delete;

    void stop() {
        if (stopped_) {
            return;
        }
        stopped_ = true;
        runtime_.stop();
        io_.stop();
        if (thread_.joinable()) {
            thread_.join();
        }
    }

    std::uint16_t port() const noexcept {
        return port_;
    }

    const UnimateWorkerAdapter& adapter() const {
        return *adapter_ptr_;
    }

private:
    asio::io_context io_;
    std::unique_ptr<UnimateWorkerAdapter> adapter_;
    UnimateWorkerAdapter* adapter_ptr_ = nullptr;
    WorkerRuntime runtime_;
    std::thread thread_;
    std::uint16_t port_ = 0;
    bool stopped_ = false;
};

UnimateWorkerConfig make_config(const TempDir& dir,
                                std::size_t max_active = 4,
                                int mock_steps = 1,
                                std::chrono::milliseconds mock_delay =
                                    std::chrono::milliseconds{1},
                                std::size_t worker_threads = 0) {
    UnimateWorkerConfig config;
    config.assets.assets_dir = (dir.path() / "assets").string();
    config.assets.mock_preprocess_delay = std::chrono::milliseconds{0};
    config.jobs.max_active = max_active;
    config.jobs.artifacts_dir = (dir.path() / "artifacts").string();
    config.jobs.mock_steps = mock_steps;
    config.jobs.mock_delay = mock_delay;
    config.jobs.worker_threads = worker_threads;
    return config;
}

Response post_job(std::uint16_t port, const json& body) {
    return client_request(
        port, http::verb::post, "/api/unimate/jobs",
        {{"X-API-Token", kToken}, {"Content-Type", "application/json"}},
        body.dump());
}

Response post_job_raw(std::uint16_t port, const std::string& body) {
    return client_request(
        port, http::verb::post, "/api/unimate/jobs",
        {{"X-API-Token", kToken}, {"Content-Type", "application/json"}}, body);
}

json fetch_job(std::uint16_t port, const std::string& id) {
    const Response response = client_request(
        port, http::verb::get, "/api/unimate/jobs/" + id,
        {{"X-API-Token", kToken}});
    check(response.result() == http::status::ok,
          "GET /api/unimate/jobs/{id} must return 200: " + response.body());
    return parse_json(response, "GET /api/unimate/jobs/{id}");
}

json wait_job_until(std::uint16_t port, const std::string& id,
                    const std::function<bool(const json&)>& predicate,
                    const std::string& what) {
    json latest;
    const bool reached = wait_until([&] {
        latest = fetch_job(port, id);
        return predicate(latest);
    });
    if (!reached) {
        fail("job " + id + " did not satisfy '" + what + "', last: " +
             latest.dump());
    }
    return latest;
}

json wait_job_status(std::uint16_t port, const std::string& id,
                     const std::string& status) {
    return wait_job_until(
        port, id,
        [&status](const json& job) {
            return job.value("status", "") == status;
        },
        "status=" + status);
}

std::int64_t fetch_active(std::uint16_t port) {
    const Response response = client_request(port, http::verb::get, "/health");
    check(response.result() == http::status::ok, "health must return 200");
    return parse_json(response, "health").at("active").get<std::int64_t>();
}

void check_unauthorized(const Response& response, const std::string& what) {
    check(response.result() == http::status::unauthorized, what + " must be 401");
    const json body = parse_json(response, what);
    check(body.at("error").at("code") == "unauthorized",
          what + " must use the nested genapi 401 envelope");
}

json check_error(const Response& response, http::status status,
                 const std::string& code, const std::string& what) {
    check(response.result() == status,
          what + " must return status " +
              std::to_string(static_cast<int>(status)) + ": " + response.body());
    json body = parse_json(response, what);
    check(body.at("error").at("code") == code,
          what + " must return error code " + code + ": " + response.body());
    return body;
}

void check_capabilities(const json& caps, std::int64_t expected_assets,
                        std::size_t expected_max_active) {
    check(caps.at("surface") == "/api/unimate", "capabilities.surface");
    check(caps.at("kind") == "unimate", "capabilities.kind");
    check(caps.at("version") == "0.1.0-native-skeleton",
          "capabilities.version");
    check(caps.at("source") == "builtin", "capabilities.source");
    check(caps.at("cancel") == "queued+running", "capabilities.cancel");
    check(caps.at("formats").at("motion") ==
              json::array({"glb", "fbx", "png"}),
          "capabilities.formats.motion");
    const json& engines = caps.at("engines");
    check(engines.is_array() && engines.size() == 1,
          "capabilities.engines must contain one built-in engine");
    const json& engine = engines.at(0);
    check(engine.at("id") == "mock-unimate", "engine id");
    check(engine.at("kind") == "motion", "engine kind");
    check(engine.at("protocol") == "builtin_mock", "engine protocol");
    check(engine.at("status") == "ready", "engine status");
    check(engine.at("cancelGenerating") == true, "engine cancelGenerating");
    check(engine.at("lifecycle") == false, "engine lifecycle");
    check(engine.at("models").size() == 1, "engine model count");
    const json& model = engine.at("models").at(0);
    check(model.at("id") == "mock-walk", "model id");
    check(model.at("formats") == json::array({"glb", "fbx", "png"}),
          "model formats");
    check(model.at("vramEstimateMb") == 256, "model vramEstimateMb");
    check(model.at("maxFrames") == 60 && model.at("frames") == 60,
          "model frames");
    check(model.at("fps") == 30, "model fps");
    check(model.at("license") == "MIT (mock)", "model license");
    check(model.at("default") == true, "model default");
    check(model.at("install").at("ready") == true, "model install");
    check(caps.at("assets").at("count") == expected_assets,
          "capabilities.assets.count");
    const json& limits = caps.at("limits");
    check(limits.at("maxActive") == expected_max_active,
          "limits.maxActive must come from job config");
    check(limits.at("vramEstimateMb") == 256, "limits.vramEstimateMb");
    check(limits.at("maxPromptChars") == 300, "limits.maxPromptChars");
    check(limits.at("maxAssetMb") == 150, "limits.maxAssetMb");
    check(limits.at("maxAssets") == 32, "limits.maxAssets");
    check(limits.at("maxRepetitions") == 4, "limits.maxRepetitions");
    check(limits.at("maxJointCount") == 70, "limits.maxJointCount");
}

std::string create_preprocessed_asset(std::uint16_t port,
                                      const std::string& glb) {
    const Response upload = upload_file(port, "humanoid.glb", glb);
    check(upload.result() == http::status::created,
          "asset upload must return 201: " + upload.body());
    const std::string id = parse_json(upload, "asset upload").at("id");
    const Response preprocess = preprocess_asset(port, id);
    check(preprocess.result() == http::status::ok,
          "asset preprocess must return 200: " + preprocess.body());
    check(parse_json(preprocess, "asset preprocess").at("status") ==
              "preprocessed",
          "asset must be preprocessed before job tests");
    return id;
}

void check_artifact_names(const json& job) {
    const auto& artifacts = job.at("artifacts");
    check(artifacts.size() == 6, "glb+fbx with two reps must have 6 artifacts");
    std::vector<std::string> names;
    for (const auto& artifact : artifacts) {
        names.push_back(artifact.at("name").get<std::string>());
        check(artifact.at("bytes").is_number_integer() &&
                  artifact.at("bytes").get<std::int64_t>() > 0,
              "artifact bytes must be positive");
        check(!artifact.contains("path"), "artifact path must not be serialized");
    }
    const std::vector<std::string> expected = {
        "humanoid-walks-forward-rep1.glb",
        "humanoid-walks-forward-rep1.fbx",
        "humanoid-walks-forward-rep1.png",
        "humanoid-walks-forward-rep2.glb",
        "humanoid-walks-forward-rep2.fbx",
        "humanoid-walks-forward-rep2.png",
    };
    check(names == expected, "artifact names/order: " + json(names).dump());
    int glb = 0;
    int fbx = 0;
    int png = 0;
    for (const auto& artifact : artifacts) {
        const std::string format = artifact.at("format");
        if (format == "glb") {
            ++glb;
        } else if (format == "fbx") {
            ++fbx;
        } else if (format == "png") {
            ++png;
        }
    }
    check(glb == 2 && fbx == 2 && png == 2,
          "artifact formats must be 2 glb + 2 fbx + 2 png");
}

// ---------------------------------------------------------------------------

void test_capabilities_health_and_job_auth() {
    const UnimateJobConfig defaults;
    check(defaults.max_active == 4, "default max_active must be 4");
    check(defaults.artifacts_dir == "./data/unimate",
          "default artifacts_dir must be ./data/unimate");
    check(defaults.mock_steps == 4, "default mock_steps must be 4");
    check(defaults.mock_delay == std::chrono::milliseconds{40},
          "default mock_delay must be 40 ms");
    check(defaults.worker_threads == 0,
          "default worker_threads must be 0 (auto = max_active)");
    check(defaults.max_prompt_chars == 300, "default max_prompt_chars must be 300");
    check(defaults.max_repetitions == 4, "default max_repetitions must be 4");
    check(defaults.max_joint_count == 70, "default max_joint_count must be 70");

    TempDir dir;
    UnimateWorkerConfig config = make_config(dir, 3, 2, std::chrono::milliseconds{1}, 2);
    RunningRuntime server(config);
    const std::uint16_t port = server.port();

    const Response health = client_request(port, http::verb::get, "/health");
    check(health.result() == http::status::ok,
          "health must be public even with a token");
    const json health_body = parse_json(health, "health");
    check(health_body.size() == 2 && health_body.at("status") == "ok",
          "health must expose status/active");
    check(health_body.at("active") == 0,
          "health.active must be 0 before jobs");

    check_unauthorized(client_request(port, http::verb::get,
                                      "/api/unimate/capabilities"),
                       "capabilities without token");
    check_unauthorized(client_request(port, http::verb::get, "/api/unimate/jobs"),
                       "jobs list without token");
    check_unauthorized(client_request(port, http::verb::post, "/api/unimate/jobs",
                                     {}, "{}"),
                       "jobs create without token");
    check_unauthorized(
        client_request(port, http::verb::get, "/api/unimate/jobs/job-missing"),
        "job get without token");

    const Response caps_response = client_request(
        port, http::verb::get, "/api/unimate/capabilities",
        {{"X-API-Token", kToken}});
    check(caps_response.result() == http::status::ok,
          "capabilities with token must return 200");
    check(caps_response.body().find(kToken) == std::string::npos,
          "capabilities must not leak the token");
    const json caps = parse_json(caps_response, "capabilities");
    check_capabilities(caps, 0, 3);

    const Response list = client_request(
        port, http::verb::get, "/api/unimate/jobs",
        {{"X-API-Token", kToken}});
    check(list.result() == http::status::ok, "empty job list must return 200");
    check(list.body().find(kToken) == std::string::npos,
          "job list must not leak the token");
    const json list_body = parse_json(list, "empty job list");
    check(list_body.at("jobs").is_array() && list_body.at("jobs").empty(),
          "empty job list");
    check(list_body.at("count") == 0, "empty job count");
    check(list_body.at("stats").at("total") == 0, "empty job stats.total");
    check(list_body.at("stats").at("queued") == 0, "empty job stats.queued");
    check(list_body.at("stats").at("running") == 0, "empty job stats.running");
    check(list_body.at("stats").at("completed") == 0,
          "empty job stats.completed");
    check(list_body.at("stats").at("failed") == 0, "empty job stats.failed");
    check(list_body.at("stats").at("canceled") == 0,
          "empty job stats.canceled");
}

void test_job_flow_and_artifacts() {
    TempDir dir;
    UnimateWorkerConfig config =
        make_config(dir, 4, 3, std::chrono::milliseconds{2}, 2);
    RunningRuntime server(config);
    const std::uint16_t port = server.port();
    const std::string glb = make_glb(rig_document());
    const std::string asset_id = create_preprocessed_asset(port, glb);

    const json body{
        {"assetId", asset_id},
        {"prompt", "An object walks forward."},
        {"format", "glb+fbx"},
        {"seed", 42},
        {"cfgScale", 3.0},
        {"numRepetitions", 2},
    };
    const Response created = post_job(port, body);
    check(created.result() == http::status::accepted,
          "POST job must return 202: " + created.body());
    check(std::string(created[http::field::content_type]) ==
              "application/json; charset=utf-8",
          "POST job must return JSON");
    const json card = parse_json(created, "POST job");
    check(card.at("status") == "queued", "created job status");
    check(card.at("stage") == "queued", "created job stage");
    check(card.at("progress") == 0, "created job progress");
    check(card.at("assetId") == asset_id, "card.assetId");
    check(card.at("assetName") == "humanoid", "card.assetName");
    check(card.at("model") == "mock-walk", "card.model");
    check(card.at("engine") == "mock-unimate", "card.engine");
    check(card.at("prompt") == "An object walks forward.", "card.prompt");
    check(card.at("params").at("numRepetitions") == 2, "params.numRepetitions");
    check(card.at("params").at("seed") == 42, "params.seed");
    check(card.at("params").at("cfgScale") == 3.0, "params.cfgScale");
    check(card.at("params").at("format") == "glb+fbx", "params.format");
    check(card.at("startedAt").is_null(), "queued startedAt must be null");
    check(card.at("finishedAt").is_null(), "queued finishedAt must be null");
    check(card.at("durationMs").is_null(), "queued durationMs must be null");
    check(card.at("error").is_null(), "queued error must be null");
    check(card.at("artifacts").is_array() && card.at("artifacts").empty(),
          "queued artifacts must be empty");
    check(created.body().find(kToken) == std::string::npos,
          "POST job response must not leak the token");
    const std::string id = card.at("id").get<std::string>();
    check(id.rfind("job-", 0) == 0, "job id must start with job-");
    check(std::string(created[http::field::location]) ==
              "/api/unimate/jobs/" + id,
          "Location header must point to the created job");

    const json done = wait_job_status(port, id, "done");
    check(done.at("stage") == "animating", "completed stage must be animating");
    check(done.at("progress") == 100, "completed progress must be 100");
    check(done.at("error").is_null(), "completed error must be null");
    check(done.at("startedAt").is_string() && done.at("finishedAt").is_string(),
          "completed job must have timestamps");
    check(done.at("durationMs").is_number_integer(),
          "completed job must have durationMs");
    check(fetch_active(port) == 0,
          "health.active must return to 0 after completion");
    check(!done.contains("kind"), "unimate card must not expose internal kind");
    check(!done.contains("state"), "unimate card must not expose internal state");
    check_artifact_names(done);
    check(done.dump().find(kToken) == std::string::npos,
          "completed job must not leak the token");

    const std::filesystem::path out_dir =
        dir.path() / "artifacts" / id;
    for (const auto& artifact : done.at("artifacts")) {
        const std::filesystem::path path =
            out_dir / artifact.at("name").get<std::string>();
        check(std::filesystem::is_regular_file(path),
              "artifact file must exist on disk: " + path.string());
        check(std::filesystem::file_size(path) ==
                  static_cast<std::uintmax_t>(
                      artifact.at("bytes").get<std::int64_t>()),
              "artifact bytes must match disk size");
    }

    const json glb_artifact = done.at("artifacts").at(0);
    const std::string glb_name = glb_artifact.at("name");
    Response glb_download = client_request(
        port, http::verb::get,
        "/api/unimate/artifacts/" + id + "/" + glb_name,
        {{"X-API-Token", kToken}});
    if (glb_download.result() != http::status::ok) {
        fail("GLB artifact download must return 200, got " +
             std::to_string(static_cast<int>(glb_download.result())) + ": " +
             glb_download.body());
    }
    check(std::string(glb_download[http::field::content_type]) ==
              "model/gltf-binary",
          "GLB artifact content type");
    check(std::string(glb_download[http::field::content_length]) ==
              std::to_string(glb_download.body().size()),
          "GLB artifact Content-Length");
    check(glb_download.body().size() >= 12 &&
              glb_download.body().compare(0, 4, "glTF") == 0,
          "GLB artifact must start with glTF magic");
    const std::uint32_t glb_version =
        static_cast<std::uint32_t>(
            static_cast<unsigned char>(glb_download.body()[4])) |
        (static_cast<std::uint32_t>(
             static_cast<unsigned char>(glb_download.body()[5]))
         << 8) |
        (static_cast<std::uint32_t>(
             static_cast<unsigned char>(glb_download.body()[6]))
         << 16) |
        (static_cast<std::uint32_t>(
             static_cast<unsigned char>(glb_download.body()[7]))
         << 24);
    check(glb_version == 2, "GLB artifact version must be 2");
    check(std::string(glb_download[http::field::content_length]) ==
              std::to_string(glb_download.body().size()),
          "GLB artifact Content-Length");

    const json fbx_artifact = done.at("artifacts").at(1);
    Response fbx_download = client_request(
        port, http::verb::get,
        "/api/unimate/artifacts/" + id + "/" +
            fbx_artifact.at("name").get<std::string>(),
        {{"X-API-Token", kToken}});
    check(fbx_download.result() == http::status::ok,
          "FBX artifact download must return 200");
    check(std::string(fbx_download[http::field::content_type]) ==
              "application/octet-stream",
          "FBX artifact content type");
    check(fbx_download.body().rfind("; FBX", 0) == 0 ||
              fbx_download.body().find("FBXHeaderExtension") !=
                  std::string::npos,
          "FBX artifact must look like FBX");

    const json png_artifact = done.at("artifacts").at(2);
    Response png_download = client_request(
        port, http::verb::get,
        "/api/unimate/artifacts/" + id + "/" +
            png_artifact.at("name").get<std::string>(),
        {{"X-API-Token", kToken}});
    check(png_download.result() == http::status::ok,
          "PNG artifact download must return 200");
    check(std::string(png_download[http::field::content_type]) == "image/png",
          "PNG artifact content type");
    const std::string png_signature("\x89PNG\r\n\x1a\n", 8);
    check(png_download.body().size() >= 8 &&
              png_download.body().compare(0, 8, png_signature) == 0,
          "PNG artifact signature");

    check_unauthorized(
        client_request(port, http::verb::get,
                       "/api/unimate/artifacts/" + id + "/" + glb_name),
        "artifact without token");
    check_error(client_request(port, http::verb::get,
                               "/api/unimate/artifacts/" + id + "/nope.glb",
                               {{"X-API-Token", kToken}}),
                http::status::not_found, "artifact_not_found",
                "unknown artifact");
    check_error(client_request(port, http::verb::get,
                               "/api/unimate/artifacts/job-missing/" + glb_name,
                               {{"X-API-Token", kToken}}),
                http::status::not_found, "job_not_found",
                "artifact for missing job");
    check_error(client_request(port, http::verb::get,
                               "/api/unimate/artifacts/" + id + "/..%2Fasset.json",
                               {{"X-API-Token", kToken}}),
                http::status::bad_request, "bad_artifact_name",
                "artifact traversal");

    // List/filter/stats and newest-first ordering.
    const Response list = client_request(
        port, http::verb::get, "/api/unimate/jobs",
        {{"X-API-Token", kToken}});
    check(list.result() == http::status::ok, "job list");
    const json list_body = parse_json(list, "job list");
    check(list_body.at("jobs").size() == 1, "list must contain one job");
    check(list_body.at("count") == 1, "list count");
    check(list_body.at("jobs").at(0).at("id") == id, "list job id");
    check(list_body.at("stats").at("total") == 1, "stats.total");
    check(list_body.at("stats").at("completed") == 1, "stats.completed");
    const Response filtered = client_request(
        port, http::verb::get, "/api/unimate/jobs?status=done",
        {{"X-API-Token", kToken}});
    const json filtered_body = parse_json(filtered, "filtered job list");
    check(filtered_body.at("count") == 1,
          "?status=done must select the completed job");
    const Response running_filter = client_request(
        port, http::verb::get, "/api/unimate/jobs?status=running",
        {{"X-API-Token", kToken}});
    check(parse_json(running_filter, "running filter").at("count") == 0,
          "?status=running must be empty");

    // Default format glb: only GLB + PNG, no FBX.
    const json glb_only_body{
        {"assetId", asset_id},
        {"prompt", "An object runs forward."},
    };
    const Response glb_only_created = post_job(port, glb_only_body);
    check(glb_only_created.result() == http::status::accepted,
          "glb-only job must return 202");
    const json glb_only_card = parse_json(glb_only_created, "glb-only job");
    const std::string glb_only_id = glb_only_card.at("id");
    check(glb_only_card.at("params").at("format") == "glb",
          "default format must normalize to glb");
    check(glb_only_card.at("params").at("numRepetitions") == 1,
          "default numRepetitions must be 1");
    check(glb_only_card.at("params").at("seed") == 0,
          "default seed must be 0");
    check(glb_only_card.at("params").at("cfgScale") == 3.0,
          "default cfgScale must be 3");
    const json glb_only_done = wait_job_status(port, glb_only_id, "done");
    check(glb_only_done.at("artifacts").size() == 2,
          "glb-only job must have glb + png artifacts");
    check(glb_only_done.at("artifacts").at(0).at("name") ==
              "humanoid-runs-forward.glb",
          "glb-only artifact name");
    check(glb_only_done.at("artifacts").at(1).at("name") ==
              "humanoid-runs-forward.png",
          "glb-only preview name");

    const Response list_two = client_request(
        port, http::verb::get, "/api/unimate/jobs",
        {{"X-API-Token", kToken}});
    const json list_two_body = parse_json(list_two, "two-job list");
    check(list_two_body.at("count") == 2, "two-job list count");
    check(list_two_body.at("jobs").at(0).at("id") == glb_only_id,
          "list must be newest first");
    check(list_two_body.at("stats").at("completed") == 2,
          "two completed jobs");

    check_error(client_request(port, http::verb::delete_,
                               "/api/unimate/jobs/" + id,
                               {{"X-API-Token", kToken}}),
                http::status::conflict, "job_finished",
                "cancel a completed job");

    // A recorded but missing artifact file is 410 artifact_missing.
    const std::filesystem::path png_path =
        out_dir / png_artifact.at("name").get<std::string>();
    std::error_code ignored;
    std::filesystem::remove(png_path, ignored);
    check_error(client_request(port, http::verb::get,
                               "/api/unimate/artifacts/" + id + "/" +
                                   png_artifact.at("name").get<std::string>(),
                               {{"X-API-Token", kToken}}),
                http::status::gone, "artifact_missing",
                "missing artifact file");

    server.stop();
}

void test_auto_preprocess_and_validation() {
    TempDir dir;
    UnimateWorkerConfig config =
        make_config(dir, 8, 1, std::chrono::milliseconds{1}, 4);
    config.assets.mock_preprocess_delay = std::chrono::milliseconds{200};
    RunningRuntime server(config);
    const std::uint16_t port = server.port();
    const std::string glb = make_glb(rig_document());

    const Response upload = upload_file(port, "humanoid.glb", glb);
    check(upload.result() == http::status::created, "upload-only asset");
    const std::string asset_id =
        parse_json(upload, "upload-only asset").at("id");
    const json base_body{{"assetId", asset_id}, {"prompt", "An object walks."}};

    const Response not_preprocessed = post_job(port, base_body);
    check_error(not_preprocessed, http::status::conflict,
                "asset_not_preprocessed", "job on unprocessed asset");
    check(parse_json(not_preprocessed, "not preprocessed")
                  .at("error")
                  .at("assetId") == asset_id,
          "asset_not_preprocessed must carry assetId");
    check(parse_json(not_preprocessed, "not preprocessed")
                  .at("error")
                  .at("assetStatus") == "uploaded",
          "asset_not_preprocessed must carry assetStatus");

    json non_bool_auto = base_body;
    non_bool_auto["autoPreprocess"] = "yes";
    check_error(post_job(port, non_bool_auto), http::status::conflict,
                "asset_not_preprocessed",
                "non-bool autoPreprocess must behave like Go's false");

    json auto_body = base_body;
    auto_body["autoPreprocess"] = true;
    const Response auto_created = post_job(port, auto_body);
    check(auto_created.result() == http::status::accepted,
          "autoPreprocess job must return 202: " + auto_created.body());
    const std::string auto_id =
        parse_json(auto_created, "autoPreprocess job").at("id");
    const json preprocessing = wait_job_until(
        port, auto_id,
        [](const json& job) { return job.value("stage", "") == "preprocess"; },
        "stage=preprocess");
    check(preprocessing.value("status", "") == "running",
          "preprocess stage must belong to a running job");
    const json auto_done = wait_job_status(port, auto_id, "done");
    check(auto_done.at("artifacts").size() == 2,
          "autoPreprocess job must produce artifacts");
    const Response asset_after = client_request(
        port, http::verb::get, "/api/unimate/assets/" + asset_id,
        {{"X-API-Token", kToken}});
    check(parse_json(asset_after, "asset after autoPreprocess").at("status") ==
              "preprocessed",
          "autoPreprocess must preprocess the asset");

    const auto count_jobs = [&]() -> std::size_t {
        const Response list = client_request(
            port, http::verb::get, "/api/unimate/jobs",
            {{"X-API-Token", kToken}});
        return parse_json(list, "job count").at("count").get<std::size_t>();
    };
    check(count_jobs() == 1, "only the autoPreprocess job must exist");

    struct Case {
        std::string body;
        int status;
        std::string code;
    };
    const std::string long_prompt(301, 'x');
    const std::vector<Case> invalid = {
        {R"({"prompt":"An object walks."})", 400, "asset_required"},
        {R"({"assetId":"nope-0000","prompt":"An object walks."})", 400,
         "asset_not_found"},
        {R"({"assetId":")" + asset_id + R"("})", 400, "prompt_required"},
        {json{{"assetId", asset_id}, {"prompt", "   "}}.dump(), 400,
         "prompt_required"},
        {json{{"assetId", asset_id}, {"prompt", long_prompt}}.dump(), 400,
         "prompt_too_long"},
        {json{{"assetId", asset_id}, {"prompt", "An object walks."},
              {"format", "obj"}}.dump(),
         400, "bad_format"},
        {json{{"assetId", asset_id}, {"prompt", "An object walks."},
              {"model", "nope"}}.dump(),
         400, "model_unknown"},
        {json{{"assetId", asset_id}, {"prompt", "An object walks."},
              {"model", "mock-unimate/nope"}}.dump(),
         400, "model_unknown"},
        {json{{"assetId", asset_id}, {"prompt", "An object walks."},
              {"model", "other/mock-walk"}}.dump(),
         400, "model_unknown"},
        {json{{"assetId", asset_id}, {"prompt", "An object walks."},
              {"engine", "other"}}.dump(),
         400, "engine_not_found"},
        {json{{"assetId", asset_id}, {"prompt", "An object walks."},
              {"numRepetitions", 0}}.dump(),
         400, "bad_num_repetitions"},
        {json{{"assetId", asset_id}, {"prompt", "An object walks."},
              {"numRepetitions", 5}}.dump(),
         400, "bad_num_repetitions"},
        {json{{"assetId", asset_id}, {"prompt", "An object walks."},
              {"numRepetitions", "abc"}}.dump(),
         400, "bad_num_repetitions"},
        {json{{"assetId", asset_id}, {"prompt", "An object walks."},
              {"seed", "abc"}}.dump(),
         400, "bad_seed"},
        {json{{"assetId", asset_id}, {"prompt", "An object walks."},
              {"cfgScale", 0}}.dump(),
         400, "bad_cfg_scale"},
        {json{{"assetId", asset_id}, {"prompt", "An object walks."},
              {"cfgScale", 11}}.dump(),
         400, "bad_cfg_scale"},
    };
    for (const auto& test_case : invalid) {
        const Response response = post_job_raw(port, test_case.body);
        check_error(response, static_cast<http::status>(test_case.status),
                    test_case.code, "invalid job " + test_case.body);
    }
    const json bad_json = check_error(post_job_raw(port, "{"), http::status::bad_request,
                                      "bad_json", "malformed job JSON");
    check(!bad_json.at("error").contains("available"),
          "bad_json must not invent refusal fields");
    check_error(post_job_raw(port, "[]"), http::status::bad_request, "bad_json",
                "non-object job JSON");
    check(count_jobs() == 1, "invalid requests must not create jobs");

    // Valid model references and the explicit built-in engine field.
    const std::vector<std::string> model_bodies = {
        json{{"assetId", asset_id}, {"prompt", "An object walks."}}.dump(),
        json{{"assetId", asset_id}, {"prompt", "An object walks."},
             {"model", "mock-walk"}}.dump(),
        json{{"assetId", asset_id}, {"prompt", "An object walks."},
             {"model", "mock-unimate"}}.dump(),
        json{{"assetId", asset_id}, {"prompt", "An object walks."},
             {"model", "mock-unimate/mock-walk"}}.dump(),
        json{{"assetId", asset_id}, {"prompt", "An object walks."},
             {"engine", "mock-unimate"}}.dump(),
    };
    std::vector<std::string> model_job_ids;
    for (const auto& model_body : model_bodies) {
        const Response created = post_job_raw(port, model_body);
        check(created.result() == http::status::accepted,
              "valid model reference must return 202: " + model_body + " -> " +
                  created.body());
        const json job = parse_json(created, "model resolution");
        check(job.at("model") == "mock-walk", "resolved model must be mock-walk");
        check(job.at("engine") == "mock-unimate",
              "resolved engine must be mock-unimate");
        model_job_ids.push_back(job.at("id").get<std::string>());
    }
    for (const auto& job_id : model_job_ids) {
        wait_job_status(port, job_id, "done");
    }

    // Nested params fallback plus unknown top-level option preservation.
    const json params_body{
        {"assetId", asset_id},
        {"prompt", "An object jumps."},
        {"format", "glb+fbx"},
        {"params", json{{"numRepetitions", 2}, {"seed", 7},
                        {"cfgScale", 2.5}}},
        {"extraOption", "kept"},
    };
    const Response params_created = post_job(port, params_body);
    check(params_created.result() == http::status::accepted,
          "nested params job must return 202: " + params_created.body());
    const json params_card = parse_json(params_created, "nested params job");
    check(params_card.at("params").at("numRepetitions") == 2,
          "nested numRepetitions");
    check(params_card.at("params").at("seed") == 7, "nested seed");
    check(params_card.at("params").at("cfgScale") == 2.5, "nested cfgScale");
    check(params_card.at("params").at("format") == "glb+fbx",
          "nested format");
    check(params_card.at("params").at("extraOption") == "kept",
          "unknown top-level option must be preserved in params");
    const json params_done =
        wait_job_status(port, params_card.at("id").get<std::string>(), "done");
    check(params_done.at("artifacts").size() == 6,
          "nested glb+fbx job with two reps must have 6 artifacts");

    server.stop();
}

void test_queue_full_and_cancellation() {
    TempDir dir;
    UnimateWorkerConfig config =
        make_config(dir, 2, 1000, std::chrono::milliseconds{10}, 1);
    RunningRuntime server(config);
    const std::uint16_t port = server.port();
    const std::string glb = make_glb(rig_document());
    const std::string asset_id = create_preprocessed_asset(port, glb);
    const json body{{"assetId", asset_id}, {"prompt", "An object walks."}};

    const Response first = post_job(port, body);
    check(first.result() == http::status::accepted, "first job 202");
    const std::string first_id = parse_json(first, "first job").at("id");
    const json running = wait_job_status(port, first_id, "running");
    const json progressing = wait_job_until(
        port, first_id,
        [](const json& job) {
            const std::string stage = job.value("stage", "");
            return stage == "sampling" || stage == "animating";
        },
        "sampling/animating stage");
    check(progressing.at("progress").get<int>() >= 0 &&
              progressing.at("progress").get<int>() <= 100,
          "running progress must be 0..100");
    (void)running;

    const Response second = post_job(port, body);
    check(second.result() == http::status::accepted, "second job 202");
    const std::string second_id = parse_json(second, "second job").at("id");
    check(fetch_job(port, second_id).at("status") == "queued",
          "second job must stay queued with one worker");
    check(fetch_active(port) == 2, "health.active must count queued+running");

    const Response cancel_queued = client_request(
        port, http::verb::delete_, "/api/unimate/jobs/" + second_id,
        {{"X-API-Token", kToken}});
    check(cancel_queued.result() == http::status::ok,
          "DELETE queued job must return 200");
    const json queued_canceled = parse_json(cancel_queued, "cancel queued");
    check(queued_canceled.at("status") == "cancelled",
          "queued cancellation status must be cancelled");
    check(queued_canceled.at("finishedAt").is_string(),
          "queued cancellation must set finishedAt");
    check(fetch_active(port) == 1, "active count after queued cancel");

    const Response third = post_job(port, body);
    check(third.result() == http::status::accepted, "third job 202");
    const std::string third_id = parse_json(third, "third job").at("id");
    check(fetch_job(port, third_id).at("status") == "queued",
          "third job must wait behind the running job");
    check(fetch_active(port) == 2, "active count before queue-full probe");

    const Response full = post_job(port, body);
    check_error(full, http::status::conflict, "queue_full",
                "job beyond max_active must be 409");
    check(!parse_json(full, "queue full").contains("id"),
          "queue full must not return a job id");

    const Response cancel_running = client_request(
        port, http::verb::delete_, "/api/unimate/jobs/" + first_id,
        {{"X-API-Token", kToken}});
    check(cancel_running.result() == http::status::ok,
          "DELETE running job must return 200");
    const json running_cancel = parse_json(cancel_running, "cancel running");
    check(running_cancel.at("status") == "running" ||
              running_cancel.at("status") == "cancelled",
          "running cancel response must be running or cancelled");
    const json canceled = wait_job_status(port, first_id, "cancelled");
    check(canceled.at("stage") == "canceled", "cancelled job stage");

    wait_job_status(port, third_id, "running");
    const Response cancel_third = client_request(
        port, http::verb::delete_, "/api/unimate/jobs/" + third_id,
        {{"X-API-Token", kToken}});
    check(cancel_third.result() == http::status::ok, "cancel third job");
    wait_job_status(port, third_id, "cancelled");
    check(fetch_active(port) == 0, "all canceled jobs must release active slots");

    const Response cancelled_filter = client_request(
        port, http::verb::get, "/api/unimate/jobs?status=cancelled",
        {{"X-API-Token", kToken}});
    const json cancelled_body = parse_json(cancelled_filter, "cancelled filter");
    check(cancelled_body.at("count") == 3,
          "three canceled jobs must match ?status=cancelled");
    check(cancelled_body.at("stats").at("canceled") == 3,
          "stats.canceled must count canceled jobs");
    check(cancelled_body.at("stats").at("queued") == 0,
          "stats.queued after cancellation");
    check(cancelled_body.at("stats").at("running") == 0,
          "stats.running after cancellation");
}

void test_artifact_contract_failure() {
    TempDir dir;
    UnimateWorkerConfig config =
        make_config(dir, 2, 1, std::chrono::milliseconds{1}, 1);
    RunningRuntime server(config);
    const std::uint16_t port = server.port();
    const std::string glb = make_glb(rig_document());
    const std::string asset_id = create_preprocessed_asset(port, glb);

    // Corrupt the preprocessed preview so the generated artifact violates the
    // PNG check in the worker's artifact contract validation.
    const std::filesystem::path preview =
        dir.path() / "assets" / asset_id / "preview.png";
    {
        std::ofstream out(preview, std::ios::binary | std::ios::trunc);
        out << "not a png";
    }

    const Response created = post_job(
        port, json{{"assetId", asset_id}, {"prompt", "An object walks."}});
    check(created.result() == http::status::accepted,
          "contract-failure job must return 202");
    const std::string id =
        parse_json(created, "contract-failure job").at("id").get<std::string>();
    const json failed = wait_job_status(port, id, "failed");
    check(failed.at("status") == "failed", "corrupt preview must fail the job");
    check(failed.at("error").at("code") == "artifact_contract_violation",
          "corrupt preview must fail with artifact_contract_violation");
    check(failed.at("artifacts").is_array() && failed.at("artifacts").empty(),
          "failed job must not expose partial artifacts");

    const Response list = client_request(
        port, http::verb::get, "/api/unimate/jobs?status=failed",
        {{"X-API-Token", kToken}});
    const json list_body = parse_json(list, "failed job filter");
    check(list_body.at("count") == 1, "?status=failed must find the job");
    check(list_body.at("stats").at("failed") == 1, "stats.failed");
}

void test_clean_stop_with_running_job() {
    TempDir dir;
    UnimateWorkerConfig config =
        make_config(dir, 2, 1000, std::chrono::milliseconds{20}, 1);
    RunningRuntime server(config);
    const std::uint16_t port = server.port();
    const std::string glb = make_glb(rig_document());
    const std::string asset_id = create_preprocessed_asset(port, glb);
    const json body{{"assetId", asset_id}, {"prompt", "An object walks."}};

    const Response created = post_job(port, body);
    check(created.result() == http::status::accepted, "stop fixture job 202");
    const std::string id = parse_json(created, "stop fixture job").at("id");
    wait_job_status(port, id, "running");
    const Response queued = post_job(port, body);
    check(queued.result() == http::status::accepted,
          "stop fixture queued job 202");
    check(parse_json(queued, "stop fixture queued job").at("status") == "queued",
          "second stop fixture job must be queued");
    check(server.adapter().snapshot().active_jobs == 2,
          "adapter snapshot must show running + queued jobs before stop");

    const auto started = std::chrono::steady_clock::now();
    server.stop();
    const auto stopped_after = std::chrono::steady_clock::now();
    check(stopped_after - started < std::chrono::seconds{2},
          "runtime stop with running + queued jobs must finish promptly");
    check(server.adapter().snapshot().active_jobs == 0,
          "adapter stop must cancel and join running and queued jobs");
}

} // namespace

int main() {
    test_capabilities_health_and_job_auth();
    test_job_flow_and_artifacts();
    test_auto_preprocess_and_validation();
    test_queue_full_and_cancellation();
    test_artifact_contract_failure();
    test_clean_stop_with_running_job();

    std::cout << "PASS: unimateworker built-in jobs/artifacts/validation/"
                 "queue/cancel/stop\n";
    return 0;
}
