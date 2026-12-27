#pragma once

#include <nlohmann/json.hpp>

#include <optional>
#include <string>
#include <vector>

namespace ol::adapters::unimateworker {

// The built-in synthetic UniMate engine from internal/unimate/builtinCatalog
// and config/unimate-catalog.json. There is no external engine catalog, HTTP
// engine client, model/HF store or admin surface in this increment.
inline constexpr char kBuiltinUnimateEngineId[] = "mock-unimate";
inline constexpr char kBuiltinUnimateModelId[] = "mock-walk";
inline constexpr char kBuiltinUnimateKind[] = "motion";
inline constexpr char kBuiltinUnimateProtocol[] = "builtin_mock";
inline constexpr char kBuiltinUnimateSource[] = "builtin";
inline constexpr char kBuiltinUnimateLicense[] = "MIT (mock)";

struct UnimateModelSpec {
    std::string id;
    std::vector<std::string> formats;
    int vram_estimate_mb = 0;
    bool is_default = false;
    int max_frames = 0;
    int fps = 0;
    std::string license;
};

struct UnimateEngineSpec {
    std::string id;
    std::string kind;
    std::string protocol;
    bool cancel_generating = true;
    bool lifecycle = false;
    std::vector<UnimateModelSpec> models;
};

// Normalized form of the request format (Go NormalizeRequestFormat).
struct UnimateFormatSpec {
    std::string name;                  // "glb" | "glb+fbx"
    std::vector<std::string> formats;  // required artifact formats
};

struct UnimateResolvedJob {
    std::string engine_id;
    std::string model_id;
    std::string format;
    std::vector<std::string> needed_formats;
};

const UnimateEngineSpec& builtin_unimate_engine();

// Mirrors Go NormalizeRequestFormat: "", "glb" => glb; the known glb+fbx
// aliases => glb+fbx; anything else => nullopt.
std::optional<UnimateFormatSpec> normalize_unimate_request_format(
    const std::string& format);

// Mirrors the built-in subset of Registry.Resolve: "", engine/model, bare
// model id or bare engine id. On failure fills error, error_code and hint.
std::optional<UnimateResolvedJob> resolve_builtin_unimate_job(
    const std::string& format, const std::string& model, std::string& error,
    std::string& error_code, std::string& hint);

// Go Registry.Capabilities().engines shape for the built-in engine.
nlohmann::json builtin_unimate_engine_json();
nlohmann::json builtin_unimate_formats_json();
std::vector<std::string> builtin_unimate_formats();
int builtin_unimate_max_vram_estimate_mb();

} // namespace ol::adapters::unimateworker
