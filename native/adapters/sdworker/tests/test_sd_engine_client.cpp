#include "ol/adapters/sdworker/sd_engine_client.hpp"

#include "ol/worker_runtime/http_server.hpp"

#include <nlohmann/json.hpp>

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/http.hpp>

#include <chrono>
#include <cstddef>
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

using ol::adapters::sdworker::SdEngineCapabilities;
using ol::adapters::sdworker::SdEngineClient;
using ol::adapters::sdworker::SdEngineClientConfig;
using ol::adapters::sdworker::SdEngineErrorKind;
using ol::adapters::sdworker::SdEngineProbeResult;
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

// Fake sd-server built on the common async HttpServer. It speaks only the
// capabilities route used by this increment.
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

    void set_response(http::status status, std::string body) {
        std::lock_guard<std::mutex> lock(mutex_);
        status_ = status;
        body_ = std::move(body);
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
        if (request.method() != http::verb::get ||
            last_target_ != "/sdcpp/v1/capabilities") {
            return make_response(http::status::not_found, R"({"error":"not found"})");
        }
        return make_response(status_, body_);
    }

    asio::io_context io_;
    HttpServer server_;
    std::thread thread_;
    std::uint16_t port_ = 0;
    mutable std::mutex mutex_;
    http::status status_ = http::status::ok;
    std::string body_ = "{}";
    http::verb last_method_ = http::verb::unknown;
    std::string last_target_;
    std::string last_accept_;
};

SdEngineClientConfig config_for(std::uint16_t port) {
    SdEngineClientConfig config;
    config.base_url = "http://127.0.0.1:" + std::to_string(port);
    config.timeout = std::chrono::milliseconds{2000};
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

// Mirrors the relevant fields of the Go fake sd-server capabilities response
// (internal/sdbackend/fakeserver_test.go) plus an unknown future field.
const char* kCapabilitiesBody = R"JSON({
  "model": {"name": "fake-model", "stem": "fake-model", "path": "/tmp/fake.gguf"},
  "current_mode": "img_gen",
  "supported_modes": ["img_gen", "vid_gen"],
  "defaults": {"width": 512, "height": 512},
  "defaults_by_mode": {"img_gen": {"steps": 20}},
  "output_formats": ["png", "jpg"],
  "output_formats_by_mode": {"img_gen": ["png", "jpg"]},
  "features": {"async": true},
  "features_by_mode": {"img_gen": {"cancel_queued": true, "cancel_generating": false}},
  "samplers": ["euler", "euler_a", "dpm++2m", "lcm"],
  "schedulers": ["discrete", "karras", "smoothstep"],
  "loras": [{"name": "detail", "path": "detail.safetensors"}],
  "upscalers": [{"name": "Lanczos", "model": false, "image_upscale": true}],
  "upscale": true,
  "limits": {
    "min_width": 64, "max_width": 4096,
    "min_height": 64, "max_height": 4096,
    "max_batch_count": 8, "max_queue_size": 64,
    "max_upscale_width": 8192, "max_upscale_height": 8192
  },
  "future_extension": {"preserved": true}
})JSON";

void test_success_mapping() {
    FakeEngine engine;
    engine.set_response(http::status::ok, kCapabilitiesBody);

    SdEngineClientConfig config = config_for(engine.port());
    config.base_url += "/";
    const SdEngineClient client(config);

    check(client.capabilities_url() ==
              "http://127.0.0.1:" + std::to_string(engine.port()) +
                  "/sdcpp/v1/capabilities",
          "capabilities URL must normalize a trailing slash");

    const SdEngineProbeResult result = client.probe_capabilities();
    check(result.ok, "probe of a valid capabilities response must succeed");
    check(result.error.kind == SdEngineErrorKind::none,
          "successful probe must not set an error kind");

    const SdEngineCapabilities& caps = result.capabilities;
    check(caps.model.name == "fake-model" &&
              caps.model.stem == "fake-model" &&
              caps.model.path == "/tmp/fake.gguf",
          "model identity fields must be parsed");
    check(caps.current_mode == "img_gen", "current_mode must be parsed");
    check(caps.supported_modes.size() == 2 && caps.supported_modes[0] == "img_gen" &&
              caps.supported_modes[1] == "vid_gen",
          "supported_modes must be parsed");
    check(caps.defaults.at("width") == 512, "defaults must be preserved");
    check(caps.defaults_by_mode.at("img_gen").at("steps") == 20,
          "defaults_by_mode must be preserved");
    check(caps.output_formats.size() == 2 && caps.output_formats[0] == "png",
          "output_formats must be parsed");
    check(caps.output_formats_by_mode.at("img_gen").size() == 2,
          "output_formats_by_mode must be parsed");
    check(caps.features.at("async") == true, "features must be preserved");
    check(caps.features_by_mode.at("img_gen").at("cancel_queued") == true,
          "features_by_mode.cancel_queued must be parsed");
    check(caps.features_by_mode.at("img_gen").at("cancel_generating") == false,
          "features_by_mode.cancel_generating must be false");
    check(caps.samplers.size() == 4 && caps.samplers[0] == "euler",
          "samplers must be parsed");
    check(caps.schedulers.size() == 3 && caps.schedulers[0] == "discrete",
          "schedulers must be parsed");
    check(caps.loras.size() == 1 && caps.loras[0].name == "detail" &&
              caps.loras[0].path == "detail.safetensors",
          "loras must be parsed");
    check(caps.upscalers.size() == 1 && caps.upscalers[0].name == "Lanczos" &&
              caps.upscalers[0].model == false &&
              caps.upscalers[0].image_upscale == true,
          "upscalers must be parsed");
    check(caps.upscale == true, "upscale flag must be parsed");

    check(caps.limits.min_width == 64 && caps.limits.max_width == 4096 &&
              caps.limits.min_height == 64 && caps.limits.max_height == 4096 &&
              caps.limits.max_batch_count == 8 && caps.limits.max_queue_size == 64 &&
              caps.limits.max_upscale_width == 8192 &&
              caps.limits.max_upscale_height == 8192,
          "all engine limits must be parsed");

    check(caps.raw.is_object(), "raw capabilities must be a JSON object");
    check(caps.raw.at("future_extension").at("preserved") == true,
          "unknown capability fields must remain in raw");
    check(caps.raw.at("model").at("stem") == "fake-model",
          "raw capabilities must retain the original response");
    check(!caps.raw.contains("revision"),
          "the Go engine contract has no revision field; none should be invented");

    check(engine.last_method() == http::verb::get,
          "capabilities probe must use GET");
    check(engine.last_target() == "/sdcpp/v1/capabilities",
          "capabilities probe must use the native sd-server route");
    check(engine.last_accept() == "application/json",
          "capabilities probe must request application/json");
}

void test_missing_fields_default_to_zero_values() {
    FakeEngine engine;
    engine.set_response(http::status::ok, "{}");

    const SdEngineClient client(config_for(engine.port()));
    const SdEngineProbeResult result = client.probe_capabilities();
    check(result.ok, "an empty JSON object must parse with zero values");
    check(result.capabilities.model.name.empty(), "missing model must default empty");
    check(result.capabilities.limits.max_width == 0,
          "missing limits must default to zero");
    check(result.capabilities.raw.is_object(),
          "raw capabilities must still contain the empty object");
}

void test_unreachable_engine() {
    const std::uint16_t port = unused_port();
    SdEngineClientConfig config = config_for(port);
    config.timeout = std::chrono::milliseconds{500};
    const SdEngineClient client(config);
    const SdEngineProbeResult result = client.probe_capabilities();

    check(!result.ok, "probe against a closed port must fail");
    check(result.error.kind == SdEngineErrorKind::transport,
          "closed port must be a transport error");
    check(result.error.http_status == 0, "transport error must not have an HTTP status");
    check(result.error.body_excerpt.empty(), "transport error must not have a body");
    check(result.error.message.find("sd-server request GET") != std::string::npos,
          "transport error must name the request");
    check(result.error.message.find("failed:") != std::string::npos,
          "transport error must include the underlying failure");
}

void test_invalid_json_and_shape() {
    FakeEngine engine;
    const SdEngineClient client(config_for(engine.port()));

    engine.set_response(http::status::ok, "{not-json");
    SdEngineProbeResult result = client.probe_capabilities();
    check(!result.ok, "malformed JSON must fail");
    check(result.error.kind == SdEngineErrorKind::parse,
          "malformed JSON must be a parse error");
    check(result.error.http_status == 200, "parse error must retain HTTP status");
    check(result.error.message.find("parse capabilities:") == 0,
          "parse error must identify capabilities parsing");
    check(result.error.body_excerpt == "{not-json",
          "parse error must retain a body excerpt");

    engine.set_response(http::status::ok, R"({"limits":[]})");
    result = client.probe_capabilities();
    check(!result.ok, "wrong field type must fail parsing");
    check(result.error.kind == SdEngineErrorKind::parse,
          "wrong field type must be a parse error");
    check(result.error.message.find("limits") != std::string::npos,
          "wrong field type must identify the field");

    engine.set_response(http::status::ok, "[]");
    result = client.probe_capabilities();
    check(!result.ok, "a non-object capabilities response must fail");
    check(result.error.kind == SdEngineErrorKind::parse,
          "non-object capabilities response must be a parse error");
}

void test_unexpected_status() {
    FakeEngine engine;
    const SdEngineClient client(config_for(engine.port()));

    engine.set_response(
        http::status::service_unavailable, R"({"error":"model is loading"})");
    SdEngineProbeResult result = client.probe_capabilities();
    check(!result.ok, "503 must fail");
    check(result.error.kind == SdEngineErrorKind::status,
          "503 must be a status error");
    check(result.error.http_status == 503, "status error must expose 503");
    check(result.error.code.empty(), "plain-string error must have no code");
    check(result.error.message.find("sd-server HTTP 503") != std::string::npos,
          "status error must include the HTTP status");
    check(result.error.message.find("model is loading") != std::string::npos,
          "status error must include the engine message");
    check(!result.error.body_excerpt.empty(),
          "status error must retain a body excerpt");

    engine.set_response(
        http::status::bad_request,
        R"({"error":{"code":"invalid_size","message":"bad size"},"code":"outer"})");
    result = client.probe_capabilities();
    check(!result.ok, "400 must fail");
    check(result.error.kind == SdEngineErrorKind::status,
          "400 must be a status error");
    check(result.error.code == "invalid_size",
          "object error must override the outer error code");
    check(result.error.message.find("invalid_size") != std::string::npos,
          "status error must include the engine code");
    check(result.error.message.find("bad size") != std::string::npos,
          "status error must include the engine message");

    engine.set_response(http::status::internal_server_error, "boom");
    result = client.probe_capabilities();
    check(!result.ok, "500 must fail");
    check(result.error.kind == SdEngineErrorKind::status,
          "500 must be a status error");
    check(result.error.message.find("boom") != std::string::npos,
          "non-JSON error body must be preserved as the message");
}

void test_invalid_config() {
    SdEngineClientConfig empty;
    empty.base_url.clear();
    SdEngineProbeResult result = SdEngineClient(empty).probe_capabilities();
    check(!result.ok, "empty base URL must fail");
    check(result.error.kind == SdEngineErrorKind::invalid_config,
          "empty base URL must be an invalid_config error");

    SdEngineClientConfig https;
    https.base_url = "https://127.0.0.1:18094";
    result = SdEngineClient(https).probe_capabilities();
    check(!result.ok, "https base URL must fail in this increment");
    check(result.error.kind == SdEngineErrorKind::invalid_config,
          "https base URL must be an invalid_config error");

    SdEngineClientConfig zero_timeout = config_for(1);
    zero_timeout.timeout = std::chrono::milliseconds{0};
    result = SdEngineClient(zero_timeout).probe_capabilities();
    check(!result.ok, "zero timeout must fail");
    check(result.error.kind == SdEngineErrorKind::invalid_config,
          "zero timeout must be an invalid_config error");
}

} // namespace

int main() {
    test_success_mapping();
    test_missing_fields_default_to_zero_values();
    test_unreachable_engine();
    test_invalid_json_and_shape();
    test_unexpected_status();
    test_invalid_config();

    std::cout << "PASS: sdworker engine client probe/parse/errors\n";
    return 0;
}
