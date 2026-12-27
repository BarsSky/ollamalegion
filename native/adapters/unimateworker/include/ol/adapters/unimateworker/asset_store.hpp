#pragma once

#include <nlohmann/json.hpp>

#include <chrono>
#include <cstdint>
#include <filesystem>
#include <map>
#include <mutex>
#include <optional>
#include <stdexcept>
#include <string>
#include <string_view>
#include <vector>

namespace ol::adapters::unimateworker {

// Asset status names from internal/unimate/assets.go.
inline constexpr char kAssetUploaded[] = "uploaded";
inline constexpr char kAssetPreprocessing[] = "preprocessing";
inline constexpr char kAssetPreprocessed[] = "preprocessed";
inline constexpr char kAssetFailed[] = "failed";

// Go defaults: internal/unimate/catalog.go DefaultMaxAssetMB (150) and
// DefaultAssetCountLimit (32), and cmd/unimateworker's --assets-dir default.
inline constexpr char kDefaultAssetsDir[] = "./data/unimate-assets";
inline constexpr std::int64_t kDefaultMaxAssetBytes = 150LL * 1024 * 1024;
inline constexpr std::size_t kDefaultAssetCountLimit = 32;

// Mirror of the Go multipart MaxBytesReader overhead (assets_http.go): the
// whole multipart body may exceed the file limit by up to 4 MiB.
inline constexpr std::uint64_t kMultipartOverheadBytes = 4ULL * 1024 * 1024;

// The built-in synthetic engine id from config/unimate-catalog.json. Only this
// id (or an omitted engine field) is accepted in this increment; external
// engine catalog ids are intentionally unknown.
inline constexpr char kMockEngineId[] = "mock-unimate";

struct UnimateAssetStoreConfig {
    std::string assets_dir = kDefaultAssetsDir;
    // Per-file and count limits. Non-positive values fall back to the Go
    // defaults above.
    std::int64_t max_bytes = kDefaultMaxAssetBytes;
    std::size_t max_assets = kDefaultAssetCountLimit;
    // Synthetic-only knob: delays the built-in mock preprocess after the asset
    // enters "preprocessing". Used to observe/verify the busy state; zero in
    // normal operation.
    std::chrono::milliseconds mock_preprocess_delay{0};
};

// Error object stored in an asset card (Go AssetError).
struct UnimateAssetFailure {
    std::string code;
    std::string message;
};

// Asset card visible through the API and persisted as asset.json. Field names
// follow internal/unimate/assets.go Asset.
struct UnimateAsset {
    std::string id;
    std::string name;
    std::string format;
    std::string status;
    std::int64_t joints = 0;
    std::string face_pair;
    std::string created_at;
    std::string updated_at;
    std::int64_t bytes = 0;
    std::string upload_name;
    std::optional<UnimateAssetFailure> error;
    nlohmann::json summary = nlohmann::json::object();
    // Computed from preview.png/summary.json presence; never persisted.
    std::map<std::string, std::string> files;
    std::string rig_name;
};

// API JSON form of a card, including the computed preview/summary file links.
nlohmann::json asset_json(const UnimateAsset& asset);

// Go internal/unimate.SafeName, shared by asset and artifact naming.
std::string unimate_safe_name(std::string_view value);

struct UnimatePreprocessOptions {
    // Go PreprocessOptions.Annotation is map[string]any; null/absent means no
    // annotation, an empty object is still a supplied annotation.
    std::optional<nlohmann::json> annotation;
    std::string face_r;
    std::string face_l;
    std::string engine;
    // Parsed for Go compatibility; the built-in mock has no reviewer mode.
    bool no_review = true;
};

// Store error mapped to the Go unimate error envelope:
// {"error":{"code":...,"message":...,"hint"?}}.
class UnimateAssetError final : public std::runtime_error {
public:
    UnimateAssetError(int status, std::string code, std::string message,
                      std::string hint = {});

    int status() const noexcept;
    const std::string& code() const noexcept;
    const std::string& hint() const noexcept;

private:
    int status_;
    std::string code_;
    std::string hint_;
};

// Module-owned rig asset store. Mirrors the on-disk contract of Go
// internal/unimate.AssetStore: <assets_dir>/<id>/asset.json plus upload.<ext>,
// cond.npy, <rigName>.glb, preview.png and summary.json. The built-in mock
// preprocess is the only preprocessor in this increment.
class UnimateAssetStore {
public:
    explicit UnimateAssetStore(UnimateAssetStoreConfig config = {});
    ~UnimateAssetStore();

    UnimateAssetStore(const UnimateAssetStore&) = delete;
    UnimateAssetStore& operator=(const UnimateAssetStore&) = delete;

    // Creates/opens the asset directory, restores persisted cards and turns an
    // interrupted "preprocessing" card into "failed" with code "interrupted".
    // Throws std::runtime_error if the directory cannot be opened. Idempotent
    // while started; after stop() the store cannot be restarted.
    void start();
    // Idempotent no-throw lifecycle hook. The store has no background threads;
    // already-started requests finish normally, new requests get 503.
    void stop() noexcept;
    bool started() const;

    // Newest first, matching Go AssetStore.List.
    std::vector<UnimateAsset> list() const;
    std::optional<UnimateAsset> get(const std::string& id) const;
    // Throws UnimateAssetError with the Go status/code mapping:
    // 400 bad_asset, 409 assets_limit, 413 asset_too_large, 500 upload_failed.
    UnimateAsset upload(std::string filename, std::string_view data);
    // 404 asset_not_found / 409 asset_busy / 500 delete_failed.
    void remove(const std::string& id);
    // Validation/request errors throw UnimateAssetError. A failure after the
    // asset entered "preprocessing" is returned as a failed card (HTTP 200),
    // matching the Go asset API.
    UnimateAsset preprocess(const std::string& id,
                            const UnimatePreprocessOptions& options);
    // Only preview.png and summary.json for an existing asset.
    std::optional<std::filesystem::path> asset_file(const std::string& id,
                                                    std::string_view name) const;
    // Asset directory (Go AssetStore.Dir) for module-internal engine use. The
    // job service reads the canonical rig GLB from here; it is never exposed
    // through the HTTP API.
    std::filesystem::path dir(const std::string& id) const;

    const UnimateAssetStoreConfig& config() const noexcept;
    std::filesystem::path root() const;
    std::size_t count() const;
    std::int64_t max_bytes() const noexcept;
    std::size_t max_assets() const noexcept;

private:
    void ensure_started_locked() const;
    std::filesystem::path asset_dir(const std::string& id) const;
    std::string new_id_locked(const std::string& name) const;
    void load_locked();
    bool save_locked(const UnimateAsset& asset) const;
    UnimateAsset present(UnimateAsset asset) const;
    std::optional<UnimateAsset> find_locked(const std::string& id) const;
    UnimateAsset finish_failed(const std::string& id, const std::string& code,
                               const std::string& message);
    UnimateAsset finish_success(const std::string& id,
                                const nlohmann::json& filtered_summary,
                                const std::string& rig_name, std::int64_t joints,
                                const std::string& face_pair);

    UnimateAssetStoreConfig config_;
    std::filesystem::path root_;
    mutable std::mutex mutex_;
    std::map<std::string, UnimateAsset> assets_;
    std::vector<std::string> order_;
    std::size_t pending_ = 0;
    bool started_ = false;
    bool stopped_ = false;
};

} // namespace ol::adapters::unimateworker
