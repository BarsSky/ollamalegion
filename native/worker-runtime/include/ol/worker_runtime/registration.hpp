#pragma once

#include <nlohmann/json.hpp>

#include <chrono>
#include <cstdint>
#include <string>
#include <vector>

namespace ol::worker_runtime {

// Common auto-registration payload for POST /api/v1/backends. Worker-specific
// fields (for example imagePort/mediaPort/unimatePort or identity fields) go
// through extra. The common layer does not know model/engine semantics.
struct BackendRegistration {
    std::string id;
    std::string name;
    std::string host;
    std::uint16_t port = 0;
    std::string port_field;
    std::string backend_type;
    std::string api_style = "openai-compatible";
    std::vector<std::string> labels{"auto-registered"};
    nlohmann::json extra = nlohmann::json::object();
};

struct RegistrationEndpoint {
    // http://host[:port][/path]; TLS is not part of this increment.
    std::string base_url;
    std::string api_token;
    // Client deadline for connect/write/read.
    std::chrono::milliseconds timeout{5000};
};

struct RegistrationResult {
    bool done = false;  // 200/201/409: balancer already has the record.
    int http_status = 0;
    std::string error;
};

nlohmann::json build_registration_payload(const BackendRegistration& registration);

// Synchronous POST. Intended for registration/retry from a worker's
// background task, not for serving requests on the HTTP io_context.
RegistrationResult register_backend(const RegistrationEndpoint& endpoint,
                                    const BackendRegistration& registration);

} // namespace ol::worker_runtime
