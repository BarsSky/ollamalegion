#include "ol/adapters/unimateworker/asset_store.hpp"
#include "ol/adapters/unimateworker/unimateworker_adapter.hpp"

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

using ol::adapters::unimateworker::UnimateAssetStoreConfig;
using ol::adapters::unimateworker::UnimateWorkerAdapter;
using ol::adapters::unimateworker::UnimateWorkerConfig;
using ol::adapters::unimateworker::make_api_auth;
using ol::worker_runtime::HttpServerOptions;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::WorkerRuntime;

constexpr char kToken[] = "asset-secret";
constexpr char kBoundary[] = "----OlUnimateBoundary7MA4YWxkTrZu0gW";

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

void check(bool condition, const std::string& why) {
    if (!condition) {
        fail(why);
    }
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
        path_ = base / ("ol_unimateworker_assets_test_" +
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
    auto endpoints = resolver.resolve("127.0.0.1", std::to_string(port));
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
    http::response_parser<http::string_body> parser;
    if (method == http::verb::head) {
        http::read_header(socket, buffer, parser);
    } else {
        http::read(socket, buffer, parser);
    }
    http::response<http::string_body> response = parser.release();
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
    append_u32_le(out, 0x46546C67u); // glTF
    append_u32_le(out, 2);
    append_u32_le(out, static_cast<std::uint32_t>(12 + 8 + json_text.size()));
    append_u32_le(out, static_cast<std::uint32_t>(json_text.size()));
    append_u32_le(out, 0x4E4F534Au); // JSON
    out += json_text;
    return out;
}

std::string multipart_body(const std::string& field,
                           const std::string& filename,
                           std::string_view data,
                           bool include_filename = true) {
    std::string body = "--" + std::string{kBoundary} + "\r\n";
    body += "Content-Disposition: form-data; name=\"" + field + "\"";
    if (include_filename) {
        body += "; filename=\"" + filename + "\"";
    }
    body += "\r\nContent-Type: application/octet-stream\r\n\r\n";
    body.append(data.data(), data.size());
    body += "\r\n--" + std::string{kBoundary} + "--\r\n";
    return body;
}

std::string multipart_content_type() {
    return std::string{"multipart/form-data; boundary="} + kBoundary;
}

Response upload_file(std::uint16_t port, const std::string& filename,
                     std::string_view data,
                     const std::string& token = kToken) {
    return client_request(
        port, http::verb::post, "/api/unimate/assets",
        {{"X-API-Token", token}, {"Content-Type", multipart_content_type()}},
        multipart_body("file", filename, data));
}

Response preprocess_asset(std::uint16_t port, const std::string& id,
                          const std::string& body,
                          const std::string& token = kToken) {
    const std::vector<std::pair<std::string, std::string>> headers = {
        {"X-API-Token", token},
        {"Content-Type", "application/json"},
    };
    return client_request(port, http::verb::post,
                          "/api/unimate/assets/" + id + "/preprocess", headers,
                          body);
}

class RuntimeFixture {
public:
    explicit RuntimeFixture(UnimateWorkerConfig config,
                            HttpServerOptions options = {},
                            std::size_t thread_count = 1,
                            std::string token = kToken)
        : runtime_(io_, std::move(options), make_api_auth(std::move(token)),
                   std::make_unique<UnimateWorkerAdapter>(std::move(config))) {
        runtime_.start();
        port_ = runtime_.port();
        threads_.reserve(thread_count);
        for (std::size_t i = 0; i < thread_count; ++i) {
            threads_.emplace_back([this] { io_.run(); });
        }
    }

    ~RuntimeFixture() {
        stop();
    }

    RuntimeFixture(const RuntimeFixture&) = delete;
    RuntimeFixture& operator=(const RuntimeFixture&) = delete;

    std::uint16_t port() const noexcept {
        return port_;
    }

    void stop() noexcept {
        if (stopped_) {
            return;
        }
        stopped_ = true;
        runtime_.stop();
        io_.stop();
        for (auto& thread : threads_) {
            if (thread.joinable()) {
                thread.join();
            }
        }
    }

private:
    asio::io_context io_;
    WorkerRuntime runtime_;
    std::uint16_t port_ = 0;
    std::vector<std::thread> threads_;
    bool stopped_ = false;
};

void check_unauthorized(const Response& response, const std::string& what) {
    check(response.result() == http::status::unauthorized, what + " must be 401");
    const json body = parse_json(response, what);
    check(body.at("error").at("code") == "unauthorized",
          what + " must use the nested genapi 401 envelope");
    check(body.at("error").at("message") == "нужен заголовок X-API-Token",
          what + " must carry the genapi 401 message");
}

void check_error(const Response& response, http::status status,
                 const std::string& code, const std::string& what) {
    check(response.result() == status,
          what + " must return status " + std::to_string(static_cast<int>(status)));
    const json body = parse_json(response, what);
    check(body.at("error").at("code") == code,
          what + " must return error code " + code);
}

std::string card_id(const Response& response, const std::string& what) {
    const json card = parse_json(response, what);
    check(card.contains("id") && card.at("id").is_string(),
          what + " must contain a string id");
    return card.at("id").get<std::string>();
}

void check_asset_card_shape(const json& card) {
    check(card.at("id").is_string(), "card.id must be a string");
    check(card.at("name").is_string(), "card.name must be a string");
    check(card.at("format") == "glb", "card.format must be glb");
    check(card.at("createdAt").is_string(), "card.createdAt must be a string");
    check(card.at("updatedAt").is_string(), "card.updatedAt must be a string");
    check(card.at("joints").is_number_integer(), "card.joints must be an integer");
    check(card.at("bytes").is_number_integer() && card.at("bytes").get<std::int64_t>() > 0,
          "card.bytes must be a positive integer");
    check(card.at("uploadName") == "humanoid.glb",
          "card.uploadName must be the uploaded basename");
    check(card.at("rigName") == "humanoid", "card.rigName must be the safe rig name");
}

void check_preprocessed_card(const json& card, const std::string& expected_name) {
    check(card.at("status") == "preprocessed", "card.status must be preprocessed");
    check(card.at("joints") == 2, "card.joints must come from the uploaded skin");
    check(card.at("facePair") == "Left/Right Thigh",
          "card.facePair must compact the mock face pair");
    check(card.at("rigName") == expected_name,
          "card.rigName must stay the rig name");
    check(!card.contains("error"), "preprocessed card must not contain an error");
    check(card.at("files").is_object(), "preprocessed card must expose files");
    check(card.at("files").at("preview") == "preview.png",
          "card.files.preview must be preview.png");
    check(card.at("files").at("summary") == "summary.json",
          "card.files.summary must be summary.json");
    const json& summary = card.at("summary");
    check(summary.is_object(), "card.summary must be an object");
    check(summary.at("name") == expected_name, "summary.name");
    check(summary.at("n_joints") == 2, "summary.n_joints");
    check(summary.at("face_pair").is_object(), "summary.face_pair must be an object");
    check(summary.at("face_pair").at("r_hip").at("clean") == "Right Thigh",
          "summary.face_pair.r_hip.clean");
    check(summary.at("face_pair").at("l_hip").at("clean") == "Left Thigh",
          "summary.face_pair.l_hip.clean");
    check(summary.at("face_pair").at("source") == "mock",
          "summary.face_pair.source must be mock");
}

bool file_starts_with(const std::filesystem::path& path,
                      const std::string& prefix) {
    std::ifstream in(path, std::ios::binary);
    if (!in) {
        return false;
    }
    std::string data(prefix.size(), '\0');
    in.read(data.data(), static_cast<std::streamsize>(data.size()));
    return in.gcount() == static_cast<std::streamsize>(data.size()) &&
           data == prefix;
}

void check_capabilities_assets(const Response& response, std::int64_t expected_count,
                               const std::string& what) {
    const json body = parse_json(response, what);
    check(body.at("assets").is_object(), what + " must expose assets");
    check(body.at("assets").at("count") == expected_count,
          what + " assets.count must match the store");
    check(body.at("limits").at("maxAssetMb") == 150,
          what + " limits.maxAssetMb must match Go DefaultMaxAssetMB");
    check(body.at("limits").at("maxAssets") == 32,
          what + " limits.maxAssets must match Go DefaultAssetCountLimit");
}

// ---------------------------------------------------------------------------

void test_asset_http_flow_and_auth() {
    TempDir root;
    UnimateWorkerConfig config;
    config.assets.assets_dir = (root.path() / "assets").string();

    RuntimeFixture runtime(config);
    const std::uint16_t port = runtime.port();
    const std::string good_glb = make_glb(rig_document());

    check_unauthorized(client_request(port, http::verb::get, "/api/unimate/assets"),
                       "GET /api/unimate/assets without token");
    check_unauthorized(
        client_request(port, http::verb::get, "/api/unimate/assets",
                       {{"X-API-Token", "wrong-token"},
                        {"Authorization", std::string{"Bearer "} + kToken}}),
        "asset route with wrong X-API-Token and valid Bearer (X-first)");
    check_unauthorized(
        client_request(port, http::verb::get, "/api/unimate/assets/unknown-id"),
        "unauthenticated unknown asset path (pre-routing auth)");

    Response list = client_request(port, http::verb::get, "/api/unimate/assets",
                                   {{"X-API-Token", kToken}});
    check(list.result() == http::status::ok, "empty asset list must return 200");
    json list_body = parse_json(list, "empty asset list");
    check(list_body.at("total") == 0, "empty asset list total must be 0");
    check(list_body.at("assets").is_array() && list_body.at("assets").empty(),
          "empty asset list must be an empty array");

    check_capabilities_assets(
        client_request(port, http::verb::get, "/api/unimate/capabilities",
                       {{"X-API-Token", kToken}}),
        0, "capabilities before upload");

    Response upload = upload_file(port, "humanoid.glb", good_glb);
    check(upload.result() == http::status::created, "upload must return 201");
    check(std::string(upload[http::field::content_type]) ==
              "application/json; charset=utf-8",
          "upload must return application/json; charset=utf-8");
    const json uploaded = parse_json(upload, "upload");
    check_asset_card_shape(uploaded);
    check(uploaded.at("status") == "uploaded", "uploaded status");
    check(uploaded.at("format") == "glb", "uploaded format");
    check(uploaded.at("name") == "humanoid", "uploaded name");
    check(uploaded.at("joints") == 0, "uploaded joints must be 0");
    check(uploaded.at("bytes").get<std::int64_t>() ==
              static_cast<std::int64_t>(good_glb.size()),
          "uploaded bytes must be the file size");
    check(!uploaded.contains("files"), "uploaded card must not have files yet");
    check(!uploaded.contains("summary"), "uploaded card must not have summary yet");
    check(!uploaded.contains("error"), "uploaded card must not have an error");
    check(!uploaded.contains("facePair"), "uploaded card must omit facePair");

    const std::string id = uploaded.at("id").get<std::string>();
    check(id.rfind("humanoid-", 0) == 0, "asset id must use the safe slug");
    check(id.size() == std::string{"humanoid-"}.size() + 4,
          "asset id must end in four hex characters");

    Response list_with_query = client_request(
        port, http::verb::get, "/api/unimate/assets?probe=1",
        {{"X-API-Token", kToken}});
    check(list_with_query.result() == http::status::ok,
          "asset list with query must return 200");
    list_body = parse_json(list_with_query, "asset list with query");
    check(list_body.at("total") == 1, "asset list total must be 1 after upload");
    check(list_body.at("assets").at(0).at("id") == id,
          "asset list must expose the uploaded id");
    check(!list_body.at("assets").at(0).contains("files"),
          "uploaded list card must not have files yet");

    Response get = client_request(
        port, http::verb::get, "/api/unimate/assets/" + id,
        {{"X-API-Token", kToken}});
    if (get.result() != http::status::ok) {
        fail("GET asset must return 200, got " +
             std::to_string(static_cast<int>(get.result())) + ": " + get.body());
    }
    const json fetched = parse_json(get, "GET asset");
    check(fetched.at("id") == id, "GET asset id");
    check(fetched.at("status") == "uploaded", "GET asset status");

    check_capabilities_assets(
        client_request(port, http::verb::get, "/api/unimate/capabilities",
                       {{"X-API-Token", kToken}}),
        1, "capabilities after upload");

    Response preprocess = preprocess_asset(port, id, "{}");
    check(preprocess.result() == http::status::ok,
          "preprocess must return 200");
    const json processed = parse_json(preprocess, "preprocess");
    check_preprocessed_card(processed, "humanoid");
    const std::filesystem::path asset_dir = root.path() / "assets" / id;
    for (const char* file :
         {"asset.json", "upload.glb", "humanoid.glb", "cond.npy", "preview.png",
          "summary.json"}) {
        check(std::filesystem::is_regular_file(asset_dir / file),
              std::string{"preprocess must produce "} + file);
    }
    check(std::filesystem::file_size(asset_dir / "humanoid.glb") == good_glb.size(),
          "mock preprocess must copy the uploaded GLB as canonical");

    Response get_after = client_request(
        port, http::verb::get, "/api/unimate/assets/" + id + "?refresh=1",
        {{"X-API-Token", kToken}});
    check(get_after.result() == http::status::ok,
          "GET asset with query after preprocess must return 200");
    check_preprocessed_card(parse_json(get_after, "GET asset after preprocess"),
                            "humanoid");

    const std::string files_base = "/api/unimate/assets/" + id + "/files/";
    const Response preview = client_request(
        port, http::verb::get, files_base + "preview.png",
        {{"X-API-Token", kToken}});
    check(preview.result() == http::status::ok, "GET preview must return 200");
    check(std::string(preview[http::field::content_type]) == "image/png",
          "preview must be image/png");
    check(std::string(preview[http::field::content_length]) ==
              std::to_string(preview.body().size()),
          "preview Content-Length must match the body");
    const std::string png_signature("\x89PNG\r\n\x1a\n", 8);
    check(preview.body().size() >= 8 &&
              preview.body().compare(0, 8, png_signature) == 0,
          "preview must be a PNG file");

    const Response summary = client_request(
        port, http::verb::get, files_base + "summary.json",
        {{"X-API-Token", kToken}});
    check(summary.result() == http::status::ok,
          "GET summary.json must return 200");
    check(std::string(summary[http::field::content_type]) == "application/json",
          "summary.json must be application/json");
    check(std::string(summary[http::field::content_length]) ==
              std::to_string(summary.body().size()),
          "summary Content-Length must match the body");
    const json summary_body = parse_json(summary, "GET summary.json");
    check(summary_body.at("name") == "humanoid", "summary.json name");
    check(summary_body.at("n_joints") == 2, "summary.json n_joints");
    check(summary_body.at("face_pair").is_object(), "summary.json face_pair");

    const Response preview_query = client_request(
        port, http::verb::get, files_base + "preview.png?probe=1",
        {{"X-API-Token", kToken}});
    check(preview_query.result() == http::status::ok,
          "GET preview with query must return 200");

    const Response preview_head = client_request(
        port, http::verb::head, files_base + "preview.png",
        {{"X-API-Token", kToken}});
    check(preview_head.result() == http::status::ok,
          "HEAD preview must return 200");
    check(std::string(preview_head[http::field::content_type]) == "image/png",
          "HEAD preview must be image/png");
    check(std::string(preview_head[http::field::content_length]) ==
              std::to_string(preview.body().size()),
          "HEAD preview Content-Length must match GET");
    // The common HttpServer does not suppress the body for HEAD; that
    // limitation is documented in the README. Only headers are asserted here.

    check_unauthorized(
        client_request(port, http::verb::get, files_base + "preview.png"),
        "GET preview without token");

    check_error(client_request(port, http::verb::get, files_base + "cond.npy",
                               {{"X-API-Token", kToken}}),
                http::status::not_found, "file_not_found",
                "GET cond.npy must not be allowed");
    check_error(client_request(port, http::verb::get, files_base + "asset.json",
                               {{"X-API-Token", kToken}}),
                http::status::not_found, "file_not_found",
                "GET asset.json must not be allowed");
    {
        const Response traversal = client_request(
            port, http::verb::get,
            "/api/unimate/assets/" + id + "/files/../asset.json",
            {{"X-API-Token", kToken}});
        check(traversal.result() == http::status::not_found,
              "file traversal must return 404");
    }

    check_error(client_request(port, http::verb::get,
                               "/api/unimate/assets/" + id + "/preprocess",
                               {{"X-API-Token", kToken}}),
                http::status::method_not_allowed, "method_not_allowed",
                "GET preprocess must return 405");
    {
        const Response response = client_request(
            port, http::verb::get, "/api/unimate/assets/" + id + "/preprocess",
            {{"X-API-Token", kToken}});
        check(std::string(response[http::field::allow]) == "POST",
              "GET preprocess must advertise Allow: POST");
    }
    check_error(client_request(port, http::verb::post,
                               "/api/unimate/assets/" + id,
                               {{"X-API-Token", kToken}}, "{}"),
                http::status::method_not_allowed, "method_not_allowed",
                "POST asset item must return 405");
    {
        const Response response = client_request(
            port, http::verb::post, "/api/unimate/assets/" + id,
            {{"X-API-Token", kToken}}, "{}");
        check(std::string(response[http::field::allow]) == "GET, DELETE",
              "POST asset item must advertise Allow: GET, DELETE");
    }

    check_error(preprocess_asset(port, id, "{"),
                http::status::bad_request, "bad_json", "malformed preprocess JSON");
    check_error(preprocess_asset(port, id, R"({"faceR":"R"})"),
                http::status::bad_request, "bad_request",
                "unpaired faceR must be rejected");
    check_error(preprocess_asset(
                    port, id,
                    R"({"annotation":{},"faceR":"R","faceL":"L"})"),
                http::status::bad_request, "bad_request",
                "annotation and faceR/faceL must be mutually exclusive");
    check_error(preprocess_asset(port, id, R"({"engine":"other"})"),
                http::status::bad_request, "engine_not_found",
                "unknown engine must be rejected");
    check_error(preprocess_asset(port, "nope-0000", "{}"),
                http::status::not_found, "asset_not_found",
                "preprocess of a missing asset");

    // The only known engine id is the built-in synthetic one; annotation is
    // persisted as annotation.json (Go asset contract).
    {
        const Response annotated = preprocess_asset(
            port, id, R"({"engine":"mock-unimate","annotation":{"format":"x"}})");
        check(annotated.result() == http::status::ok,
              "explicit mock engine and annotation must be accepted");
        check_preprocessed_card(parse_json(annotated, "annotated preprocess"),
                                "humanoid");
        check(std::filesystem::is_regular_file(
                  root.path() / "assets" / id / "annotation.json"),
              "annotation.json must be written to the asset directory");
    }

    check_error(client_request(port, http::verb::get,
                               "/api/unimate/assets/unknown-id",
                               {{"X-API-Token", kToken}}),
                http::status::not_found, "asset_not_found",
                "GET missing asset");
    check_error(client_request(port, http::verb::get,
                               "/api/unimate/assets/..",
                               {{"X-API-Token", kToken}}),
                http::status::not_found, "not_found",
                "GET traversal asset id");
    check_error(client_request(port, http::verb::get,
                               "/api/unimate/assets/",
                               {{"X-API-Token", kToken}}),
                http::status::not_found, "not_found",
                "GET trailing-slash asset collection");

    Response remove = client_request(
        port, http::verb::delete_, "/api/unimate/assets/" + id,
        {{"X-API-Token", kToken}});
    check(remove.result() == http::status::ok, "DELETE asset must return 200");
    check(parse_json(remove, "DELETE asset").at("deleted") == id,
          "DELETE asset must echo the id");
    check(!std::filesystem::exists(root.path() / "assets" / id),
          "DELETE asset must remove its directory");
    check_error(client_request(port, http::verb::get,
                               "/api/unimate/assets/" + id,
                               {{"X-API-Token", kToken}}),
                http::status::not_found, "asset_not_found",
                "GET deleted asset");
    check_error(client_request(port, http::verb::get, files_base + "preview.png",
                               {{"X-API-Token", kToken}}),
                http::status::not_found, "file_not_found",
                "GET file of deleted asset");
    check_capabilities_assets(
        client_request(port, http::verb::get, "/api/unimate/capabilities",
                       {{"X-API-Token", kToken}}),
        0, "capabilities after delete");

    runtime.stop();
}

void test_upload_validation_and_traversal() {
    TempDir root;
    UnimateWorkerConfig config;
    config.assets.assets_dir = (root.path() / "assets").string();
    RuntimeFixture runtime(config);
    const std::uint16_t port = runtime.port();
    const std::string good_glb = make_glb(rig_document());

    check_error(upload_file(port, "evil.exe", good_glb),
                http::status::bad_request, "bad_asset",
                "upload with an invalid extension");
    check_error(upload_file(port, "evil.glb", "not a glb at all"),
                http::status::bad_request, "bad_asset",
                "upload with invalid GLB magic");

    check_error(client_request(port, http::verb::post, "/api/unimate/assets",
                               {{"X-API-Token", kToken},
                                {"Content-Type", "application/json"}},
                               "{}"),
                http::status::bad_request, "bad_upload",
                "non-multipart upload");

    check_error(client_request(
                    port, http::verb::post, "/api/unimate/assets",
                    {{"X-API-Token", kToken},
                     {"Content-Type", multipart_content_type()}},
                    multipart_body("other", "ignored.glb", good_glb)),
                http::status::bad_request, "bad_upload",
                "multipart request without a file field");

    check_error(client_request(
                    port, http::verb::post, "/api/unimate/assets",
                    {{"X-API-Token", kToken},
                     {"Content-Type", multipart_content_type()}},
                    multipart_body("file", "", good_glb, false)),
                http::status::bad_request, "bad_upload",
                "file part without a filename");

    // A client-supplied path must never escape the asset directory.
    Response traversal = upload_file(port, "../../evil.glb", good_glb);
    check(traversal.result() == http::status::created,
          "path-like upload name must be reduced to its basename");
    const json card = parse_json(traversal, "traversal upload");
    check(card.at("uploadName") == "evil.glb",
          "uploadName must be the basename of the client filename");
    check(card.at("name") == "evil", "safe name must come from the basename");
    const std::string id = card.at("id").get<std::string>();
    check(id.rfind("evil-", 0) == 0, "id must not contain a path");
    check(!std::filesystem::exists(root.path() / "evil.glb") &&
              !std::filesystem::exists(root.path() / "assets" / ".." / "evil.glb"),
          "upload must not write outside the asset directory");
    check(std::filesystem::is_regular_file(
              root.path() / "assets" / id / "upload.glb"),
          "upload must be stored under the generated asset id");

    check_error(client_request(port, http::verb::get,
                               "/api/unimate/assets/../../asset.json",
                               {{"X-API-Token", kToken}}),
                http::status::not_found, "not_found",
                "asset id path traversal");

    runtime.stop();
}

void test_upload_size_and_count_limits() {
    TempDir root;
    UnimateWorkerConfig config;
    config.assets.assets_dir = (root.path() / "assets").string();
    const std::string good_glb = make_glb(rig_document());
    config.assets.max_bytes = static_cast<std::int64_t>(good_glb.size());
    config.assets.max_assets = 1;

    RuntimeFixture runtime(config);
    const std::uint16_t port = runtime.port();

    Response first = upload_file(port, "first.glb", good_glb);
    check(first.result() == http::status::created,
          "file exactly at max_bytes must be accepted");
    check_error(upload_file(port, "second.glb", good_glb),
                http::status::conflict, "assets_limit",
                "second asset over max_assets");
    const std::string first_id = card_id(first, "first upload");
    Response remove = client_request(
        port, http::verb::delete_, "/api/unimate/assets/" + first_id,
        {{"X-API-Token", kToken}});
    check(remove.result() == http::status::ok, "delete before oversize test");

    json large_doc = rig_document();
    large_doc["padding"] = std::string(2048, 'x');
    const std::string large_glb = make_glb(large_doc);
    check(large_glb.size() > good_glb.size(), "oversize fixture must be larger");
    check_error(upload_file(port, "large.glb", large_glb),
                http::status::payload_too_large, "asset_too_large",
                "file over max_bytes");

    runtime.stop();
}

void test_gltf_and_fbx_mock_preprocess() {
    TempDir root;
    UnimateWorkerConfig config;
    config.assets.assets_dir = (root.path() / "assets").string();
    RuntimeFixture runtime(config);
    const std::uint16_t port = runtime.port();

    const json gltf_document = rig_document();
    const std::string gltf = gltf_document.dump();
    Response gltf_upload = upload_file(port, "rig.gltf", gltf);
    check(gltf_upload.result() == http::status::created,
          "valid .gltf upload must return 201");
    const json gltf_card = parse_json(gltf_upload, "gltf upload");
    check(gltf_card.at("format") == "gltf", "gltf card format");
    const std::string gltf_id = gltf_card.at("id").get<std::string>();
    Response gltf_preprocess = preprocess_asset(port, gltf_id, "{}");
    check(gltf_preprocess.result() == http::status::ok,
          ".gltf preprocess must return 200");
    check_preprocessed_card(parse_json(gltf_preprocess, ".gltf preprocess"), "rig");
    const std::filesystem::path gltf_dir =
        root.path() / "assets" / gltf_id;
    check(file_starts_with(gltf_dir / "rig.glb", "glTF"),
          ".gltf preprocess must generate a valid canonical GLB");

    check_error(upload_file(port, "old.gltf", R"({"asset":{"version":"1.0"}})"),
                http::status::bad_request, "bad_asset",
                "glTF with asset.version 1.0");
    check_error(upload_file(port, "bad.fbx", "not fbx"),
                http::status::bad_request, "bad_asset",
                "FBX without magic or ASCII header");

    const std::string fbx =
        "; FBX 7.4.0 project file\nFBXHeaderExtension: {}\n";
    Response fbx_upload = upload_file(port, "rig.fbx", fbx);
    check(fbx_upload.result() == http::status::created,
          "ASCII FBX upload must return 201");
    const json fbx_card = parse_json(fbx_upload, "fbx upload");
    check(fbx_card.at("format") == "fbx", "fbx card format");
    const std::string fbx_id = fbx_card.at("id").get<std::string>();
    Response fbx_preprocess = preprocess_asset(port, fbx_id, "{}");
    check(fbx_preprocess.result() == http::status::ok,
          ".fbx preprocess must return 200");
    check_preprocessed_card(parse_json(fbx_preprocess, ".fbx preprocess"), "rig");
    check(file_starts_with(root.path() / "assets" / fbx_id / "rig.glb", "glTF"),
          ".fbx preprocess must generate a valid canonical GLB");

    runtime.stop();
}

void test_preprocess_busy_and_delete() {
    TempDir root;
    UnimateWorkerConfig config;
    config.assets.assets_dir = (root.path() / "assets").string();
    config.assets.mock_preprocess_delay = std::chrono::milliseconds{600};

    RuntimeFixture runtime(config, HttpServerOptions{}, 2);
    const std::uint16_t port = runtime.port();
    const std::string good_glb = make_glb(rig_document());
    Response upload = upload_file(port, "busy.glb", good_glb);
    check(upload.result() == http::status::created, "busy fixture upload");
    const std::string id = card_id(upload, "busy fixture upload");

    std::atomic<int> preprocess_status{0};
    std::string preprocess_body;
    std::thread worker([&] {
        const Response response = preprocess_asset(port, id, "{}");
        preprocess_status.store(static_cast<int>(response.result()));
        preprocess_body = response.body();
    });

    bool saw_preprocessing = false;
    const auto deadline =
        std::chrono::steady_clock::now() + std::chrono::seconds{5};
    while (std::chrono::steady_clock::now() < deadline) {
        const Response get = client_request(
            port, http::verb::get, "/api/unimate/assets/" + id,
            {{"X-API-Token", kToken}});
        if (get.result() == http::status::ok) {
            const json card = parse_json(get, "busy poll");
            if (card.value("status", "") == "preprocessing") {
                saw_preprocessing = true;
                break;
            }
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{5});
    }
    check(saw_preprocessing, "asset must be observable as preprocessing");

    check_error(client_request(port, http::verb::delete_,
                               "/api/unimate/assets/" + id,
                               {{"X-API-Token", kToken}}),
                http::status::conflict, "asset_busy",
                "DELETE during preprocessing");
    check_error(preprocess_asset(port, id, "{}"),
                http::status::conflict, "asset_busy",
                "second preprocess during preprocessing");

    worker.join();
    check(preprocess_status.load() == static_cast<int>(http::status::ok),
          "worker preprocess must return 200");
    check_preprocessed_card(json::parse(preprocess_body), "busy");

    Response remove = client_request(
        port, http::verb::delete_, "/api/unimate/assets/" + id,
        {{"X-API-Token", kToken}});
    check(remove.result() == http::status::ok,
          "DELETE after preprocess must succeed");
    check(!std::filesystem::exists(root.path() / "assets" / id),
          "DELETE after preprocess must remove the directory");

    runtime.stop();
}

void test_persistence_and_interrupted_marker() {
    TempDir root;
    UnimateWorkerConfig config;
    config.assets.assets_dir = (root.path() / "assets").string();
    const std::string good_glb = make_glb(rig_document());
    std::string id;

    {
        RuntimeFixture runtime(config);
        const std::uint16_t port = runtime.port();
        Response upload = upload_file(port, "persist.glb", good_glb);
        check(upload.result() == http::status::created, "persistence upload");
        id = card_id(upload, "persistence upload");
        Response preprocess = preprocess_asset(port, id, "{}");
        check(preprocess.result() == http::status::ok,
              "persistence preprocess");
        check_preprocessed_card(parse_json(preprocess, "persistence preprocess"),
                                "persist");
        runtime.stop();
    }
    check(std::filesystem::is_regular_file(
              root.path() / "assets" / id / "asset.json"),
          "asset.json must persist after stop");

    {
        RuntimeFixture runtime(config);
        const std::uint16_t port = runtime.port();
        Response list = client_request(port, http::verb::get,
                                       "/api/unimate/assets",
                                       {{"X-API-Token", kToken}});
        check(list.result() == http::status::ok, "list after restart");
        const json list_body = parse_json(list, "list after restart");
        check(list_body.at("total") == 1, "restart must restore one asset");
        Response get = client_request(
            port, http::verb::get, "/api/unimate/assets/" + id,
            {{"X-API-Token", kToken}});
        check(get.result() == http::status::ok, "get after restart");
        check_preprocessed_card(parse_json(get, "get after restart"), "persist");
        runtime.stop();
    }

    // Simulate a worker restarted in the middle of preprocessing.
    {
        const std::filesystem::path card_path =
            root.path() / "assets" / id / "asset.json";
        std::ifstream in(card_path, std::ios::binary);
        json card = json::parse(in);
        card["status"] = "preprocessing";
        card.erase("error");
        in.close();
        std::ofstream out(card_path, std::ios::binary | std::ios::trunc);
        out << card.dump(2) << "\n";
        out.close();
    }

    {
        RuntimeFixture runtime(config);
        const std::uint16_t port = runtime.port();
        Response get = client_request(
            port, http::verb::get, "/api/unimate/assets/" + id,
            {{"X-API-Token", kToken}});
        check(get.result() == http::status::ok, "get interrupted asset");
        const json card = parse_json(get, "get interrupted asset");
        check(card.at("status") == "failed",
              "preprocessing asset must load as failed");
        check(card.at("error").at("code") == "interrupted",
              "interrupted asset must carry code interrupted");
        check(card.at("files").at("preview") == "preview.png",
              "interrupted asset must keep existing preview link");
        runtime.stop();
    }
}

void test_preprocess_failure_returns_failed_card() {
    TempDir root;
    UnimateWorkerConfig config;
    config.assets.assets_dir = (root.path() / "assets").string();
    RuntimeFixture runtime(config);
    const std::uint16_t port = runtime.port();
    const std::string good_glb = make_glb(rig_document());

    Response upload = upload_file(port, "broken.glb", good_glb);
    check(upload.result() == http::status::created, "failure fixture upload");
    const std::string id = card_id(upload, "failure fixture upload");

    std::error_code ignored;
    std::filesystem::remove(root.path() / "assets" / id / "upload.glb", ignored);

    Response preprocess = preprocess_asset(port, id, "{}");
    check(preprocess.result() == http::status::ok,
          "mock preprocess failure must still return HTTP 200 with the card");
    const json card = parse_json(preprocess, "failed preprocess card");
    check(card.at("status") == "failed", "failed preprocess card status");
    check(card.at("error").at("code") == "preprocess_failed",
          "failed preprocess card error code");
    check(!card.contains("summary"), "failed preprocess card must clear summary");

    Response get = client_request(
        port, http::verb::get, "/api/unimate/assets/" + id,
        {{"X-API-Token", kToken}});
    check(get.result() == http::status::ok, "GET failed asset");
    check(parse_json(get, "GET failed asset").at("status") == "failed",
          "GET must expose failed status");

    Response remove = client_request(
        port, http::verb::delete_, "/api/unimate/assets/" + id,
        {{"X-API-Token", kToken}});
    check(remove.result() == http::status::ok,
          "DELETE failed asset must succeed");

    runtime.stop();
}

void test_asset_dev_mode() {
    TempDir root;
    UnimateWorkerConfig config;
    config.assets.assets_dir = (root.path() / "assets").string();
    RuntimeFixture runtime(config, HttpServerOptions{}, 1, "");
    const std::uint16_t port = runtime.port();

    Response list = client_request(port, http::verb::get, "/api/unimate/assets");
    check(list.result() == http::status::ok,
          "dev-mode asset list must allow requests without a token");
    check(parse_json(list, "dev-mode asset list").at("total") == 0,
          "dev-mode asset list must be empty");

    Response capabilities = client_request(
        port, http::verb::get, "/api/unimate/capabilities");
    check(capabilities.result() == http::status::ok,
          "dev-mode capabilities must allow requests without a token");

    runtime.stop();
}

} // namespace

int main() {
    test_asset_http_flow_and_auth();
    test_upload_validation_and_traversal();
    test_upload_size_and_count_limits();
    test_gltf_and_fbx_mock_preprocess();
    test_preprocess_busy_and_delete();
    test_persistence_and_interrupted_marker();
    test_preprocess_failure_returns_failed_card();
    test_asset_dev_mode();

    std::cout << "PASS: unimateworker asset store/upload/preprocess/files/busy/"
                 "limits/traversal/persistence/auth\n";
    return 0;
}
