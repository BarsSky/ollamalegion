#pragma once

#include "ol/worker_runtime/job_store.hpp"

#include <string>

namespace ol::adapters::mediaworker {

struct MediaArtifactResult {
    bool ok = false;
    ol::worker_runtime::Artifact artifact;
    std::string error;
};

// Minimal artifacts ported from internal/genartifact. They prove the container
// format and the artifact path contract; they are not real generators.
MediaArtifactResult write_media_wav(const std::string& dir, const std::string& name);
MediaArtifactResult write_media_glb(const std::string& dir, const std::string& name);

// Explicit content type for artifact download: audio/wav, model/gltf-binary.
std::string media_artifact_content_type(const std::string& format);

} // namespace ol::adapters::mediaworker
