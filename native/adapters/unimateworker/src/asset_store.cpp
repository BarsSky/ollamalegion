#include "ol/adapters/unimateworker/asset_store.hpp"

#include <algorithm>
#include <cctype>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <ctime>
#include <fstream>
#include <limits>
#include <random>
#include <string>
#include <system_error>
#include <thread>
#include <utility>

namespace ol::adapters::unimateworker {

namespace {

namespace fs = std::filesystem;
using json = nlohmann::json;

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

bool contains(std::string_view value, std::string_view needle) {
    return value.find(needle) != std::string_view::npos;
}

std::string trim_edges(std::string value, std::string_view edge_chars) {
    std::size_t first = 0;
    while (first < value.size() &&
           edge_chars.find(value[first]) != std::string_view::npos) {
        ++first;
    }
    std::size_t last = value.size();
    while (last > first &&
           edge_chars.find(value[last - 1]) != std::string_view::npos) {
        --last;
    }
    return value.substr(first, last - first);
}

// Go internal/unimate.SafeName: strip the path, replace every disallowed rune
// with '_' (one underscore per rune, not per UTF-8 byte), then trim "._-".
std::string safe_name(std::string_view value) {
    std::string text = trim_copy(value);
    const auto slash = text.find_last_of("/\\");
    if (slash != std::string::npos) {
        text = text.substr(slash + 1);
    }

    std::string out;
    for (std::size_t i = 0; i < text.size();) {
        const auto ch = static_cast<unsigned char>(text[i]);
        if (ch < 0x80) {
            const bool allowed =
                (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
                (ch >= '0' && ch <= '9') || ch == '.' || ch == '_' || ch == '-';
            out.push_back(allowed ? static_cast<char>(ch) : '_');
            ++i;
            continue;
        }
        std::size_t sequence = 1;
        if ((ch & 0xE0) == 0xC0) {
            sequence = 2;
        } else if ((ch & 0xF0) == 0xE0) {
            sequence = 3;
        } else if ((ch & 0xF8) == 0xF0) {
            sequence = 4;
        }
        bool valid = i + sequence <= text.size();
        for (std::size_t j = 1; valid && j < sequence; ++j) {
            valid = (static_cast<unsigned char>(text[i + j]) & 0xC0) == 0x80;
        }
        out.push_back('_');
        i += valid ? sequence : 1;
    }
    return trim_edges(std::move(out), "._-");
}

// Go filepath.Base after normalizing both slash kinds.
std::string upload_basename(std::string_view filename) {
    std::string text{filename};
    std::replace(text.begin(), text.end(), '\\', '/');
    while (!text.empty() && text.back() == '/') {
        text.pop_back();
    }
    const auto slash = text.find_last_of('/');
    if (slash != std::string::npos) {
        text = text.substr(slash + 1);
    }
    return text;
}

// Go filepath.Ext: the suffix starting at the final dot of the final element.
std::string file_extension_with_dot(const std::string& base) {
    const auto slash = base.find_last_of("/\\");
    const auto dot = base.find_last_of('.');
    if (dot == std::string::npos ||
        (slash != std::string::npos && dot < slash)) {
        return {};
    }
    return base.substr(dot);
}

std::string lower_extension(const std::string& ext_with_dot) {
    if (ext_with_dot.size() <= 1) {
        return {};
    }
    return lower_copy(ext_with_dot.substr(1));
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

// Go idSlugRe: [^a-z0-9]+ -> '-', trim '-', cut to 40 characters.
std::string slug_id(std::string_view name) {
    const std::string lowered = lower_copy(name);
    std::string out;
    bool pending_dash = false;
    for (const char ch : lowered) {
        const auto byte = static_cast<unsigned char>(ch);
        if ((byte >= 'a' && byte <= 'z') || (byte >= '0' && byte <= '9')) {
            if (pending_dash && !out.empty()) {
                out.push_back('-');
            }
            pending_dash = false;
            out.push_back(static_cast<char>(byte));
        } else {
            pending_dash = true;
        }
    }
    if (out.size() > 40) {
        out.resize(40);
        out = trim_edges(std::move(out), "-");
    }
    return out;
}

std::string random_hex4() {
    static thread_local std::mt19937_64 generator{std::random_device{}()};
    static thread_local std::uniform_int_distribution<unsigned int> distribution(
        0, 0xFFFF);
    const unsigned int value = distribution(generator);
    static constexpr char kDigits[] = "0123456789abcdef";
    std::string out(4, '0');
    for (std::size_t i = 0; i < out.size(); ++i) {
        out[out.size() - 1 - i] = kDigits[(value >> (i * 4)) & 0xF];
    }
    return out;
}

std::string now_rfc3339() {
    const auto now = std::chrono::system_clock::now();
    const std::time_t time = std::chrono::system_clock::to_time_t(now);
    std::tm tm{};
#if defined(_WIN32)
    gmtime_s(&tm, &time);
#else
    gmtime_r(&time, &tm);
#endif
    char buffer[32] = {};
    std::strftime(buffer, sizeof(buffer), "%Y-%m-%dT%H:%M:%SZ", &tm);
    return buffer;
}

bool write_binary_file(const fs::path& path, std::string_view data) {
    std::ofstream out(path, std::ios::binary | std::ios::trunc);
    if (!out) {
        return false;
    }
    out.write(data.data(), static_cast<std::streamsize>(data.size()));
    out.flush();
    return static_cast<bool>(out);
}

std::optional<std::string> read_binary_file(const fs::path& path) {
    std::ifstream in(path, std::ios::binary);
    if (!in) {
        return std::nullopt;
    }
    std::string data((std::istreambuf_iterator<char>(in)),
                     std::istreambuf_iterator<char>());
    if (in.bad()) {
        return std::nullopt;
    }
    return data;
}

bool write_atomic(const fs::path& path, std::string_view data) {
    fs::path temp = path;
    temp += ".tmp";
    if (!write_binary_file(temp, data)) {
        return false;
    }
    std::error_code ec;
    fs::remove(path, ec);
    ec.clear();
    fs::rename(temp, path, ec);
    if (ec) {
        std::error_code ignored;
        fs::remove(temp, ignored);
        return false;
    }
    return true;
}

void remove_all_quiet(const fs::path& path) {
    std::error_code ignored;
    fs::remove_all(path, ignored);
}

// ---------------------------------------------------------------------------
// JSON helpers
// ---------------------------------------------------------------------------

std::int64_t json_int(const json& value) {
    if (value.is_number_integer()) {
        return value.get<std::int64_t>();
    }
    if (value.is_number_unsigned()) {
        const auto unsigned_value = value.get<std::uint64_t>();
        return static_cast<std::int64_t>(unsigned_value);
    }
    if (value.is_number_float()) {
        return static_cast<std::int64_t>(value.get<double>());
    }
    if (value.is_string()) {
        const std::string text = trim_copy(value.get_ref<const std::string&>());
        if (!text.empty()) {
            char* end = nullptr;
            const long long parsed = std::strtoll(text.c_str(), &end, 10);
            if (end != text.c_str()) {
                return static_cast<std::int64_t>(parsed);
            }
        }
    }
    return 0;
}

std::string string_field(const json& object, const char* key) {
    if (!object.is_object()) {
        return {};
    }
    const auto it = object.find(key);
    if (it == object.end() || !it->is_string()) {
        return {};
    }
    return it->get<std::string>();
}

std::string first_nonempty_trimmed(std::string first, std::string second) {
    first = trim_copy(first);
    if (!first.empty()) {
        return first;
    }
    return trim_copy(second);
}

// Go compactFacePair.
std::string compact_face_pair(std::string_view left, std::string_view right) {
    constexpr std::string_view kLeft = "Left ";
    constexpr std::string_view kRight = "Right ";
    if (starts_with(left, kLeft) && starts_with(right, kRight)) {
        const auto left_part = left.substr(kLeft.size());
        const auto right_part = right.substr(kRight.size());
        if (left_part == right_part) {
            return "Left/Right " + std::string{left_part};
        }
    }
    return std::string{left} + " / " + std::string{right};
}

// Go facePairFromSummary; supports both map and string forms.
std::string face_pair_from_summary(const json& raw) {
    if (!raw.is_object()) {
        return {};
    }
    const auto fp = raw.find("face_pair");
    if (fp == raw.end() || fp->is_null()) {
        return {};
    }
    if (fp->is_string()) {
        return trim_copy(fp->get_ref<const std::string&>());
    }
    if (!fp->is_object()) {
        return {};
    }

    std::string left;
    std::string right;
    const auto r_hip = fp->find("r_hip");
    if (r_hip != fp->end()) {
        if (r_hip->is_object()) {
            right = first_nonempty_trimmed(string_field(*r_hip, "clean"),
                                           string_field(*r_hip, "raw"));
        } else if (r_hip->is_string()) {
            right = trim_copy(r_hip->get_ref<const std::string&>());
        }
    }
    const auto l_hip = fp->find("l_hip");
    if (l_hip != fp->end()) {
        if (l_hip->is_object()) {
            left = first_nonempty_trimmed(string_field(*l_hip, "clean"),
                                          string_field(*l_hip, "raw"));
        } else if (l_hip->is_string()) {
            left = trim_copy(l_hip->get_ref<const std::string&>());
        }
    }
    if (left.empty()) {
        left = first_nonempty_trimmed(string_field(*fp, "left"),
                                      string_field(*fp, "l_hip"));
    }
    if (right.empty()) {
        right = first_nonempty_trimmed(string_field(*fp, "right"),
                                       string_field(*fp, "r_hip"));
    }
    if (left.empty() || right.empty()) {
        return {};
    }
    return compact_face_pair(left, right);
}

json filter_summary(const json& raw) {
    json out = json::object();
    if (!raw.is_object()) {
        return out;
    }
    static constexpr const char* kKeys[] = {
        "name",           "profile",           "animated",
        "n_joints_export", "n_joints",         "model_joint_limit",
        "face_pair",      "notes",             "n_clips",
        "dropped_translation", "annotation_notes", "stats_dataset",
    };
    for (const char* key : kKeys) {
        const auto it = raw.find(key);
        if (it != raw.end()) {
            out[key] = *it;
        }
    }
    return out;
}

json asset_to_json(const UnimateAsset& asset, bool include_files) {
    json out = json::object();
    out["id"] = asset.id;
    out["name"] = asset.name;
    out["format"] = asset.format;
    out["status"] = asset.status;
    out["joints"] = asset.joints;
    if (!asset.face_pair.empty()) {
        out["facePair"] = asset.face_pair;
    }
    out["createdAt"] = asset.created_at;
    out["updatedAt"] = asset.updated_at;
    if (asset.bytes != 0) {
        out["bytes"] = asset.bytes;
    }
    if (!asset.upload_name.empty()) {
        out["uploadName"] = asset.upload_name;
    }
    if (asset.error.has_value()) {
        out["error"] = json{{"code", asset.error->code},
                            {"message", asset.error->message}};
    }
    if (asset.summary.is_object() && !asset.summary.empty()) {
        out["summary"] = asset.summary;
    }
    if (include_files && !asset.files.empty()) {
        out["files"] = asset.files;
    }
    if (!asset.rig_name.empty()) {
        out["rigName"] = asset.rig_name;
    }
    return out;
}

bool read_optional_string(const json& object, const char* key, std::string& out) {
    const auto it = object.find(key);
    if (it == object.end() || it->is_null()) {
        return true;
    }
    if (!it->is_string()) {
        return false;
    }
    out = it->get<std::string>();
    return true;
}

bool read_optional_int(const json& object, const char* key, std::int64_t& out) {
    const auto it = object.find(key);
    if (it == object.end() || it->is_null()) {
        return true;
    }
    if (!it->is_number_integer() && !it->is_number_unsigned() &&
        !it->is_number_float()) {
        return false;
    }
    out = json_int(*it);
    return true;
}

bool asset_from_json(const json& raw, UnimateAsset& out) {
    if (!raw.is_object()) {
        return false;
    }
    const auto id = raw.find("id");
    if (id == raw.end() || !id->is_string() ||
        id->get_ref<const std::string&>().empty()) {
        return false;
    }
    out = UnimateAsset{};
    out.id = id->get<std::string>();
    if (!read_optional_string(raw, "name", out.name) ||
        !read_optional_string(raw, "format", out.format) ||
        !read_optional_string(raw, "status", out.status) ||
        !read_optional_string(raw, "facePair", out.face_pair) ||
        !read_optional_string(raw, "createdAt", out.created_at) ||
        !read_optional_string(raw, "updatedAt", out.updated_at) ||
        !read_optional_string(raw, "uploadName", out.upload_name) ||
        !read_optional_string(raw, "rigName", out.rig_name)) {
        return false;
    }
    if (!read_optional_int(raw, "joints", out.joints) ||
        !read_optional_int(raw, "bytes", out.bytes)) {
        return false;
    }
    const auto error = raw.find("error");
    if (error != raw.end() && !error->is_null()) {
        if (!error->is_object()) {
            return false;
        }
        UnimateAssetFailure failure;
        if (!read_optional_string(*error, "code", failure.code) ||
            !read_optional_string(*error, "message", failure.message)) {
            return false;
        }
        out.error = std::move(failure);
    }
    const auto summary = raw.find("summary");
    if (summary != raw.end() && !summary->is_null()) {
        if (!summary->is_object()) {
            return false;
        }
        out.summary = *summary;
    }
    return true;
}

// ---------------------------------------------------------------------------
// Rig validation / introspection (mirrors internal/unimate/validate_glb.go)
// ---------------------------------------------------------------------------

std::uint32_t read_u32_le(std::string_view data, std::size_t offset) {
    const auto b0 = static_cast<unsigned char>(data[offset]);
    const auto b1 = static_cast<unsigned char>(data[offset + 1]);
    const auto b2 = static_cast<unsigned char>(data[offset + 2]);
    const auto b3 = static_cast<unsigned char>(data[offset + 3]);
    return static_cast<std::uint32_t>(b0) |
           (static_cast<std::uint32_t>(b1) << 8) |
           (static_cast<std::uint32_t>(b2) << 16) |
           (static_cast<std::uint32_t>(b3) << 24);
}

bool parse_gltf_json(std::string_view data, json& out, std::string& error) {
    if (data.size() >= 3 &&
        static_cast<unsigned char>(data[0]) == 0xEF &&
        static_cast<unsigned char>(data[1]) == 0xBB &&
        static_cast<unsigned char>(data[2]) == 0xBF) {
        data.remove_prefix(3);
    }
    try {
        out = json::parse(data.begin(), data.end());
    } catch (const std::exception& ex) {
        error = std::string{"glTF JSON: "} + ex.what();
        return false;
    }
    if (!out.is_object()) {
        error = "glTF JSON must be an object";
        return false;
    }
    return true;
}

bool check_gltf_version(const json& doc, std::string& error) {
    const auto asset = doc.find("asset");
    if (asset == doc.end() || !asset->is_object()) {
        error = "glTF asset.version is missing";
        return false;
    }
    const auto version = asset->find("version");
    if (version == asset->end() || !version->is_string()) {
        error = "glTF asset.version is missing";
        return false;
    }
    const auto& value = version->get_ref<const std::string&>();
    if (!starts_with(value, "2.")) {
        error = "glTF asset.version is not 2.x";
        return false;
    }
    return true;
}

bool parse_glb_json(std::string_view data, json& out, std::string& error) {
    constexpr std::uint32_t kGlbMagic = 0x46546C67u;
    constexpr std::uint32_t kJsonChunk = 0x4E4F534Au;
    if (data.size() < 12) {
        error = "GLB is shorter than its header";
        return false;
    }
    if (read_u32_le(data, 0) != kGlbMagic) {
        error = "not a GLB file (bad magic)";
        return false;
    }
    if (read_u32_le(data, 4) != 2) {
        error = "GLB version is not 2";
        return false;
    }
    const std::uint64_t total = read_u32_le(data, 8);
    if (total < 12 || total > data.size()) {
        error = "GLB length does not match the file";
        return false;
    }
    std::size_t offset = 12;
    bool found_json = false;
    std::string_view json_chunk;
    while (offset + 8 <= total) {
        const std::uint32_t chunk_length = read_u32_le(data, offset);
        const std::uint32_t chunk_type = read_u32_le(data, offset + 4);
        offset += 8;
        if (static_cast<std::uint64_t>(offset) + chunk_length > total) {
            error = "GLB chunk exceeds the file";
            return false;
        }
        if (chunk_type == kJsonChunk && !found_json) {
            json_chunk = data.substr(offset, chunk_length);
            found_json = true;
        }
        offset += chunk_length;
    }
    if (!found_json) {
        error = "GLB has no JSON chunk";
        return false;
    }
    try {
        out = json::parse(json_chunk.begin(), json_chunk.end());
    } catch (const std::exception& ex) {
        error = std::string{"GLB JSON chunk: "} + ex.what();
        return false;
    }
    if (!out.is_object()) {
        error = "GLB JSON chunk must be an object";
        return false;
    }
    return true;
}

bool fbx_looks_valid(std::string_view data, std::string& error) {
    if (data.size() < 12) {
        error = "FBX is too short";
        return false;
    }
    const std::string_view head = data.substr(0, std::min<std::size_t>(1024, data.size()));
    if (contains(head, "Kaydara FBX Binary")) {
        return true;
    }
    std::string text{head};
    if (text.size() >= 3 && static_cast<unsigned char>(text[0]) == 0xEF &&
        static_cast<unsigned char>(text[1]) == 0xBB &&
        static_cast<unsigned char>(text[2]) == 0xBF) {
        text.erase(0, 3);
    }
    text = trim_copy(text);
    while (!text.empty() && text.front() == '\0') {
        text.erase(text.begin());
    }
    if (starts_with(text, "; FBX") || contains(text, "FBXHeaderExtension")) {
        return true;
    }
    error = "file does not look like FBX (no Kaydara magic or ASCII header)";
    return false;
}

bool validate_rig(const std::string& format, std::string_view data,
                  std::string& error) {
    if (format == "glb") {
        json doc;
        if (!parse_glb_json(data, doc, error)) {
            return false;
        }
        return check_gltf_version(doc, error);
    }
    if (format == "gltf") {
        json doc;
        if (!parse_gltf_json(data, doc, error)) {
            return false;
        }
        return check_gltf_version(doc, error);
    }
    if (format == "fbx") {
        return fbx_looks_valid(data, error);
    }
    error = "unknown rig format";
    return false;
}

struct RigInfo {
    int joints = 0;
    std::vector<std::string> names;
};

RigInfo read_rig_info(std::string_view data, const std::string& format) {
    json doc;
    std::string ignored;
    bool parsed = false;
    if (format == "glb") {
        parsed = parse_glb_json(data, doc, ignored);
    } else if (format == "gltf") {
        parsed = parse_gltf_json(data, doc, ignored);
    }
    if (!parsed) {
        return {};
    }
    const auto skins = doc.find("skins");
    if (skins == doc.end() || !skins->is_array() || skins->empty()) {
        return {};
    }
    const auto& first = skins->front();
    if (!first.is_object()) {
        return {};
    }
    const auto joints_array = first.find("joints");
    if (joints_array == first.end() || !joints_array->is_array()) {
        return {};
    }
    const auto nodes = doc.find("nodes");
    RigInfo info;
    info.joints = static_cast<int>(joints_array->size());
    for (const auto& joint : *joints_array) {
        const std::int64_t node_index = json_int(joint);
        if (node_index >= 0 && nodes != doc.end() && nodes->is_array() &&
            static_cast<std::size_t>(node_index) < nodes->size()) {
            const auto& node = (*nodes)[static_cast<std::size_t>(node_index)];
            info.names.push_back(string_field(node, "name"));
        } else {
            info.names.emplace_back();
        }
    }
    return info;
}

struct FacePairNames {
    std::string right_raw;
    std::string left_raw;
    std::string right_clean;
    std::string left_clean;
};

std::string clean_mock_label(const std::string& raw, const std::string& fallback) {
    if (raw.empty()) {
        return fallback;
    }
    const std::string lower = lower_copy(raw);
    if (contains(lower, "r thigh") || contains(lower, "right thigh")) {
        return "Right Thigh";
    }
    if (contains(lower, "l thigh") || contains(lower, "left thigh")) {
        return "Left Thigh";
    }
    return raw;
}

// Go mock.pickFacePairNames.
FacePairNames pick_face_pair_names(const std::vector<std::string>& names) {
    FacePairNames pair;
    for (const auto& name : names) {
        const std::string lower = lower_copy(name);
        if (!contains(lower, "thigh")) {
            continue;
        }
        if (pair.right_raw.empty() &&
            (contains(lower, "r thigh") || contains(lower, "right") ||
             contains(lower, "_r_"))) {
            pair.right_raw = name;
        }
        if (pair.left_raw.empty() &&
            (contains(lower, "l thigh") || contains(lower, "left") ||
             contains(lower, "_l_"))) {
            pair.left_raw = name;
        }
    }
    if (pair.right_raw.empty() || pair.left_raw.empty()) {
        for (const auto& name : names) {
            const std::string lower = lower_copy(name);
            if (pair.right_raw.empty() &&
                (contains(lower, "right") || contains(lower, " r ") ||
                 contains(lower, "_r"))) {
                pair.right_raw = name;
            }
            if (pair.left_raw.empty() &&
                (contains(lower, "left") || contains(lower, " l ") ||
                 contains(lower, "_l"))) {
                pair.left_raw = name;
            }
        }
    }
    if (pair.right_raw.empty() && names.size() >= 2) {
        pair.right_raw = names[1];
    }
    if (pair.left_raw.empty() && !names.empty()) {
        pair.left_raw = names[0];
    }
    pair.right_clean = clean_mock_label(pair.right_raw, "Right Thigh");
    pair.left_clean = clean_mock_label(pair.left_raw, "Left Thigh");
    if (pair.right_clean == pair.left_clean) {
        pair.right_clean = "Right Thigh";
        pair.left_clean = "Left Thigh";
    }
    return pair;
}

// ---------------------------------------------------------------------------
// Synthetic artifacts (mirror internal/genartifact/artifact.go)
// ---------------------------------------------------------------------------

void append_u16_le(std::string& out, std::uint16_t value) {
    out.push_back(static_cast<char>(value & 0xFF));
    out.push_back(static_cast<char>((value >> 8) & 0xFF));
}

void append_u32_le(std::string& out, std::uint32_t value) {
    out.push_back(static_cast<char>(value & 0xFF));
    out.push_back(static_cast<char>((value >> 8) & 0xFF));
    out.push_back(static_cast<char>((value >> 16) & 0xFF));
    out.push_back(static_cast<char>((value >> 24) & 0xFF));
}

void append_u32_be(std::string& out, std::uint32_t value) {
    out.push_back(static_cast<char>((value >> 24) & 0xFF));
    out.push_back(static_cast<char>((value >> 16) & 0xFF));
    out.push_back(static_cast<char>((value >> 8) & 0xFF));
    out.push_back(static_cast<char>(value & 0xFF));
}

std::string minimal_glb() {
    std::string json =
        R"({"asset":{"version":"2.0"},"scene":0,"scenes":[{"nodes":[]}],"nodes":[]})";
    while (json.size() % 4 != 0) {
        json.push_back(' ');
    }
    std::string out;
    append_u32_le(out, 0x46546C67u); // glTF
    append_u32_le(out, 2);
    append_u32_le(out, static_cast<std::uint32_t>(12 + 8 + json.size()));
    append_u32_le(out, static_cast<std::uint32_t>(json.size()));
    append_u32_le(out, 0x4E4F534Au); // JSON
    out += json;
    return out;
}

std::string make_npy() {
    // Same header as genartifact.WriteNPY: .npy v1.0, float32 1x1.
    const std::string header_dict =
        "{'descr': '<f4', 'fortran_order': False, 'shape': (1, 1), }";
    std::size_t header_length = header_dict.size() + 1;
    constexpr std::size_t kPreamble = 10; // magic(6) + version(2) + length(2)
    if (const auto remainder = (kPreamble + header_length) % 64; remainder != 0) {
        header_length += 64 - remainder;
    }
    std::string header = header_dict;
    if (header_length > header.size() + 1) {
        header.append(header_length - header.size() - 1, ' ');
    }
    header.push_back('\n');

    std::string out;
    out.append("\x93NUMPY", 6);
    out.push_back(static_cast<char>(1));
    out.push_back(static_cast<char>(0));
    append_u16_le(out, static_cast<std::uint16_t>(header_length));
    out += header;
    out.append(4, '\0'); // 1 x 1 float32 = 0.0
    return out;
}

std::uint32_t crc32_update(std::uint32_t crc, const unsigned char* data,
                           std::size_t size) {
    for (std::size_t i = 0; i < size; ++i) {
        crc ^= data[i];
        for (int bit = 0; bit < 8; ++bit) {
            crc = (crc & 1u) ? ((crc >> 1) ^ 0xEDB88320u) : (crc >> 1);
        }
    }
    return crc;
}

std::uint32_t adler32(const std::string& data) {
    std::uint32_t a = 1;
    std::uint32_t b = 0;
    for (const char ch : data) {
        a = (a + static_cast<unsigned char>(ch)) % 65521u;
        b = (b + a) % 65521u;
    }
    return (b << 16) | a;
}

void append_png_chunk(std::string& png, const char type[4],
                      std::string_view data) {
    append_u32_be(png, static_cast<std::uint32_t>(data.size()));
    png.append(type, 4);
    png.append(data);
    std::uint32_t crc = 0xFFFFFFFFu;
    crc = crc32_update(crc, reinterpret_cast<const unsigned char*>(type), 4);
    if (!data.empty()) {
        crc = crc32_update(crc, reinterpret_cast<const unsigned char*>(data.data()),
                           data.size());
    }
    append_u32_be(png, crc ^ 0xFFFFFFFFu);
}

std::string make_png_preview() {
    // Matches genartifact.WritePNG's 320x180 dark-blue -> teal gradient.
    constexpr int kWidth = 320;
    constexpr int kHeight = 180;
    std::string raw;
    raw.reserve(static_cast<std::size_t>(kHeight) *
                (1 + static_cast<std::size_t>(kWidth) * 4));
    for (int y = 0; y < kHeight; ++y) {
        raw.push_back('\0'); // filter type: none
        for (int x = 0; x < kWidth; ++x) {
            raw.push_back(static_cast<char>(17 + x * 40 / kWidth));
            raw.push_back(static_cast<char>(42 + y * 110 / kHeight));
            raw.push_back(static_cast<char>(90 + x * 80 / kWidth));
            raw.push_back(static_cast<char>(255));
        }
    }

    // A zlib stream with stored (uncompressed) deflate blocks.
    std::string zlib;
    zlib.push_back(static_cast<char>(0x78));
    zlib.push_back(static_cast<char>(0x01));
    for (std::size_t offset = 0; offset < raw.size();) {
        const std::size_t length =
            std::min<std::size_t>(65535, raw.size() - offset);
        const bool final = offset + length == raw.size();
        zlib.push_back(final ? static_cast<char>(0x01) : static_cast<char>(0x00));
        const auto len = static_cast<std::uint16_t>(length);
        const auto nlen = static_cast<std::uint16_t>(~len);
        append_u16_le(zlib, len);
        append_u16_le(zlib, nlen);
        zlib.append(raw, offset, length);
        offset += length;
    }
    append_u32_be(zlib, adler32(raw));

    std::string png;
    png.append("\x89PNG\r\n\x1a\n", 8);
    std::string ihdr;
    append_u32_be(ihdr, kWidth);
    append_u32_be(ihdr, kHeight);
    ihdr.push_back(static_cast<char>(8)); // bit depth
    ihdr.push_back(static_cast<char>(6)); // RGBA
    ihdr.push_back(static_cast<char>(0)); // compression
    ihdr.push_back(static_cast<char>(0)); // filter
    ihdr.push_back(static_cast<char>(0)); // interlace
    append_png_chunk(png, "IHDR", ihdr);
    append_png_chunk(png, "IDAT", zlib);
    append_png_chunk(png, "IEND", {});
    return png;
}

json mock_face_pair_json(const FacePairNames& pair) {
    return json{
        {"r_hip", {{"raw", pair.right_raw}, {"clean", pair.right_clean}}},
        {"l_hip", {{"raw", pair.left_raw}, {"clean", pair.left_clean}}},
        {"source", "mock"},
    };
}

json mock_summary(const std::string& name, int joints,
                  const std::string& format, const FacePairNames& face_pair) {
    const int joint_limit = 70 + 1; // Go mock: DefaultMaxJointCount + 1
    return json{
        {"name", name},
        {"profile", "mock"},
        {"inputs", json::array({"upload." + format})},
        {"animated", false},
        {"annotate", "rule"},
        {"annotate_names", "rule"},
        {"annotate_face", "rule"},
        {"stats_dataset", "general"},
        {"n_joints_export", joints},
        {"n_joints", joints},
        {"model_joint_limit",
         json{{"max_joints", joint_limit},
              {"source", "mock"},
              {"fits", joints <= joint_limit}}},
        {"face_pair", mock_face_pair_json(face_pair)},
        {"canonical_glb", name + ".glb"},
        {"cond", "cond.npy"},
        {"preview", "preview.png"},
        {"notes", json::array()},
        {"n_clips", 0},
    };
}

} // namespace

nlohmann::json asset_json(const UnimateAsset& asset) {
    return asset_to_json(asset, true);
}

std::string unimate_safe_name(std::string_view value) {
    return safe_name(value);
}

UnimateAssetError::UnimateAssetError(int status, std::string code,
                                     std::string message, std::string hint)
    : std::runtime_error(message),
      status_(status),
      code_(std::move(code)),
      hint_(std::move(hint)) {}

int UnimateAssetError::status() const noexcept {
    return status_;
}

const std::string& UnimateAssetError::code() const noexcept {
    return code_;
}

const std::string& UnimateAssetError::hint() const noexcept {
    return hint_;
}

UnimateAssetStore::UnimateAssetStore(UnimateAssetStoreConfig config)
    : config_(std::move(config)) {
    std::string directory = trim_copy(config_.assets_dir);
    if (directory.empty()) {
        directory = kDefaultAssetsDir;
    }
    config_.assets_dir = std::move(directory);
    if (config_.max_bytes <= 0) {
        config_.max_bytes = kDefaultMaxAssetBytes;
    }
    if (config_.max_assets == 0) {
        config_.max_assets = kDefaultAssetCountLimit;
    }
    if (config_.mock_preprocess_delay < std::chrono::milliseconds::zero()) {
        config_.mock_preprocess_delay = std::chrono::milliseconds::zero();
    }
    std::error_code ec;
    const auto absolute = fs::absolute(fs::path(config_.assets_dir), ec);
    root_ = ec ? fs::path(config_.assets_dir) : absolute.lexically_normal();
}

UnimateAssetStore::~UnimateAssetStore() {
    stop();
}

void UnimateAssetStore::start() {
    std::lock_guard<std::mutex> lock(mutex_);
    if (started_) {
        return;
    }
    if (stopped_) {
        throw std::runtime_error("asset store cannot be restarted after stop");
    }
    std::error_code ec;
    fs::create_directories(root_, ec);
    if (ec) {
        throw std::runtime_error("asset directory " + root_.string() + ": " +
                                 ec.message());
    }
    if (!fs::is_directory(root_, ec) || ec) {
        throw std::runtime_error("asset directory " + root_.string() +
                                 " is not accessible");
    }
    assets_.clear();
    order_.clear();
    pending_ = 0;
    load_locked();
    started_ = true;
}

void UnimateAssetStore::stop() noexcept {
    try {
        std::lock_guard<std::mutex> lock(mutex_);
        if (stopped_ || !started_) {
            return;
        }
        started_ = false;
        stopped_ = true;
    } catch (...) {
    }
}

bool UnimateAssetStore::started() const {
    std::lock_guard<std::mutex> lock(mutex_);
    return started_ && !stopped_;
}

void UnimateAssetStore::ensure_started_locked() const {
    if (!started_ || stopped_) {
        throw UnimateAssetError(503, "asset_store_unavailable",
                                "asset store is not started");
    }
}

std::filesystem::path UnimateAssetStore::asset_dir(const std::string& id) const {
    return root_ / id;
}

void UnimateAssetStore::load_locked() {
    std::error_code ec;
    fs::directory_iterator iterator(root_, ec);
    if (ec) {
        throw std::runtime_error("read asset directory " + root_.string() + ": " +
                                 ec.message());
    }
    std::vector<fs::directory_entry> entries;
    for (const auto& entry : iterator) {
        std::error_code type_ec;
        if (entry.is_directory(type_ec)) {
            entries.push_back(entry);
        }
    }
    std::sort(entries.begin(), entries.end(),
              [](const fs::directory_entry& lhs, const fs::directory_entry& rhs) {
                  return lhs.path().filename().string() <
                         rhs.path().filename().string();
              });

    std::vector<std::string> changed;
    for (const auto& entry : entries) {
        const std::string id = entry.path().filename().string();
        if (!valid_asset_id(id)) {
            continue;
        }
        const auto raw = read_binary_file(entry.path() / "asset.json");
        if (!raw.has_value()) {
            continue;
        }
        json document;
        try {
            document = json::parse(*raw);
        } catch (const std::exception&) {
            continue;
        }
        UnimateAsset asset;
        if (!asset_from_json(document, asset) || asset.id != id) {
            continue;
        }
        if (asset.status == kAssetPreprocessing) {
            // Go NewAssetStore: an interrupted preprocess becomes failed with
            // code "interrupted", so the operator can run it again.
            asset.status = kAssetFailed;
            asset.error = UnimateAssetFailure{
                "interrupted",
                "worker was restarted during preprocessing; run preprocess again"};
            asset.updated_at = now_rfc3339();
            changed.push_back(id);
        }
        assets_[id] = asset;
        order_.push_back(id);
    }
    for (const auto& id : changed) {
        const auto it = assets_.find(id);
        if (it != assets_.end()) {
            save_locked(it->second);
        }
    }
}

bool UnimateAssetStore::save_locked(const UnimateAsset& asset) const {
    if (asset.id.empty()) {
        return false;
    }
    const fs::path dir = asset_dir(asset.id);
    std::error_code ec;
    fs::create_directories(dir, ec);
    if (ec) {
        return false;
    }
    const std::string raw = asset_to_json(asset, false).dump(2) + "\n";
    return write_atomic(dir / "asset.json", raw);
}

UnimateAsset UnimateAssetStore::present(UnimateAsset asset) const {
    asset.files.clear();
    const fs::path dir = asset_dir(asset.id);
    std::error_code ec;
    if (fs::is_regular_file(dir / "preview.png", ec) && !ec) {
        asset.files["preview"] = "preview.png";
    }
    ec.clear();
    if (fs::is_regular_file(dir / "summary.json", ec) && !ec) {
        asset.files["summary"] = "summary.json";
    }
    return asset;
}

std::optional<UnimateAsset> UnimateAssetStore::find_locked(
    const std::string& id) const {
    const auto it = assets_.find(id);
    if (it == assets_.end()) {
        return std::nullopt;
    }
    return it->second;
}

std::vector<UnimateAsset> UnimateAssetStore::list() const {
    std::vector<UnimateAsset> out;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        ensure_started_locked();
        for (auto it = order_.rbegin(); it != order_.rend(); ++it) {
            const auto found = assets_.find(*it);
            if (found != assets_.end()) {
                out.push_back(present(found->second));
            }
        }
    }
    return out;
}

std::optional<UnimateAsset> UnimateAssetStore::get(const std::string& id) const {
    std::lock_guard<std::mutex> lock(mutex_);
    ensure_started_locked();
    const auto found = find_locked(id);
    if (!found.has_value()) {
        return std::nullopt;
    }
    return present(*found);
}

std::string UnimateAssetStore::new_id_locked(const std::string& name) const {
    std::string slug = slug_id(name);
    if (slug.empty()) {
        slug = "rig";
    }
    for (int attempt = 0; attempt < 32; ++attempt) {
        const std::string id = slug + "-" + random_hex4();
        if (assets_.find(id) != assets_.end()) {
            continue;
        }
        std::error_code ec;
        if (fs::exists(asset_dir(id), ec)) {
            continue;
        }
        return id;
    }
    throw UnimateAssetError(500, "upload_failed",
                            "could not allocate a unique asset id");
}

UnimateAsset UnimateAssetStore::upload(std::string filename,
                                       std::string_view data) {
    const std::string base = upload_basename(filename);
    const std::string ext_with_dot = file_extension_with_dot(base);
    const std::string format = lower_extension(ext_with_dot);
    if (format != "glb" && format != "gltf" && format != "fbx") {
        throw UnimateAssetError(400, "bad_asset",
                                "expected a .glb, .gltf or .fbx rig");
    }
    const std::string stem = base.substr(0, base.size() - ext_with_dot.size());
    std::string name = safe_name(stem);
    if (name.empty()) {
        name = "rig";
    }

    std::string id;
    fs::path dir;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        ensure_started_locked();
        if (assets_.size() + pending_ >= config_.max_assets) {
            throw UnimateAssetError(
                409, "assets_limit",
                "asset limit reached: " + std::to_string(config_.max_assets));
        }
        id = new_id_locked(name);
        dir = asset_dir(id);
        std::error_code ec;
        fs::create_directories(dir, ec);
        if (ec) {
            throw UnimateAssetError(500, "upload_failed",
                                    "asset directory: " + ec.message());
        }
        ++pending_;
    }

    bool reserved = true;
    try {
        if (static_cast<std::int64_t>(data.size()) > config_.max_bytes) {
            throw UnimateAssetError(
                413, "asset_too_large",
                "rig exceeds the " +
                    std::to_string(config_.max_bytes / (1024 * 1024)) + " MB limit");
        }
        std::string validation_error;
        if (!validate_rig(format, data, validation_error)) {
            throw UnimateAssetError(400, "bad_asset", validation_error);
        }
        if (!write_binary_file(dir / ("upload." + format), data)) {
            throw UnimateAssetError(500, "upload_failed",
                                    "failed to write the uploaded rig");
        }

        UnimateAsset asset;
        asset.id = id;
        asset.name = name;
        asset.format = format;
        asset.status = kAssetUploaded;
        asset.joints = 0;
        asset.created_at = now_rfc3339();
        asset.updated_at = asset.created_at;
        asset.bytes = static_cast<std::int64_t>(data.size());
        asset.upload_name = base;
        asset.rig_name = name;
        asset.summary = json::object();

        {
            std::lock_guard<std::mutex> lock(mutex_);
            if (pending_ > 0) {
                --pending_;
            }
            reserved = false;
            assets_.emplace(id, asset);
            order_.push_back(id);
            if (!save_locked(asset)) {
                assets_.erase(id);
                order_.pop_back();
                remove_all_quiet(dir);
                throw UnimateAssetError(500, "upload_failed",
                                        "failed to write the asset card");
            }
        }
        return present(asset);
    } catch (...) {
        if (reserved) {
            {
                std::lock_guard<std::mutex> lock(mutex_);
                if (pending_ > 0) {
                    --pending_;
                }
            }
            remove_all_quiet(dir);
        }
        throw;
    }
}

void UnimateAssetStore::remove(const std::string& id) {
    fs::path dir;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        ensure_started_locked();
        const auto found = assets_.find(id);
        if (found == assets_.end()) {
            throw UnimateAssetError(404, "asset_not_found", "asset not found");
        }
        if (found->second.status == kAssetPreprocessing) {
            throw UnimateAssetError(409, "asset_busy",
                                    "asset is currently being preprocessed");
        }
        dir = asset_dir(id);
        assets_.erase(found);
        order_.erase(std::remove(order_.begin(), order_.end(), id), order_.end());
    }
    std::error_code ec;
    fs::remove_all(dir, ec);
    if (ec) {
        throw UnimateAssetError(500, "delete_failed", ec.message());
    }
}

std::filesystem::path UnimateAssetStore::dir(const std::string& id) const {
    return asset_dir(id);
}

std::optional<std::filesystem::path> UnimateAssetStore::asset_file(
    const std::string& id, std::string_view name) const {
    if (name != "preview.png" && name != "summary.json") {
        return std::nullopt;
    }
    std::lock_guard<std::mutex> lock(mutex_);
    ensure_started_locked();
    if (assets_.find(id) == assets_.end()) {
        return std::nullopt;
    }
    std::error_code ec;
    const fs::path full = asset_dir(id) / std::string{name};
    if (!fs::is_regular_file(full, ec) || ec) {
        return std::nullopt;
    }
    return full;
}

UnimateAsset UnimateAssetStore::finish_failed(const std::string& id,
                                              const std::string& code,
                                              const std::string& message) {
    UnimateAsset asset;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        const auto found = assets_.find(id);
        if (found == assets_.end()) {
            throw UnimateAssetError(404, "asset_not_found", "asset not found");
        }
        found->second.status = kAssetFailed;
        found->second.error = UnimateAssetFailure{code, message};
        found->second.updated_at = now_rfc3339();
        found->second.summary = json::object();
        found->second.joints = 0;
        found->second.face_pair.clear();
        save_locked(found->second);
        asset = found->second;
    }
    return present(std::move(asset));
}

UnimateAsset UnimateAssetStore::finish_success(
    const std::string& id, const nlohmann::json& filtered_summary,
    const std::string& rig_name, std::int64_t joints,
    const std::string& face_pair) {
    UnimateAsset asset;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        const auto found = assets_.find(id);
        if (found == assets_.end()) {
            throw UnimateAssetError(404, "asset_not_found", "asset not found");
        }
        found->second.status = kAssetPreprocessed;
        found->second.error.reset();
        found->second.updated_at = now_rfc3339();
        found->second.summary = filtered_summary;
        if (!rig_name.empty()) {
            found->second.rig_name = rig_name;
        }
        found->second.joints = joints;
        found->second.face_pair = face_pair;
        save_locked(found->second);
        asset = found->second;
    }
    return present(std::move(asset));
}

UnimateAsset UnimateAssetStore::preprocess(
    const std::string& id, const UnimatePreprocessOptions& options) {
    const std::string face_r = trim_copy(options.face_r);
    const std::string face_l = trim_copy(options.face_l);
    if (options.annotation.has_value() &&
        (!face_r.empty() || !face_l.empty())) {
        throw UnimateAssetError(
            400, "bad_request",
            "annotation and faceR/faceL are mutually exclusive");
    }
    if (face_r.empty() != face_l.empty()) {
        throw UnimateAssetError(400, "bad_request",
                                "faceR and faceL must be supplied together");
    }
    const std::string engine = trim_copy(options.engine);
    if (!engine.empty() && engine != kMockEngineId) {
        throw UnimateAssetError(400, "engine_not_found",
                                "engine " + engine + " is not declared or enabled");
    }

    UnimateAsset snapshot;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        ensure_started_locked();
        const auto found = assets_.find(id);
        if (found == assets_.end()) {
            throw UnimateAssetError(404, "asset_not_found", "asset not found");
        }
        if (found->second.status == kAssetPreprocessing) {
            throw UnimateAssetError(409, "asset_busy",
                                    "asset is already being preprocessed");
        }
        found->second.status = kAssetPreprocessing;
        found->second.error.reset();
        found->second.updated_at = now_rfc3339();
        save_locked(found->second);
        snapshot = found->second;
    }

    const fs::path dir = asset_dir(id);
    if (options.annotation.has_value()) {
        const std::string raw = options.annotation->dump(2);
        if (!write_binary_file(dir / "annotation.json", raw)) {
            return finish_failed(id, "preprocess_failed",
                                 "annotation.json: write failed");
        }
    }

    if (config_.mock_preprocess_delay > std::chrono::milliseconds::zero()) {
        std::this_thread::sleep_for(config_.mock_preprocess_delay);
    }

    const fs::path upload = dir / ("upload." + snapshot.format);
    std::string name = safe_name(snapshot.rig_name.empty() ? snapshot.name
                                                           : snapshot.rig_name);
    if (name.empty()) {
        const std::string upload_base = upload.filename().string();
        const std::string upload_ext = file_extension_with_dot(upload_base);
        name = safe_name(upload_base.substr(0, upload_base.size() - upload_ext.size()));
    }
    if (name.empty()) {
        name = "asset";
    }

    const fs::path temp_dir =
        dir / (".preprocess-" + random_hex4() + random_hex4());
    std::error_code ec;
    fs::create_directories(temp_dir, ec);
    if (ec) {
        return finish_failed(id, "preprocess_failed",
                             "output dir: " + ec.message());
    }
    const auto cleanup = [&temp_dir] { remove_all_quiet(temp_dir); };

    try {
        if (snapshot.format == "glb") {
            const auto data = read_binary_file(upload);
            if (!data.has_value()) {
                cleanup();
                return finish_failed(id, "preprocess_failed",
                                     "failed to read the uploaded rig");
            }
            if (!write_binary_file(temp_dir / (name + ".glb"), *data)) {
                cleanup();
                return finish_failed(id, "preprocess_failed",
                                     "failed to write the canonical GLB");
            }
        } else if (!write_binary_file(temp_dir / (name + ".glb"),
                                      minimal_glb())) {
            cleanup();
            return finish_failed(id, "preprocess_failed",
                                 "failed to write the canonical GLB");
        }

        RigInfo rig_info;
        if (snapshot.format == "glb" || snapshot.format == "gltf") {
            const auto data = read_binary_file(upload);
            if (data.has_value()) {
                rig_info = read_rig_info(*data, snapshot.format);
            }
        }
        const int joints = rig_info.joints > 0 ? rig_info.joints : 2;
        const std::vector<std::string> names =
            rig_info.joints > 0 ? rig_info.names : std::vector<std::string>{};
        const FacePairNames face_names = pick_face_pair_names(names);

        if (!write_binary_file(temp_dir / "cond.npy", make_npy())) {
            cleanup();
            return finish_failed(id, "preprocess_failed",
                                 "failed to write cond.npy");
        }
        if (!write_binary_file(temp_dir / "preview.png", make_png_preview())) {
            cleanup();
            return finish_failed(id, "preprocess_failed",
                                 "failed to write preview.png");
        }
        const std::string summary_text =
            mock_summary(name, joints, snapshot.format, face_names).dump(2) + "\n";
        if (!write_binary_file(temp_dir / "summary.json", summary_text)) {
            cleanup();
            return finish_failed(id, "preprocess_failed",
                                 "failed to write summary.json");
        }

        // Move engine outputs from the clean output dir back into the asset dir,
        // never touching upload.* or asset.json (mirrors copyPreprocessOutputs).
        std::vector<fs::path> outputs;
        for (const auto& entry : fs::directory_iterator(temp_dir)) {
            std::error_code type_ec;
            if (entry.is_regular_file(type_ec)) {
                outputs.push_back(entry.path());
            }
        }
        for (const auto& source : outputs) {
            const std::string file_name = source.filename().string();
            if (starts_with(file_name, "upload.") || file_name == "asset.json") {
                continue;
            }
            const fs::path destination = dir / file_name;
            std::error_code remove_ec;
            fs::remove(destination, remove_ec);
            std::error_code rename_ec;
            fs::rename(source, destination, rename_ec);
            if (rename_ec) {
                cleanup();
                return finish_failed(id, "preprocess_failed",
                                     "failed to move preprocess output " +
                                         file_name + ": " + rename_ec.message());
            }
        }
        cleanup();

        const auto summary_raw = read_binary_file(dir / "summary.json");
        if (!summary_raw.has_value()) {
            return finish_failed(id, "preprocess_failed",
                                 "summary.json is missing");
        }
        json summary;
        try {
            summary = json::parse(*summary_raw);
        } catch (const std::exception& ex) {
            return finish_failed(id, "preprocess_failed",
                                 std::string{"summary.json: "} + ex.what());
        }
        if (!summary.is_object()) {
            return finish_failed(id, "preprocess_failed",
                                 "summary.json must be an object");
        }

        std::string rig_name = safe_name(string_field(summary, "name"));
        if (rig_name.empty()) {
            rig_name = snapshot.rig_name;
        }
        std::error_code exists_ec;
        if (!fs::is_regular_file(dir / "cond.npy", exists_ec) || exists_ec) {
            return finish_failed(id, "preprocess_failed",
                                 "rig_preprocess did not create cond.npy");
        }
        exists_ec.clear();
        if (!fs::is_regular_file(dir / (rig_name + ".glb"), exists_ec) ||
            exists_ec) {
            return finish_failed(
                id, "preprocess_failed",
                "rig_preprocess did not create canonical " + rig_name + ".glb");
        }

        std::int64_t joint_count = 0;
        const auto n_joints = summary.find("n_joints");
        if (n_joints != summary.end()) {
            joint_count = json_int(*n_joints);
        }
        if (joint_count <= 0) {
            const auto n_joints_export = summary.find("n_joints_export");
            if (n_joints_export != summary.end()) {
                joint_count = json_int(*n_joints_export);
            }
        }
        const std::string face_pair = face_pair_from_summary(summary);
        return finish_success(id, filter_summary(summary), rig_name, joint_count,
                              face_pair);
    } catch (const std::exception& ex) {
        cleanup();
        return finish_failed(id, "preprocess_failed", ex.what());
    }
}

const UnimateAssetStoreConfig& UnimateAssetStore::config() const noexcept {
    return config_;
}

std::filesystem::path UnimateAssetStore::root() const {
    return root_;
}

std::size_t UnimateAssetStore::count() const {
    std::lock_guard<std::mutex> lock(mutex_);
    return assets_.size();
}

std::int64_t UnimateAssetStore::max_bytes() const noexcept {
    return config_.max_bytes;
}

std::size_t UnimateAssetStore::max_assets() const noexcept {
    return config_.max_assets;
}

} // namespace ol::adapters::unimateworker
