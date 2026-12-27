#include "ol/adapters/sdworker/sd_engine_client.hpp"

#include "ol/worker_runtime/http_server.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/http.hpp>

#include <chrono>
#include <cstdint>
#include <cstdlib>
#include <iostream>
#include <mutex>
#include <string>
#include <thread>
#include <utility>

namespace asio = boost::asio;
namespace http = boost::beast::http;
using tcp = asio::ip::tcp;

namespace {

using json = nlohmann::json;

using ol::adapters::sdworker::SdCancelJobOutcome;
using ol::adapters::sdworker::SdEngineClient;
using ol::adapters::sdworker::SdEngineClientConfig;
using ol::adapters::sdworker::SdEngineErrorKind;
using ol::adapters::sdworker::SdImgGenLoraRef;
using ol::adapters::sdworker::SdImgGenRequest;
using ol::adapters::sdworker::SdImgGenSampleParams;
using ol::adapters::sdworker::serialize_img_gen_request;
using ol::worker_runtime::HttpServer;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;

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

// Fake sd-server built on the common async HttpServer: capabilities plus the
// native img_gen/jobs/cancel protocol.
class FakeEngine {
public:
    FakeEngine()
        : server_(io_, server_options(), [this](const Request& request) {
              return handle(request);
          }) {
        server_.start();
        port_ = server_.port();
        thread_ = std::thread([this] { io_.run(); });
    }

    ~FakeEngine() {
        server_.stop();
        io_.stop();
        if (thread_.joinable()) {
            thread_.join();
        }
    }

    FakeEngine(const FakeEngine&) = delete;
    FakeEngine& operator=(const FakeEngine&) = delete;

    std::uint16_t port() const noexcept {
        return port_;
    }

    void set_capabilities_response(http::status status, std::string body) {
        std::lock_guard<std::mutex> lock(mutex_);
        capabilities_status_ = status;
        capabilities_body_ = std::move(body);
    }

    void set_submit_response(http::status status, std::string body) {
        std::lock_guard<std::mutex> lock(mutex_);
        submit_status_ = status;
        submit_body_ = std::move(body);
    }

    void set_job_response(http::status status, std::string body) {
        std::lock_guard<std::mutex> lock(mutex_);
        job_status_ = status;
        job_body_ = std::move(body);
    }

    void set_cancel_response(http::status status, std::string body) {
        std::lock_guard<std::mutex> lock(mutex_);
        cancel_status_ = status;
        cancel_body_ = std::move(body);
    }

    http::verb last_method() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_method_;
    }

    std::string last_target() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_target_;
    }

    std::string last_accept() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_accept_;
    }

    std::string last_content_type() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_content_type_;
    }

    std::string last_body() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return last_body_;
    }

private:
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
        last_method_ = request.method();
        last_target_ = std::string(request.target());
        last_accept_ = std::string(request[http::field::accept]);
        last_content_type_ = std::string(request[http::field::content_type]);
        last_body_ = request.body();

        if (request.method() == http::verb::get &&
            last_target_ == "/sdcpp/v1/capabilities") {
            return make_response(capabilities_status_, capabilities_body_);
        }
        if (request.method() == http::verb::post &&
            last_target_ == "/sdcpp/v1/img_gen") {
            return make_response(submit_status_, submit_body_);
        }
        if (request.method() == http::verb::post &&
            starts_with(last_target_, "/sdcpp/v1/jobs/") &&
            ends_with(last_target_, "/cancel")) {
            return make_response(cancel_status_, cancel_body_);
        }
        if (request.method() == http::verb::get &&
            starts_with(last_target_, "/sdcpp/v1/jobs/")) {
            return make_response(job_status_, job_body_);
        }
        return make_response(http::status::not_found, R"({"error":"not found"})");
    }

    asio::io_context io_;
    HttpServer server_;
    std::thread thread_;
    std::uint16_t port_ = 0;
    mutable std::mutex mutex_;

    http::status capabilities_status_ = http::status::ok;
    std::string capabilities_body_ = "{}";
    http::status submit_status_ = http::status::not_found;
    std::string submit_body_ = R"({"error":"submit not configured"})";
    http::status job_status_ = http::status::not_found;
    std::string job_body_ = R"({"error":"job not configured"})";
    http::status cancel_status_ = http::status::not_found;
    std::string cancel_body_ = R"({"error":"cancel not configured"})";

    http::verb last_method_ = http::verb::unknown;
    std::string last_target_;
    std::string last_accept_;
    std::string last_content_type_;
    std::string last_body_;
};

SdEngineClientConfig config_for(std::uint16_t port) {
    SdEngineClientConfig config;
    config.base_url = "http://127.0.0.1:" + std::to_string(port);
    config.timeout = std::chrono::milliseconds{1500};
    return config;
}

std::uint16_t unused_port() {
    asio::io_context io;
    tcp::acceptor acceptor(
        io, tcp::endpoint(asio::ip::make_address("127.0.0.1"), 0));
    const std::uint16_t port = acceptor.local_endpoint().port();
    acceptor.close();
    return port;
}

SdImgGenRequest full_request() {
    SdImgGenRequest request;
    request.prompt = "cat";
    request.negative_prompt = "blurry";
    request.clip_skip = 2;
    request.width = 512;
    request.height = 768;
    request.seed = 12345;
    request.batch_count = 3;
    request.sample_params = SdImgGenSampleParams{};
    request.sample_params->scheduler = "karras";
    request.sample_params->sample_method = "euler";
    request.sample_params->sample_steps = 20;
    request.sample_params->eta = 0.5;
    request.sample_params->shifted_timestep = 10;
    request.sample_params->flow_shift = 1.5;
    request.sample_params->guidance = ol::adapters::sdworker::SdImgGenGuidance{};
    request.sample_params->guidance->txt_cfg = 7.0;
    request.sample_params->guidance->img_cfg = 3.5;
    request.lora.push_back(SdImgGenLoraRef{});
    request.lora[0].path = "detail.safetensors";
    request.lora[0].multiplier = 0.75;
    request.lora[0].is_high_noise = true;
    request.lora.push_back(SdImgGenLoraRef{});
    request.lora[1].path = "other.safetensors";
    request.output_format = "png";
    request.output_compression = 9;
    request.init_image = "aW5pdA==";
    request.mask_image = "bWFzaw==";
    request.strength = 0.6;
    return request;
}

json expected_full_request_body() {
    json guidance = json::object();
    guidance["txt_cfg"] = 7.0;
    guidance["img_cfg"] = 3.5;

    json sample_params = json::object();
    sample_params["scheduler"] = "karras";
    sample_params["sample_method"] = "euler";
    sample_params["sample_steps"] = 20;
    sample_params["eta"] = 0.5;
    sample_params["shifted_timestep"] = 10;
    sample_params["flow_shift"] = 1.5;
    sample_params["guidance"] = guidance;

    json loras = json::array();
    {
        json lora = json::object();
        lora["path"] = "detail.safetensors";
        lora["multiplier"] = 0.75;
        lora["is_high_noise"] = true;
        loras.push_back(lora);
    }
    {
        json lora = json::object();
        lora["path"] = "other.safetensors";
        loras.push_back(lora);
    }

    json body = json::object();
    body["prompt"] = "cat";
    body["negative_prompt"] = "blurry";
    body["clip_skip"] = 2;
    body["width"] = 512;
    body["height"] = 768;
    body["seed"] = 12345;
    body["batch_count"] = 3;
    body["sample_params"] = sample_params;
    body["lora"] = loras;
    body["output_format"] = "png";
    body["output_compression"] = 9;
    body["init_image"] = "aW5pdA==";
    body["mask_image"] = "bWFzaw==";
    body["strength"] = 0.6;
    return body;
}

void test_request_serialization() {
    SdImgGenRequest minimal;
    minimal.prompt = "cat";
    minimal.seed = 0;

    const std::string minimal_text = serialize_img_gen_request(minimal);
    check(minimal_text == serialize_img_gen_request(minimal),
          "img_gen serialization must be deterministic");

    json expected_minimal = json::object();
    expected_minimal["prompt"] = "cat";
    expected_minimal["seed"] = 0;
    check(json::parse(minimal_text) == expected_minimal,
          "minimal img_gen body must emit only prompt and seed");

    SdImgGenRequest zero_optionals;
    zero_optionals.prompt = "p";
    zero_optionals.seed = 1;
    zero_optionals.clip_skip = 0;
    zero_optionals.output_compression = 0;
    zero_optionals.strength = 0.0;
    zero_optionals.sample_params = SdImgGenSampleParams{};
    const json zero_json = json::parse(serialize_img_gen_request(zero_optionals));
    check(zero_json.at("clip_skip") == 0,
          "explicit clip_skip=0 must be serialized");
    check(zero_json.at("output_compression") == 0,
          "explicit output_compression=0 must be serialized");
    check(zero_json.at("strength").is_number_float() &&
              zero_json.at("strength").get<double>() == 0.0,
          "explicit strength=0.0 must be serialized");
    check(zero_json.contains("sample_params") &&
              zero_json.at("sample_params").is_object() &&
              zero_json.at("sample_params").empty(),
          "a present empty sample_params must serialize as an empty object");
    check(!zero_json.contains("negative_prompt") && !zero_json.contains("width") &&
              !zero_json.contains("height") && !zero_json.contains("batch_count") &&
              !zero_json.contains("lora") && !zero_json.contains("output_format") &&
              !zero_json.contains("init_image") && !zero_json.contains("mask_image"),
          "empty Go omitempty fields must not be serialized");

    const SdImgGenRequest full = full_request();
    const std::string full_text = serialize_img_gen_request(full);
    check(full_text == serialize_img_gen_request(full),
          "full img_gen serialization must be deterministic");
    check(json::parse(full_text) == expected_full_request_body(),
          "full img_gen body must match the Go ImgGenRequest field set");
}

void test_submit_success() {
    FakeEngine engine;
    engine.set_submit_response(
        http::status::accepted,
        R"JSON({
          "id":"job_1",
          "kind":"img_gen",
          "status":"queued",
          "created":1700000000,
          "poll_url":"/sdcpp/v1/jobs/job_1",
          "future_field":"ignored"
        })JSON");

    const SdEngineClient client(config_for(engine.port()));
    const SdImgGenRequest request = full_request();
    const auto result = client.submit_img_gen(request);

    check(result.ok, "202 img_gen submit must succeed");
    check(result.http_status == 202, "submit must preserve HTTP 202");
    check(result.error.kind == SdEngineErrorKind::none,
          "successful submit must not set an error kind");
    check(result.response.id == "job_1", "submit id must be parsed");
    check(result.response.kind == "img_gen", "submit kind must be parsed");
    check(result.response.status == "queued", "submit status must be parsed");
    check(result.response.created == 1700000000, "submit created must be parsed");
    check(result.response.poll_url == "/sdcpp/v1/jobs/job_1",
          "submit poll_url must be parsed");

    check(engine.last_method() == http::verb::post, "submit must use POST");
    check(engine.last_target() == "/sdcpp/v1/img_gen",
          "submit must use the native img_gen route");
    check(engine.last_accept() == "application/json",
          "submit must request application/json");
    check(engine.last_content_type() == "application/json",
          "submit must send a JSON content type");
    check(engine.last_body() == serialize_img_gen_request(request),
          "submit body must be the deterministic img_gen request JSON");

    engine.set_submit_response(
        http::status::ok,
        R"({"id":"job_2","kind":"img_gen","status":"queued","created":1,"poll_url":"/sdcpp/v1/jobs/job_2"})");
    const auto accepted_200 = client.submit_img_gen(request);
    check(accepted_200.ok && accepted_200.http_status == 200,
          "submit must accept HTTP 200 as the Go client does");
}

void test_submit_errors() {
    FakeEngine engine;
    const SdEngineClient client(config_for(engine.port()));
    SdImgGenRequest request;
    request.prompt = "cat";
    request.seed = 1;

    engine.set_submit_response(
        http::status::too_many_requests,
        R"({"error":"job queue is full","code":"engine_queue_full"})");
    const auto queue_full = client.submit_img_gen(request);
    check(!queue_full.ok, "429 img_gen submit must fail");
    check(queue_full.http_status == 429, "submit result must preserve HTTP 429");
    check(queue_full.error.kind == SdEngineErrorKind::status,
          "429 must be a status error");
    check(queue_full.error.http_status == 429,
          "submit status error must expose 429");
    check(queue_full.error.code == "engine_queue_full",
          "submit status error must extract the engine code");
    check(queue_full.error.message.find("job queue is full") != std::string::npos,
          "submit status error must include the engine message");

    engine.set_submit_response(http::status::accepted, "{not-json");
    const auto malformed = client.submit_img_gen(request);
    check(!malformed.ok, "malformed submit JSON must fail");
    check(malformed.http_status == 202,
          "submit parse error must retain HTTP status");
    check(malformed.error.kind == SdEngineErrorKind::parse,
          "malformed submit JSON must be a parse error");
    check(malformed.error.http_status == 202,
          "submit parse error must expose the HTTP status");
    check(malformed.error.message.find("parse img_gen response:") == 0,
          "submit parse error must identify img_gen parsing");
    check(malformed.error.body_excerpt == "{not-json",
          "submit parse error must retain a body excerpt");

    engine.set_submit_response(http::status::accepted, R"({"status":"queued"})");
    const auto missing_id = client.submit_img_gen(request);
    check(!missing_id.ok, "submit response without an id must fail");
    check(missing_id.error.kind == SdEngineErrorKind::parse,
          "missing submit id must be a parse error");
    check(missing_id.error.message.find("no job id") != std::string::npos,
          "missing submit id must be explained");
}

void test_submit_transport_failure() {
    const std::uint16_t port = unused_port();
    SdEngineClientConfig config = config_for(port);
    config.timeout = std::chrono::milliseconds{500};
    const SdEngineClient client(config);

    SdImgGenRequest request;
    request.prompt = "cat";
    request.seed = 1;
    const auto result = client.submit_img_gen(request);

    check(!result.ok, "submit against a closed port must fail");
    check(result.http_status == 0,
          "transport failure must not report an HTTP status");
    check(result.error.kind == SdEngineErrorKind::transport,
          "closed port must be a transport error");
    check(result.error.http_status == 0,
          "transport error must not have an HTTP status");
    check(result.error.message.find("sd-server request POST") != std::string::npos,
          "transport error must name the POST request");
    check(result.error.message.find("failed:") != std::string::npos,
          "transport error must include the underlying failure");
}

void test_get_job_states() {
    FakeEngine engine;
    const SdEngineClient client(config_for(engine.port()));

    engine.set_job_response(
        http::status::ok,
        R"JSON({
          "id":"job_1",
          "kind":"img_gen",
          "status":"generating",
          "created":1700000000,
          "started":1700000001,
          "completed":null,
          "queue_position":0,
          "future_job_field":{"x":1}
        })JSON");
    const auto running = client.get_job("job_1");
    check(running.ok, "running engine job must parse");
    check(running.http_status == 200, "get_job must preserve HTTP 200");
    check(running.error.kind == SdEngineErrorKind::none,
          "successful get_job must not set an error kind");
    check(running.job.id == "job_1", "job id must be parsed");
    check(running.job.kind == "img_gen", "job kind must be parsed");
    check(running.job.status == "generating", "job status must be parsed");
    check(running.job.created == 1700000000, "job created must be parsed");
    check(running.job.started.has_value() && running.job.started.value() == 1700000001,
          "job started must be parsed");
    check(!running.job.completed.has_value(), "null completed must stay unset");
    check(running.job.queue_position == 0, "job queue_position must be parsed");
    check(!running.job.result.has_value(), "running job has no result");
    check(!running.job.error.has_value(), "running job has no error");
    check(running.job.raw.at("future_job_field").at("x") == 1,
          "unknown job fields must remain in raw");
    check(engine.last_method() == http::verb::get, "get_job must use GET");
    check(engine.last_target() == "/sdcpp/v1/jobs/job_1",
          "get_job must use the native jobs route");
    check(engine.last_content_type().empty(),
          "get_job must not send a content type");
    check(engine.last_body().empty(), "get_job must not send a body");

    engine.set_job_response(
        http::status::ok,
        R"JSON({
          "id":"job_1",
          "kind":"img_gen",
          "status":"completed",
          "created":1700000000,
          "started":1700000001,
          "completed":1700000002,
          "queue_position":0,
          "result":{
            "output_format":"png",
            "images":[{"index":0,"b64_json":"AAA"},{"index":1,"b64_json":"BBB"}],
            "mime_type":"image/png",
            "frame_count":2,
            "future_result_field":true
          }
        })JSON");
    const auto completed = client.get_job("job_1");
    check(completed.ok, "completed engine job must parse");
    check(completed.job.status == "completed", "completed status must be parsed");
    check(completed.job.completed.has_value() &&
              completed.job.completed.value() == 1700000002,
          "job completed timestamp must be parsed");
    check(completed.job.result.has_value(),
          "completed job must expose its result");
    const auto& job_result = completed.job.result.value();
    check(job_result.output_format == "png",
          "result output_format must be parsed");
    check(job_result.images.size() == 2, "result images must be parsed");
    check(job_result.images[0].index == 0 && job_result.images[0].b64_json == "AAA",
          "first result image must be parsed");
    check(job_result.images[1].index == 1 && job_result.images[1].b64_json == "BBB",
          "second result image must be parsed");
    check(job_result.mime_type == "image/png",
          "result mime_type must be parsed");
    check(job_result.frame_count == 2, "result frame_count must be parsed");
    check(!completed.job.error.has_value(), "completed job has no error");
    check(completed.job.raw.at("result").at("future_result_field") == true,
          "unknown result fields must remain in raw");

    engine.set_job_response(
        http::status::ok,
        R"JSON({
          "id":"job_1",
          "kind":"img_gen",
          "status":"failed",
          "created":1700000000,
          "queue_position":0,
          "error":{"code":"generation_failed","message":"boom"}
        })JSON");
    const auto failed = client.get_job("job_1");
    check(failed.ok, "failed engine job payload itself must parse");
    check(failed.job.status == "failed", "failed status must be parsed");
    check(!failed.job.result.has_value(), "failed job has no result");
    check(failed.job.error.has_value(), "failed job must expose its error");
    check(failed.job.error->code == "generation_failed",
          "job error code must be parsed");
    check(failed.job.error->message == "boom",
          "job error message must be parsed");
}

void test_get_job_errors() {
    FakeEngine engine;
    const SdEngineClient client(config_for(engine.port()));

    engine.set_job_response(http::status::ok, "{not-json");
    const auto malformed = client.get_job("job_1");
    check(!malformed.ok, "malformed job JSON must fail");
    check(malformed.http_status == 200, "get_job parse error must retain status");
    check(malformed.error.kind == SdEngineErrorKind::parse,
          "malformed job JSON must be a parse error");
    check(malformed.error.http_status == 200,
          "get_job parse error must expose HTTP status");
    check(malformed.error.message.find("parse job job_1:") == 0,
          "get_job parse error must identify the job id");
    check(malformed.error.body_excerpt == "{not-json",
          "get_job parse error must retain a body excerpt");

    engine.set_job_response(http::status::ok, R"({"result":[]})");
    const auto wrong_type = client.get_job("job_1");
    check(!wrong_type.ok, "wrong job result type must fail parsing");
    check(wrong_type.error.kind == SdEngineErrorKind::parse,
          "wrong job result type must be a parse error");
    check(wrong_type.error.message.find("job field 'result'") != std::string::npos,
          "wrong job result type must identify the field");

    engine.set_job_response(http::status::not_found, R"({"error":"job not found"})");
    const auto missing = client.get_job("job_1");
    check(!missing.ok, "unknown engine job must fail");
    check(missing.http_status == 404, "get_job must preserve HTTP 404");
    check(missing.error.kind == SdEngineErrorKind::status,
          "unknown engine job must be a status error");
    check(missing.error.http_status == 404,
          "get_job status error must expose 404");
    check(missing.error.message.find("job not found") != std::string::npos,
          "get_job status error must include the engine message");

    const auto empty = client.get_job("");
    check(!empty.ok, "empty job id must fail");
    check(empty.error.kind == SdEngineErrorKind::invalid_config,
          "empty job id must be an invalid_config error");
    check(empty.error.message.find("empty") != std::string::npos,
          "empty job id must be explained");

    engine.set_job_response(http::status::ok, R"({"id":"job/1","status":"queued"})");
    const auto escaped = client.get_job("job/1");
    check(escaped.ok, "job id with a slash must still parse");
    check(engine.last_target() == "/sdcpp/v1/jobs/job%2F1",
          "job id must be path-escaped");
}

void test_cancel_classification() {
    FakeEngine engine;
    const SdEngineClient client(config_for(engine.port()));

    engine.set_cancel_response(http::status::ok, "");
    const auto cancel_ok = client.cancel_job("job_1");
    check(cancel_ok.ok, "HTTP 200 cancel must succeed");
    check(cancel_ok.outcome == SdCancelJobOutcome::accepted,
          "HTTP 200 cancel must be classified as accepted");
    check(cancel_ok.http_status == 200, "cancel must preserve HTTP 200");
    check(cancel_ok.error.kind == SdEngineErrorKind::none,
          "successful cancel must not set an error kind");
    check(engine.last_method() == http::verb::post, "cancel must use POST");
    check(engine.last_target() == "/sdcpp/v1/jobs/job_1/cancel",
          "cancel must use the native cancel route");
    check(engine.last_accept() == "application/json",
          "cancel must request application/json");
    check(engine.last_content_type().empty(),
          "cancel must not send a content type without a body");
    check(engine.last_body().empty(), "cancel must not send a body");
    check(ol::adapters::sdworker::to_string(SdCancelJobOutcome::conflict) == "conflict",
          "cancel outcome names must be stable");

    engine.set_cancel_response(http::status::no_content, "");
    const auto cancel_204 = client.cancel_job("job_1");
    check(cancel_204.ok && cancel_204.http_status == 204 &&
              cancel_204.outcome == SdCancelJobOutcome::accepted,
          "any 2xx cancel must be classified as accepted");

    engine.set_cancel_response(http::status::not_found, R"({"error":"job not found"})");
    const auto cancel_404 = client.cancel_job("job_1");
    check(!cancel_404.ok, "HTTP 404 cancel must fail");
    check(cancel_404.outcome == SdCancelJobOutcome::not_found,
          "HTTP 404 cancel must be classified as not_found");
    check(cancel_404.http_status == 404, "cancel must preserve HTTP 404");
    check(cancel_404.error.kind == SdEngineErrorKind::status,
          "HTTP 404 cancel must be a status error");
    check(cancel_404.error.http_status == 404,
          "cancel status error must expose 404");
    check(cancel_404.error.message.find("job not found") != std::string::npos,
          "cancel 404 must include the engine message");

    engine.set_cancel_response(
        http::status::conflict,
        R"({"error":{"code":"job_generating","message":"job is currently generating"},"code":"outer"})");
    const auto cancel_409 = client.cancel_job("job_1");
    check(!cancel_409.ok, "HTTP 409 cancel must fail");
    check(cancel_409.outcome == SdCancelJobOutcome::conflict,
          "HTTP 409 cancel must be classified as conflict");
    check(cancel_409.http_status == 409, "cancel must preserve HTTP 409");
    check(cancel_409.error.kind == SdEngineErrorKind::status,
          "HTTP 409 cancel must be a status error");
    check(cancel_409.error.http_status == 409,
          "cancel status error must expose 409");
    check(cancel_409.error.code == "job_generating",
          "cancel error code must be extracted from the nested error");
    check(cancel_409.error.message.find("job is currently generating") !=
              std::string::npos,
          "cancel 409 must include the engine message");

    engine.set_cancel_response(http::status::gone, R"({"error":"job expired"})");
    const auto cancel_410 = client.cancel_job("job_1");
    check(!cancel_410.ok, "HTTP 410 cancel must fail");
    check(cancel_410.outcome == SdCancelJobOutcome::gone,
          "HTTP 410 cancel must be classified as gone");
    check(cancel_410.error.kind == SdEngineErrorKind::status,
          "HTTP 410 cancel must be a status error");
    check(cancel_410.error.http_status == 410,
          "cancel status error must expose 410");
    check(cancel_410.error.message.find("job expired") != std::string::npos,
          "cancel 410 must include the engine message");

    engine.set_cancel_response(http::status::internal_server_error, "boom");
    const auto cancel_500 = client.cancel_job("job_1");
    check(!cancel_500.ok, "HTTP 500 cancel must fail");
    check(cancel_500.outcome == SdCancelJobOutcome::other_status,
          "other cancel status must be classified as other_status");
    check(cancel_500.error.kind == SdEngineErrorKind::status,
          "HTTP 500 cancel must be a status error");
    check(cancel_500.error.http_status == 500,
          "cancel status error must expose 500");
    check(cancel_500.error.message.find("boom") != std::string::npos,
          "non-JSON cancel error body must be preserved");

    const auto cancel_empty = client.cancel_job("");
    check(!cancel_empty.ok, "empty job id cancel must fail");
    check(cancel_empty.outcome == SdCancelJobOutcome::invalid_config,
          "empty job id cancel must be invalid_config");
    check(cancel_empty.error.kind == SdEngineErrorKind::invalid_config,
          "empty job id cancel must set invalid_config error");

    engine.set_cancel_response(http::status::ok, "");
    const auto cancel_escaped = client.cancel_job("job/1");
    check(cancel_escaped.ok, "job id with a slash must still cancel");
    check(engine.last_target() == "/sdcpp/v1/jobs/job%2F1/cancel",
          "cancel job id must be path-escaped");
}

void test_job_invalid_config() {
    SdEngineClientConfig config;
    config.base_url = "https://127.0.0.1:18094";
    const SdEngineClient client(config);

    SdImgGenRequest request;
    request.prompt = "cat";
    request.seed = 0;

    const auto submit = client.submit_img_gen(request);
    check(!submit.ok && submit.error.kind == SdEngineErrorKind::invalid_config,
          "submit must reject a non-http base URL");

    const auto job = client.get_job("job_1");
    check(!job.ok && job.error.kind == SdEngineErrorKind::invalid_config,
          "get_job must reject a non-http base URL");

    const auto cancel = client.cancel_job("job_1");
    check(!cancel.ok &&
              cancel.outcome == SdCancelJobOutcome::invalid_config &&
              cancel.error.kind == SdEngineErrorKind::invalid_config,
          "cancel must reject a non-http base URL");
}

} // namespace

int main() {
    test_request_serialization();
    test_submit_success();
    test_submit_errors();
    test_submit_transport_failure();
    test_get_job_states();
    test_get_job_errors();
    test_cancel_classification();
    test_job_invalid_config();

    std::cout << "PASS: sdworker engine client job protocol\n";
    return 0;
}
