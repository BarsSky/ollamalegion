#include "ol/adapters/unimateworker/unimate_builtin_engine.hpp"

#include <algorithm>
#include <cctype>
#include <string_view>
#include <utility>

namespace ol::adapters::unimateworker {

namespace {

std::string trim_ascii(std::string_view text) {
    std::size_t begin = 0;
    while (begin < text.size() &&
           std::isspace(static_cast<unsigned char>(text[begin])) != 0) {
        ++begin;
    }
    std::size_t end = text.size();
    while (end > begin &&
           std::isspace(static_cast<unsigned char>(text[end - 1])) != 0) {
        --end;
    }
    return std::string{text.substr(begin, end - begin)};
}

std::string lower_ascii(std::string_view text) {
    std::string out;
    out.reserve(text.size());
    for (const char ch : text) {
        const auto byte = static_cast<unsigned char>(ch);
        out.push_back(static_cast<char>(
            (byte >= 'A' && byte <= 'Z') ? byte + ('a' - 'A') : byte));
    }
    return out;
}

std::string join(const std::vector<std::string>& items,
                 const std::string& separator) {
    std::string out;
    for (const auto& item : items) {
        if (!out.empty()) {
            out += separator;
        }
        out += item;
    }
    return out;
}

const UnimateModelSpec* find_model(const UnimateEngineSpec& engine,
                                   const std::string& id) {
    for (const auto& model : engine.models) {
        if (model.id == id) {
            return &model;
        }
    }
    return nullptr;
}

const UnimateModelSpec* default_model(const UnimateEngineSpec& engine) {
    if (engine.models.empty()) {
        return nullptr;
    }
    for (const auto& model : engine.models) {
        if (model.is_default) {
            return &model;
        }
    }
    return &engine.models.front();
}

std::vector<std::string> model_ids(const UnimateEngineSpec& engine) {
    std::vector<std::string> out;
    for (const auto& model : engine.models) {
        out.push_back(model.id);
    }
    return out;
}

bool model_supports(const UnimateModelSpec& model, const std::string& format) {
    return std::find(model.formats.begin(), model.formats.end(), format) !=
           model.formats.end();
}

std::optional<UnimateResolvedJob> resolved(const UnimateEngineSpec& engine,
                                           const UnimateModelSpec& model,
                                           const UnimateFormatSpec& format) {
    UnimateResolvedJob result;
    result.engine_id = engine.id;
    result.model_id = model.id;
    result.format = format.name;
    result.needed_formats = format.formats;
    return result;
}

std::optional<UnimateResolvedJob> check_format(
    const UnimateEngineSpec& engine, const UnimateModelSpec& model,
    const UnimateFormatSpec& format, std::string& error,
    std::string& error_code, std::string& hint) {
    for (const auto& needed : format.formats) {
        if (!model_supports(model, needed)) {
            error_code = "unsupported_format";
            error = "model \"" + model.id + "\" of engine \"" + engine.id +
                    "\" does not support format \"" + needed +
                    "\" (supports: " + join(model.formats, ", ") + ")";
            hint = "choose a model with the requested format or request format=glb";
            return std::nullopt;
        }
    }
    return resolved(engine, model, format);
}

} // namespace

const UnimateEngineSpec& builtin_unimate_engine() {
    static const UnimateEngineSpec engine = [] {
        UnimateEngineSpec out;
        out.id = kBuiltinUnimateEngineId;
        out.kind = kBuiltinUnimateKind;
        out.protocol = kBuiltinUnimateProtocol;
        out.cancel_generating = true;
        out.lifecycle = false;
        UnimateModelSpec model;
        model.id = kBuiltinUnimateModelId;
        model.formats = {"glb", "fbx", "png"};
        model.vram_estimate_mb = 256;
        model.is_default = true;
        model.max_frames = 60;
        model.fps = 30;
        model.license = kBuiltinUnimateLicense;
        out.models.push_back(std::move(model));
        return out;
    }();
    return engine;
}

std::optional<UnimateFormatSpec> normalize_unimate_request_format(
    const std::string& format) {
    const std::string value = lower_ascii(trim_ascii(format));
    if (value.empty() || value == "glb") {
        return UnimateFormatSpec{"glb", {"glb"}};
    }
    if (value == "glb+fbx" || value == "fbx+glb" || value == "glb,fbx" ||
        value == "fbx,glb" || value == "glb_fbx" || value == "fbx_glb") {
        return UnimateFormatSpec{"glb+fbx", {"glb", "fbx"}};
    }
    return std::nullopt;
}

std::optional<UnimateResolvedJob> resolve_builtin_unimate_job(
    const std::string& format, const std::string& model, std::string& error,
    std::string& error_code, std::string& hint) {
    error.clear();
    error_code.clear();
    hint.clear();

    const auto normalized_format = normalize_unimate_request_format(format);
    if (!normalized_format.has_value()) {
        error_code = "bad_format";
        error = "format \"" + format + "\" is not supported (expected glb or glb+fbx)";
        hint = "format=glb produces GLB and PNG; format=glb+fbx adds FBX";
        return std::nullopt;
    }

    const UnimateEngineSpec& engine = builtin_unimate_engine();
    const std::string requested = trim_ascii(model);
    if (requested.empty()) {
        const UnimateModelSpec* model_spec = default_model(engine);
        if (model_spec == nullptr) {
            error_code = "no_engine";
            error = "no enabled unimate engine";
            hint = "the built-in synthetic engine has no models";
            return std::nullopt;
        }
        return check_format(engine, *model_spec, *normalized_format, error,
                            error_code, hint);
    }

    const auto slash = requested.find('/');
    if (slash != std::string::npos) {
        const std::string engine_id = requested.substr(0, slash);
        const std::string model_id = requested.substr(slash + 1);
        if (engine_id == engine.id) {
            const UnimateModelSpec* model_spec = find_model(engine, model_id);
            if (model_spec == nullptr) {
                error_code = "model_unknown";
                error = "engine \"" + engine.id + "\" has no model \"" + model_id +
                        "\" (models: " + join(model_ids(engine), ", ") + ")";
                hint = "GET /api/unimate/capabilities lists the built-in models";
                return std::nullopt;
            }
            return check_format(engine, *model_spec, *normalized_format, error,
                                error_code, hint);
        }
        error_code = "model_unknown";
        error = "engine \"" + engine_id +
                "\" is not declared or enabled (available: " + engine.id + ")";
        hint = "GET /api/unimate/capabilities lists the built-in engines and models";
        return std::nullopt;
    }

    if (const UnimateModelSpec* model_spec = find_model(engine, requested)) {
        return check_format(engine, *model_spec, *normalized_format, error,
                            error_code, hint);
    }
    if (requested == engine.id) {
        const UnimateModelSpec* model_spec = default_model(engine);
        if (model_spec == nullptr) {
            error_code = "model_unknown";
            error = "engine \"" + engine.id + "\" has no models";
            return std::nullopt;
        }
        return check_format(engine, *model_spec, *normalized_format, error,
                            error_code, hint);
    }

    error_code = "model_unknown";
    error = "model \"" + requested + "\" is unknown (engines: " + engine.id +
            "; models: " + engine.id + "/" + model_ids(engine).front() + ")";
    hint = "GET /api/unimate/capabilities lists the built-in engines and models";
    return std::nullopt;
}

nlohmann::json builtin_unimate_engine_json() {
    using json = nlohmann::json;
    const UnimateEngineSpec& engine = builtin_unimate_engine();
    json models = json::array();
    for (const auto& model : engine.models) {
        json item{
            {"id", model.id},
            {"formats", model.formats},
            {"vramEstimateMb", model.vram_estimate_mb},
        };
        if (model.max_frames > 0) {
            item["maxFrames"] = model.max_frames;
            item["frames"] = model.max_frames;
        }
        if (model.fps > 0) {
            item["fps"] = model.fps;
        }
        if (!model.license.empty()) {
            item["license"] = model.license;
        }
        if (model.is_default) {
            item["default"] = true;
        }
        // Mock models have no weight source; Go installView reports ready.
        item["install"] = json{{"ready", true}};
        models.push_back(std::move(item));
    }
    json engine_json{
        {"id", engine.id},
        {"kind", engine.kind},
        {"protocol", engine.protocol},
        {"status", "ready"},
        {"cancelGenerating", engine.cancel_generating},
        {"lifecycle", engine.lifecycle},
        {"models", std::move(models)},
    };
    return json::array({std::move(engine_json)});
}

nlohmann::json builtin_unimate_formats_json() {
    return nlohmann::json{{kBuiltinUnimateKind, builtin_unimate_formats()}};
}

std::vector<std::string> builtin_unimate_formats() {
    return {"glb", "fbx", "png"};
}

int builtin_unimate_max_vram_estimate_mb() {
    int maximum = 0;
    for (const auto& model : builtin_unimate_engine().models) {
        maximum = std::max(maximum, model.vram_estimate_mb);
    }
    return maximum;
}

} // namespace ol::adapters::unimateworker
