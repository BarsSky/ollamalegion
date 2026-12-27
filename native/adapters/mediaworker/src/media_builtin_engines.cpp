#include "ol/adapters/mediaworker/media_builtin_engines.hpp"

#include <algorithm>
#include <cctype>
#include <string_view>
#include <utility>

namespace ol::adapters::mediaworker {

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

std::string join(const std::vector<std::string>& items, const std::string& separator) {
    std::string out;
    for (const auto& item : items) {
        if (!out.empty()) {
            out += separator;
        }
        out += item;
    }
    return out;
}

const std::vector<std::pair<std::string, std::vector<std::string>>>& kind_formats() {
    static const std::vector<std::pair<std::string, std::vector<std::string>>> table = {
        {kAudioKind, {"wav", "flac", "mp3"}},
        {kMeshKind, {"glb", "obj", "stl"}},
    };
    return table;
}

const MediaEngineSpec* find_engine(const std::string& id) {
    for (const auto& engine : builtin_media_engines()) {
        if (engine.id == id) {
            return &engine;
        }
    }
    return nullptr;
}

const MediaModelSpec* find_model(const MediaEngineSpec& engine, const std::string& id) {
    for (const auto& model : engine.models) {
        if (model.id == id) {
            return &model;
        }
    }
    return nullptr;
}

const MediaModelSpec* default_model(const MediaEngineSpec& engine) {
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

std::vector<std::string> model_ids(const MediaEngineSpec& engine) {
    std::vector<std::string> out;
    out.reserve(engine.models.size());
    for (const auto& model : engine.models) {
        out.push_back(model.id);
    }
    return out;
}

std::vector<std::string> engine_ids_for_kind(const std::string& kind) {
    std::vector<std::string> out;
    for (const auto& engine : builtin_media_engines()) {
        if (engine.kind == kind) {
            out.push_back(engine.id);
        }
    }
    return out;
}

std::vector<std::string> known_models_for_kind(const std::string& kind) {
    std::vector<std::string> out;
    for (const auto& engine : builtin_media_engines()) {
        if (engine.kind != kind) {
            continue;
        }
        for (const auto& model : engine.models) {
            out.push_back(engine.id + "/" + model.id);
        }
    }
    std::sort(out.begin(), out.end());
    return out;
}

bool model_supports_format(const MediaModelSpec& model, const std::string& format) {
    return std::find(model.formats.begin(), model.formats.end(), format) !=
           model.formats.end();
}

std::string format_unsupported_error(const MediaEngineSpec& engine,
                                     const MediaModelSpec& model,
                                     const std::string& format) {
    return "model \"" + model.id + "\" of engine \"" + engine.id +
           "\" does not support format \"" + format + "\" (supports: " +
           join(model.formats, ", ") + ")";
}

std::string engine_kind_mismatch_error(const std::string& engine_id,
                                       const std::string& engine_kind,
                                       const std::string& format,
                                       const std::string& required_kind) {
    return "engine \"" + engine_id + "\" has kind \"" + engine_kind +
           "\", but format \"" + format + "\" requires kind \"" +
           required_kind + "\"";
}

std::optional<MediaResolvedJob> resolved(const MediaEngineSpec& engine,
                                         const MediaModelSpec& model,
                                         const std::string& format) {
    MediaResolvedJob result;
    result.engine_id = engine.id;
    result.model_id = model.id;
    result.kind = engine.kind;
    result.format = format;
    result.default_steps = model.steps;
    return result;
}

} // namespace

const std::vector<MediaEngineSpec>& builtin_media_engines() {
    // Mirrors mediaengine.builtinCatalog(): two engines, one per kind. Keeping
    // them separate is the Go contract: a real engine has one kind, and a mock
    // that "does everything" would hide that distinction.
    static const std::vector<MediaEngineSpec> engines = [] {
        std::vector<MediaEngineSpec> out;

        MediaEngineSpec audio;
        audio.id = "mock-audio";
        audio.kind = kAudioKind;
        audio.protocol = kBuiltinProtocol;
        audio.cancel_generating = true;
        audio.models.push_back(MediaModelSpec{
            "mock-tone", {"wav"}, 512, 0, true});
        out.push_back(std::move(audio));

        MediaEngineSpec mesh;
        mesh.id = "mock-mesh";
        mesh.kind = kMeshKind;
        mesh.protocol = kBuiltinProtocol;
        mesh.cancel_generating = true;
        mesh.models.push_back(MediaModelSpec{
            "mock-cube", {"glb"}, 512, 0, true});
        out.push_back(std::move(mesh));

        return out;
    }();
    return engines;
}

std::optional<std::string> normalize_media_format(const std::string& format) {
    if (format.empty() || format == "wav" || format == "audio") {
        return std::string{"wav"};
    }
    if (format == "flac") {
        return std::string{"flac"};
    }
    if (format == "mp3") {
        return std::string{"mp3"};
    }
    if (format == "glb" || format == "mesh" || format == "3d") {
        return std::string{"glb"};
    }
    if (format == "obj") {
        return std::string{"obj"};
    }
    if (format == "stl") {
        return std::string{"stl"};
    }
    return std::nullopt;
}

std::string media_kind_of_format(const std::string& format) {
    if (format == "wav" || format == "flac" || format == "mp3" ||
        format == "audio") {
        return std::string{kAudioKind};
    }
    if (format == "glb" || format == "obj" || format == "stl" ||
        format == "mesh" || format == "3d") {
        return std::string{kMeshKind};
    }
    return {};
}

std::vector<std::string> media_supported_formats() {
    std::vector<std::string> out;
    for (const auto& item : kind_formats()) {
        out.insert(out.end(), item.second.begin(), item.second.end());
    }
    return out;
}

std::optional<MediaResolvedJob> resolve_builtin_media_job(
    const std::string& format,
    const std::string& model,
    std::string& error) {
    error.clear();
    const std::string requested_format = trim_ascii(format);
    const std::string requested_model = trim_ascii(model);

    const auto canonical = normalize_media_format(requested_format);
    if (!canonical) {
        error = "unsupported format \"" + requested_format + "\" (supported: " +
                join(media_supported_formats(), "|") + ")";
        return std::nullopt;
    }
    const std::string kind = media_kind_of_format(*canonical);
    if (kind.empty()) {
        error = "unsupported format \"" + requested_format + "\"";
        return std::nullopt;
    }

    if (!requested_model.empty()) {
        const auto slash = requested_model.find('/');
        if (slash != std::string::npos) {
            const std::string engine_id = requested_model.substr(0, slash);
            const std::string model_id = requested_model.substr(slash + 1);
            if (const MediaEngineSpec* engine = find_engine(engine_id)) {
                if (engine->kind != kind) {
                    error = engine_kind_mismatch_error(
                        engine->id, engine->kind, *canonical, kind);
                    return std::nullopt;
                }
                const MediaModelSpec* model_spec = find_model(*engine, model_id);
                if (!model_spec) {
                    error = "engine \"" + engine->id + "\" has no model \"" +
                            model_id + "\" (models: " +
                            join(model_ids(*engine), ", ") + ")";
                    return std::nullopt;
                }
                if (!model_supports_format(*model_spec, *canonical)) {
                    error = format_unsupported_error(*engine, *model_spec, *canonical);
                    return std::nullopt;
                }
                return resolved(*engine, *model_spec, *canonical);
            }
            // Unknown engine prefix falls through, exactly like Go: "foo/bar"
            // is then treated as a bare model id and finally reported unknown.
        }

        for (const auto& engine : builtin_media_engines()) {
            if (engine.kind != kind) {
                continue;
            }
            if (const MediaModelSpec* model_spec = find_model(engine, requested_model)) {
                if (!model_supports_format(*model_spec, *canonical)) {
                    error = format_unsupported_error(engine, *model_spec, *canonical);
                    return std::nullopt;
                }
                return resolved(engine, *model_spec, *canonical);
            }
        }

        if (const MediaEngineSpec* engine = find_engine(requested_model)) {
            if (engine->kind != kind) {
                error = engine_kind_mismatch_error(
                    engine->id, engine->kind, *canonical, kind);
                return std::nullopt;
            }
            const MediaModelSpec* model_spec = default_model(*engine);
            if (!model_spec) {
                error = "engine \"" + engine->id + "\" has no models";
                return std::nullopt;
            }
            if (!model_supports_format(*model_spec, *canonical)) {
                error = format_unsupported_error(*engine, *model_spec, *canonical);
                return std::nullopt;
            }
            return resolved(*engine, *model_spec, *canonical);
        }

        error = "unknown model \"" + requested_model + "\" (engines: " +
                join(engine_ids_for_kind(kind), ", ") + "; models: " +
                join(known_models_for_kind(kind), ", ") + ")";
        return std::nullopt;
    }

    for (const auto& engine : builtin_media_engines()) {
        if (engine.kind != kind) {
            continue;
        }
        const MediaModelSpec* model_spec = default_model(engine);
        if (!model_spec) {
            continue;
        }
        if (!model_supports_format(*model_spec, *canonical)) {
            continue;
        }
        return resolved(engine, *model_spec, *canonical);
    }

    error = "no engine of kind \"" + kind + "\" supports format \"" +
            *canonical + "\" (models: " + join(known_models_for_kind(kind), ", ") +
            ")";
    return std::nullopt;
}

nlohmann::json builtin_media_engines_json() {
    using json = nlohmann::json;
    json engines = json::array();
    for (const auto& engine : builtin_media_engines()) {
        json models = json::array();
        for (const auto& model : engine.models) {
            json item{
                {"id", model.id},
                {"formats", model.formats},
                {"vramEstimateMb", model.vram_estimate_mb},
            };
            if (model.steps > 0) {
                item["steps"] = model.steps;
            }
            if (model.is_default) {
                item["default"] = true;
            }
            models.push_back(std::move(item));
        }
        json item{
            {"id", engine.id},
            {"kind", engine.kind},
            {"protocol", engine.protocol},
            {"status", "ready"},
            {"cancelGenerating", engine.cancel_generating},
            {"models", std::move(models)},
        };
        engines.push_back(std::move(item));
    }
    return engines;
}

nlohmann::json media_kind_formats_json() {
    nlohmann::json formats = nlohmann::json::object();
    for (const auto& item : kind_formats()) {
        formats[item.first] = item.second;
    }
    return formats;
}

std::vector<std::string> builtin_media_enabled_formats() {
    std::vector<std::string> out;
    for (const auto& engine : builtin_media_engines()) {
        for (const auto& model : engine.models) {
            for (const auto& format : model.formats) {
                if (std::find(out.begin(), out.end(), format) == out.end()) {
                    out.push_back(format);
                }
            }
        }
    }
    return out;
}

int builtin_media_max_vram_estimate_mb() {
    int maximum = 0;
    for (const auto& engine : builtin_media_engines()) {
        for (const auto& model : engine.models) {
            maximum = std::max(maximum, model.vram_estimate_mb);
        }
    }
    return maximum;
}

} // namespace ol::adapters::mediaworker
