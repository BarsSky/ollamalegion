#include "ol/adapters/cppworker/cppworker_adapter.hpp"

#include "generation_scheduler.hpp"
#include "ol/worker_runtime/http_client.hpp"
#include "ol/worker_runtime/worker_runtime.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/io_context.hpp>
#include <boost/beast/http/verb.hpp>

#include <chrono>
#include <condition_variable>
#include <cstddef>
#include <cstdint>
#include <cstdlib>
#include <filesystem>
#include <fstream>
#include <future>
#include <iostream>
#include <memory>
#include <mutex>
#include <string>
#include <thread>
#include <utility>
#include <vector>

namespace {

using json = nlohmann::json;
using ol::adapters::cppworker::CppWorkerAdapter;
using ol::adapters::cppworker::CppWorkerConfig;
using ol::adapters::cppworker::CppWorkerState;
using ol::adapters::cppworker::GenerationTestHooks;
using ol::adapters::cppworker::make_api_auth;
using ol::adapters::cppworker::set_generation_test_hooks;
using ol::worker_runtime::HttpClient;
using ol::worker_runtime::HttpRequest;
using ol::worker_runtime::HttpResponse;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::WorkerRuntime;
namespace http = boost::beast::http;

constexpr char kToken[] = "async-generation-secret";
using Headers = std::vector<std::pair<std::string, std::string>>;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

void check(bool condition, const std::string& why) {
    if (!condition) {
        fail(why);
    }
}

Headers bearer_headers() {
    return {{"Authorization", std::string("Bearer ") + kToken}};
}

bool ascii_iequals(const std::string& lhs, const std::string& rhs) {
    if (lhs.size() != rhs.size()) {
        return false;
    }
    for (std::size_t i = 0; i < lhs.size(); ++i) {
        auto a = static_cast<unsigned char>(lhs[i]);
        auto b = static_cast<unsigned char>(rhs[i]);
        if (a >= 'A' && a <= 'Z') {
            a = static_cast<unsigned char>(a + ('a' - 'A'));
        }
        if (b >= 'A' && b <= 'Z') {
            b = static_cast<unsigned char>(b + ('a' - 'A'));
        }
        if (a != b) {
            return false;
        }
    }
    return true;
}

std::string header_value(const HttpResponse& response, const std::string& name) {
    for (const auto& field : response.headers) {
        if (ascii_iequals(field.first, name)) {
            return field.second;
        }
    }
    return {};
}

HttpRequest make_request(http::verb method, std::uint16_t port,
                         const std::string& target, const std::string& body,
                         const Headers& headers, int timeout_ms) {
    HttpRequest request;
    request.method = method;
    request.url = "http://127.0.0.1:" + std::to_string(port) + target;
    request.headers = headers;
    if (!body.empty()) {
        request.headers.emplace_back("Content-Type", "application/json");
        request.body = body;
    }
    request.timeout = std::chrono::milliseconds{timeout_ms};
    return request;
}

HttpResponse post_json(std::uint16_t port, const std::string& target,
                       const json& body, const Headers& headers = {},
                       int timeout_ms = 10000) {
    return HttpClient::send(make_request(http::verb::post, port, target,
                                         body.dump(), headers, timeout_ms));
}

HttpResponse post(std::uint16_t port, const std::string& target,
                  const Headers& headers = {}, int timeout_ms = 10000) {
    return HttpClient::send(make_request(http::verb::post, port, target, {},
                                         headers, timeout_ms));
}

HttpResponse get(std::uint16_t port, const std::string& target,
                 const Headers& headers = {}, int timeout_ms = 2000) {
    return HttpClient::send(make_request(http::verb::get, port, target, {},
                                         headers, timeout_ms));
}

json parse_json(const HttpResponse& response, const std::string& what) {
    try {
        return json::parse(response.body);
    } catch (const std::exception& error) {
        fail(what + ": response is not valid JSON: " + error.what() +
             "; status=" + std::to_string(response.status) +
             " error='" + response.error + "' body='" + response.body + "'");
    }
}

json expect_json(const HttpResponse& response, int expected_status,
                 const std::string& what) {
    check(response.ok, what + ": HTTP request failed: " + response.error);
    check(response.status == expected_status,
          what + ": expected HTTP " + std::to_string(expected_status) +
              ", got " + std::to_string(response.status));
    check(header_value(response, "Content-Type") == "application/json",
          what + ": Content-Type must be application/json");
    return parse_json(response, what);
}

void expect_error(const HttpResponse& response, int expected_status,
                  const std::string& what, const std::string& contains) {
    const json body = expect_json(response, expected_status, what);
    check(body.contains("error") && body.at("error").is_string(),
          what + ": error body must carry an error string");
    check(body.at("error").get<std::string>().find(contains) !=
              std::string::npos,
          what + ": error should contain '" + contains + "', got: " +
              body.at("error").get<std::string>());
}

std::vector<json> expect_stream_frames(const HttpResponse& response,
                                       const std::string& what) {
    check(response.ok, what + ": HTTP request failed: " + response.error);
    check(response.status == 200,
          what + ": expected HTTP 200, got " +
              std::to_string(response.status));
    check(header_value(response, "Content-Type") == "application/x-ndjson",
          what + ": Content-Type must be application/x-ndjson");
    check(header_value(response, "Transfer-Encoding").find("chunked") !=
              std::string::npos,
          what + ": streaming response must be chunked");
    check(header_value(response, "Content-Length").empty(),
          what + ": streaming response must not carry Content-Length");

    std::vector<json> frames;
    std::size_t start = 0;
    while (start < response.body.size()) {
        const std::size_t newline = response.body.find('\n', start);
        if (newline == std::string::npos) {
            fail(what + ": NDJSON frame is not newline-terminated");
        }
        if (newline == start) {
            fail(what + ": NDJSON response contains an empty line");
        }
        try {
            frames.push_back(json::parse(
                response.body.substr(start, newline - start)));
        } catch (const std::exception& error) {
            fail(what + ": invalid NDJSON frame: " + error.what() +
                 " body='" + response.body + "'");
        }
        start = newline + 1;
    }
    check(!frames.empty(), what + ": NDJSON stream had no frames");
    return frames;
}

std::vector<json> expect_sse_frames(const HttpResponse& response,
                                    const std::string& what) {
    check(response.ok, what + ": HTTP request failed: " + response.error);
    check(response.status == 200,
          what + ": expected HTTP 200, got " +
              std::to_string(response.status));
    check(header_value(response, "Content-Type") == "text/event-stream",
          what + ": Content-Type must be text/event-stream");
    check(header_value(response, "Transfer-Encoding").find("chunked") !=
              std::string::npos,
          what + ": SSE response must be chunked");

    std::vector<json> frames;
    bool done = false;
    std::size_t start = 0;
    while (start < response.body.size()) {
        const std::size_t end = response.body.find("\n\n", start);
        check(end != std::string::npos,
              what + ": SSE frame is not terminated by a blank line");
        const std::string event = response.body.substr(start, end - start);
        start = end + 2;
        if (event.rfind("data: ", 0) != 0) {
            fail(what + ": SSE frame does not start with 'data: ': " + event);
        }
        const std::string payload = event.substr(6);
        if (payload == "[DONE]") {
            done = true;
            break;
        }
        try {
            frames.push_back(json::parse(payload));
        } catch (const std::exception& error) {
            fail(what + ": invalid SSE JSON: " + error.what() +
                 " payload='" + payload + "'");
        }
    }
    check(done, what + ": SSE stream must end with [DONE]");
    check(start == response.body.size(), what + ": SSE content after [DONE]");
    check(!frames.empty(), what + ": SSE stream had no JSON frames");
    return frames;
}

void check_stream_frames(const std::vector<json>& frames,
                         int expected_tokens, const std::string& what) {
    check(frames.size() == static_cast<std::size_t>(expected_tokens + 1),
          what + ": expected one frame per token plus the final done frame");
    std::string concatenated;
    for (std::size_t i = 0; i < frames.size(); ++i) {
        const json& frame = frames[i];
        check(frame.at("model") == "tiny", what + ": model");
        check(frame.contains("created_at") &&
                  frame.at("created_at").is_string() &&
                  !frame.at("created_at").get<std::string>().empty(),
              what + ": created_at");
        if (i + 1 == frames.size()) {
            check(frame.at("done") == true, what + ": final done");
            check(frame.at("response") == "", what + ": final response");
            check(frame.at("done_reason") == "length", what + ": done_reason");
            check(frame.at("prompt_eval_count") == 2,
                  what + ": prompt_eval_count");
            check(frame.at("eval_count") == expected_tokens,
                  what + ": eval_count");
            check(frame.at("tokens") == expected_tokens, what + ": tokens");
            check(frame.at("context").is_array() &&
                      frame.at("context").size() ==
                          static_cast<std::size_t>(2 + expected_tokens),
                  what + ": context");
            check(frame.at("durationMs").is_number_integer(),
                  what + ": durationMs");
            check(frame.at("tokensPerSec").is_number(),
                  what + ": tokensPerSec");
        } else {
            check(frame.at("done") == false, what + ": token done flag");
            check(frame.at("response").is_string(),
                  what + ": token response must be a string");
            concatenated += frame.at("response").get<std::string>();
        }
    }
    check(concatenated == std::string(expected_tokens, 'a'),
          what + ": concatenated token response differs from the final text");
}

void check_no_token_leak(const HttpResponse& response, const std::string& what) {
    check(response.body.find(kToken) == std::string::npos,
          what + ": response body leaked the API token");
    for (const auto& field : response.headers) {
        check(field.first.find(kToken) == std::string::npos &&
                  field.second.find(kToken) == std::string::npos,
              what + ": response header leaked the API token");
    }
}

class RunningRuntime {
public:
    explicit RunningRuntime(const CppWorkerConfig& config)
        : adapter_(std::make_unique<CppWorkerAdapter>(config, CppWorkerState{})),
          runtime_(io_,
                   HttpServerOptions{"127.0.0.1", 0, 8 * 1024 * 1024},
                   make_api_auth(config), std::move(adapter_)) {
        runtime_.start();
        port_ = runtime_.port();
        thread_ = std::thread([this] { io_.run(); });
    }

    ~RunningRuntime() {
        runtime_.stop();
        io_.stop();
        if (thread_.joinable()) {
            thread_.join();
        }
    }

    RunningRuntime(const RunningRuntime&) = delete;
    RunningRuntime& operator=(const RunningRuntime&) = delete;

    std::uint16_t port() const noexcept {
        return port_;
    }

    WorkerRuntime& runtime() noexcept {
        return runtime_;
    }

private:
    boost::asio::io_context io_;
    std::unique_ptr<CppWorkerAdapter> adapter_;
    WorkerRuntime runtime_;
    std::thread thread_;
    std::uint16_t port_ = 0;
};

class PendingHttpRequest {
public:
    PendingHttpRequest(std::uint16_t port, const std::string& target,
                       const json& body, const Headers& headers = {},
                       int timeout_ms = 10000) {
        HttpRequest request = make_request(
            http::verb::post, port, target, body.dump(), headers, timeout_ms);
        future_ = promise_.get_future();
        thread_ = std::thread([this, request = std::move(request)]() mutable {
            promise_.set_value(HttpClient::send(request));
        });
    }

    ~PendingHttpRequest() {
        if (thread_.joinable()) {
            thread_.join();
        }
    }

    PendingHttpRequest(const PendingHttpRequest&) = delete;
    PendingHttpRequest& operator=(const PendingHttpRequest&) = delete;

    HttpResponse wait_for(std::chrono::milliseconds timeout,
                          const std::string& what) {
        if (future_.wait_for(timeout) != std::future_status::ready) {
            fail(what + ": timed out waiting for the HTTP response");
        }
        return future_.get();
    }

private:
    std::promise<HttpResponse> promise_;
    std::future<HttpResponse> future_;
    std::thread thread_;
};

CppWorkerConfig make_config(const std::string& model_path,
                            const std::string& eos_path,
                            std::uint32_t queue_limit,
                            std::uint32_t queue_timeout_ms = 0) {
    CppWorkerConfig config;
    config.build_identity.service = "cppworker";
    config.api_token = kToken;
    config.engine.enabled = true;
    config.engine.models = {
        {"tiny", model_path},
        {"tiny-eos", eos_path},
    };
    config.engine.default_model = "tiny";
    config.engine.n_ctx = 256;
    config.engine.n_batch = 16;
    config.engine.n_ubatch = 8;
    config.engine.n_seq_max = 1;
    config.engine.n_threads = 1;
    config.engine.n_threads_batch = 1;
    config.engine.default_max_tokens = 8;
    config.engine.generation_queue_limit = queue_limit;
    config.engine.generation_queue_timeout_ms = queue_timeout_ms;
    return config;
}

json load_tiny(std::uint16_t port) {
    const HttpResponse response = post_json(
        port, "/api/models/load", json{{"name", "tiny"}}, bearer_headers());
    return expect_json(response, 200, "load tiny");
}

json generate_json(const std::string& model, int max_tokens,
                   bool include_model = true) {
    json body{{"prompt", "a"}, {"max_tokens", max_tokens}};
    if (include_model) {
        body["model"] = model;
    }
    return body;
}

json stream_generate_json(int max_tokens) {
    return json{
        {"model", "tiny"},
        {"prompt", "a"},
        {"stream", true},
        {"max_tokens", max_tokens},
    };
}

void check_generate_body(const json& generated, int expected_tokens,
                         const std::string& what) {
    check(generated.at("model") == "tiny", what + ": model");
    check(generated.at("response") == std::string(expected_tokens, 'a'),
          what + ": response text");
    check(generated.at("done") == true, what + ": done");
    check(generated.at("done_reason") == "length", what + ": done_reason");
    check(generated.at("prompt_eval_count") == 2,
          what + ": prompt_eval_count");
    check(generated.at("eval_count") == expected_tokens,
          what + ": eval_count");
    check(generated.at("tokens") == expected_tokens, what + ": tokens");
    check(generated.at("context").is_array() &&
              generated.at("context").size() ==
                  static_cast<std::size_t>(2 + expected_tokens),
          what + ": context must contain prompt and generated token ids");
    check(generated.at("durationMs").is_number_integer(),
          what + ": durationMs");
    check(generated.at("tokensPerSec").is_number(),
          what + ": tokensPerSec");
    check(generated.contains("created_at") && generated.at("created_at").is_string() &&
              !generated.at("created_at").get<std::string>().empty(),
          what + ": created_at");
}

struct GenerationGate {
    std::mutex mutex;
    std::condition_variable cv;
    std::size_t enqueued = 0;
    std::size_t started = 0;
    bool release = false;
};

void install_generation_gate(GenerationGate& gate) {
    set_generation_test_hooks(GenerationTestHooks{
        [&gate] {
            std::unique_lock<std::mutex> lock(gate.mutex);
            ++gate.started;
            gate.cv.notify_all();
            gate.cv.wait(lock, [&gate] { return gate.release; });
        },
        [&gate] {
            std::lock_guard<std::mutex> lock(gate.mutex);
            ++gate.enqueued;
            gate.cv.notify_all();
        }});
}

void release_generation_gate(GenerationGate& gate) {
    {
        std::lock_guard<std::mutex> lock(gate.mutex);
        gate.release = true;
    }
    gate.cv.notify_all();
}

void wait_for_gate(GenerationGate& gate, std::size_t enqueued,
                   std::size_t started, const std::string& what) {
    std::unique_lock<std::mutex> lock(gate.mutex);
    if (!gate.cv.wait_for(lock, std::chrono::seconds(10), [&] {
            return gate.enqueued >= enqueued && gate.started >= started;
        })) {
        fail(what + ": timed out waiting for scheduler gate");
    }
}

std::size_t gate_started(GenerationGate& gate) {
    std::lock_guard<std::mutex> lock(gate.mutex);
    return gate.started;
}

void clear_generation_gate() {
    set_generation_test_hooks(GenerationTestHooks{});
}

void test_async_generation_response(const std::string& model_path,
                                    const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    const HttpResponse response = post_json(
        port, "/api/generate", generate_json("tiny", 3),
        {}, 5000);
    const json generated =
        expect_json(response, 200, "async POST /api/generate");
    check_generate_body(generated, 3, "async POST /api/generate");
    check_no_token_leak(response, "async POST /api/generate");
    check(header_value(response, "Content-Length") ==
              std::to_string(response.body.size()),
          "non-stream response must carry a matching Content-Length");
    check(header_value(response, "Transfer-Encoding").empty(),
          "non-stream response must not be chunked");

    const HttpResponse invalid_stream = post_json(
        port, "/api/generate",
        json{{"model", "tiny"}, {"prompt", "a"}, {"stream", "yes"}},
        {}, 3000);
    expect_error(invalid_stream, 400, "async invalid stream type", "stream");
}

void test_bounded_queue_and_busy_admin(const std::string& model_path,
                                       const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 2));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    GenerationGate gate;
    install_generation_gate(gate);

    // The first request becomes the active (gated) generation.
    PendingHttpRequest first(port, "/api/generate", generate_json("tiny", 2));
    wait_for_gate(gate, 1, 1, "first generation did not start");

    // Two more requests fit the configured waiting queue (limit 2).
    PendingHttpRequest second(port, "/api/generate", generate_json("tiny", 2));
    PendingHttpRequest third(port, "/api/generate", generate_json("tiny", 2));
    wait_for_gate(gate, 3, 1, "queued generations were not accepted");
    check(gate_started(gate) == 1,
          "more than one generation reached the engine worker");

    // The io_context must stay responsive while generation is gated.
    const auto health_begin = std::chrono::steady_clock::now();
    const HttpResponse health = get(port, "/health", {}, 2000);
    const auto health_ms = std::chrono::duration_cast<std::chrono::milliseconds>(
                               std::chrono::steady_clock::now() - health_begin)
                               .count();
    const json health_body = expect_json(health, 200, "health while gated");
    check(health_body.at("engine").at("loaded") == true &&
              health_body.at("engine").at("state") == "loaded" &&
              health_body.at("engine").at("loaded_model") == "tiny",
          "health while gated must report the loaded engine");
    check(health_ms < 1500,
          "health waited for the gated generation (took " +
              std::to_string(health_ms) + " ms)");

    const auto tags_begin = std::chrono::steady_clock::now();
    const HttpResponse tags = get(port, "/api/tags", {}, 2000);
    const auto tags_ms = std::chrono::duration_cast<std::chrono::milliseconds>(
                             std::chrono::steady_clock::now() - tags_begin)
                             .count();
    const json tags_body =
        expect_json(tags, 200, "tags while gated");
    check(tags_body.at("models").size() == 2,
          "tags while gated must list configured models");
    check(tags_ms < 1500,
          "tags waited for the gated generation (took " +
              std::to_string(tags_ms) + " ms)");

    // Load/unload must reject with 409 instead of blocking on the active/queued
    // generation.
    const HttpResponse busy_unload = post(
        port, "/api/models/unload?name=tiny", bearer_headers(), 2000);
    expect_error(busy_unload, 409, "unload while generation is queued/running",
                 "busy");
    const HttpResponse busy_load = post_json(
        port, "/api/models/load", json{{"name", "tiny"}},
        bearer_headers(), 2000);
    expect_error(busy_load, 409, "load while generation is queued/running",
                 "busy");

    // Active + two waiting = the configured limit plus one active request.
    const HttpResponse full = post_json(
        port, "/api/generate", generate_json("tiny", 2), {}, 2000);
    expect_error(full, 429, "generation queue full", "queue is full");

    check(gate_started(gate) == 1,
          "generation workers overlapped while the first was gated");

    release_generation_gate(gate);

    for (PendingHttpRequest* request : {&first, &second, &third}) {
        const HttpResponse completed =
            request->wait_for(std::chrono::seconds(10),
                              "accepted generation completion");
        const json generated = expect_json(
            completed, 200, "accepted generation completion");
        check_generate_body(generated, 2, "accepted generation completion");
    }

    clear_generation_gate();

    // The admin paths work again once generation is idle.
    const json unloaded = expect_json(
        post(port, "/api/models/unload?name=tiny", bearer_headers(), 3000),
        200, "unload after generation");
    check(unloaded.at("status") == "unloaded", "idle unload status");
    const json loaded = expect_json(
        post_json(port, "/api/models/load", json{{"name", "tiny"}},
                  bearer_headers(), 3000),
        200, "load after generation");
    check(loaded.at("status") == "loaded", "idle reload status");
}

void test_streaming_generation(const std::string& model_path,
                               const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    const HttpResponse response = post_json(
        port, "/api/generate", stream_generate_json(3), {}, 5000);
    const std::vector<json> frames =
        expect_stream_frames(response, "streaming POST /api/generate");
    check_stream_frames(frames, 3, "streaming POST /api/generate");
    check_no_token_leak(response, "streaming POST /api/generate");

    // Default model resolution and options.num_predict must also work in the
    // streaming path; token frames carry the resolved model name.
    const HttpResponse default_response = post_json(
        port, "/api/generate",
        json{{"prompt", "a"},
             {"stream", true},
             {"options", json{{"num_predict", 2}}}},
        {}, 5000);
    const std::vector<json> default_frames =
        expect_stream_frames(default_response,
                             "streaming default model/options");
    check_stream_frames(default_frames, 2,
                        "streaming default model/options");
    HttpResponse last_prompt_response = get(
        port, "/api/v1/cppworker/debug/last-prompt", bearer_headers(), 5000);
    const json last_prompt =
        expect_json(last_prompt_response, 200,
                    "streaming last-prompt");
    check(last_prompt.at("endpoint") == "/api/generate" &&
              last_prompt.at("status") == "ok" &&
              last_prompt.at("model") == "tiny",
          "streaming generation must populate last-prompt");
}

void test_openai_completions_stream_last_prompt(const std::string& model_path,
                                                 const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);
    HttpResponse response = post_json(
        port, "/v1/completions",
        json{{"model", "tiny"},
             {"prompt", "a"},
             {"stream", true},
             {"max_tokens", 1}},
        {}, 5000);
    const std::vector<json> frames =
        expect_sse_frames(response, "streaming /v1/completions");
    bool finished = false;
    for (const auto& frame : frames) {
        if (frame.contains("choices") && frame.at("choices").is_array() &&
            !frame.at("choices").empty() &&
            frame.at("choices").at(0).contains("finish_reason")) {
            finished = true;
        }
    }
    check(finished, "streaming completions must finish with a finish_reason");
    const HttpResponse logprob_response = post_json(
        port, "/v1/completions",
        json{{"model", "tiny"},
             {"prompt", "a"},
             {"stream", true},
             {"max_tokens", 2},
             {"logprobs", 2}},
        {}, 5000);
    const std::vector<json> logprob_frames =
        expect_sse_frames(logprob_response,
                          "streaming /v1/completions logprobs");
    bool saw_logprobs = false;
    for (const auto& frame : logprob_frames) {
        if (!frame.contains("choices") || !frame.at("choices").is_array() ||
            frame.at("choices").empty()) {
            continue;
        }
        const auto& choice = frame.at("choices").at(0);
        if (choice.contains("logprobs") &&
            choice.at("logprobs").at("tokens").is_array() &&
            !choice.at("logprobs").at("tokens").empty()) {
            saw_logprobs = true;
        }
    }
    check(saw_logprobs,
          "streaming completions logprobs must emit per-token chunks");
    HttpResponse last_prompt_response = get(
        port, "/api/v1/cppworker/debug/last-prompt", bearer_headers(), 5000);
    const json last_prompt = expect_json(
        last_prompt_response, 200, "completions stream last-prompt");
    check(last_prompt.at("endpoint") == "/v1/completions" &&
              last_prompt.at("model") == "tiny",
          "streaming completions must populate last-prompt");
}

void test_chat_streaming_response(const std::string& model_path,
                                  const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    const HttpResponse response = post_json(
        port, "/api/chat",
        json{{"model", "tiny"},
             {"messages",
              json::array({json{{"role", "user"}, {"content", "a"}}})},
             {"stream", true},
             {"max_tokens", 2}},
        {}, 5000);
    const std::vector<json> frames =
        expect_stream_frames(response, "streaming POST /api/chat");
    check(frames.size() >= 2, "chat stream must carry initial and final frames");
    check(frames.front().at("done") == false &&
              frames.front().at("message").at("role") == "assistant" &&
              frames.front().at("message").at("content") == "",
          "chat stream must start with an empty assistant frame");
    const json& final = frames.back();
    check(final.at("done") == true &&
              final.at("done_reason") == "length" &&
              final.at("message").at("role") == "assistant" &&
              final.at("message").at("content") == "aa",
          "plain chat stream must carry the full content in the done frame");
    check(final.at("eval_count") == 2,
          "plain chat stream done frame must carry eval_count");
    std::string deltas;
    for (std::size_t i = 1; i + 1 < frames.size(); ++i) {
        const auto& message = frames[i].at("message");
        if (message.contains("content")) {
            deltas += message.at("content").get<std::string>();
        }
    }
    check(deltas == "aa",
          "chat stream content deltas must concatenate to the final content");
    HttpResponse last_prompt_response = get(
        port, "/api/v1/cppworker/debug/last-prompt", bearer_headers(), 5000);
    const json last_prompt =
        expect_json(last_prompt_response, 200, "chat stream last-prompt");
    check(last_prompt.at("endpoint") == "/api/chat" &&
              last_prompt.at("model") == "tiny",
          "streaming chat must populate last-prompt");
}

void test_streaming_queue_and_busy_admin(const std::string& model_path,
                                         const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 1));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    GenerationGate gate;
    install_generation_gate(gate);

    PendingHttpRequest first(port, "/api/generate", stream_generate_json(2));
    wait_for_gate(gate, 1, 1, "first stream did not start");

    PendingHttpRequest second(port, "/api/generate", stream_generate_json(2));
    wait_for_gate(gate, 2, 1, "queued stream was not accepted");
    check(gate_started(gate) == 1,
          "more than one stream reached the engine worker");

    const json health_body = expect_json(
        get(port, "/health", {}, 2000), 200, "health while streaming");
    check(health_body.at("engine").at("loaded") == true &&
              health_body.at("engine").at("loaded_model") == "tiny",
          "health while streaming must report the loaded engine");
    const json tags_body = expect_json(
        get(port, "/api/tags", {}, 2000), 200, "tags while streaming");
    check(tags_body.at("models").size() == 2,
          "tags while streaming must list configured models");

    expect_error(post(port, "/api/models/unload?name=tiny",
                      bearer_headers(), 2000),
                 409, "unload while streaming", "busy");
    expect_error(post_json(port, "/api/models/load", json{{"name", "tiny"}},
                           bearer_headers(), 2000),
                 409, "load while streaming", "busy");

    const HttpResponse full = post_json(
        port, "/api/generate", stream_generate_json(2), {}, 2000);
    expect_error(full, 429, "streaming queue full", "queue is full");
    check(header_value(full, "Transfer-Encoding").empty(),
          "queue-full rejection must not be a streaming response");

    release_generation_gate(gate);
    for (PendingHttpRequest* request : {&first, &second}) {
        const HttpResponse completed =
            request->wait_for(std::chrono::seconds(10),
                              "accepted stream completion");
        const std::vector<json> frames = expect_stream_frames(
            completed, "accepted stream completion");
        check_stream_frames(frames, 2, "accepted stream completion");
    }
    clear_generation_gate();
}

void test_streaming_clean_stop(const std::string& model_path,
                               const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 1));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    GenerationGate gate;
    install_generation_gate(gate);

    PendingHttpRequest first(port, "/api/generate", stream_generate_json(2));
    wait_for_gate(gate, 1, 1, "running stream did not start");
    PendingHttpRequest second(port, "/api/generate", stream_generate_json(2));
    wait_for_gate(gate, 2, 1, "queued stream was not accepted");

    std::promise<void> stop_promise;
    std::future<void> stop_future = stop_promise.get_future();
    std::thread stop_thread([&] {
        runtime.runtime().stop();
        stop_promise.set_value();
    });

    const HttpResponse canceled = second.wait_for(
        std::chrono::seconds(5), "queued stream cancellation");
    const std::vector<json> canceled_frames =
        expect_stream_frames(canceled, "queued stream cancellation");
    check(canceled_frames.size() == 1,
          "queued stream cancellation must be a single NDJSON error frame");
    check(canceled_frames[0].contains("error") &&
              canceled_frames[0].at("error").is_string() &&
              canceled_frames[0].at("error").get<std::string>().find(
                  "stopping") != std::string::npos,
          "queued stream cancellation must report stopping honestly");

    check(stop_future.wait_for(std::chrono::milliseconds(0)) ==
              std::future_status::timeout,
          "stop returned before the running stream finished");

    release_generation_gate(gate);

    const HttpResponse completed = first.wait_for(
        std::chrono::seconds(10), "running stream completion during stop");
    const std::vector<json> completed_frames =
        expect_stream_frames(completed, "running stream completion during stop");
    check_stream_frames(completed_frames, 2,
                        "running stream completion during stop");

    check(stop_future.wait_for(std::chrono::seconds(10)) ==
              std::future_status::ready,
          "stop did not finish after the running stream completed");
    stop_thread.join();
    clear_generation_gate();
}

void test_streaming_unavailable_and_invalid(const std::string& model_path,
                                            const std::string& eos_path) {
    CppWorkerConfig disabled;
    disabled.api_token = kToken;
    RunningRuntime unavailable_runtime(disabled);
    const HttpResponse unavailable = post_json(
        unavailable_runtime.port(), "/api/generate", stream_generate_json(2),
        {}, 3000);
    expect_error(unavailable, 503, "streaming with disabled engine", "engine");

    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    expect_error(post_json(port, "/api/generate",
                           json{{"model", "tiny"}, {"stream", true}}),
                 400, "streaming missing prompt", "prompt");
    expect_error(post_json(port, "/api/generate",
                           json{{"model", "nope"},
                                {"prompt", "a"},
                                {"stream", true}}),
                 404, "streaming unknown model", "model not found");
}

void test_clean_stop_with_queued_and_running(const std::string& model_path,
                                             const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 2));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    GenerationGate gate;
    install_generation_gate(gate);

    PendingHttpRequest first(port, "/api/generate", generate_json("tiny", 2));
    wait_for_gate(gate, 1, 1, "running generation did not start");
    PendingHttpRequest second(port, "/api/generate", generate_json("tiny", 2));
    PendingHttpRequest third(port, "/api/generate", generate_json("tiny", 2));
    wait_for_gate(gate, 3, 1, "queued generations were not accepted");

    std::promise<void> stop_promise;
    std::future<void> stop_future = stop_promise.get_future();
    std::thread stop_thread([&] {
        runtime.runtime().stop();
        stop_promise.set_value();
    });

    // Queued work is rejected promptly while the active generation is still
    // gated; stop itself must keep waiting for it.
    for (PendingHttpRequest* request : {&second, &third}) {
        const HttpResponse canceled =
            request->wait_for(std::chrono::seconds(5),
                              "queued generation cancellation");
        expect_error(canceled, 503, "queued generation cancellation",
                     "stopping");
    }
    check(stop_future.wait_for(std::chrono::milliseconds(0)) ==
              std::future_status::timeout,
          "stop returned before the running generation finished");

    release_generation_gate(gate);

    const HttpResponse running_response =
        first.wait_for(std::chrono::seconds(10),
                       "running generation completion during stop");
    const json generated = expect_json(
        running_response, 200, "running generation completion during stop");
    check_generate_body(generated, 2, "running generation completion during stop");

    check(stop_future.wait_for(std::chrono::seconds(10)) ==
              std::future_status::ready,
          "stop did not finish after the running generation completed");
    stop_thread.join();
    clear_generation_gate();
}

void test_tokenize_during_generation(const std::string& model_path,
                                     const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    GenerationGate gate;
    install_generation_gate(gate);
    PendingHttpRequest generation(port, "/api/generate",
                                  generate_json("tiny", 2));
    wait_for_gate(gate, 1, 1, "tokenize-during-generation start");

    const HttpResponse response = post_json(
        port, "/api/tokenize", json{{"model", "tiny"}, {"text", "a"}},
        bearer_headers(), 2000);
    const json tokenized =
        expect_json(response, 200, "POST /api/tokenize during generation");
    check(tokenized.at("source") == "tokenizer" &&
              tokenized.at("tokens") == 2 &&
              tokenized.at("model_loaded") == true,
          "tokenize must not wait for the running generation");

    release_generation_gate(gate);
    const HttpResponse finished = generation.wait_for(
        std::chrono::seconds(10), "gated generation after tokenize");
    expect_json(finished, 200, "gated generation after tokenize");
    clear_generation_gate();
}

void test_force_reload_cancels_generation(const std::string& model_path,
                                           const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);
    GenerationGate gate;
    install_generation_gate(gate);
    PendingHttpRequest generation(port, "/api/generate",
                                  generate_json("tiny", 2));
    wait_for_gate(gate, 1, 1, "force reload generation start");
    std::thread release([&] {
        std::this_thread::sleep_for(std::chrono::milliseconds(100));
        release_generation_gate(gate);
    });
    const HttpResponse reloaded = post_json(
        port, "/api/models/reload?force=true", json{{"name", "tiny"}},
        bearer_headers(), 8000);
    release.join();
    const json reloaded_body = expect_json(reloaded, 200, "force reload");
    check(reloaded_body.at("status") == "loaded" &&
              reloaded_body.at("cancelled").get<std::size_t>() >= 1,
          "force reload must unload/load and report cancelled generations");
    const json generation_body = expect_json(
        generation.wait_for(std::chrono::seconds(10),
                            "force reload generation completion"),
        200, "force reload generation completion");
    check(generation_body.at("done_reason") == "cancelled",
          "force reload must cancel the active generation");
    const HttpResponse shown =
        get(port, "/api/show?name=tiny", {}, 2000);
    const json shown_body = expect_json(shown, 200, "show after force reload");
    check(shown_body.at("loaded") == true,
          "force reload must leave the model loaded");
    clear_generation_gate();
}

void test_force_unload_cancels_generation(const std::string& model_path,
                                           const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);
    GenerationGate gate;
    install_generation_gate(gate);
    PendingHttpRequest generation(port, "/api/generate",
                                  generate_json("tiny", 2));
    wait_for_gate(gate, 1, 1, "force unload generation start");
    std::thread release([&] {
        std::this_thread::sleep_for(std::chrono::milliseconds(100));
        release_generation_gate(gate);
    });
    const HttpResponse unloaded = post_json(
        port, "/api/models/unload?force=true", json{{"name", "tiny"}},
        bearer_headers(), 8000);
    release.join();
    const json unloaded_body =
        expect_json(unloaded, 200, "force unload generation");
    check(unloaded_body.at("status") == "unloaded",
          "force unload must unload the model");
    const json generation_body = expect_json(
        generation.wait_for(std::chrono::seconds(10),
                            "force unload generation completion"),
        200, "force unload generation completion");
    check(generation_body.at("done_reason") == "cancelled" &&
              generation_body.at("response") == "",
          "force unload must cancel the active generation");
    const HttpResponse shown =
        get(port, "/api/show?name=tiny", {}, 2000);
    check(shown.ok && shown.status == 200,
          "show after force unload must return 200");
    const json shown_body = expect_json(shown, 200, "show after force unload");
    check(shown_body.at("loaded") == false,
          "force unload must leave the model unloaded");
    clear_generation_gate();
}

void test_load_progress_stream(const std::string& model_path,
                                const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);
    const HttpResponse response = get(
        port, "/api/models/load/progress/stream?model=tiny", {}, 5000);
    check(response.ok && response.status == 200 &&
              header_value(response, "Content-Type") == "text/event-stream",
          "load progress stream must be SSE with 200 status");
    check(response.body.find("\"state\":\"loaded\"") != std::string::npos &&
              response.body.find("data: ") != std::string::npos,
          "load progress stream must emit a terminal loaded event");
}

void test_nonstream_disconnect_cancels(const std::string& model_path,
                                        const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    GenerationGate gate;
    install_generation_gate(gate);
    PendingHttpRequest disconnected(
        port, "/api/generate", generate_json("tiny", 2), {}, 300);
    wait_for_gate(gate, 1, 1, "disconnect generation start");
    const HttpResponse gone =
        disconnected.wait_for(std::chrono::seconds(5),
                               "non-stream client timeout");
    if (gone.ok) {
        fail("non-stream disconnect client unexpectedly got a response");
    }
    release_generation_gate(gate);

    bool saw_cancel = false;
    const auto deadline =
        std::chrono::steady_clock::now() + std::chrono::seconds(5);
    while (std::chrono::steady_clock::now() < deadline) {
        const HttpResponse metrics =
            get(port, "/api/infer/metrics", {}, 2000);
        if (metrics.ok && metrics.status == 200) {
            const json body = json::parse(metrics.body, nullptr, false);
            if (!body.is_discarded() && body.contains("totals") &&
                body.at("totals").at("cancelled").get<std::uint64_t>() > 0 &&
                body.at("totals").at("active_requests") == 0) {
                saw_cancel = true;
                break;
            }
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{20});
    }
    check(saw_cancel,
          "non-stream disconnect must cancel the generation and clear active");
    clear_generation_gate();
}

void test_export_endpoints(const std::string& model_path,
                            const std::string& eos_path) {
    CppWorkerConfig config = make_config(model_path, eos_path, 0);
    config.engine.models_dir =
        std::filesystem::path(model_path).parent_path().string();
    RunningRuntime runtime(config);
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    HttpResponse unauthorized_manifest = get(
        port, "/api/models/export/manifest?name=tiny", {}, 5000);
    check(unauthorized_manifest.status == 401,
          "export manifest must require authentication");
    HttpResponse manifest_response = get(
        port, "/api/models/export/manifest?name=tiny", bearer_headers(),
        5000);
    const json manifest = expect_json(
        manifest_response, 200, "GET /api/models/export/manifest");
    check(manifest.at("split") == false &&
              manifest.at("complete") == true &&
              manifest.at("fileCount") == 1 &&
              manifest.at("totalBytes").get<std::uintmax_t>() ==
                  std::filesystem::file_size(model_path) &&
              manifest.at("parts").at(0).at("name") ==
                  std::filesystem::path(model_path).filename().string(),
          "export manifest must describe the single model file");
    HttpResponse head_response = HttpClient::send(
        make_request(http::verb::head, port,
                     "/api/models/export/manifest?name=tiny", "",
                     bearer_headers(), 5000));
    check(head_response.ok && head_response.status == 200 &&
              head_response.body.empty() &&
              std::stoull(header_value(head_response, "Content-Length")) > 0,
          "HEAD export manifest must return headers without a body");

    HttpResponse export_response =
        get(port, "/api/models/export?name=tiny", bearer_headers(), 5000);
    check(export_response.ok && export_response.status == 200,
          "GET /api/models/export: HTTP failed: " + export_response.error);
    std::ifstream input(model_path, std::ios::binary);
    std::string expected;
    input.seekg(0, std::ios::end);
    expected.resize(static_cast<std::size_t>(input.tellg()));
    input.seekg(0, std::ios::beg);
    input.read(expected.data(),
               static_cast<std::streamsize>(expected.size()));
    check(export_response.body == expected,
          "exported bytes must match the model file");
    check(header_value(export_response, "X-Model-Filename") ==
              std::filesystem::path(model_path).filename().string() &&
              header_value(export_response, "X-Model-SizeBytes") ==
                  std::to_string(expected.size()),
          "export headers must describe the model file");
    HttpResponse head_export = HttpClient::send(
        make_request(http::verb::head, port,
                     "/api/models/export?name=tiny", "", bearer_headers(),
                     5000));
    check(head_export.ok && head_export.status == 200 &&
              head_export.body.empty() &&
              header_value(head_export, "Content-Length") ==
                  std::to_string(expected.size()) &&
              header_value(head_export, "X-Model-Filename") ==
                  std::filesystem::path(model_path).filename().string(),
          "HEAD export must return file headers without a body");
    Headers head_inm_headers = bearer_headers();
    head_inm_headers.emplace_back("If-None-Match",
                                  header_value(export_response, "ETag"));
    HttpResponse head_inm = HttpClient::send(
        make_request(http::verb::head, port, "/api/models/export?name=tiny",
                     "", head_inm_headers, 5000));
    check(head_inm.status == 304 && head_inm.body.empty(),
          "HEAD export If-None-Match must return 304");
    Headers head_ims_headers = bearer_headers();
    head_ims_headers.emplace_back(
        "If-Modified-Since", header_value(export_response, "Last-Modified"));
    HttpResponse head_ims = HttpClient::send(
        make_request(http::verb::head, port, "/api/models/export?name=tiny",
                     "", head_ims_headers, 5000));
    check(head_ims.status == 304 && head_ims.body.empty(),
          "HEAD export If-Modified-Since must return 304");
    Headers head_range_headers = bearer_headers();
    head_range_headers.emplace_back("Range", "bytes=0-3");
    HttpResponse head_range = HttpClient::send(
        make_request(http::verb::head, port, "/api/models/export?name=tiny",
                     "", head_range_headers, 5000));
    check(head_range.status == 206 && head_range.body.empty() &&
              header_value(head_range, "Content-Length") == "4" &&
              header_value(head_range, "Content-Range") ==
                  "bytes 0-3/" + std::to_string(expected.size()),
          "HEAD Range must return 206 headers without a body");
    Headers head_bad_range_headers = bearer_headers();
    head_bad_range_headers.emplace_back(
        "Range", "bytes=" + std::to_string(expected.size()) + "-");
    HttpResponse head_bad_range = HttpClient::send(
        make_request(http::verb::head, port, "/api/models/export?name=tiny",
                     "", head_bad_range_headers, 5000));
    check(head_bad_range.status == 416 && head_bad_range.body.empty() &&
              header_value(head_bad_range, "Content-Range") ==
                  "bytes */" + std::to_string(expected.size()),
          "HEAD unsatisfiable Range must return 416 headers without a body");
    Headers head_if_range_headers = bearer_headers();
    head_if_range_headers.emplace_back("Range", "bytes=0-3");
    head_if_range_headers.emplace_back(
        "If-Range", header_value(export_response, "ETag"));
    HttpResponse head_if_range = HttpClient::send(
        make_request(http::verb::head, port, "/api/models/export?name=tiny",
                     "", head_if_range_headers, 5000));
    check(head_if_range.status == 206 && head_if_range.body.empty() &&
              header_value(head_if_range, "Content-Length") == "4",
          "HEAD matching If-Range must keep the range length");
    Headers head_date_if_range_headers = bearer_headers();
    head_date_if_range_headers.emplace_back("Range", "bytes=0-3");
    head_date_if_range_headers.emplace_back(
        "If-Range", header_value(export_response, "Last-Modified"));
    HttpResponse head_date_if_range = HttpClient::send(
        make_request(http::verb::head, port, "/api/models/export?name=tiny",
                     "", head_date_if_range_headers, 5000));
    check(head_date_if_range.status == 206 &&
              head_date_if_range.body.empty() &&
              header_value(head_date_if_range, "Content-Length") == "4",
          "HEAD date If-Range must keep the range length");
    Headers head_stale_date_headers = bearer_headers();
    head_stale_date_headers.emplace_back("Range", "bytes=0-3");
    head_stale_date_headers.emplace_back(
        "If-Range", "Sun, 06 Nov 1994 08:49:37 GMT");
    HttpResponse head_stale_date = HttpClient::send(
        make_request(http::verb::head, port, "/api/models/export?name=tiny",
                     "", head_stale_date_headers, 5000));
    check(head_stale_date.status == 200 && head_stale_date.body.empty() &&
              header_value(head_stale_date, "Content-Length") ==
                  std::to_string(expected.size()),
          "HEAD stale date If-Range must return full length");
    Headers head_weak_if_range_headers = bearer_headers();
    head_weak_if_range_headers.emplace_back("Range", "bytes=0-3");
    head_weak_if_range_headers.emplace_back(
        "If-Range", "W/" + header_value(export_response, "ETag"));
    HttpResponse head_weak_if_range = HttpClient::send(
        make_request(http::verb::head, port, "/api/models/export?name=tiny",
                     "", head_weak_if_range_headers, 5000));
    check(head_weak_if_range.status == 200 &&
              head_weak_if_range.body.empty() &&
              header_value(head_weak_if_range, "Content-Length") ==
                  std::to_string(expected.size()),
          "HEAD weak If-Range must fall back to the full length");
    Headers head_inm_range_headers = bearer_headers();
    head_inm_range_headers.emplace_back("Range", "bytes=0-3");
    head_inm_range_headers.emplace_back(
        "If-None-Match", header_value(export_response, "ETag"));
    HttpResponse head_inm_range = HttpClient::send(
        make_request(http::verb::head, port, "/api/models/export?name=tiny",
                     "", head_inm_range_headers, 5000));
    check(head_inm_range.status == 304 && head_inm_range.body.empty(),
          "HEAD If-None-Match must take precedence over Range");
    Headers head_ims_range_headers = bearer_headers();
    head_ims_range_headers.emplace_back("Range", "bytes=0-3");
    head_ims_range_headers.emplace_back(
        "If-Modified-Since", header_value(export_response, "Last-Modified"));
    HttpResponse head_ims_range = HttpClient::send(
        make_request(http::verb::head, port, "/api/models/export?name=tiny",
                     "", head_ims_range_headers, 5000));
    check(head_ims_range.status == 206 && head_ims_range.body.empty() &&
              header_value(head_ims_range, "Content-Length") == "4",
          "HEAD If-Modified-Since must be ignored when Range is present");
    HttpResponse head_unauthorized = HttpClient::send(
        make_request(http::verb::head, port,
                     "/api/models/export?name=tiny", "", {}, 5000));
    check(head_unauthorized.status == 401 &&
              head_unauthorized.body.empty(),
          "HEAD export must require authentication");
    HttpResponse head_missing = HttpClient::send(
        make_request(http::verb::head, port,
                     "/api/models/export?name=missing", "",
                     bearer_headers(), 5000));
    check(head_missing.status == 404 && head_missing.body.empty(),
          "HEAD export for unknown model must return 404 without a body");
    check(header_value(export_response, "Last-Modified").find("GMT") !=
              std::string::npos,
          "export must include an HTTP Last-Modified header");
    Headers ims_headers = bearer_headers();
    ims_headers.emplace_back(
        "If-Modified-Since", header_value(export_response, "Last-Modified"));
    HttpResponse not_modified = get(
        port, "/api/models/export?name=tiny", ims_headers, 5000);
    check(not_modified.status == 304 && not_modified.body.empty(),
          "export If-Modified-Since must return 304 without a body");
    Headers if_range_headers = bearer_headers();
    if_range_headers.emplace_back("Range", "bytes=0-3");
    if_range_headers.emplace_back(
        "If-Range", header_value(export_response, "Last-Modified"));
    HttpResponse if_range_response = get(
        port, "/api/models/export?name=tiny", if_range_headers, 5000);
    check(if_range_response.status == 206 &&
              if_range_response.body == expected.substr(0, 4),
          "matching If-Range must keep the partial response");
    Headers stale_if_range_headers = bearer_headers();
    stale_if_range_headers.emplace_back("Range", "bytes=0-3");
    stale_if_range_headers.emplace_back(
        "If-Range", "Sun, 06 Nov 1994 08:49:37 GMT");
    HttpResponse stale_if_range_response = get(
        port, "/api/models/export?name=tiny", stale_if_range_headers, 5000);
    check(stale_if_range_response.status == 200 &&
              stale_if_range_response.body == expected,
          "stale If-Range must return the full representation");
    const std::string etag = header_value(export_response, "ETag");
    check(!etag.empty(), "export must include an ETag header");
    Headers if_none_match_headers = bearer_headers();
    if_none_match_headers.emplace_back("If-None-Match", etag);
    HttpResponse if_none_match_response = get(
        port, "/api/models/export?name=tiny", if_none_match_headers, 5000);
    check(if_none_match_response.status == 304 &&
              if_none_match_response.body.empty(),
          "matching If-None-Match must return 304 without a body");
    Headers weak_list_headers = bearer_headers();
    weak_list_headers.emplace_back(
        "If-None-Match", "\"stale\", W/" + etag);
    HttpResponse weak_list_response = get(
        port, "/api/models/export?name=tiny", weak_list_headers, 5000);
    check(weak_list_response.status == 304,
          "weak/list If-None-Match must match the export ETag");
    Headers any_etag_headers = bearer_headers();
    any_etag_headers.emplace_back("If-None-Match", "*");
    HttpResponse any_etag_response = get(
        port, "/api/models/export?name=tiny", any_etag_headers, 5000);
    check(any_etag_response.status == 304,
          "If-None-Match: * must return 304");
    Headers etag_with_range_headers = bearer_headers();
    etag_with_range_headers.emplace_back("Range", "bytes=0-3");
    etag_with_range_headers.emplace_back("If-None-Match", etag);
    HttpResponse etag_with_range_response = get(
        port, "/api/models/export?name=tiny", etag_with_range_headers, 5000);
    check(etag_with_range_response.status == 304 &&
              etag_with_range_response.body.empty(),
          "If-None-Match must take precedence over Range");
    Headers etag_range_headers = bearer_headers();
    etag_range_headers.emplace_back("Range", "bytes=0-3");
    etag_range_headers.emplace_back("If-Range", etag);
    HttpResponse etag_range_response =
        get(port, "/api/models/export?name=tiny", etag_range_headers, 5000);
    check(etag_range_response.status == 206 &&
              etag_range_response.body == expected.substr(0, 4),
          "matching ETag If-Range must keep the partial response");
    Headers stale_etag_headers = bearer_headers();
    stale_etag_headers.emplace_back("Range", "bytes=0-3");
    stale_etag_headers.emplace_back("If-Range", "\"stale\"");
    HttpResponse stale_etag_response =
        get(port, "/api/models/export?name=tiny", stale_etag_headers, 5000);
    check(stale_etag_response.status == 200 &&
              stale_etag_response.body == expected,
          "stale ETag If-Range must return the full representation");
    Headers nonmatching_etag_range_headers = bearer_headers();
    nonmatching_etag_range_headers.emplace_back("Range", "bytes=0-3");
    nonmatching_etag_range_headers.emplace_back("If-None-Match", "\"other\"");
    HttpResponse nonmatching_etag_range_response = get(
        port, "/api/models/export?name=tiny",
        nonmatching_etag_range_headers, 5000);
    check(nonmatching_etag_range_response.status == 206 &&
              nonmatching_etag_range_response.body == expected.substr(0, 4),
          "non-matching If-None-Match must let Range return 206");
    Headers ims_range_headers = bearer_headers();
    ims_range_headers.emplace_back("Range", "bytes=0-3");
    ims_range_headers.emplace_back(
        "If-Modified-Since", header_value(export_response, "Last-Modified"));
    HttpResponse ims_range_response =
        get(port, "/api/models/export?name=tiny", ims_range_headers, 5000);
    check(ims_range_response.status == 206 &&
              ims_range_response.body == expected.substr(0, 4),
          "If-Modified-Since must be ignored when Range is present");
    Headers weak_if_range_headers = bearer_headers();
    weak_if_range_headers.emplace_back("Range", "bytes=0-3");
    weak_if_range_headers.emplace_back("If-Range", "W/" + etag);
    HttpResponse weak_if_range_response = get(
        port, "/api/models/export?name=tiny", weak_if_range_headers, 5000);
    check(weak_if_range_response.status == 200 &&
              weak_if_range_response.body == expected,
          "weak ETag If-Range must not be treated as a strong validator");
    const std::filesystem::path scratch_dir =
        std::filesystem::temp_directory_path() /
        ("cppworker-export-outside-" + std::to_string(std::time(nullptr)));
    std::filesystem::create_directories(scratch_dir, std::error_code{});
    {
        CppWorkerConfig outside = make_config(model_path, eos_path, 0);
        outside.engine.models_dir = scratch_dir.string();
        RunningRuntime outside_runtime(outside);
        const std::uint16_t outside_port = outside_runtime.port();
        HttpResponse outside_manifest = get(
            outside_port, "/api/models/export/manifest?name=tiny",
            bearer_headers(), 5000);
        check(outside_manifest.status == 403,
              "export manifest must reject paths outside models_dir");
        HttpResponse outside_export = get(
            outside_port, "/api/models/export?name=tiny",
            bearer_headers(), 5000);
        check(outside_export.status == 403,
              "export must reject paths outside models_dir");
        HttpResponse outside_head = HttpClient::send(
            make_request(http::verb::head, outside_port,
                         "/api/models/export?name=tiny", "",
                         bearer_headers(), 5000));
        check(outside_head.status == 403 && outside_head.body.empty(),
              "HEAD export must reject paths outside models_dir");
    }
    std::filesystem::remove_all(scratch_dir, std::error_code{});
    Headers range_headers = bearer_headers();
    range_headers.emplace_back("Range", "bytes=10-25");
    HttpResponse range_response = get(
        port, "/api/models/export?name=tiny", range_headers, 5000);
    check(range_response.ok && range_response.status == 206 &&
              range_response.body == expected.substr(10, 16) &&
              header_value(range_response, "Content-Range") ==
                  "bytes 10-25/" + std::to_string(expected.size()) &&
              header_value(range_response, "Accept-Ranges") == "bytes",
          "export Range request must return 206 and the requested bytes");
    Headers suffix_headers = bearer_headers();
    suffix_headers.emplace_back("Range", "bytes=-16");
    HttpResponse suffix_response =
        get(port, "/api/models/export?name=tiny", suffix_headers, 5000);
    check(suffix_response.ok && suffix_response.status == 206 &&
              suffix_response.body ==
                  expected.substr(expected.size() - 16, 16) &&
              header_value(suffix_response, "Content-Range") ==
                  "bytes " + std::to_string(expected.size() - 16) + "-" +
                      std::to_string(expected.size() - 1) + "/" +
                      std::to_string(expected.size()),
          "export suffix Range must return the final bytes");
    Headers bad_range_headers = bearer_headers();
    bad_range_headers.emplace_back(
        "Range", "bytes=" + std::to_string(expected.size()) + "-");
    HttpResponse bad_range_response =
        get(port, "/api/models/export?name=tiny", bad_range_headers, 5000);
    check(bad_range_response.status == 416 &&
              header_value(bad_range_response, "Content-Range") ==
                  "bytes */" + std::to_string(expected.size()),
          "export unsatisfiable Range must return 416 with Content-Range");
    Headers bad_range_syntax_headers = bearer_headers();
    bad_range_syntax_headers.emplace_back("Range", "bytes=0x-3");
    HttpResponse bad_range_syntax = get(
        port, "/api/models/export?name=tiny", bad_range_syntax_headers, 5000);
    check(bad_range_syntax.status == 416,
          "Range with trailing junk must return 416");
    Headers multi_range_headers = bearer_headers();
    multi_range_headers.emplace_back("Range", "bytes=0-1,4-5");
    HttpResponse multi_range_response =
        get(port, "/api/models/export?name=tiny", multi_range_headers, 5000);
    check(multi_range_response.status == 416,
          "export multi-range must return 416");
}

void test_export_split_endpoints(const std::string& model_path,
                                  const std::string& eos_path) {
    const std::filesystem::path temp_dir =
        std::filesystem::temp_directory_path() /
        ("cppworker-export-split-" + std::to_string(std::time(nullptr)));
    std::filesystem::create_directories(temp_dir, std::error_code{});
    const std::filesystem::path first =
        temp_dir / "exportsplit-00001-of-00002.gguf";
    const std::filesystem::path second =
        temp_dir / "exportsplit-00002-of-00002.gguf";
    std::filesystem::copy_file(
        model_path, first, std::filesystem::copy_options::overwrite_existing);
    std::string filler(256, 'z');
    {
        std::ofstream output(second, std::ios::binary);
        output.write(filler.data(),
                     static_cast<std::streamsize>(filler.size()));
    }
    {
        CppWorkerConfig config = make_config(model_path, eos_path, 0);
        config.engine.models_dir = temp_dir.string();
        config.engine.models.push_back({"exportsplit", first.string()});
        RunningRuntime runtime(config);
        const std::uint16_t port = runtime.port();
        HttpResponse manifest_response = get(
            port, "/api/models/export/manifest?name=exportsplit",
            bearer_headers(), 5000);
        const json manifest = expect_json(
            manifest_response, 200, "GET split export manifest");
        check(manifest.at("split") == true &&
                  manifest.at("complete") == true &&
                  manifest.at("fileCount") == 2 &&
                  manifest.at("parts").at(1).at("size") == filler.size(),
              "split export manifest must report both parts");
        HttpResponse split_head = HttpClient::send(
            make_request(http::verb::head, port,
                         "/api/models/export/manifest?name=exportsplit", "",
                         bearer_headers(), 5000));
        check(split_head.ok && split_head.status == 200 &&
                  split_head.body.empty() &&
                  std::stoull(header_value(split_head, "Content-Length")) > 0,
              "HEAD split export manifest must return headers without a body");
        HttpResponse split_part_head = HttpClient::send(
            make_request(http::verb::head, port,
                         "/api/models/export?name=exportsplit&part=2", "",
                         bearer_headers(), 5000));
        check(split_part_head.ok && split_part_head.status == 200 &&
                  split_part_head.body.empty() &&
                  header_value(split_part_head, "Content-Length") ==
                      std::to_string(filler.size()) &&
                  header_value(split_part_head, "X-Model-Part") == "2" &&
                  header_value(split_part_head, "X-Model-Parts") == "2",
              "HEAD split export part must return part headers and length");
        Headers split_head_inm_headers = bearer_headers();
        split_head_inm_headers.emplace_back(
            "If-None-Match", header_value(split_part_head, "ETag"));
        HttpResponse split_head_inm = HttpClient::send(
            make_request(http::verb::head, port,
                         "/api/models/export?name=exportsplit&part=2", "",
                         split_head_inm_headers, 5000));
        check(split_head_inm.status == 304 &&
                  split_head_inm.body.empty(),
              "HEAD split If-None-Match must return 304 without a body");
        Headers split_head_if_range_headers = bearer_headers();
        split_head_if_range_headers.emplace_back("Range", "bytes=0-3");
        split_head_if_range_headers.emplace_back(
            "If-Range", header_value(split_part_head, "ETag"));
        HttpResponse split_head_if_range = HttpClient::send(
            make_request(http::verb::head, port,
                         "/api/models/export?name=exportsplit&part=2", "",
                         split_head_if_range_headers, 5000));
        check(split_head_if_range.status == 206 &&
                  split_head_if_range.body.empty() &&
                  header_value(split_head_if_range, "Content-Length") == "4",
              "HEAD split If-Range must keep the range length");
        Headers split_head_stale_range_headers = bearer_headers();
        split_head_stale_range_headers.emplace_back("Range", "bytes=0-3");
        split_head_stale_range_headers.emplace_back("If-Range", "\"stale\"");
        HttpResponse split_head_stale_range = HttpClient::send(
            make_request(http::verb::head, port,
                         "/api/models/export?name=exportsplit&part=2", "",
                         split_head_stale_range_headers, 5000));
        check(split_head_stale_range.status == 200 &&
                  split_head_stale_range.body.empty() &&
                  header_value(split_head_stale_range, "Content-Length") ==
                      std::to_string(filler.size()),
              "HEAD split stale If-Range must return full part length");
        Headers split_head_weak_range_headers = bearer_headers();
        split_head_weak_range_headers.emplace_back("Range", "bytes=0-3");
        split_head_weak_range_headers.emplace_back(
            "If-Range", "W/" + header_value(split_part_head, "ETag"));
        HttpResponse split_head_weak_range = HttpClient::send(
            make_request(http::verb::head, port,
                         "/api/models/export?name=exportsplit&part=2", "",
                         split_head_weak_range_headers, 5000));
        check(split_head_weak_range.status == 200 &&
                  split_head_weak_range.body.empty() &&
                  header_value(split_head_weak_range, "Content-Length") ==
                      std::to_string(filler.size()),
              "HEAD split weak If-Range must fall back to full part length");
        Headers split_head_date_range_headers = bearer_headers();
        split_head_date_range_headers.emplace_back("Range", "bytes=0-3");
        split_head_date_range_headers.emplace_back(
            "If-Range", header_value(split_part_head, "Last-Modified"));
        HttpResponse split_head_date_range = HttpClient::send(
            make_request(http::verb::head, port,
                         "/api/models/export?name=exportsplit&part=2", "",
                         split_head_date_range_headers, 5000));
        check(split_head_date_range.status == 206 &&
                  split_head_date_range.body.empty() &&
                  header_value(split_head_date_range, "Content-Length") == "4",
              "HEAD split date If-Range must keep the range length");
        Headers split_head_range_headers = bearer_headers();
        split_head_range_headers.emplace_back("Range", "bytes=0-3");
        HttpResponse split_head_range = HttpClient::send(
            make_request(http::verb::head, port,
                         "/api/models/export?name=exportsplit&part=2", "",
                         split_head_range_headers, 5000));
        check(split_head_range.status == 206 &&
                  split_head_range.body.empty() &&
                  header_value(split_head_range, "Content-Length") == "4" &&
                  header_value(split_head_range, "Content-Range") ==
                      "bytes 0-3/" + std::to_string(filler.size()) &&
                  header_value(split_head_range, "X-Model-Part") == "2",
              "HEAD split Range must return 206 with per-part length");
        HttpResponse split_head_no_part = HttpClient::send(
            make_request(http::verb::head, port,
                         "/api/models/export?name=exportsplit", "",
                         bearer_headers(), 5000));
        check(split_head_no_part.status == 409 &&
                  split_head_no_part.body.empty(),
              "HEAD split export without part must return 409 without body");
        HttpResponse missing_part = get(
            port, "/api/models/export?name=exportsplit", bearer_headers(),
            5000);
        expect_error(missing_part, 409, "split export without part",
                     "requires part");
        HttpResponse part_response = get(
            port, "/api/models/export?name=exportsplit&part=2",
            bearer_headers(), 5000);
        check(part_response.ok && part_response.status == 200,
              "GET split export part 2: HTTP failed: " + part_response.error);
        check(part_response.body == filler,
              "split export part 2 must match the source part");
        check(header_value(part_response, "X-Model-Part") == "2" &&
                  header_value(part_response, "X-Model-Parts") == "2" &&
                  header_value(part_response, "X-Model-SizeBytes") ==
                      std::to_string(filler.size()),
              "split export headers must identify part 2 of 2");
        HttpResponse bad_part = get(
            port, "/api/models/export?name=exportsplit&part=1x",
            bearer_headers(), 5000);
        check(bad_part.status == 404,
              "split part with trailing junk must be rejected");
        Headers split_range_headers = bearer_headers();
        split_range_headers.emplace_back("Range", "bytes=0-3");
        HttpResponse split_range = get(
            port, "/api/models/export?name=exportsplit&part=2",
            split_range_headers, 5000);
        check(split_range.status == 206 &&
                  split_range.body == filler.substr(0, 4) &&
                  header_value(split_range, "Content-Range") ==
                      "bytes 0-3/" + std::to_string(filler.size()) &&
                  header_value(split_range, "X-Model-Part") == "2",
              "split part Range must return 206 for the selected part");
        const std::string split_etag =
            header_value(part_response, "ETag");
        check(!split_etag.empty(), "split export must include an ETag");
        Headers split_inm_headers = bearer_headers();
        split_inm_headers.emplace_back("If-None-Match", split_etag);
        HttpResponse split_inm = get(
            port, "/api/models/export?name=exportsplit&part=2",
            split_inm_headers, 5000);
        check(split_inm.status == 304 && split_inm.body.empty(),
              "split part If-None-Match must return 304");
        Headers split_head_ims_headers = bearer_headers();
        split_head_ims_headers.emplace_back(
            "If-Modified-Since", header_value(part_response, "Last-Modified"));
        HttpResponse split_head_ims = HttpClient::send(
            make_request(http::verb::head, port,
                         "/api/models/export?name=exportsplit&part=2", "",
                         split_head_ims_headers, 5000));
        check(split_head_ims.status == 304 && split_head_ims.body.empty(),
              "HEAD split If-Modified-Since must return 304");
        std::filesystem::remove(second);
        HttpResponse incomplete_manifest = get(
            port, "/api/models/export/manifest?name=exportsplit",
            bearer_headers(), 5000);
        const json incomplete = expect_json(
            incomplete_manifest, 200, "GET incomplete split manifest");
        check(incomplete.at("complete") == false &&
                  incomplete.at("parts").at(1).at("exists") == false,
              "incomplete split manifest must report the missing part");
        HttpResponse incomplete_export = get(
            port, "/api/models/export?name=exportsplit&part=1",
            bearer_headers(), 5000);
        check(incomplete_export.status == 409,
              "incomplete split export must return 409");
    }
    std::filesystem::remove_all(temp_dir, std::error_code{});
}

void test_openai_chat_nonstream_last_prompt(const std::string& model_path,
                                             const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);
    HttpResponse response = post_json(
        port, "/v1/chat/completions",
        json{{"model", "tiny"},
             {"messages",
              json::array({json{{"role", "user"}, {"content", "a"}}})},
             {"stream", false},
             {"max_tokens", 1}},
        {}, 5000);
    const json completion = expect_json(
        response, 200, "non-stream OpenAI chat last-prompt");
    check(!completion.at("choices").empty(),
          "non-stream OpenAI chat must return choices");
    HttpResponse last_prompt_response = get(
        port, "/api/v1/cppworker/debug/last-prompt", bearer_headers(), 5000);
    const json last_prompt = expect_json(
        last_prompt_response, 200, "non-stream OpenAI last-prompt");
    check(last_prompt.at("endpoint") == "/v1/chat/completions" &&
              last_prompt.at("model") == "tiny" &&
              last_prompt.at("status") == "ok",
          "non-stream OpenAI chat must populate last-prompt");
}

void test_openai_completions_nonstream_last_prompt(const std::string& model_path,
                                                    const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);
    HttpResponse response = post_json(
        port, "/v1/completions",
        json{{"model", "tiny"},
             {"prompt", "a"},
             {"stream", false},
             {"max_tokens", 1}},
        {}, 5000);
    const json completion = expect_json(
        response, 200, "non-stream completions last-prompt");
    check(!completion.at("choices").empty() &&
              completion.at("usage").at("total_tokens").is_number(),
          "non-stream completions must return choices and usage");
    HttpResponse last_prompt_response = get(
        port, "/api/v1/cppworker/debug/last-prompt", bearer_headers(), 5000);
    const json last_prompt = expect_json(
        last_prompt_response, 200, "non-stream completions last-prompt");
    check(last_prompt.at("endpoint") == "/v1/completions" &&
              last_prompt.at("model") == "tiny" &&
              last_prompt.at("status") == "ok",
          "non-stream completions must populate last-prompt");
}

void test_ollama_chat_nonstream_last_prompt(const std::string& model_path,
                                             const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);
    HttpResponse response = post_json(
        port, "/api/chat",
        json{{"model", "tiny"},
             {"messages",
              json::array({json{{"role", "user"}, {"content", "a"}}})},
             {"stream", false},
             {"max_tokens", 1}},
        {}, 5000);
    const json chat =
        expect_json(response, 200, "non-stream Ollama chat last-prompt");
    check(chat.at("message").at("role") == "assistant",
          "non-stream Ollama chat must return an assistant message");
    HttpResponse last_prompt_response = get(
        port, "/api/v1/cppworker/debug/last-prompt", bearer_headers(), 5000);
    const json last_prompt = expect_json(
        last_prompt_response, 200, "non-stream Ollama last-prompt");
    check(last_prompt.at("endpoint") == "/api/chat" &&
              last_prompt.at("model") == "tiny" &&
              last_prompt.at("status") == "ok",
          "non-stream Ollama chat must populate last-prompt");
}

void test_last_prompt_none(const std::string& model_path,
                           const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    HttpResponse response = get(
        runtime.port(), "/api/v1/cppworker/debug/last-prompt",
        bearer_headers(), 5000);
    check(response.status == 404 && !response.body.empty(),
          "last-prompt must return 404 before any inference");
}

void test_embedding_does_not_populate_last_prompt(
    const std::string& model_path, const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);
    HttpResponse response = post_json(
        port, "/api/embed",
        json{{"model", "tiny"}, {"input", "a"}}, {}, 5000);
    const json embedded = expect_json(response, 200, "POST /api/embed");
    check(embedded.contains("embeddings") &&
              embedded.at("embeddings").is_array(),
          "embedding endpoints must return embeddings");
    HttpResponse legacy = post_json(
        port, "/api/embeddings",
        json{{"model", "tiny"}, {"prompt", "a"}}, {}, 5000);
    expect_json(legacy, 200, "POST /api/embeddings");
    HttpResponse openai = post_json(
        port, "/v1/embeddings",
        json{{"model", "tiny"}, {"input", {"a", "b"}}}, {}, 5000);
    const json openai_embeddings = expect_json(
        openai, 200, "POST /v1/embeddings");
    check(openai_embeddings.at("object") == "list" &&
              openai_embeddings.at("data").size() == 2,
          "/v1/embeddings must return two embeddings");
    HttpResponse last_prompt = get(
        port, "/api/v1/cppworker/debug/last-prompt", bearer_headers(), 5000);
    check(last_prompt.status == 404,
          "embeddings must not populate the inference last-prompt");
    HttpResponse generated = post_json(
        port, "/api/generate", generate_json("tiny", 1), {}, 5000);
    expect_json(generated, 200, "generate before embedding");
    HttpResponse after_inference = get(
        port, "/api/v1/cppworker/debug/last-prompt", bearer_headers(), 5000);
    check(expect_json(after_inference, 200, "last-prompt after generate")
                  .at("endpoint") == "/api/generate",
          "generation must populate last-prompt");
    HttpResponse embedding_after = post_json(
        port, "/api/embed",
        json{{"model", "tiny"}, {"input", "a"}}, {}, 5000);
    expect_json(embedding_after, 200, "embed after generate");
    HttpResponse legacy_after = post_json(
        port, "/api/embeddings",
        json{{"model", "tiny"}, {"prompt", "a"}}, {}, 5000);
    expect_json(legacy_after, 200, "legacy embeddings after generate");
    HttpResponse openai_after = post_json(
        port, "/v1/embeddings",
        json{{"model", "tiny"}, {"input", "a"}}, {}, 5000);
    expect_json(openai_after, 200, "OpenAI embeddings after generate");
    HttpResponse streaming = post_json(
        port, "/api/chat",
        json{{"model", "tiny"},
             {"messages",
              json::array({json{{"role", "user"}, {"content", "a"}}})},
             {"stream", true},
             {"max_tokens", 1}},
        {}, 5000);
    expect_stream_frames(streaming, "chat stream before embedding");
    HttpResponse after_stream = get(
        port, "/api/v1/cppworker/debug/last-prompt", bearer_headers(), 5000);
    check(expect_json(after_stream, 200, "last-prompt after chat stream")
                  .at("endpoint") == "/api/chat",
          "streaming chat must populate last-prompt before embeddings");
    HttpResponse embed_after_stream = post_json(
        port, "/api/embed",
        json{{"model", "tiny"}, {"input", "a"}}, {}, 5000);
    expect_json(embed_after_stream, 200, "embed after chat stream");
    HttpResponse still_stream = get(
        port, "/api/v1/cppworker/debug/last-prompt", bearer_headers(), 5000);
    check(expect_json(still_stream, 200, "last-prompt after stream embedding")
                  .at("endpoint") == "/api/chat",
          "embedding must not overwrite a streaming last-prompt");
}

void test_cancel_active_generation(const std::string& model_path,
                                   const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    GenerationGate gate;
    install_generation_gate(gate);
    PendingHttpRequest generation(port, "/api/generate",
                                  generate_json("tiny", 2));
    wait_for_gate(gate, 1, 1, "cancel-during-generation start");

    const HttpResponse cancel = post_json(
        port, "/api/cancel", json{{"model", "tiny"}}, bearer_headers(), 2000);
    const json cancel_body =
        expect_json(cancel, 200, "POST /api/cancel active");
    check(cancel_body.at("cancelled") == 1 &&
              cancel_body.at("by") == "model",
          "cancel must signal the active model generation");

    release_generation_gate(gate);
    const HttpResponse finished = generation.wait_for(
        std::chrono::seconds(10), "cancelled generation completion");
    const json generated =
        expect_json(finished, 200, "cancelled generation completion");
    check(generated.at("done") == true &&
              generated.at("done_reason") == "cancelled" &&
              generated.at("response") == "" &&
              generated.at("eval_count") == 0,
          "cancelled generation must finish honestly with no extra tokens");

    const HttpResponse idle =
        post_json(port, "/api/cancel", json::object(), bearer_headers(), 2000);
    const json idle_body = expect_json(idle, 200, "POST /api/cancel idle");
    check(idle_body.at("cancelled") == 0 && idle_body.at("by") == "all",
          "cancel after completion must report no active generation");
    clear_generation_gate();
}

void test_cancel_queued_generation(const std::string& model_path,
                                   const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 1));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    GenerationGate gate;
    install_generation_gate(gate);
    PendingHttpRequest active(
        port, "/api/generate", generate_json("tiny", 2),
        {{"X-Request-Id", "req-active"}, {"X-User-Id", "user-1"}});
    wait_for_gate(gate, 1, 1, "cancel-queued active start");
    PendingHttpRequest queued(
        port, "/api/generate", generate_json("tiny", 2),
        {{"X-Request-Id", "req-queued"}, {"X-User-Id", "user-1"}});
    wait_for_gate(gate, 2, 1, "cancel-queued enqueue");

    const HttpResponse cancel = post_json(
        port, "/api/cancel", json{{"request_id", "req-queued"}},
        bearer_headers(), 2000);
    const json cancel_body =
        expect_json(cancel, 200, "POST /api/cancel queued request_id");
    check(cancel_body.at("cancelled") == 1 &&
              cancel_body.at("by") == "id",
          "cancel by request_id must also signal a queued generation");

    release_generation_gate(gate);
    const json active_body = expect_json(
        active.wait_for(std::chrono::seconds(10),
                        "active generation after queued cancel"),
        200, "active generation after queued cancel");
    check(active_body.at("done_reason") == "length" &&
              active_body.at("response") == "aa",
          "queued cancellation must not cancel the active generation");
    const json queued_body = expect_json(
        queued.wait_for(std::chrono::seconds(10),
                        "queued cancelled generation completion"),
        200, "queued cancelled generation completion");
    check(queued_body.at("done_reason") == "cancelled" &&
              queued_body.at("response") == "" &&
              queued_body.at("eval_count") == 0,
          "queued cancelled generation must finish cancelled with no tokens");
    clear_generation_gate();
}

void test_activity_endpoints(const std::string& model_path,
                             const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 1));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    GenerationGate gate;
    install_generation_gate(gate);
    PendingHttpRequest active(
        port, "/api/generate", generate_json("tiny", 2),
        {{"X-Request-Id", "req-active"}, {"X-User-Id", "user-7"}});
    wait_for_gate(gate, 1, 1, "activity active start");
    PendingHttpRequest queued(
        port, "/api/generate", generate_json("tiny", 2),
        {{"X-Request-Id", "req-queued"}, {"X-User-Id", "user-7"}});
    wait_for_gate(gate, 2, 1, "activity queued enqueue");

    const json snapshot = expect_json(
        get(port, "/api/infer/active", {}, 2000), 200,
        "GET /api/infer/active");
    check(snapshot.at("count") == 2, "active snapshot must include queued job");
    bool saw_active = false;
    bool saw_queued = false;
    for (const auto& generation : snapshot.at("generations")) {
        if (generation.at("request_id") == "req-active") {
            saw_active = generation.at("active") == true &&
                         generation.at("user_id") == "user-7" &&
                         generation.at("model") == "tiny";
        }
        if (generation.at("request_id") == "req-queued") {
            saw_queued = generation.at("active") == false;
        }
    }
    check(saw_active && saw_queued,
          "active snapshot must distinguish active and queued jobs");

    const json users = expect_json(get(port, "/api/infer/users", {}, 2000), 200,
                                   "GET /api/infer/users");
    bool saw_user = false;
    for (const auto& user : users.at("users")) {
        if (user.at("user_id") == "user-7" && user.at("current") == 2) {
            saw_user = true;
        }
    }
    check(saw_user, "infer users must aggregate active+queued by user");

    const json per_model = expect_json(
        get(port, "/api/models/active-queries?model=tiny", {}, 2000), 200,
        "GET /api/models/active-queries?model=tiny");
    check(per_model.at("activeQueries") == 2,
          "per-model active queries must include queued job");
    const json all_models = expect_json(
        get(port, "/api/models/active-queries", {}, 2000), 200,
        "GET /api/models/active-queries");
    check(all_models.at("queries").at("tiny") == 2 &&
              all_models.at("count") == 1 && all_models.at("total") == 2,
          "unfiltered active queries must aggregate models");

    release_generation_gate(gate);
    expect_json(active.wait_for(std::chrono::seconds(10), "activity active done"),
                200, "activity active done");
    expect_json(queued.wait_for(std::chrono::seconds(10), "activity queued done"),
                200, "activity queued done");
    check(expect_json(get(port, "/api/infer/active", {}, 2000), 200,
                      "idle infer active").at("count") == 0,
          "idle inference snapshot must be empty");
    check(expect_json(get(port, "/api/infer/users", {}, 2000), 200,
                      "idle infer users").at("users").empty(),
          "idle inference users must be empty");
    check(expect_json(get(port, "/api/models/active-queries", {}, 2000), 200,
                      "idle active queries").at("total") == 0,
          "idle active queries must be empty");
    clear_generation_gate();
}

void test_openai_stream_usage(const std::string& model_path,
                              const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    const json request_base = {
        {"model", "tiny"},
        {"messages",
         json::array({json{{"role", "user"}, {"content", "a"}}})},
        {"stream", true},
        {"max_tokens", 2},
    };
    json no_usage = request_base;
    no_usage["stream_options"] = json{{"include_usage", false}};
    const HttpResponse without = post_json(port, "/v1/chat/completions",
                                            no_usage, {}, 5000);
    const std::vector<json> frames_without =
        expect_sse_frames(without, "OpenAI stream without usage");
    check(!frames_without.back().contains("usage"),
          "include_usage=false must omit the final usage object");
    check(frames_without.back().at("choices").at(0).at("finish_reason") ==
              "length",
          "include_usage=false must still finish the chat completion");
    std::string content;
    for (const auto& frame : frames_without) {
        const auto& delta = frame.at("choices").at(0).at("delta");
        if (delta.contains("content") && delta.at("content").is_string()) {
            content += delta.at("content").get<std::string>();
        }
    }
    check(content == "aa", "OpenAI stream content must still be delivered");

    json with_usage = request_base;
    with_usage["stream_options"] = json{{"include_usage", true}};
    const HttpResponse with = post_json(port, "/v1/chat/completions",
                                         with_usage, {}, 5000);
    const std::vector<json> frames_with =
        expect_sse_frames(with, "OpenAI stream with usage");
    check(frames_with.back().contains("usage") &&
              frames_with.back().at("choices").is_array() &&
              frames_with.back().at("choices").empty() &&
              frames_with.back().at("usage").at("completion_tokens") == 2,
          "include_usage=true must include a separate final usage chunk");
    check(frames_with.size() >= 2 &&
              frames_with.at(frames_with.size() - 2).at("choices").at(0)
                      .at("finish_reason") == "length",
          "the finish chunk must precede the separate usage chunk");
    HttpResponse last_prompt_response = get(
        port, "/api/v1/cppworker/debug/last-prompt", bearer_headers(), 5000);
    const json last_prompt =
        expect_json(last_prompt_response, 200, "OpenAI stream last-prompt");
    check(last_prompt.at("endpoint") == "/v1/chat/completions" &&
              last_prompt.at("model") == "tiny",
          "streaming OpenAI chat must populate last-prompt");
}

void test_cancel_by_request_id_and_user(const std::string& model_path,
                                        const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 0));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    GenerationGate id_gate;
    install_generation_gate(id_gate);
    Headers id_headers = {{"X-Request-Id", "req-42"},
                          {"X-User-Id", "user-7"}};
    PendingHttpRequest by_id(port, "/api/generate", generate_json("tiny", 2),
                             id_headers);
    wait_for_gate(id_gate, 1, 1, "cancel-by-request-id start");
    const HttpResponse id_cancel = post_json(
        port, "/api/cancel", json{{"request_id", "req-42"}},
        bearer_headers(), 2000);
    const json id_cancel_body =
        expect_json(id_cancel, 200, "POST /api/cancel by request_id");
    check(id_cancel_body.at("cancelled") == 1 &&
              id_cancel_body.at("by") == "id",
          "cancel by request_id must signal the matching active generation");
    release_generation_gate(id_gate);
    const json id_finished = expect_json(
        by_id.wait_for(std::chrono::seconds(10),
                       "cancelled-by-id generation completion"),
        200, "cancelled-by-id generation completion");
    check(id_finished.at("done_reason") == "cancelled",
          "cancelled-by-id generation must report cancelled");
    clear_generation_gate();

    const HttpResponse missing_id = post_json(
        port, "/api/cancel", json{{"request_id", "does-not-exist"}},
        bearer_headers(), 2000);
    expect_json(missing_id, 404, "POST /api/cancel missing request_id");

    GenerationGate user_gate;
    install_generation_gate(user_gate);
    Headers user_headers = {{"X-Request-Id", "req-43"},
                            {"X-User-Id", "user-7"}};
    PendingHttpRequest by_user(port, "/api/generate", generate_json("tiny", 2),
                               user_headers);
    wait_for_gate(user_gate, 1, 1, "cancel-by-user start");
    const HttpResponse wrong_user = post_json(
        port, "/api/cancel", json{{"user_id", "other-user"}},
        bearer_headers(), 2000);
    const json wrong_user_body =
        expect_json(wrong_user, 200, "POST /api/cancel wrong user");
    check(wrong_user_body.at("cancelled") == 0 &&
              wrong_user_body.at("by") == "user",
          "cancel by a different user must not signal the generation");
    const HttpResponse user_cancel = post_json(
        port, "/api/cancel", json{{"user_id", "user-7"}},
        bearer_headers(), 2000);
    const json user_cancel_body =
        expect_json(user_cancel, 200, "POST /api/cancel by user_id");
    check(user_cancel_body.at("cancelled") == 1 &&
              user_cancel_body.at("by") == "user",
          "cancel by user_id must signal the matching active generation");
    release_generation_gate(user_gate);
    const json user_finished = expect_json(
        by_user.wait_for(std::chrono::seconds(10),
                         "cancelled-by-user generation completion"),
        200, "cancelled-by-user generation completion");
    check(user_finished.at("done_reason") == "cancelled",
          "cancelled-by-user generation must report cancelled");
    clear_generation_gate();
}

}  // namespace

void test_generation_queue_timeout(const std::string& model_path,
                                   const std::string& eos_path) {
    RunningRuntime runtime(make_config(model_path, eos_path, 1, 50));
    const std::uint16_t port = runtime.port();
    load_tiny(port);

    GenerationGate gate;
    install_generation_gate(gate);
    PendingHttpRequest first(port, "/api/generate", generate_json("tiny", 2));
    wait_for_gate(gate, 1, 1, "queue-timeout active generation start");
    PendingHttpRequest queued(port, "/api/generate", generate_json("tiny", 2));
    const HttpResponse expired =
        queued.wait_for(std::chrono::seconds(5),
                        "queued generation timeout");
    expect_error(expired, 504, "queued generation timeout",
                 "queue timeout");
    check(gate_started(gate) == 1,
          "queue timeout must not start a second generation");
    release_generation_gate(gate);
    const HttpResponse active = first.wait_for(
        std::chrono::seconds(10), "active generation after queue timeout");
    expect_json(active, 200, "active generation after queue timeout");
    clear_generation_gate();
}

int main(int argc, char** argv) {
    if (argc != 3) {
        std::cerr << "usage: " << (argc > 0 ? argv[0] : "test")
                  << " <tiny-gguf-path> <tiny-eos-gguf-path>\n";
        return 2;
    }

    const std::string model_path = argv[1];
    const std::string eos_path = argv[2];
    test_async_generation_response(model_path, eos_path);
    test_streaming_generation(model_path, eos_path);
    test_chat_streaming_response(model_path, eos_path);
    test_openai_completions_stream_last_prompt(model_path, eos_path);
    test_openai_chat_nonstream_last_prompt(model_path, eos_path);
    test_openai_completions_nonstream_last_prompt(model_path, eos_path);
    test_ollama_chat_nonstream_last_prompt(model_path, eos_path);
    test_last_prompt_none(model_path, eos_path);
    test_embedding_does_not_populate_last_prompt(model_path, eos_path);
    test_bounded_queue_and_busy_admin(model_path, eos_path);
    test_streaming_queue_and_busy_admin(model_path, eos_path);
    test_clean_stop_with_queued_and_running(model_path, eos_path);
    test_streaming_clean_stop(model_path, eos_path);
    test_streaming_unavailable_and_invalid(model_path, eos_path);
    test_tokenize_during_generation(model_path, eos_path);
    test_generation_queue_timeout(model_path, eos_path);
    test_force_reload_cancels_generation(model_path, eos_path);
    test_force_unload_cancels_generation(model_path, eos_path);
    test_load_progress_stream(model_path, eos_path);
    test_nonstream_disconnect_cancels(model_path, eos_path);
    test_cancel_active_generation(model_path, eos_path);
    test_export_endpoints(model_path, eos_path);
    test_export_split_endpoints(model_path, eos_path);
    test_cancel_by_request_id_and_user(model_path, eos_path);
    test_openai_stream_usage(model_path, eos_path);
    test_activity_endpoints(model_path, eos_path);
    test_cancel_queued_generation(model_path, eos_path);
    std::cout << "cppworker async generation tests passed\n";
    return 0;
}
