#pragma once

namespace ol::adapters::sdworker {

// Model lifecycle states mirrored from the Go image worker
// (internal/sdbackend/models.go). With no probe/engine attached, the adapter
// reports "not_loaded".
inline constexpr char kStateNotLoaded[] = "not_loaded";
inline constexpr char kStateLoading[] = "loading";
inline constexpr char kStateLoaded[] = "loaded";
inline constexpr char kStateError[] = "error";

} // namespace ol::adapters::sdworker
