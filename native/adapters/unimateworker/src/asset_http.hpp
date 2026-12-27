#pragma once

#include "ol/adapters/unimateworker/asset_store.hpp"
#include "ol/worker_runtime/http_server.hpp"

#include <string>

namespace ol::adapters::unimateworker::detail {

// Router-facing handlers for the /api/unimate/assets surface. Every handler
// maps store errors to the Go unimate error envelope and never throws.
ol::worker_runtime::Response handle_assets_collection(
    UnimateAssetStore& store, const ol::worker_runtime::Request& request);

ol::worker_runtime::Response handle_assets_get(
    UnimateAssetStore& store, const std::string& assets_base,
    const ol::worker_runtime::Request& request);

ol::worker_runtime::Response handle_assets_head(
    UnimateAssetStore& store, const std::string& assets_base,
    const ol::worker_runtime::Request& request);

ol::worker_runtime::Response handle_assets_post(
    UnimateAssetStore& store, const std::string& assets_base,
    const ol::worker_runtime::Request& request);

ol::worker_runtime::Response handle_assets_delete(
    UnimateAssetStore& store, const std::string& assets_base,
    const ol::worker_runtime::Request& request);

} // namespace ol::adapters::unimateworker::detail
