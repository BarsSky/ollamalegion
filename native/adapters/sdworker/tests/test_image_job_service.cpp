#include "ol/adapters/sdworker/sdworker_adapter.hpp"
#include "ol/adapters/sdworker/image_job_service.hpp"
#include "ol/worker_runtime/http_server.hpp"
#include "ol/worker_runtime/worker_runtime.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

#include <atomic>
#include <chrono>
#include <cstdint>
#include <cstdlib>
#include <filesystem>
#include <fstream>
#include <iostream>
#include <iterator>
#include <memory>
#include <mutex>
#include <string>
#include <thread>
#include <unordered_map>
#include <utility>
#include <vector>

namespace asio = boost::asio;
namespace beast = boost::beast;
namespace http = boost::beast::http;
using tcp = asio::ip::tcp;

namespace {

using json = nlohmann::json;

using ol::adapters::sdworker::SdWorkerAdapter;
using ol::adapters::sdworker::SdWorkerConfig;
using ol::worker_runtime::ApiAuth;
using ol::worker_runtime::HttpServer;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::WorkerRuntime;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

void check(bool condition, const std::string& why) {
    if (!condition) {
        fail(why);
    }
}

bool starts_with(const std::string& text, const std::string& prefix) {
    return text.size() >= prefix.size() &&
           text.compare(0, prefix.size(), prefix) == 0;
}

bool ends_with(const std::string& text, const std::string& suffix) {
    return text.size() >= suffix.size() &&
           text.compare(text.size() - suffix.size(), suffix.size(), suffix) == 0;
}

// Minimal fake sd-server speaking the native img_gen/jobs/cancel protocol.
class FakeEngine {
public:
    enum class Mode {
        AutoComplete,
        BadImagePayload,
        StayGenerating,
        Fail,
    };

    FakeEngine()
        : server_(io_, server_options(), [this](const Request& request) {
              return handle(request);
          }) {
        server_.start();
        port_ = server_.port();
        thread_ = std::thread([this] { io_.run(); });
    }

    ~FakeEngine() {
        stop();
    }

    FakeEngine(const FakeEngine&) = delete;
    FakeEngine& operator=(const FakeEngine&) = delete;

    std::uint16_t port() const noexcept {
        return port_;
    }

    void stop() noexcept {
        bool expected = false;
        if (!stopped_.compare_exchange_strong(expected, true)) {
            return;
        }
        server_.stop();
        io_.stop();
        if (thread_.joinable()) {
            thread_.join();
        }
    }

    void set_mode(Mode mode) {
        std::lock_guard<std::mutex> lock(mutex_);
        mode_ = mode;
    }

    void set_cancel_response(http::status status,
                             std::string body,
                             bool mark_cancelled) {
        std::lock_guard<std::mutex> lock(mutex_);
        cancel_status_ = status;
        cancel_body_ = std::move(body);
        cancel_marks_cancelled_ = mark_cancelled;
    }

    std::size_t submit_count() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return submit_count_;
    }

    std::size_t cancel_count() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return cancel_count_;
    }

    json last_submit_body() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_submit_body_;
    }

private:
    struct JobEntry {
        std::size_t polls = 0;
        bool cancelled = false;
    };

    static HttpServerOptions server_options() {
        HttpServerOptions options;
        options.host = "127.0.0.1";
        options.port = 0;
        return options;
    }

    static Response make_response(http::status status, const std::string& body) {
        Response response{status, 11};
        response.set(http::field::content_type, "application/json");
        response.body() = body;
        return response;
    }

    Response handle(const Request& request) {
        std::lock_guard<std::mutex> lock(mutex_);
        const std::string target = std::string(request.target());
        if (request.method() == http::verb::post &&
            target == "/sdcpp/v1/img_gen") {
            return handle_submit(request);
        }
        if (request.method() == http::verb::get &&
            starts_with(target, "/sdcpp/v1/jobs/")) {
            return handle_get_job(target);
        }
        if (request.method() == http::verb::post &&
            starts_with(target, "/sdcpp/v1/jobs/") &&
            ends_with(target, "/cancel")) {
            return handle_cancel(target);
        }
        return make_response(http::status::not_found,
                             R"({"error":"not found"})");
    }

    Response handle_submit(const Request& request) {
        ++submit_count_;
        try {
            last_submit_body_ = json::parse(request.body());
        } catch (const std::exception&) {
            last_submit_body_ = json::object();
        }
        const std::string id =
            "engine_job_" + std::to_string(++next_engine_id_);
        jobs_[id] = JobEntry{};
        json body{
            {"id", id},
            {"kind", "img_gen"},
            {"status", "queued"},
            {"created", 1700000000},
            {"poll_url", "/sdcpp/v1/jobs/" + id},
        };
        return make_response(http::status::accepted, body.dump());
    }

    Response handle_get_job(const std::string& target) {
        const std::string prefix = "/sdcpp/v1/jobs/";
        const std::string id = target.substr(prefix.size());
        const auto it = jobs_.find(id);
        if (it == jobs_.end()) {
            return make_response(http::status::not_found,
                                 R"({"error":"job not found"})");
        }
        JobEntry& entry = it->second;
        ++entry.polls;
        std::string status;
        if (entry.cancelled) {
            status = "cancelled";
        } else {
            switch (mode_) {
            case Mode::AutoComplete:
            case Mode::BadImagePayload:
                if (entry.polls <= 1) {
                    status = "queued";
                } else if (entry.polls == 2) {
                    status = "generating";
                } else {
                    status = "completed";
                }
                break;
            case Mode::StayGenerating:
                status = entry.polls <= 1 ? "queued" : "generating";
                break;
            case Mode::Fail:
                status = entry.polls <= 1 ? "generating" : "failed";
                break;
            }
        }

        json body{
            {"id", id},
            {"kind", "img_gen"},
            {"status", status},
            {"created", 1700000000},
            {"queue_position", 0},
        };
        if (status == "completed") {
            json images = json::array();
            if (mode_ == Mode::BadImagePayload) {
                images.push_back(json{{"index", 0}, {"b64_json", "!!!"}});
            } else {
                images.push_back(json{{"index", 0}, {"b64_json", "QUJD"}});
                images.push_back(json{{"index", 1}, {"b64_json", "REVG"}});
            }
            body["result"] = json{
                {"output_format", "png"},
                {"images", std::move(images)},
            };
            body["started"] = 1700000001;
            body["completed"] = 1700000002;
        }
        if (status == "failed") {
            body["error"] = json{
                {"code", "fake_generation_failed"},
                {"message", "fake engine failure"},
            };
        }
        return make_response(http::status::ok, body.dump());
    }

    Response handle_cancel(const std::string& target) {
        const std::string prefix = "/sdcpp/v1/jobs/";
        const std::string suffix = "/cancel";
        const std::string id =
            target.substr(prefix.size(), target.size() - prefix.size() - suffix.size());
        if (jobs_.find(id) == jobs_.end()) {
            return make_response(http::status::not_found,
                                 R"({"error":"job not found"})");
        }
        ++cancel_count_;
        if (cancel_status_ == http::status::ok && cancel_marks_cancelled_) {
            jobs_[id].cancelled = true;
        }
        return make_response(cancel_status_, cancel_body_);
    }

    asio::io_context io_;
    HttpServer server_;
    std::thread thread_;
    std::uint16_t port_ = 0;
    std::atomic<bool> stopped_{false};
    mutable std::mutex mutex_;
    Mode mode_ = Mode::AutoComplete;
    std::unordered_map<std::string, JobEntry> jobs_;
    std::size_t next_engine_id_ = 0;
    std::size_t submit_count_ = 0;
    std::size_t cancel_count_ = 0;
    json last_submit_body_ = json::object();
    http::status cancel_status_ = http::status::conflict;
    std::string cancel_body_ = R"({"error":"job is currently generating and cannot be interrupted yet"})";
    bool cancel_marks_cancelled_ = false;
};

class TestEnv {
public:
    TestEnv()
        : artifacts_dir_(make_temp_dir()),
          engine_(),
          io_(),
          runtime_(io_, HttpServerOptions{}, ApiAuth{"secret-token"},
                   make_adapter(artifacts_dir_, engine_.port())) {
        runtime_.start();
        io_thread_ = std::thread([this] { io_.run(); });
    }

    ~TestEnv() {
        stop();
        std::error_code ignored;
        std::filesystem::remove_all(artifacts_dir_, ignored);
    }

    TestEnv(const TestEnv&) = delete;
    TestEnv& operator=(const TestEnv&) = delete;

    std::uint16_t port() const noexcept {
        return runtime_.port();
    }

    FakeEngine& engine() {
        return engine_;
    }

    const std::filesystem::path& artifacts_dir() const {
        return artifacts_dir_;
    }

    void stop() {
        if (stopped_) {
            return;
        }
        stopped_ = true;
        runtime_.stop();
        io_.stop();
        if (io_thread_.joinable()) {
            io_thread_.join();
        }
    }

private:
    static std::filesystem::path make_temp_dir() {
        static std::atomic<std::uint64_t> counter{0};
        const auto stamp = static_cast<std::uint64_t>(
            std::chrono::steady_clock::now().time_since_epoch().count());
        return std::filesystem::temp_directory_path() /
               ("ol_sdworker_jobs_" + std::to_string(stamp) + "_" +
                std::to_string(counter.fetch_add(1)));
    }

    static std::unique_ptr<SdWorkerAdapter> make_adapter(
        const std::filesystem::path& artifacts_dir,
        std::uint16_t engine_port) {
        SdWorkerConfig config;
        config.version = "test-version";
        config.jobs.engine.base_url =
            "http://127.0.0.1:" + std::to_string(engine_port);
        config.jobs.engine.timeout = std::chrono::milliseconds{500};
        config.jobs.artifacts_dir = artifacts_dir.string();
        config.jobs.poll_interval = std::chrono::milliseconds{5};
        config.jobs.max_active_jobs = 8;
        return std::make_unique<SdWorkerAdapter>(std::move(config));
    }

    std::filesystem::path artifacts_dir_;
    FakeEngine engine_;
    asio::io_context io_;
    WorkerRuntime runtime_;
    std::thread io_thread_;
    bool stopped_ = false;
};

Response client_request(
    std::uint16_t port,
    http::verb method,
    const std::string& target,
    const std::string& body = {},
    const std::vector<std::pair<std::string, std::string>>& headers = {}) {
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

json parse_json(const Response& response, const std::string& what) {
    try {
        return json::parse(response.body());
    } catch (const std::exception& error) {
        fail(what + ": invalid JSON: " + error.what());
    }
}

json get_job_json(TestEnv& env, const std::string& id) {
    const Response response = client_request(
        env.port(), http::verb::get, "/api/image/jobs/" + id);
    check(response.result() == http::status::ok,
          "GET job must return 200");
    const json body = parse_json(response, "GET job");
    check(body.contains("job") && body.at("job").is_object(),
          "GET job must wrap the job object");
    return body.at("job");
}

json wait_for_job_state(TestEnv& env,
                        const std::string& id,
                        const std::string& state,
                        std::chrono::milliseconds timeout =
                            std::chrono::milliseconds{4000}) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    json last = json::object();
    while (std::chrono::steady_clock::now() < deadline) {
        const Response response = client_request(
            env.port(), http::verb::get, "/api/image/jobs/" + id);
        if (response.result() == http::status::ok) {
            const json body = parse_json(response, "GET job");
            last = body.at("job");
            if (last.at("state") == state) {
                return last;
            }
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{5});
    }
    fail("job " + id + " did not reach state '" + state +
         "' (last: " + last.dump() + ")");
}

json wait_for_engine_job(TestEnv& env,
                         const std::string& id,
                         std::chrono::milliseconds timeout =
                             std::chrono::milliseconds{4000}) {
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    json last = json::object();
    while (std::chrono::steady_clock::now() < deadline) {
        last = get_job_json(env, id);
        if (last.contains("engine_job_id") &&
            last.at("engine_job_id").is_string() &&
            !last.at("engine_job_id").get<std::string>().empty()) {
            return last;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{5});
    }
    fail("job " + id + " did not record an engine job id (last: " +
         last.dump() + ")");
}

json submit_generate(TestEnv& env, const json& request) {
    const Response response = client_request(
        env.port(), http::verb::post, "/api/image/generate", request.dump());
    check(response.result() == http::status::accepted,
          "POST /api/image/generate must return 202");
    return parse_json(response, "POST generate");
}

std::string read_file(const std::filesystem::path& path) {
    std::ifstream input(path, std::ios::binary);
    if (!input) {
        fail("cannot read artifact file: " + path.string());
    }
    return std::string((std::istreambuf_iterator<char>(input)),
                       std::istreambuf_iterator<char>());
}

json full_generate_request() {
    return json{
        {"model", "sd15"},
        {"prompt", "cat"},
        {"negativePrompt", "blurry"},
        {"width", 512},
        {"height", 768},
        {"steps", 8},
        {"cfg", 7.5},
        {"seed", 4242},
        {"sampler", "euler"},
        {"scheduler", "karras"},
        {"batch", 2},
        {"clipSkip", 2},
        {"outputFormat", "png"},
        {"outputCompression", 9},
        {"lora", json::array({json{
                     {"path", "detail.safetensors"},
                     {"multiplier", 0.75},
                     {"is_high_noise", true},
                 }})},
    };
}

json expected_engine_request() {
    json guidance = json::object();
    guidance["txt_cfg"] = 7.5;
    json sample_params = json::object();
    sample_params["scheduler"] = "karras";
    sample_params["sample_method"] = "euler";
    sample_params["sample_steps"] = 8;
    sample_params["guidance"] = guidance;

    json lora = json::array();
    {
        json item = json::object();
        item["path"] = "detail.safetensors";
        item["multiplier"] = 0.75;
        item["is_high_noise"] = true;
        lora.push_back(item);
    }

    json body = json::object();
    body["prompt"] = "cat";
    body["negative_prompt"] = "blurry";
    body["clip_skip"] = 2;
    body["width"] = 512;
    body["height"] = 768;
    body["seed"] = 4242;
    body["batch_count"] = 2;
    body["sample_params"] = sample_params;
    body["lora"] = lora;
    body["output_format"] = "png";
    body["output_compression"] = 9;
    return body;
}

void test_generate_poll_completed_and_artifacts() {
    TestEnv env;
    env.engine().set_mode(FakeEngine::Mode::AutoComplete);

    const json submitted = submit_generate(env, full_generate_request());
    const std::string job_id = submitted.at("id").get<std::string>();
    check(!job_id.empty(), "generate must return a worker job id");
    check(submitted.at("state") == "queued",
          "generate must report the queued state");
    check(submitted.at("poll_url") == "/api/image/jobs/" + job_id,
          "generate poll_url must point at the job");
    check(submitted.at("model") == "sd15", "generate model must be echoed");
    check(submitted.at("seed") == 4242, "generate seed must be echoed");
    check(submitted.at("width") == 512, "generate width must be echoed");
    check(submitted.at("height") == 768, "generate height must be echoed");
    check(submitted.at("steps") == 8, "generate steps must be echoed");
    check(submitted.at("batch") == 2, "generate batch must be echoed");

    const json completed = wait_for_job_state(env, job_id, "completed");
    check(completed.at("state") == "completed",
          "completed engine job must set the worker job to completed");
    check(completed.at("engine_status") == "completed",
          "engine status must be reflected");
    check(completed.at("engine_job_id").get<std::string>().rfind(
              "engine_job_", 0) == 0,
          "engine job id must be recorded");
    check(completed.at("width") == 512 && completed.at("height") == 768 &&
              completed.at("steps") == 8 && completed.at("seed") == 4242 &&
              completed.at("batch_count") == 2 &&
              completed.at("output_format") == "png",
          "image request metadata must be promoted in the job JSON");

    check(env.engine().submit_count() == 1,
          "generate must submit exactly one engine job");
    check(env.engine().last_submit_body() == expected_engine_request(),
          "native generate request must map to the engine img_gen request");

    check(completed.contains("artifacts") &&
              completed.at("artifacts").is_array() &&
              completed.at("artifacts").size() == 2,
          "completed job must expose two artifacts");
    const json& artifact0 = completed.at("artifacts").at(0);
    const json& artifact1 = completed.at("artifacts").at(1);
    check(artifact0.at("format") == "png" && artifact1.at("format") == "png",
          "artifact format must be png");
    check(artifact0.at("size") == 3 && artifact1.at("size") == 3,
          "artifact byte sizes must be recorded");
    check(artifact0.at("name") == job_id + "-0.png" &&
              artifact1.at("name") == job_id + "-1.png",
          "artifact names must use the worker job id and index");
    check(!artifact0.contains("path") && !artifact1.contains("path"),
          "artifact filesystem paths must not be serialized");

    const std::filesystem::path file0 =
        env.artifacts_dir() / artifact0.at("name").get<std::string>();
    const std::filesystem::path file1 =
        env.artifacts_dir() / artifact1.at("name").get<std::string>();
    check(std::filesystem::exists(file0) && std::filesystem::exists(file1),
          "decoded artifact files must exist");
    check(read_file(file0) == "ABC", "first artifact bytes must match base64");
    check(read_file(file1) == "DEF", "second artifact bytes must match base64");

    const Response list_response =
        client_request(env.port(), http::verb::get, "/api/image/jobs");
    check(list_response.result() == http::status::ok,
          "GET /api/image/jobs must return 200");
    const json list = parse_json(list_response, "GET /api/image/jobs");
    check(list.at("count") == 1 && list.at("jobs").is_array() &&
              list.at("jobs").size() == 1 &&
              list.at("jobs").at(0).at("id") == job_id,
          "job list must contain the completed job");

    const Response public_response = client_request(
        env.port(), http::verb::get, "/api/image/jobs", {},
        {{"Authorization", "Bearer wrong-token"}});
    check(public_response.result() == http::status::ok,
          "native job routes must stay public with an arbitrary token");

    const Response health_response =
        client_request(env.port(), http::verb::get, "/health");
    check(health_response.result() == http::status::ok,
          "GET /health must stay available");
    const json health = parse_json(health_response, "GET /health");
    check(health.at("state") == "not_loaded" &&
              health.at("model_loaded") == false,
          "job completion must not claim a loaded model");
    check(health.at("queue_in_flight") == 0 && health.at("queue_size") == 0,
          "idle JobStore counters must be reflected in health");

    const Response caps_response =
        client_request(env.port(), http::verb::get, "/api/image/capabilities");
    check(caps_response.result() == http::status::ok,
          "GET /api/image/capabilities must stay available");
    const json caps = parse_json(caps_response, "GET capabilities");
    check(caps.at("ready") == false,
          "job throughput must not claim capabilities.ready");
}

void test_engine_failure_marks_worker_job_failed() {
    TestEnv env;
    env.engine().set_mode(FakeEngine::Mode::Fail);

    const json submitted =
        submit_generate(env, json{{"prompt", "x"}, {"seed", 1}});
    const std::string job_id = submitted.at("id").get<std::string>();
    const json failed = wait_for_job_state(env, job_id, "failed");
    check(failed.at("state") == "failed", "engine failure must fail the job");
    check(failed.at("errorCode") == "fake_generation_failed",
          "engine error code must be preserved");
    check(failed.at("error").get<std::string>().find("fake engine failure") !=
              std::string::npos,
          "engine error message must be preserved");
    check(failed.at("engine_status") == "failed",
          "engine failure status must be reflected");
    check(!failed.contains("artifacts"),
          "failed job must not have artifacts");
}

void test_engine_completed_invalid_payload_fails() {
    TestEnv env;
    env.engine().set_mode(FakeEngine::Mode::BadImagePayload);

    const json submitted =
        submit_generate(env, json{{"prompt", "bad image"}, {"seed", 9}});
    const std::string job_id = submitted.at("id").get<std::string>();
    const json failed = wait_for_job_state(env, job_id, "failed");
    check(failed.at("state") == "failed",
          "completed engine job with an invalid artifact must fail the worker job");
    check(failed.at("engine_status") == "completed",
          "the engine completed status must still be visible");
    check(failed.at("errorCode") == "invalid_image_base64",
          "invalid image payload must use invalid_image_base64");
    check(!failed.contains("artifacts"),
          "invalid image payload must not record artifacts");
}

void test_missing_engine_marks_worker_job_failed() {
    TestEnv env;
    env.engine().stop();

    const json submitted =
        submit_generate(env, json{{"prompt", "x"}, {"seed", 1}});
    const std::string job_id = submitted.at("id").get<std::string>();
    const json failed = wait_for_job_state(
        env, job_id, "failed", std::chrono::milliseconds{6000});
    check(failed.at("state") == "failed",
          "missing engine must fail the worker job");
    check(failed.at("errorCode") == "engine_unavailable",
          "missing engine must report engine_unavailable");
    check(failed.at("error").get<std::string>().find("sd-server request POST") !=
              std::string::npos,
          "missing engine must preserve the transport failure");
}

void test_queued_cancel_and_running_conflict() {
    TestEnv env;
    env.engine().set_mode(FakeEngine::Mode::StayGenerating);
    env.engine().set_cancel_response(
        http::status::conflict,
        R"({"error":"job is currently generating and cannot be interrupted yet"})",
        false);

    const json first = submit_generate(env, json{{"prompt", "first"}, {"seed", 1}});
    const std::string first_id = first.at("id").get<std::string>();
    wait_for_job_state(env, first_id, "running");
    wait_for_engine_job(env, first_id);

    const json second = submit_generate(env, json{{"prompt", "second"}, {"seed", 2}});
    const std::string second_id = second.at("id").get<std::string>();
    check(second.at("state") == "queued",
          "a second job must remain queued behind the running job");
    check(get_job_json(env, second_id).at("state") == "queued",
          "the queued job must be visible as queued");
    const std::size_t submits_after_second = env.engine().submit_count();
    if (submits_after_second != 1) {
        fail("the queued job must not have been submitted to the engine "
             "(submit_count=" + std::to_string(submits_after_second) +
             ", first=" + get_job_json(env, first_id).dump() +
             ", second=" + get_job_json(env, second_id).dump() + ")");
    }

    const Response health_before =
        client_request(env.port(), http::verb::get, "/health");
    const json health_before_json = parse_json(health_before, "GET /health");
    check(health_before_json.at("queue_in_flight") == 1 &&
              health_before_json.at("queue_size") == 1,
          "health must reflect one running and one queued job");

    const Response caps_before = client_request(
        env.port(), http::verb::get, "/api/image/capabilities");
    const json caps_before_json =
        parse_json(caps_before, "GET capabilities");
    check(caps_before_json.at("limits").at("queue_in_flight") == 1 &&
              caps_before_json.at("limits").at("queue_waiting") == 1 &&
              caps_before_json.at("limits").at("queue_size") == 0,
          "capabilities queue counters must reflect JobStore running/queued jobs");

    const Response cancel_second = client_request(
        env.port(), http::verb::post,
        "/api/image/jobs/" + second_id + "/cancel");
    check(cancel_second.result() == http::status::ok,
          "cancelling a queued job must return 200");
    const json cancel_second_body =
        parse_json(cancel_second, "POST cancel queued");
    check(cancel_second_body.at("status") == "cancelled",
          "queued cancel must report cancelled");
    check(cancel_second_body.at("job").at("state") == "canceled",
          "queued cancel must use the local JobStore state");
    check(env.engine().submit_count() == 1,
          "cancelling a queued job must not submit it to the engine");
    check(env.engine().cancel_count() == 0,
          "cancelling a queued job must not call engine cancel");

    const Response health_after =
        client_request(env.port(), http::verb::get, "/health");
    const json health_after_json = parse_json(health_after, "GET /health");
    check(health_after_json.at("queue_in_flight") == 1 &&
              health_after_json.at("queue_size") == 0,
          "cancelled queued job must leave the queue counter");

    const Response cancel_first = client_request(
        env.port(), http::verb::post,
        "/api/image/jobs/" + first_id + "/cancel");
    check(cancel_first.result() == http::status::conflict,
          "engine cancel conflict must be surfaced as HTTP 409");
    const json cancel_first_body =
        parse_json(cancel_first, "POST cancel running");
    check(cancel_first_body.at("code") == "cannot_cancel_generating",
          "engine cancel conflict must use cannot_cancel_generating");
    check(get_job_json(env, first_id).at("state") == "running",
          "conflicting cancel must leave the job running");
    check(env.engine().cancel_count() == 1,
          "queued cancel must not call engine; running cancel must call it once");

    const auto stop_started = std::chrono::steady_clock::now();
    env.stop();
    const auto stopped_after = std::chrono::steady_clock::now();
    check(stopped_after - stop_started < std::chrono::seconds{5},
          "stopping with a running job must not leak or hang");
}

void test_running_cancel_accepted_then_cancelled() {
    TestEnv env;
    env.engine().set_mode(FakeEngine::Mode::StayGenerating);
    env.engine().set_cancel_response(
        http::status::ok, R"({"status":"cancelled"})", true);

    const json submitted =
        submit_generate(env, json{{"prompt", "cancel me"}, {"seed", 7}});
    const std::string job_id = submitted.at("id").get<std::string>();
    wait_for_job_state(env, job_id, "running");
    wait_for_engine_job(env, job_id);

    const Response cancel = client_request(
        env.port(), http::verb::post,
        "/api/image/jobs/" + job_id + "/cancel");
    check(cancel.result() == http::status::ok,
          "accepted engine cancel must return 200");
    const json cancel_body = parse_json(cancel, "POST cancel accepted");
    check(cancel_body.at("status") == "canceling",
          "accepted running cancel must not claim completion");
    check(cancel_body.at("job").is_object(),
          "accepted running cancel must return the job snapshot");

    const json canceled = wait_for_job_state(env, job_id, "canceled");
    check(canceled.at("engine_status") == "cancelled",
          "engine cancelled status must be reflected");
    check(env.engine().cancel_count() == 1,
          "running cancel must call the engine once");
}

void test_list_get_cancel_404() {
    TestEnv env;

    const Response list_response =
        client_request(env.port(), http::verb::get, "/api/image/jobs");
    check(list_response.result() == http::status::ok,
          "empty job list must return 200");
    const json list = parse_json(list_response, "GET jobs");
    check(list.at("jobs").is_array() && list.at("jobs").empty() &&
              list.at("count") == 0,
          "empty job list must contain an empty array");

    const Response missing = client_request(
        env.port(), http::verb::get, "/api/image/jobs/job-nope");
    check(missing.result() == http::status::not_found,
          "unknown job must return 404");
    const json missing_body = parse_json(missing, "GET missing job");
    check(missing_body.at("code") == "job_not_found",
          "unknown job must use job_not_found");

    const Response cancel_missing = client_request(
        env.port(), http::verb::post, "/api/image/jobs/job-nope/cancel");
    check(cancel_missing.result() == http::status::not_found,
          "cancelling an unknown job must return 404");
    check(parse_json(cancel_missing, "POST cancel unknown").at("code") ==
              "job_not_found",
          "unknown cancel must use job_not_found");

    const Response empty_get =
        client_request(env.port(), http::verb::get, "/api/image/jobs/");
    check(empty_get.result() == http::status::bad_request,
          "empty job id must return 400");
}

void test_malformed_generate_requests() {
    TestEnv env;

    const Response invalid = client_request(
        env.port(), http::verb::post, "/api/image/generate", "{not-json");
    check(invalid.result() == http::status::bad_request,
          "malformed JSON must return 400");
    check(parse_json(invalid, "invalid generate").contains("error"),
          "malformed JSON error must be JSON");

    const Response missing_prompt =
        client_request(env.port(), http::verb::post, "/api/image/generate",
                       json{{"prompt", "   "}}.dump());
    check(missing_prompt.result() == http::status::bad_request,
          "empty prompt must return 400");
    check(parse_json(missing_prompt, "missing prompt").at("error") ==
              "prompt is required",
          "empty prompt must report prompt is required");

    const Response wrong_type =
        client_request(env.port(), http::verb::post, "/api/image/generate",
                       json{{"prompt", "x"}, {"width", "512"}}.dump());
    check(wrong_type.result() == http::status::bad_request,
          "wrong field type must return 400");
    check(parse_json(wrong_type, "wrong type").at("error")
                  .get<std::string>()
                  .find("width") != std::string::npos,
          "wrong field type must identify the field");

    const Response sync = client_request(
        env.port(), http::verb::post, "/api/image/generate",
        json{{"prompt", "x"}, {"sync", true}}.dump());
    check(sync.result() == http::status::not_implemented,
          "sync generation must be explicit not_implemented");
    check(parse_json(sync, "sync generate").at("code") == "not_implemented",
          "sync generation must use not_implemented");

    const Response url_mode = client_request(
        env.port(), http::verb::post, "/api/image/generate",
        json{{"prompt", "x"}, {"responseFormat", "url"}}.dump());
    check(url_mode.result() == http::status::not_implemented,
          "url responseFormat must be explicit not_implemented");

    check(env.engine().submit_count() == 0,
          "invalid generate requests must not submit engine jobs");
}

void test_clean_stop_with_running_and_queued_jobs() {
    TestEnv env;
    env.engine().set_mode(FakeEngine::Mode::StayGenerating);

    const json first = submit_generate(env, json{{"prompt", "first"}, {"seed", 1}});
    const std::string first_id = first.at("id").get<std::string>();
    wait_for_job_state(env, first_id, "running");
    wait_for_engine_job(env, first_id);

    const json second = submit_generate(env, json{{"prompt", "second"}, {"seed", 2}});
    check(second.at("state") == "queued",
          "second job must be queued before stop");

    const auto stop_started = std::chrono::steady_clock::now();
    env.stop();
    const auto stopped_after = std::chrono::steady_clock::now();
    check(stopped_after - stop_started < std::chrono::seconds{5},
          "service stop must join the executor without leaking it");
}

} // namespace

int main() {
    test_generate_poll_completed_and_artifacts();
    test_engine_failure_marks_worker_job_failed();
    test_engine_completed_invalid_payload_fails();
    test_missing_engine_marks_worker_job_failed();
    test_queued_cancel_and_running_conflict();
    test_running_cancel_accepted_then_cancelled();
    test_list_get_cancel_404();
    test_malformed_generate_requests();
    test_clean_stop_with_running_and_queued_jobs();

    std::cout << "PASS: sdworker image job service generate/poll/cancel\n";
    return 0;
}
