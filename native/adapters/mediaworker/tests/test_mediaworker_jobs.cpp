#include "ol/adapters/mediaworker/media_job_service.hpp"
#include "ol/adapters/mediaworker/mediaworker_adapter.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/connect.hpp>
#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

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
#include <thread>
#include <utility>
#include <vector>

namespace asio = boost::asio;
namespace beast = boost::beast;
namespace http = beast::http;
using tcp = asio::ip::tcp;

namespace {

using json = nlohmann::json;

using ol::adapters::mediaworker::make_api_auth;
using ol::adapters::mediaworker::MediaJobConfig;
using ol::adapters::mediaworker::MediaJobService;
using ol::adapters::mediaworker::MediaJobSubmitError;
using ol::adapters::mediaworker::MediaWorkerAdapter;
using ol::adapters::mediaworker::MediaWorkerConfig;
using ol::worker_runtime::JobState;
using ol::worker_runtime::JobStats;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::WorkerRuntime;

namespace fs = std::filesystem;

constexpr const char* kTestToken = "jobs-test-token";
constexpr const char* kTestVersion = "jobs-test-version";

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
                    std::chrono::milliseconds{6000}) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    while (std::chrono::steady_clock::now() < deadline) {
        if (condition()) {
            return true;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{3});
    }
    return condition();
}

json parse_json(const Response& response, const std::string& what) {
    try {
        return json::parse(response.body());
    } catch (const std::exception& error) {
        fail(what + ": response body is not valid JSON: " + error.what());
    }
}

bool is_json_content_type(const Response& response) {
    return std::string(response[http::field::content_type])
               .rfind("application/json", 0) == 0;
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
        request.set(http::field::content_type, "application/json");
        request.body() = body;
    }
    request.prepare_payload();
    request.keep_alive(false);
    http::write(socket, request);

    beast::flat_buffer buffer;
    http::response<http::string_body> response;
    http::read(socket, buffer, response);
    boost::system::error_code ignored;
    socket.shutdown(tcp::socket::shutdown_both, ignored);
    return response;
}

class TempDir {
public:
    TempDir() {
        const auto stamp =
            std::chrono::steady_clock::now().time_since_epoch().count();
        std::random_device random;
        path_ = fs::temp_directory_path() /
                ("ol_mediaworker_jobs_" + std::to_string(stamp) + "_" +
                 std::to_string(random()));
        fs::create_directories(path_);
    }

    ~TempDir() {
        std::error_code ignored;
        fs::remove_all(path_, ignored);
    }

    TempDir(const TempDir&) = delete;
    TempDir& operator=(const TempDir&) = delete;

    const fs::path& path() const noexcept {
        return path_;
    }

    std::string string() const {
        return path_.string();
    }

private:
    fs::path path_;
};

class RunningRuntime {
public:
    explicit RunningRuntime(const MediaWorkerConfig& config)
        : adapter_(std::make_unique<MediaWorkerAdapter>(config)),
          adapter_ptr_(adapter_.get()),
          runtime_(io_,
                   HttpServerOptions{"127.0.0.1", 0, 8 * 1024 * 1024},
                   make_api_auth(config),
                   std::move(adapter_)) {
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

    // Adapter remains owned by WorkerRuntime until it is destroyed; after
    // stop() its snapshot still exposes the terminal active count.
    const MediaWorkerAdapter& adapter() const {
        return *adapter_ptr_;
    }

private:
    asio::io_context io_;
    std::unique_ptr<MediaWorkerAdapter> adapter_;
    MediaWorkerAdapter* adapter_ptr_ = nullptr;
    WorkerRuntime runtime_;
    std::thread thread_;
    std::uint16_t port_ = 0;
    bool stopped_ = false;
};

MediaWorkerConfig make_config(const TempDir& dir,
                              std::size_t max_active,
                              int mock_steps,
                              std::chrono::milliseconds mock_delay,
                              std::size_t worker_threads = 0) {
    MediaWorkerConfig config;
    config.version = kTestVersion;
    config.api_token = kTestToken;
    config.jobs.max_active = max_active;
    config.jobs.artifacts_dir = dir.string();
    config.jobs.mock_steps = mock_steps;
    config.jobs.mock_delay = mock_delay;
    config.jobs.worker_threads = worker_threads;
    return config;
}

std::string header_value(const Response& response, http::field field) {
    return std::string(response[field]);
}

std::uint32_t read_le32(const std::string& bytes, std::size_t offset) {
    return static_cast<std::uint32_t>(
               static_cast<unsigned char>(bytes[offset])) |
           (static_cast<std::uint32_t>(
                static_cast<unsigned char>(bytes[offset + 1]))
            << 8) |
           (static_cast<std::uint32_t>(
                static_cast<unsigned char>(bytes[offset + 2]))
            << 16) |
           (static_cast<std::uint32_t>(
                static_cast<unsigned char>(bytes[offset + 3]))
            << 24);
}

std::uint16_t read_le16(const std::string& bytes, std::size_t offset) {
    return static_cast<std::uint16_t>(
        static_cast<unsigned char>(bytes[offset]) |
        (static_cast<unsigned char>(bytes[offset + 1]) << 8));
}

Response post_job(std::uint16_t port, const json& body) {
    return client_request(
        port, http::verb::post, "/api/media/jobs",
        {{"X-API-Token", kTestToken}}, body.dump());
}

json post_job_ok(std::uint16_t port, const json& body) {
    const Response response = post_job(port, body);
    check(response.result() == http::status::accepted,
          "POST /api/media/jobs must return 202: " + response.body());
    check(is_json_content_type(response),
          "POST /api/media/jobs must return JSON");
    return parse_json(response, "POST /api/media/jobs");
}

json fetch_job(std::uint16_t port, const std::string& id) {
    const Response response = client_request(
        port, http::verb::get, "/api/media/jobs/" + id,
        {{"X-API-Token", kTestToken}});
    check(response.result() == http::status::ok,
          "GET /api/media/jobs/{id} must return 200: " + response.body());
    return parse_json(response, "GET /api/media/jobs/{id}");
}

json wait_job_state(std::uint16_t port,
                    const std::string& id,
                    const std::string& state) {
    json latest;
    const bool reached = wait_until([&] {
        latest = fetch_job(port, id);
        return latest.at("state") == state;
    });
    if (!reached) {
        fail("job " + id + " did not reach state '" + state +
             "', last: " + latest.dump());
    }
    return latest;
}

void test_capabilities_and_health() {
    const MediaJobConfig job_defaults;
    check(job_defaults.max_active == 8, "default max_active must be 8");
    check(job_defaults.artifacts_dir == "./data/media",
          "default artifacts_dir must be ./data/media");
    check(job_defaults.mock_steps == 4, "default mock_steps must be 4");
    check(job_defaults.mock_delay == std::chrono::milliseconds{40},
          "default mock_delay must be 40 ms");
    check(job_defaults.worker_threads == 0,
          "default worker_threads must be 0 (auto = max_active)");

    TempDir dir;
    MediaWorkerConfig config =
        make_config(dir, 3, 2, std::chrono::milliseconds{1}, 2);
    RunningRuntime server(config);
    const std::uint16_t port = server.port();

    const Response health = client_request(port, http::verb::get, "/health");
    check(health.result() == http::status::ok,
          "GET /health must be public even with a non-empty token");
    const json health_json = parse_json(health, "GET /health");
    check(health_json.at("status") == "ok", "health.status must be 'ok'");
    check(health_json.at("active") == 0,
          "health.active must be 0 before any job is created");

    const Response unauth = client_request(
        port, http::verb::get, "/api/media/capabilities");
    check(unauth.result() == http::status::unauthorized,
          "capabilities without a token must return 401");

    const Response caps_response = client_request(
        port, http::verb::get, "/api/media/capabilities",
        {{"X-API-Token", kTestToken}});
    check(caps_response.result() == http::status::ok,
          "capabilities with a token must return 200");
    const json caps = parse_json(caps_response, "GET /api/media/capabilities");

    check(caps.at("surface") == "/api/media", "capabilities.surface");
    check(caps.at("kind") == "media", "capabilities.kind");
    check(caps.at("version") == kTestVersion, "capabilities.version");
    check(caps.at("source") == "builtin", "capabilities.source must be builtin");
    check(caps.at("cancel") == "queued+running", "capabilities.cancel");
    check(caps.at("limits").at("maxActive") == 3,
          "capabilities.limits.maxActive must come from config");
    check(caps.at("limits").at("formats") == json::array({"wav", "glb"}),
          "capabilities.limits.formats must be the enabled built-in formats");
    check(caps.at("limits").at("vramEstimateMb") == 512,
          "capabilities.limits.vramEstimateMb must be 512");
    check(caps.at("formats").at("audio") ==
              json::array({"wav", "flac", "mp3"}),
          "capabilities.formats.audio must mirror mediaengine.kindFormats");
    check(caps.at("formats").at("mesh") ==
              json::array({"glb", "obj", "stl"}),
          "capabilities.formats.mesh must mirror mediaengine.kindFormats");

    const json engines = caps.at("engines");
    check(engines.is_array() && engines.size() == 2,
          "capabilities.engines must contain the two built-in engines");
    json audio;
    json mesh;
    for (const auto& engine : engines) {
        if (engine.at("id") == "mock-audio") {
            audio = engine;
        } else if (engine.at("id") == "mock-mesh") {
            mesh = engine;
        }
    }
    check(!audio.is_null() && !mesh.is_null(),
          "built-in engines must be mock-audio and mock-mesh");
    check(audio.at("kind") == "audio", "mock-audio kind");
    check(audio.at("protocol") == "builtin_mock", "mock-audio protocol");
    check(audio.at("status") == "ready", "mock-audio status");
    check(audio.at("cancelGenerating") == true,
          "mock-audio cancelGenerating");
    check(audio.at("models").size() == 1 &&
              audio.at("models").at(0).at("id") == "mock-tone",
          "mock-audio model must be mock-tone");
    check(audio.at("models").at(0).at("formats") == json::array({"wav"}),
          "mock-tone formats");
    check(audio.at("models").at(0).at("vramEstimateMb") == 512,
          "mock-tone vramEstimateMb");
    check(audio.at("models").at(0).at("default") == true,
          "mock-tone must be the default model");
    check(mesh.at("kind") == "mesh", "mock-mesh kind");
    check(mesh.at("protocol") == "builtin_mock", "mock-mesh protocol");
    check(mesh.at("status") == "ready", "mock-mesh status");
    check(mesh.at("models").size() == 1 &&
              mesh.at("models").at(0).at("id") == "mock-cube",
          "mock-mesh model must be mock-cube");
    check(mesh.at("models").at(0).at("formats") == json::array({"glb"}),
          "mock-cube formats");
    check(mesh.at("models").at(0).at("vramEstimateMb") == 512,
          "mock-cube vramEstimateMb");
    check(caps_response.body().find(kTestToken) == std::string::npos,
          "capabilities must not leak the API token");
}

void test_audio_and_mesh_jobs_and_artifacts() {
    TempDir dir;
    MediaWorkerConfig config =
        make_config(dir, 4, 3, std::chrono::milliseconds{2});
    RunningRuntime server(config);
    const std::uint16_t port = server.port();

    // Audio job: explicit wav, default model resolution.
    const Response audio_response =
        client_request(port, http::verb::post, "/api/media/jobs",
                       {{"X-API-Token", kTestToken}},
                       json{{"format", "wav"}}.dump());
    check(audio_response.result() == http::status::accepted,
          "POST audio job must return 202");
    check(is_json_content_type(audio_response),
          "POST audio job must return JSON");
    const json audio_created = parse_json(audio_response, "POST audio job");
    check(audio_response.body().find(kTestToken) == std::string::npos,
          "POST job response must not leak the API token");
    const std::string audio_id = audio_created.at("id");
    check(audio_id.rfind("job-", 0) == 0, "job id must start with job-");
    check(audio_created.at("state") == "queued",
          "POST job card must be the created queued copy");
    check(audio_created.at("kind") == "media", "job.kind must be media");
    check(audio_created.at("model") == "mock-audio/mock-tone",
          "default audio model must resolve to mock-audio/mock-tone");
    check(audio_created.at("stage") == "queued", "job.stage queued");
    check(audio_created.at("progress") == 0, "job.progress queued");
    check(audio_created.at("params").at("engine") == "mock-audio",
          "params.engine must record the resolved engine");
    check(audio_created.at("params").at("model") == "mock-audio/mock-tone",
          "params.model must record the resolved reference");
    check(!audio_created.contains("artifacts"),
          "queued job must not have artifacts");
    check(!audio_created.contains("error"), "queued job must not have error");
    check(header_value(audio_response, http::field::location) ==
              "/api/media/jobs/" + audio_id,
          "Location must point to the created job");

    json audio = wait_job_state(port, audio_id, "completed");
    check(audio.dump().find(kTestToken) == std::string::npos,
          "job card must not leak the API token");
    check(audio.at("progress") == 100, "completed audio progress must be 100");
    check(audio.at("stage") == "completed", "completed audio stage");
    check(audio.at("artifacts").size() == 1, "audio must have one artifact");
    const json audio_artifact = audio.at("artifacts").at(0);
    check(audio_artifact.at("name") == "output.wav",
          "audio artifact name must be output.wav");
    check(audio_artifact.at("format") == "wav",
          "audio artifact format must be wav");
    check(audio_artifact.at("size") == 88244,
          "WAV artifact must have the genartifact size 88244");
    check(!audio_artifact.contains("path"),
          "artifact path must not be serialized");
    check(audio.contains("createdAt") && audio.contains("startedAt") &&
              audio.contains("finishedAt"),
          "completed job must have timestamps");

    const fs::path wav_path = dir.path() / audio_id / "output.wav";
    check(fs::exists(wav_path), "WAV file must exist in artifacts_dir/<job>/");
    check(fs::file_size(wav_path) == 88244, "WAV file size on disk");

    const Response wav_response = client_request(
        port, http::verb::get,
        "/api/media/artifacts/" + audio_id + "/output.wav",
        {{"X-API-Token", kTestToken}});
    check(wav_response.result() == http::status::ok,
          "GET WAV artifact must return 200");
    check(std::string(wav_response[http::field::content_type]) == "audio/wav",
          "WAV content type must be audio/wav");
    check(wav_response.body().size() == 88244, "WAV HTTP size");
    check(header_value(wav_response, http::field::content_length) == "88244",
          "WAV Content-Length");
    const std::string& wav = wav_response.body();
    check(wav.compare(0, 4, "RIFF") == 0, "WAV must start with RIFF");
    check(wav.compare(8, 4, "WAVE") == 0, "WAV must be WAVE");
    check(wav.compare(12, 4, "fmt ") == 0, "WAV must have fmt chunk");
    check(wav.compare(36, 4, "data") == 0, "WAV must have data chunk");
    check(read_le16(wav, 20) == 1, "WAV audio format must be PCM");
    check(read_le16(wav, 22) == 1, "WAV must be mono");
    check(read_le32(wav, 24) == 44100, "WAV sample rate must be 44100");
    check(read_le16(wav, 34) == 16, "WAV bits per sample must be 16");
    check(read_le32(wav, 40) == 88200, "WAV data size must be 88200");

    const Response wav_unauth = client_request(
        port, http::verb::get,
        "/api/media/artifacts/" + audio_id + "/output.wav");
    check(wav_unauth.result() == http::status::unauthorized,
          "artifact without a token must return 401");

    // Mesh job: bare model id resolution.
    const Response mesh_response =
        client_request(port, http::verb::post, "/api/media/jobs",
                       {{"X-API-Token", kTestToken}},
                       json{{"format", "glb"}, {"model", "mock-cube"}}.dump());
    check(mesh_response.result() == http::status::accepted,
          "POST mesh job must return 202");
    const json mesh_created = parse_json(mesh_response, "POST mesh job");
    const std::string mesh_id = mesh_created.at("id");
    check(mesh_created.at("model") == "mock-mesh/mock-cube",
          "bare mock-cube must resolve to mock-mesh/mock-cube");

    json mesh = wait_job_state(port, mesh_id, "completed");
    check(mesh.at("progress") == 100, "completed mesh progress must be 100");
    check(mesh.at("artifacts").size() == 1, "mesh must have one artifact");
    const json mesh_artifact = mesh.at("artifacts").at(0);
    check(mesh_artifact.at("name") == "output.glb",
          "mesh artifact name must be output.glb");
    check(mesh_artifact.at("format") == "glb",
          "mesh artifact format must be glb");

    const fs::path glb_path = dir.path() / mesh_id / "output.glb";
    check(fs::exists(glb_path), "GLB file must exist in artifacts_dir/<job>/");

    const Response glb_response = client_request(
        port, http::verb::get,
        "/api/media/artifacts/" + mesh_id + "/output.glb?download=1",
        {{"X-API-Token", kTestToken}});
    check(glb_response.result() == http::status::ok,
          "GET GLB artifact with query must return 200");
    check(std::string(glb_response[http::field::content_type]) ==
              "model/gltf-binary",
          "GLB content type must be model/gltf-binary");
    const std::string& glb = glb_response.body();
    check(glb.size() == fs::file_size(glb_path), "GLB HTTP size equals disk size");
    check(glb.size() >= 20 && glb.compare(0, 4, "glTF") == 0,
          "GLB must start with glTF magic");
    check(read_le32(glb, 4) == 2, "GLB version must be 2");
    check(read_le32(glb, 8) == glb.size(),
          "GLB header length must equal the response body size");
    const std::uint32_t chunk_length = read_le32(glb, 12);
    check(read_le32(glb, 16) == 0x4E4F534AU,
          "GLB first chunk must be JSON");
    check(chunk_length % 4 == 0, "GLB JSON chunk must be 4-byte padded");
    check(20 + chunk_length == glb.size(), "GLB JSON chunk length");
    const json gltf = json::parse(glb.substr(20, chunk_length));
    check(gltf.at("asset").at("version") == "2.0",
          "GLB JSON must declare asset.version 2.0");

    // List/get/stats.
    const Response list_response = client_request(
        port, http::verb::get, "/api/media/jobs?limit=10",
        {{"X-API-Token", kTestToken}});
    check(list_response.result() == http::status::ok,
          "GET /api/media/jobs must return 200");
    const json list = parse_json(list_response, "GET /api/media/jobs");
    check(list_response.body().find(kTestToken) == std::string::npos,
          "job list must not leak the API token");
    check(list.at("jobs").is_array() && list.at("jobs").size() == 2,
          "list must contain the two created jobs");
    check(list.at("count") == 2, "list count");
    check(list.at("stats").at("total") == 2, "stats.total");
    check(list.at("stats").at("completed") == 2, "stats.completed");
    check(list.at("stats").at("queued") == 0, "stats.queued");
    check(list.at("stats").at("running") == 0, "stats.running");
    check(list.at("stats").at("failed") == 0, "stats.failed");
    check(list.at("stats").at("canceled") == 0, "stats.canceled");
    check(list.at("jobs").at(0).at("id") == mesh_id,
          "list must be newest first");

    const Response get_response = client_request(
        port, http::verb::get, "/api/media/jobs/" + audio_id + "?x=1",
        {{"X-API-Token", kTestToken}});
    check(get_response.result() == http::status::ok,
          "GET job with query must return 200");
    check(parse_json(get_response, "GET job").at("id") == audio_id,
          "GET job must return the requested job");

    const Response missing_job = client_request(
        port, http::verb::get, "/api/media/jobs/job-missing",
        {{"X-API-Token", kTestToken}});
    check(missing_job.result() == http::status::not_found,
          "GET missing job must return 404");
    check(parse_json(missing_job, "GET missing job")
                  .at("error")
                  .at("code") == "job_not_found",
          "missing job error code");

    const Response finished_delete = client_request(
        port, http::verb::delete_, "/api/media/jobs/" + audio_id,
        {{"X-API-Token", kTestToken}});
    check(finished_delete.result() == http::status::conflict,
          "DELETE completed job must return 409");
    check(parse_json(finished_delete, "DELETE completed job")
                  .at("error")
                  .at("code") == "job_finished",
          "completed job cancellation error code");

    const Response empty_id = client_request(
        port, http::verb::get, "/api/media/jobs/",
        {{"X-API-Token", kTestToken}});
    check(empty_id.result() == http::status::not_found,
          "GET /api/media/jobs/ without id must return 404");
    const Response slice = client_request(
        port, http::verb::get, "/api/media/jobs/" + audio_id + "/log",
        {{"X-API-Token", kTestToken}});
    check(slice.result() == http::status::not_found,
          "job slices are not implemented and must return 404");

    // Invalid requests must use genapi's nested error shape.
    struct InvalidCase {
        std::string body;
        std::string must_contain;
    };
    const std::vector<InvalidCase> invalid = {
        {"{\"format\":\"mp4\"}", "format"},
        {"{\"format\":\"wav\",\"model\":\"sdxl\"}", "unknown model"},
        {"{\"format\":\"glb\",\"model\":\"mock-audio\"}", "mock-audio"},
        {"{\"format\":\"wav\",\"model\":\"mock-audio/nope\"}", "has no model"},
        {"{", "JSON object"},
        {"[]", "JSON object"},
    };
    for (const auto& item : invalid) {
        const Response response = client_request(
            port, http::verb::post, "/api/media/jobs",
            {{"X-API-Token", kTestToken}}, item.body);
        check(response.result() == http::status::bad_request,
              "invalid POST must return 400: " + item.body);
        const json error = parse_json(response, "invalid POST");
        check(error.contains("error") && error.at("error").is_object(),
              "invalid POST must use the nested genapi error envelope");
        check(error.at("error").at("code") == "bad_json" ||
                  error.at("error").at("code") == "bad_request",
              "invalid POST code");
        check(error.at("error").at("message").is_string(),
              "invalid POST message");
        check(std::string(error.at("error").at("message")).find(
                  item.must_contain) != std::string::npos,
              "invalid POST message must explain the reason: " +
                  error.at("error").at("message").get<std::string>());
    }

    // Validation failures do not create jobs.
    const Response list_after_invalid = client_request(
        port, http::verb::get, "/api/media/jobs",
        {{"X-API-Token", kTestToken}});
    check(parse_json(list_after_invalid, "list after invalid").at("count") == 2,
          "invalid requests must not create jobs");

    // Method mismatches and missing-id routes from the common router.
    const Response jobs_delete = client_request(
        port, http::verb::delete_, "/api/media/jobs",
        {{"X-API-Token", kTestToken}});
    check(jobs_delete.result() == http::status::method_not_allowed,
          "DELETE /api/media/jobs must return 405");
    check(header_value(jobs_delete, http::field::allow) == "GET, POST",
          "jobs 405 Allow header");

    const Response artifact_post = client_request(
        port, http::verb::post,
        "/api/media/artifacts/" + audio_id + "/output.wav",
        {{"X-API-Token", kTestToken}});
    check(artifact_post.result() == http::status::method_not_allowed,
          "POST artifact must return 405");
    check(header_value(artifact_post, http::field::allow) == "GET",
          "artifact 405 Allow header");

    // Artifact path safety: the URL name is validated and the filesystem path
    // always comes from the job's artifact record.
    const std::vector<std::string> traversal = {
        "/api/media/artifacts/" + audio_id + "/..%2F..%2Fsecret",
        "/api/media/artifacts/" + audio_id + "/../secret",
        "/api/media/artifacts/" + audio_id + "/..%5C..%5Csecret",
        "/api/media/artifacts/" + audio_id + "/..",
    };
    for (const auto& target : traversal) {
        const Response response = client_request(
            port, http::verb::get, target, {{"X-API-Token", kTestToken}});
        check(response.result() == http::status::bad_request,
              "artifact traversal must be rejected with 400: " + target);
        check(parse_json(response, "artifact traversal")
                      .at("error")
                      .at("code") == "bad_artifact_name",
              "artifact traversal error code");
    }

    const Response missing_artifact = client_request(
        port, http::verb::get,
        "/api/media/artifacts/" + audio_id + "/nope.wav",
        {{"X-API-Token", kTestToken}});
    check(missing_artifact.result() == http::status::not_found,
          "unknown artifact name must return 404");
    check(parse_json(missing_artifact, "missing artifact")
                  .at("error")
                  .at("code") == "artifact_not_found",
          "unknown artifact error code");

    const Response missing_job_artifact = client_request(
        port, http::verb::get, "/api/media/artifacts/job-missing/output.wav",
        {{"X-API-Token", kTestToken}});
    check(missing_job_artifact.result() == http::status::not_found,
          "artifact for missing job must return 404");
    check(parse_json(missing_job_artifact, "missing job artifact")
                  .at("error")
                  .at("code") == "job_not_found",
          "missing job artifact error code");

    // A recorded artifact whose file disappeared is 410 (Go artifact_missing).
    fs::remove(wav_path);
    const Response gone_artifact = client_request(
        port, http::verb::get,
        "/api/media/artifacts/" + audio_id + "/output.wav",
        {{"X-API-Token", kTestToken}});
    check(gone_artifact.result() == http::status::gone,
          "missing artifact file must return 410");
    check(parse_json(gone_artifact, "gone artifact")
                  .at("error")
                  .at("code") == "artifact_missing",
          "missing artifact file error code");

    // Auth is required before routing for job routes too.
    const Response jobs_unauth =
        client_request(port, http::verb::get, "/api/media/jobs");
    check(jobs_unauth.result() == http::status::unauthorized,
          "GET /api/media/jobs without a token must return 401");
    const Response post_unauth = client_request(
        port, http::verb::post, "/api/media/jobs",
        {}, json{{"format", "wav"}}.dump());
    check(post_unauth.result() == http::status::unauthorized,
          "POST /api/media/jobs without a token must return 401");
}

void test_model_resolution_and_validation() {
    TempDir dir;
    MediaJobConfig config;
    config.max_active = 16;
    config.artifacts_dir = dir.string();
    config.mock_steps = 1;
    config.mock_delay = std::chrono::milliseconds{1};
    config.worker_threads = 2;

    MediaJobService service(config);
    service.start();

    struct ValidCase {
        std::string body;
        std::string model;
        std::string engine;
    };
    const std::vector<ValidCase> valid = {
        {"{}", "mock-audio/mock-tone", "mock-audio"},
        {"{\"format\":\"glb\"}", "mock-mesh/mock-cube", "mock-mesh"},
        {"{\"format\":\"audio\",\"model\":\"mock-tone\"}",
         "mock-audio/mock-tone", "mock-audio"},
        {"{\"format\":\"wav\",\"model\":\"mock-audio\"}",
         "mock-audio/mock-tone", "mock-audio"},
        {"{\"format\":\"wav\",\"model\":\"mock-audio/mock-tone\"}",
         "mock-audio/mock-tone", "mock-audio"},
        {"{\"format\":\"mesh\",\"model\":\"mock-cube\"}",
         "mock-mesh/mock-cube", "mock-mesh"},
        {"{\"format\":\"mesh\",\"model\":\"mock-mesh\"}",
         "mock-mesh/mock-cube", "mock-mesh"},
        {"{\"format\":\"glb\",\"model\":\"mock-mesh/mock-cube\"}",
         "mock-mesh/mock-cube", "mock-mesh"},
        {"{\"format\":\"3d\"}", "mock-mesh/mock-cube", "mock-mesh"},
    };
    for (const auto& item : valid) {
        const auto result = service.submit(item.body);
        check(result.error == MediaJobSubmitError::none,
              "valid model resolution failed for " + item.body + ": " +
                  result.message);
        check(result.job.model == item.model,
              "resolved model for " + item.body + " must be " + item.model);
        check(result.job.params.at("model") == item.model,
              "params.model must contain the resolved reference");
        check(result.job.params.at("engine") == item.engine,
              "params.engine must contain the resolved engine");
    }

    struct InvalidCase {
        std::string body;
        MediaJobSubmitError error;
        std::string must_contain;
    };
    const std::vector<InvalidCase> invalid = {
        {"{\"format\":\"mp4\"}", MediaJobSubmitError::bad_request, "mp4"},
        {"{\"format\":\"glb\",\"model\":\"mock-audio\"}",
         MediaJobSubmitError::bad_request, "mock-audio"},
        {"{\"format\":\"wav\",\"model\":\"mock-cube\"}",
         MediaJobSubmitError::bad_request, "unknown model"},
        {"{\"format\":\"wav\",\"model\":\"sdxl\"}",
         MediaJobSubmitError::bad_request, "unknown model"},
        {"{\"format\":\"wav\",\"model\":\"mock-audio/nope\"}",
         MediaJobSubmitError::bad_request, "has no model"},
        {"{\"format\":\"flac\"}", MediaJobSubmitError::bad_request, "flac"},
        {"{\"format\":\"wav\",\"model\":\"mock-audio/\"}",
         MediaJobSubmitError::bad_request, "has no model"},
        {"{", MediaJobSubmitError::bad_json, "JSON object"},
        {"[]", MediaJobSubmitError::bad_json, "JSON object"},
    };
    for (const auto& item : invalid) {
        const auto result = service.submit(item.body);
        check(result.error == item.error,
              "unexpected submit error for " + item.body);
        check(!result.message.empty(),
              "error message must explain the rejection for " + item.body);
        check(result.message.find(item.must_contain) != std::string::npos,
              "error message for " + item.body + " must contain '" +
                  item.must_contain + "': " + result.message);
    }

    check(service.stats().total == valid.size(),
          "invalid requests must not create jobs in JobStore");
    service.stop();
}

void test_queue_full_and_cancellation() {
    TempDir dir;
    // One worker and a long mock run make the queue deterministic: job 1 runs,
    // job 2 stays queued, and a third active job hits max_active.
    MediaWorkerConfig config =
        make_config(dir, 2, 50, std::chrono::milliseconds{20}, 1);
    RunningRuntime server(config);
    const std::uint16_t port = server.port();

    const json job1 = post_job_ok(port, json{{"format", "wav"}});
    const std::string id1 = job1.at("id");
    wait_job_state(port, id1, "running");

    const json job2 = post_job_ok(port, json{{"format", "wav"}});
    const std::string id2 = job2.at("id");
    const json job2_state = fetch_job(port, id2);
    check(job2_state.at("state") == "queued",
          "second job must be queued with one worker and max_active 2");

    const Response health_two = client_request(port, http::verb::get, "/health");
    check(parse_json(health_two, "health two").at("active") == 2,
          "health.active must come from JobStore active count (2)");

    // Cancel queued job: immediate terminal canceled state.
    const Response cancel_queued = client_request(
        port, http::verb::delete_, "/api/media/jobs/" + id2,
        {{"X-API-Token", kTestToken}});
    check(cancel_queued.result() == http::status::ok,
          "DELETE queued job must return 200");
    const json queued_canceled = parse_json(cancel_queued, "DELETE queued job");
    check(queued_canceled.at("state") == "canceled",
          "queued job must become canceled immediately");
    check(queued_canceled.contains("finishedAt"),
          "canceled queued job must have finishedAt");

    const Response health_one = client_request(port, http::verb::get, "/health");
    check(parse_json(health_one, "health one").at("active") == 1,
          "health.active after queued cancel must be 1");

    const json job3 = post_job_ok(port, json{{"format", "glb"}});
    const std::string id3 = job3.at("id");
    check(fetch_job(port, id3).at("state") == "queued",
          "third job must be queued while the single worker is busy");

    // Active count is now 2 (job 1 running + job 3 queued): queue full.
    const Response full_response = post_job(port, json{{"format", "wav"}});
    check(full_response.result() == http::status::too_many_requests,
          "job beyond max_active must return 429");
    const json full_error = parse_json(full_response, "queue full");
    check(full_response.body().find(kTestToken) == std::string::npos,
          "queue full error must not leak the API token");
    check(full_error.at("error").at("code") == "queue_full",
          "queue full error code");
    check(full_error.at("error").at("message").is_string(),
          "queue full message");
    const Response list_after_full = client_request(
        port, http::verb::get, "/api/media/jobs",
        {{"X-API-Token", kTestToken}});
    check(parse_json(list_after_full, "list after queue full").at("count") == 3,
          "a queue-full rejection must not create a job");

    // Cancel running job: request is accepted; worker marks it canceled.
    const Response cancel_running = client_request(
        port, http::verb::delete_, "/api/media/jobs/" + id1,
        {{"X-API-Token", kTestToken}});
    check(cancel_running.result() == http::status::ok,
          "DELETE running job must return 200");
    const json running_cancel = parse_json(cancel_running, "DELETE running job");
    check(running_cancel.at("state") == "running" ||
              running_cancel.at("state") == "canceled",
          "running cancel response must be running/canceling or canceled");
    const json canceled = wait_job_state(port, id1, "canceled");
    check(canceled.at("stage") == "canceled", "canceled stage");
    check(canceled.contains("finishedAt"), "canceled job finishedAt");

    // The queued third job now starts; cancel it and let stop clean up.
    wait_job_state(port, id3, "running");
    const Response cancel_job3 = client_request(
        port, http::verb::delete_, "/api/media/jobs/" + id3,
        {{"X-API-Token", kTestToken}});
    check(cancel_job3.result() == http::status::ok,
          "DELETE running job 3 must return 200");
    wait_job_state(port, id3, "canceled");

    const Response health_zero = client_request(port, http::verb::get, "/health");
    check(parse_json(health_zero, "health zero").at("active") == 0,
          "health.active must be 0 after all jobs are terminal");
}

void test_runtime_stop_with_running_job() {
    TempDir dir;
    MediaWorkerConfig config =
        make_config(dir, 2, 1000, std::chrono::milliseconds{20}, 1);
    RunningRuntime server(config);

    const json job = post_job_ok(server.port(), json{{"format", "wav"}});
    const std::string id = job.at("id");
    wait_job_state(server.port(), id, "running");
    check(server.adapter().snapshot().active_jobs == 1,
          "adapter snapshot must show the running job before stop");

    const auto started = std::chrono::steady_clock::now();
    server.stop();
    const auto stopped_after = std::chrono::steady_clock::now();
    check(stopped_after - started < std::chrono::seconds{2},
          "WorkerRuntime stop with a running job must finish promptly");
    check(server.adapter().snapshot().active_jobs == 0,
          "adapter stop must cancel and join its running job");
}

void test_clean_stop_with_running_job() {
    TempDir dir;
    MediaJobConfig config;
    config.max_active = 2;
    config.artifacts_dir = dir.string();
    config.mock_steps = 1000;
    config.mock_delay = std::chrono::milliseconds{20};
    config.worker_threads = 1;

    MediaJobService service(config);
    service.start();
    const auto submitted = service.submit("{\"format\":\"wav\"}");
    check(submitted.error == MediaJobSubmitError::none,
          "direct submit must succeed");
    const std::string id = submitted.job.id;

    check(wait_until([&] {
              const auto job = service.get(id);
              return job && job->state == JobState::running;
          }),
          "job must reach running before stop");
    check(service.active() == 1, "service active count must be 1");

    const auto started = std::chrono::steady_clock::now();
    service.stop();
    const auto stopped_after = std::chrono::steady_clock::now();
    check(stopped_after - started < std::chrono::seconds{2},
          "stop with a running job must finish promptly");
    check(wait_until([&] {
              const auto job = service.get(id);
              return job && job->state == JobState::canceled;
          }),
          "running job must be canceled on service stop");
    check(service.active() == 0, "service active count after stop must be 0");

    // Idempotent stop.
    service.stop();
}

} // namespace

int main() {
    test_capabilities_and_health();
    test_audio_and_mesh_jobs_and_artifacts();
    test_model_resolution_and_validation();
    test_queue_full_and_cancellation();
    test_runtime_stop_with_running_job();
    test_clean_stop_with_running_job();
    std::cout << "PASS: mediaworker built-in media jobs/artifacts/queue/stop\n";
    return 0;
}
