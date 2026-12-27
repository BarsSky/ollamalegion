#pragma once

#include <nlohmann/json.hpp>

#include <optional>
#include <string>
#include <vector>

namespace ol::adapters::mediaworker {

// Built-in synthetic media engines: the production default when no external
// engine catalog is configured. There is no external catalog, HTTP engine
// client, HF source or admin surface in this increment.
inline constexpr char kBuiltinSource[] = "builtin";
inline constexpr char kBuiltinProtocol[] = "builtin_mock";
inline constexpr char kAudioKind[] = "audio";
inline constexpr char kMeshKind[] = "mesh";
inline constexpr char kWavFormat[] = "wav";
inline constexpr char kGlbFormat[] = "glb";

struct MediaModelSpec {
    std::string id;
    std::vector<std::string> formats;
    int vram_estimate_mb = 0;
    // Go ModelSpec.Steps. Kept for contract parity; built-in models use 0 so
    // the service's mock_steps default applies.
    int steps = 0;
    bool is_default = false;
};

struct MediaEngineSpec {
    std::string id;
    std::string kind;
    std::string protocol;
    bool cancel_generating = true;
    std::vector<MediaModelSpec> models;
};

struct MediaResolvedJob {
    std::string engine_id;
    std::string model_id;
    std::string kind;
    // Canonical artifact format (wav/glb, or flac/mp3/obj/stl for a future
    // engine; built-in engines only advertise wav/glb).
    std::string format;
    int default_steps = 0;

    std::string model_ref() const {
        return engine_id + "/" + model_id;
    }
};

const std::vector<MediaEngineSpec>& builtin_media_engines();

// Normalize a client format the same way mediaengine.NormalizeFormat does:
// ""/"audio" => wav, "mesh"/"3d" => glb; unsupported => nullopt.
std::optional<std::string> normalize_media_format(const std::string& format);

// Media kind (audio|mesh) for a raw or canonical format, or "" if unsupported.
std::string media_kind_of_format(const std::string& format);

// All format names in the Go kindFormats table, used in error messages.
std::vector<std::string> media_supported_formats();

// Resolve a request with Go mediaengine.Registry.Resolve precedence:
// format selects the kind; a non-empty model may be "engine/model", a bare
// model id, or a bare engine id (its default model); an empty model selects
// the first engine/model of the format's kind. On failure returns nullopt and
// fills error with an explicit reason.
std::optional<MediaResolvedJob> resolve_builtin_media_job(
    const std::string& format,
    const std::string& model,
    std::string& error);

// Go mediaengine.Registry.Capabilities shape for the built-in engines.
nlohmann::json builtin_media_engines_json();
nlohmann::json media_kind_formats_json();

// Unique formats of enabled built-in models (limits.formats): wav, glb.
std::vector<std::string> builtin_media_enabled_formats();

// Maximum vramMb over enabled built-in models (limits.vramEstimateMb): 512.
int builtin_media_max_vram_estimate_mb();

} // namespace ol::adapters::mediaworker
