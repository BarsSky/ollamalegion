#include "ol/worker_runtime/router.hpp"

#include <boost/beast/core/string_type.hpp>
#include <boost/beast/http/verb.hpp>

#include <stdexcept>
#include <string_view>
#include <utility>

namespace ol::worker_runtime {

namespace http = boost::beast::http;
namespace beast = boost::beast;

namespace {

Response json_error(RouterErrorFormat format, http::status status,
                    const char* code, const char* message) {
    Response response{status, 11};
    if (format == RouterErrorFormat::genapi) {
        response.set(http::field::content_type,
                     "application/json; charset=utf-8");
        response.body() = std::string{"{\"error\":{\"code\":\""} + code +
                          "\",\"message\":\"" + message + "\"}}";
        return response;
    }
    response.set(http::field::content_type, "application/json");
    response.body() = std::string{"{\"error\":\""} + code + "\"}";
    return response;
}

std::string path_of(beast::string_view target) {
    const auto query = target.find('?');
    const auto part = target.substr(0, query);
    return std::string{part.data(), part.size()};
}

} // namespace

void Router::add(http::verb method, std::string path, Handler handler) {
    if (path.empty() || path.front() != '/') {
        throw std::invalid_argument("route path must start with '/'");
    }
    routes_.push_back(Route{method, std::move(path), std::move(handler),
                            StreamHandler{}, AsyncHandler{}, false, false,
                            false});
}

void Router::add_any(std::string path, Handler handler) {
    if (path.empty() || path.front() != '/') {
        throw std::invalid_argument("route path must start with '/'");
    }
    routes_.push_back(Route{http::verb::unknown, std::move(path),
                            std::move(handler), StreamHandler{}, AsyncHandler{},
                            false, false, true});
}

void Router::add_async(http::verb method, std::string path,
                       AsyncHandler handler) {
    if (path.empty() || path.front() != '/') {
        throw std::invalid_argument("async route path must start with '/'");
    }
    routes_.push_back(Route{method, std::move(path), Handler{}, StreamHandler{},
                            std::move(handler), false, true, false});
}

void Router::add_dispatch(http::verb method, std::string path,
                          Dispatcher dispatcher) {
    if (path.empty() || path.front() != '/') {
        throw std::invalid_argument("dispatch route path must start with '/'");
    }
    Route route{method, std::move(path), Handler{}, StreamHandler{},
                AsyncHandler{}, false, false, false};
    route.dispatcher = std::move(dispatcher);
    route.dispatch = true;
    routes_.push_back(std::move(route));
}

void Router::add_stream(http::verb method, std::string path, StreamHandler handler) {
    if (path.empty() || path.front() != '/') {
        throw std::invalid_argument("stream route path must start with '/'");
    }
    routes_.push_back(
        Route{method, std::move(path), Handler{}, std::move(handler),
              AsyncHandler{}, true, false, false});
}

void Router::add_prefix(http::verb method, std::string prefix, Handler handler) {
    if (prefix.empty() || prefix.front() != '/') {
        throw std::invalid_argument("route prefix must start with '/'");
    }
    prefix_routes_.push_back(Route{method, std::move(prefix), std::move(handler),
                                   StreamHandler{}, AsyncHandler{}, false, false,
                                   false});
}

void Router::add_prefix_stream(http::verb method, std::string prefix,
                               StreamHandler handler) {
    if (prefix.empty() || prefix.front() != '/') {
        throw std::invalid_argument("stream route prefix must start with '/'");
    }
    prefix_routes_.push_back(
        Route{method, std::move(prefix), Handler{}, std::move(handler),
              AsyncHandler{}, true, false, false});
}

void Router::get(std::string path, Handler handler) {
    add(http::verb::get, std::move(path), std::move(handler));
}

void Router::post(std::string path, Handler handler) {
    add(http::verb::post, std::move(path), std::move(handler));
}

void Router::stream_get(std::string path, StreamHandler handler) {
    add_stream(http::verb::get, std::move(path), std::move(handler));
}

void Router::set_not_found(Handler handler) {
    not_found_ = std::move(handler);
}

void Router::set_error_format(RouterErrorFormat format) {
    error_format_ = format;
}

DispatchResult Router::dispatch(const Request& request) const {
    auto invoke = [](const Route& route, const Request& req) -> DispatchResult {
        if (route.dispatch) {
            return route.dispatcher(req);
        }
        if (route.async) {
            return route.async_handler(req);
        }
        if (route.stream) {
            return route.stream_handler(req);
        }
        return route.handler(req);
    };

    const std::string path = path_of(request.target());
    bool exact_path_matched = false;
    std::string exact_allow;

    for (const auto& route : routes_) {
        if (route.path != path) {
            continue;
        }
        exact_path_matched = true;
        if (route.any_method) {
            return invoke(route, request);
        }
        if (!exact_allow.empty()) {
            exact_allow += ", ";
        }
        const auto method = http::to_string(route.method);
        exact_allow.append(method.data(), method.size());
        if (route.method == request.method()) {
            return invoke(route, request);
        }
    }

    const Route* best_prefix = nullptr;
    std::size_t best_prefix_length = 0;
    std::string prefix_allow;
    bool prefix_path_matched = false;
    for (const auto& route : prefix_routes_) {
        if (path.compare(0, route.path.size(), route.path) != 0) {
            continue;
        }
        prefix_path_matched = true;
        if (!prefix_allow.empty()) {
            prefix_allow += ", ";
        }
        const auto method = http::to_string(route.method);
        prefix_allow.append(method.data(), method.size());
        if (route.method == request.method() && route.path.size() > best_prefix_length) {
            best_prefix = &route;
            best_prefix_length = route.path.size();
        }
    }

    if (best_prefix != nullptr) {
        return invoke(*best_prefix, request);
    }

    if (exact_path_matched || prefix_path_matched) {
        Response response = json_error(
            error_format_, http::status::method_not_allowed,
            "method_not_allowed", "метод не поддержан");
        response.set(http::field::allow,
                     exact_path_matched ? exact_allow : prefix_allow);
        return response;
    }

    if (not_found_) {
        return not_found_(request);
    }
    return json_error(error_format_, http::status::not_found, "not_found",
                      "неизвестный путь");
}

Response Router::handle(const Request& request) const {
    DispatchResult result = dispatch(request);
    if (auto* response = std::get_if<Response>(&result)) {
        return std::move(*response);
    }
    throw std::logic_error(
        "Router::handle called for a dispatch/streaming/async route; use Router::dispatch");
}

} // namespace ol::worker_runtime
