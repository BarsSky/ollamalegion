#pragma once

#include "ol/worker_runtime/http_server.hpp"

#include <nlohmann/json.hpp>

#include <string>
#include <utility>

namespace ol::adapters::unimateworker::detail {

inline ol::worker_runtime::Response json_response(
    boost::beast::http::status status, const nlohmann::json& body) {
    ol::worker_runtime::Response response{status, 11};
    response.set(boost::beast::http::field::content_type,
                 "application/json; charset=utf-8");
    response.body() = body.dump();
    return response;
}

inline ol::worker_runtime::Response ok_json(const nlohmann::json& body) {
    return json_response(boost::beast::http::status::ok, body);
}

// Go unimate error envelope: {"error":{"code":...,"message":...,"hint"?}}
// plus optional refusal fields merged before code/message (Go writeRefusal
// order: fields first, then code/message/hint).
inline ol::worker_runtime::Response error_response(
    int status, std::string code, std::string message, std::string hint = {},
    nlohmann::json fields = nlohmann::json::object()) {
    nlohmann::json error = std::move(fields);
    if (!error.is_object()) {
        error = nlohmann::json::object();
    }
    error["code"] = std::move(code);
    error["message"] = std::move(message);
    if (!hint.empty()) {
        error["hint"] = std::move(hint);
    }
    return json_response(static_cast<boost::beast::http::status>(status),
                         nlohmann::json{{"error", std::move(error)}});
}

} // namespace ol::adapters::unimateworker::detail
