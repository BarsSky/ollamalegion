#include "asset_http.hpp"

#include "http_json.hpp"

#include <boost/beast/http.hpp>

#include <algorithm>
#include <cstdint>
#include <fstream>
#include <iterator>
#include <string>
#include <string_view>
#include <system_error>
#include <utility>
#include <vector>

namespace ol::adapters::unimateworker::detail {

namespace {

namespace http = boost::beast::http;
using json = nlohmann::json;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;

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

std::string lower_copy(std::string_view value) {
    std::string out;
    out.reserve(value.size());
    for (const char ch : value) {
        const auto byte = static_cast<unsigned char>(ch);
        out.push_back(static_cast<char>(
            (byte >= 'A' && byte <= 'Z') ? byte + ('a' - 'A') : byte));
    }
    return out;
}

bool starts_with(std::string_view value, std::string_view prefix) {
    return value.size() >= prefix.size() &&
           value.compare(0, prefix.size(), prefix) == 0;
}

std::string string_from_view(boost::beast::string_view value) {
    return std::string{value.data(), value.size()};
}

std::string path_of(std::string_view target) {
    const auto query = target.find('?');
    return std::string{target.substr(0, query)};
}

void trim_slashes(std::string& value) {
    while (!value.empty() && value.front() == '/') {
        value.erase(value.begin());
    }
    while (!value.empty() && value.back() == '/') {
        value.pop_back();
    }
}

std::vector<std::string> split_path(std::string_view value) {
    std::vector<std::string> parts;
    std::size_t start = 0;
    while (true) {
        const auto slash = value.find('/', start);
        if (slash == std::string_view::npos) {
            parts.emplace_back(value.substr(start));
            break;
        }
        parts.emplace_back(value.substr(start, slash - start));
        start = slash + 1;
    }
    return parts;
}

bool valid_asset_id(std::string_view id) {
    if (id.empty()) {
        return false;
    }
    const auto first = static_cast<unsigned char>(id.front());
    if (!((first >= 'a' && first <= 'z') || (first >= '0' && first <= '9'))) {
        return false;
    }
    for (const char ch : id) {
        const auto byte = static_cast<unsigned char>(ch);
        if (!((byte >= 'a' && byte <= 'z') || (byte >= '0' && byte <= '9') ||
              byte == '-')) {
            return false;
        }
    }
    return true;
}

struct ParsedAssetPath {
    bool valid = false;
    std::string id;
    std::vector<std::string> parts;
};

ParsedAssetPath parse_asset_path(const std::string& assets_base,
                                 const Request& request) {
    ParsedAssetPath parsed;
    const std::string path = path_of(string_from_view(request.target()));
    const std::string prefix = assets_base + "/";
    if (!starts_with(path, prefix)) {
        return parsed;
    }
    std::string rest = path.substr(prefix.size());
    trim_slashes(rest);
    parsed.parts = split_path(rest);
    if (parsed.parts.empty() || !valid_asset_id(parsed.parts[0])) {
        return parsed;
    }
    parsed.id = parsed.parts[0];
    parsed.valid = true;
    return parsed;
}

Response method_not_allowed(std::string allow) {
    Response response =
        error_response(405, "method_not_allowed", "method not allowed");
    response.set(http::field::allow, std::move(allow));
    return response;
}

// ---------------------------------------------------------------------------
// Multipart/form-data parsing (no external dependency)
// ---------------------------------------------------------------------------

std::string find_header_param(std::string_view header, std::string_view wanted) {
    const auto first_semicolon = header.find(';');
    if (first_semicolon == std::string_view::npos) {
        return {};
    }
    std::size_t pos = first_semicolon + 1;
    while (pos < header.size()) {
        while (pos < header.size() &&
               (header[pos] == ' ' || header[pos] == '\t' || header[pos] == ';')) {
            ++pos;
        }
        if (pos >= header.size()) {
            break;
        }
        const std::size_t name_start = pos;
        while (pos < header.size() && header[pos] != '=' && header[pos] != ';') {
            ++pos;
        }
        const std::string name =
            lower_copy(trim_copy(header.substr(name_start, pos - name_start)));
        if (pos >= header.size() || header[pos] != '=') {
            if (pos < header.size()) {
                ++pos;
            }
            continue;
        }
        ++pos;
        while (pos < header.size() && (header[pos] == ' ' || header[pos] == '\t')) {
            ++pos;
        }
        std::string value;
        if (pos < header.size() && header[pos] == '"') {
            ++pos;
            while (pos < header.size()) {
                const char ch = header[pos++];
                if (ch == '\\' && pos < header.size()) {
                    value.push_back(header[pos++]);
                } else if (ch == '"') {
                    break;
                } else {
                    value.push_back(ch);
                }
            }
        } else {
            const std::size_t value_start = pos;
            while (pos < header.size() && header[pos] != ';') {
                ++pos;
            }
            value = trim_copy(header.substr(value_start, pos - value_start));
        }
        if (name == wanted) {
            return value;
        }
    }
    return {};
}

bool parse_multipart_file(std::string_view body, std::string_view boundary,
                          std::string& filename, std::string_view& content,
                          std::string& error) {
    if (boundary.empty()) {
        error = "multipart boundary is empty";
        return false;
    }
    const std::string delimiter = "--" + std::string{boundary};
    const auto find_delimiter = [&delimiter](std::string_view data,
                                             std::size_t from) -> std::size_t {
        std::size_t pos = from;
        while (pos < data.size()) {
            const auto found = data.find(delimiter, pos);
            if (found == std::string_view::npos) {
                return found;
            }
            if (found == 0 || data[found - 1] == '\n') {
                return found;
            }
            pos = found + 1;
        }
        return std::string_view::npos;
    };

    std::size_t pos = find_delimiter(body, 0);
    if (pos == std::string_view::npos) {
        error = "multipart boundary was not found";
        return false;
    }
    pos += delimiter.size();

    while (true) {
        if (pos + 2 <= body.size() && body[pos] == '-' && body[pos + 1] == '-') {
            error = "multipart has no file field";
            return false;
        }
        while (pos < body.size() && (body[pos] == ' ' || body[pos] == '\t')) {
            ++pos;
        }
        if (pos + 2 > body.size() || body[pos] != '\r' || body[pos + 1] != '\n') {
            error = "malformed multipart boundary line";
            return false;
        }
        pos += 2;

        const auto headers_end = body.find("\r\n\r\n", pos);
        if (headers_end == std::string_view::npos) {
            error = "malformed multipart part headers";
            return false;
        }
        const std::string_view headers = body.substr(pos, headers_end - pos);
        pos = headers_end + 4;

        std::string field_name;
        std::string part_filename;
        std::size_t line_start = 0;
        while (line_start < headers.size()) {
            auto line_end = headers.find("\r\n", line_start);
            if (line_end == std::string_view::npos) {
                line_end = headers.size();
            }
            const std::string_view line = headers.substr(line_start, line_end - line_start);
            line_start = line_end + 2;
            const auto colon = line.find(':');
            if (colon == std::string_view::npos) {
                continue;
            }
            const std::string header_name =
                lower_copy(trim_copy(line.substr(0, colon)));
            const std::string header_value = trim_copy(line.substr(colon + 1));
            if (header_name == "content-disposition") {
                field_name = find_header_param(header_value, "name");
                part_filename = find_header_param(header_value, "filename");
            }
        }

        const std::size_t content_start = pos;
        const std::size_t next_delimiter = find_delimiter(body, content_start);
        if (next_delimiter == std::string_view::npos) {
            error = "multipart closing boundary was not found";
            return false;
        }
        std::size_t content_end = next_delimiter;
        if (content_end >= content_start + 2 && body[content_end - 2] == '\r' &&
            body[content_end - 1] == '\n') {
            content_end -= 2;
        } else if (content_end > content_start && body[content_end - 1] == '\n') {
            content_end -= 1;
        }

        if (field_name == "file") {
            if (trim_copy(part_filename).empty()) {
                error = "file part has no filename";
                return false;
            }
            filename = part_filename;
            content = body.substr(content_start, content_end - content_start);
            return true;
        }
        pos = next_delimiter + delimiter.size();
    }
}

// ---------------------------------------------------------------------------
// Request/response helpers
// ---------------------------------------------------------------------------

Response upload_asset(UnimateAssetStore& store, const Request& request) {
    const std::string content_type =
        string_from_view(request[http::field::content_type]);
    if (!starts_with(lower_copy(content_type), "multipart/form-data")) {
        return error_response(
            400, "bad_upload",
            "expected multipart/form-data with a file field");
    }
    const std::string boundary = find_header_param(content_type, "boundary");
    if (boundary.empty()) {
        return error_response(400, "bad_upload",
                              "multipart: boundary is missing");
    }
    const std::string_view body = request.body();
    const std::uint64_t limit =
        static_cast<std::uint64_t>(store.max_bytes()) + kMultipartOverheadBytes;
    if (static_cast<std::uint64_t>(body.size()) > limit) {
        return error_response(413, "asset_too_large",
                              "multipart body exceeds the asset limit");
    }

    std::string filename;
    std::string_view content;
    std::string error;
    if (!parse_multipart_file(body, boundary, filename, content, error)) {
        return error_response(400, "bad_upload", error);
    }
    const UnimateAsset card = store.upload(std::move(filename), content);
    return json_response(http::status::created, asset_json(card));
}

UnimatePreprocessOptions parse_preprocess_body(const Request& request) {
    UnimatePreprocessOptions options;
    const std::string_view body = request.body();
    if (trim_copy(body).empty()) {
        return options;
    }
    if (body.size() > (1U << 20)) {
        throw UnimateAssetError(400, "bad_json", "request body is too large");
    }
    json document;
    try {
        document = json::parse(body.begin(), body.end());
    } catch (const std::exception& ex) {
        throw UnimateAssetError(
            400, "bad_json",
            std::string{"request body must be a JSON object: "} + ex.what());
    }
    // Go's json.Decoder decodes null into a struct as a no-op.
    if (document.is_null()) {
        return options;
    }
    if (!document.is_object()) {
        throw UnimateAssetError(400, "bad_json",
                                "request body must be a JSON object");
    }

    const auto read_string = [&document](const char* key, std::string& out) {
        const auto it = document.find(key);
        if (it == document.end() || it->is_null()) {
            return;
        }
        if (!it->is_string()) {
            throw UnimateAssetError(400, "bad_json",
                                    std::string{"field "} + key +
                                        " must be a string or null");
        }
        out = it->get<std::string>();
    };
    read_string("faceR", options.face_r);
    read_string("faceL", options.face_l);
    read_string("engine", options.engine);

    const auto annotation = document.find("annotation");
    if (annotation != document.end() && !annotation->is_null()) {
        if (!annotation->is_object()) {
            throw UnimateAssetError(
                400, "bad_json",
                "field annotation must be a JSON object or null");
        }
        options.annotation = *annotation;
    }
    const auto no_review = document.find("noReview");
    if (no_review != document.end() && !no_review->is_null()) {
        if (!no_review->is_boolean()) {
            throw UnimateAssetError(
                400, "bad_json", "field noReview must be a boolean or null");
        }
        options.no_review = no_review->get<bool>();
    }
    return options;
}

Response serve_file(UnimateAssetStore& store, const std::string& id,
                    const std::string& name, bool head) {
    if (name != "preview.png" && name != "summary.json") {
        return error_response(404, "file_not_found",
                              "only preview.png and summary.json are available");
    }
    const auto path = store.asset_file(id, name);
    if (!path.has_value()) {
        return error_response(404, "file_not_found", "asset file not found");
    }
    std::ifstream in(*path, std::ios::binary);
    if (!in) {
        return error_response(404, "file_not_found", "asset file not found");
    }
    std::string data((std::istreambuf_iterator<char>(in)),
                     std::istreambuf_iterator<char>());
    if (in.bad()) {
        return error_response(404, "file_not_found", "asset file not found");
    }

    Response response{http::status::ok, 11};
    response.set(http::field::content_type,
                 name == "preview.png" ? "image/png" : "application/json");
    response.content_length(data.size());
    response.body() = std::move(data);
    // The common HttpServer does not special-case HEAD. Returning the body keeps
    // Content-Length correct; suppressing it for HEAD needs a common-runtime
    // change (documented in the adapter README).
    (void)head;
    return response;
}

Response preprocess_asset(UnimateAssetStore& store, const std::string& id,
                          const Request& request) {
    const auto existing = store.get(id);
    if (!existing.has_value()) {
        throw UnimateAssetError(404, "asset_not_found", "asset not found");
    }
    UnimatePreprocessOptions options = parse_preprocess_body(request);
    const std::string engine = trim_copy(options.engine);
    if (!engine.empty() && engine != kMockEngineId) {
        throw UnimateAssetError(400, "engine_not_found",
                                "engine " + engine + " is not declared or enabled");
    }
    const UnimateAsset card = store.preprocess(id, options);
    return ok_json(asset_json(card));
}

Response list_assets(UnimateAssetStore& store) {
    const auto assets = store.list();
    json array = json::array();
    for (const auto& asset : assets) {
        array.push_back(asset_json(asset));
    }
    return ok_json(json{{"assets", std::move(array)}, {"total", assets.size()}});
}

template <typename Function>
Response guard(Function&& function) {
    try {
        return function();
    } catch (const UnimateAssetError& error) {
        return error_response(error.status(), error.code(), error.what(),
                              error.hint());
    } catch (const std::exception& error) {
        return error_response(500, "error", error.what());
    }
}

} // namespace

Response handle_assets_collection(UnimateAssetStore& store,
                                  const Request& request) {
    return guard([&store, &request]() -> Response {
        if (request.method() == http::verb::get) {
            return list_assets(store);
        }
        if (request.method() == http::verb::post) {
            return upload_asset(store, request);
        }
        return method_not_allowed("GET, POST");
    });
}

Response handle_assets_get(UnimateAssetStore& store,
                           const std::string& assets_base,
                           const Request& request) {
    return guard([&store, &assets_base, &request]() -> Response {
        const ParsedAssetPath parsed = parse_asset_path(assets_base, request);
        if (!parsed.valid) {
            return error_response(404, "not_found", "unknown asset");
        }
        if (parsed.parts.size() == 1) {
            const auto asset = store.get(parsed.id);
            if (!asset.has_value()) {
                return error_response(404, "asset_not_found", "asset not found");
            }
            return ok_json(asset_json(*asset));
        }
        if (parsed.parts.size() == 2 && parsed.parts[1] == "preprocess") {
            return method_not_allowed("POST");
        }
        if (parsed.parts.size() == 3 && parsed.parts[1] == "files") {
            return serve_file(store, parsed.id, parsed.parts[2], false);
        }
        return error_response(
            404, "not_found",
            "expected /api/unimate/assets/{id}[/preprocess|/files/{name}]");
    });
}

Response handle_assets_head(UnimateAssetStore& store,
                            const std::string& assets_base,
                            const Request& request) {
    return guard([&store, &assets_base, &request]() -> Response {
        const ParsedAssetPath parsed = parse_asset_path(assets_base, request);
        if (!parsed.valid) {
            return error_response(404, "not_found", "unknown asset");
        }
        if (parsed.parts.size() == 3 && parsed.parts[1] == "files") {
            return serve_file(store, parsed.id, parsed.parts[2], true);
        }
        if (parsed.parts.size() == 1) {
            return method_not_allowed("GET, DELETE");
        }
        if (parsed.parts.size() == 2 && parsed.parts[1] == "preprocess") {
            return method_not_allowed("POST");
        }
        return error_response(
            404, "not_found",
            "expected /api/unimate/assets/{id}[/preprocess|/files/{name}]");
    });
}

Response handle_assets_post(UnimateAssetStore& store,
                            const std::string& assets_base,
                            const Request& request) {
    return guard([&store, &assets_base, &request]() -> Response {
        const ParsedAssetPath parsed = parse_asset_path(assets_base, request);
        if (!parsed.valid) {
            return error_response(404, "not_found", "unknown asset");
        }
        if (parsed.parts.size() == 2 && parsed.parts[1] == "preprocess") {
            return preprocess_asset(store, parsed.id, request);
        }
        if (parsed.parts.size() == 1) {
            return method_not_allowed("GET, DELETE");
        }
        if (parsed.parts.size() == 3 && parsed.parts[1] == "files") {
            return method_not_allowed("GET, HEAD");
        }
        return error_response(
            404, "not_found",
            "expected /api/unimate/assets/{id}[/preprocess|/files/{name}]");
    });
}

Response handle_assets_delete(UnimateAssetStore& store,
                              const std::string& assets_base,
                              const Request& request) {
    return guard([&store, &assets_base, &request]() -> Response {
        const ParsedAssetPath parsed = parse_asset_path(assets_base, request);
        if (!parsed.valid) {
            return error_response(404, "not_found", "unknown asset");
        }
        if (parsed.parts.size() == 1) {
            store.remove(parsed.id);
            return ok_json(json{{"deleted", parsed.id}});
        }
        if (parsed.parts.size() == 2 && parsed.parts[1] == "preprocess") {
            return method_not_allowed("POST");
        }
        if (parsed.parts.size() == 3 && parsed.parts[1] == "files") {
            return method_not_allowed("GET, HEAD");
        }
        return error_response(
            404, "not_found",
            "expected /api/unimate/assets/{id}[/preprocess|/files/{name}]");
    });
}

} // namespace ol::adapters::unimateworker::detail
