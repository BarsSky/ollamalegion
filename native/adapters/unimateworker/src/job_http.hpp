#pragma once

#include "ol/adapters/unimateworker/unimate_job_service.hpp"
#include "ol/worker_runtime/http_server.hpp"

#include <string>

namespace ol::adapters::unimateworker::detail {

// Router-facing handlers for /api/unimate/jobs and /api/unimate/artifacts.
// They map service results/errors to the genapi envelope and never throw.
ol::worker_runtime::Response handle_jobs_collection(
    UnimateJobService& jobs, const std::string& jobs_base,
    const ol::worker_runtime::Request& request);

ol::worker_runtime::Response handle_job_item_get(
    UnimateJobService& jobs, const std::string& jobs_base,
    const ol::worker_runtime::Request& request);

ol::worker_runtime::Response handle_job_item_delete(
    UnimateJobService& jobs, const std::string& jobs_base,
    const ol::worker_runtime::Request& request);

ol::worker_runtime::Response handle_artifact_get(
    UnimateJobService& jobs, const std::string& artifacts_base,
    const ol::worker_runtime::Request& request);

} // namespace ol::adapters::unimateworker::detail
