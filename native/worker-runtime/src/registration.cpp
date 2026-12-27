#include "ol/worker_runtime/registration.hpp"

#include "ol/worker_runtime/http_client.hpp"

#include <utility>

namespace ol::worker_runtime {

nlohmann::json build_registration_payload(const BackendRegistration& registration) {
    nlohmann::json payload = registration.extra.is_object()
        ? registration.extra
        : nlohmann::json::object();

    payload["id"] = registration.id;
    payload["name"] = registration.name;
    payload["host"] = registration.host;

    if (!registration.port_field.empty()) {
        payload[registration.port_field] = registration.port;
    }
    if (!registration.backend_type.empty()) {
        payload["backendType"] = registration.backend_type;
    }
    if (!registration.api_style.empty()) {
        payload["apiStyle"] = registration.api_style;
    }
    if (!registration.labels.empty()) {
        payload["labels"] = registration.labels;
    }
    return payload;
}

RegistrationResult register_backend(const RegistrationEndpoint& endpoint,
                                    const BackendRegistration& registration) {
    RegistrationResult result;

    std::string base_url = endpoint.base_url;
    while (!base_url.empty() && base_url.back() == '/') {
        base_url.pop_back();
    }
    base_url += "/api/v1/backends";

    const nlohmann::json payload = build_registration_payload(registration);
    HttpRequest request;
    request.method = boost::beast::http::verb::post;
    request.url = std::move(base_url);
    request.timeout = endpoint.timeout;
    request.headers.emplace_back("Content-Type", "application/json");
    if (!endpoint.api_token.empty()) {
        request.headers.emplace_back("X-API-Token", endpoint.api_token);
    }
    request.body = payload.dump();

    const HttpResponse response = HttpClient::send(request);
    if (!response.ok) {
        result.error = response.error;
        return result;
    }
    result.http_status = response.status;
    if (response.status == 200 || response.status == 201 || response.status == 409) {
        result.done = true;
        return result;
    }
    result.error = "balancer returned HTTP " + std::to_string(result.http_status);
    return result;
}

} // namespace ol::worker_runtime
