#pragma once

#include "ol/worker_runtime/http_server.hpp"

#include <boost/beast/http.hpp>

#include <functional>
#include <string>
#include <vector>

namespace ol::worker_runtime {

using StreamHandler = std::function<StreamResponse(const Request&)>;

// Error bodies for unmatched paths/methods. Genapi workers use the nested
// envelope; cppworker-style surfaces keep the compact one.
enum class RouterErrorFormat {
    compact,
    genapi,
};

// Exact-path router for the common worker runtime. Query strings are ignored
// for matching; the handler still receives the original target.
class Router {
public:
    void add(boost::beast::http::verb method, std::string path, Handler handler);
    // Genapi-style endpoint that accepts every HTTP method (for example
    // /health, /api/version and capabilities). Exact path only.
    void add_any(std::string path, Handler handler);
    // Handler whose Response is produced asynchronously on another thread.
    void add_async(boost::beast::http::verb method, std::string path,
                   AsyncHandler handler);
    // A route is free to choose Response, StreamResponse or AsyncResponse for
    // each request (for example a streaming flag in the JSON body).
    void add_dispatch(boost::beast::http::verb method, std::string path,
                      Dispatcher dispatcher);
    void add_stream(boost::beast::http::verb method, std::string path,
                    StreamHandler handler);
    // Longest-prefix routes are tried after an exact method/path match. The
    // handler receives the full original target and extracts any suffix.
    void add_prefix(boost::beast::http::verb method, std::string prefix, Handler handler);
    void add_prefix_stream(boost::beast::http::verb method, std::string prefix,
                           StreamHandler handler);
    void get(std::string path, Handler handler);
    void post(std::string path, Handler handler);
    void stream_get(std::string path, StreamHandler handler);

    // Fallback for an unknown path. If unset, returns JSON 404 in the
    // configured error format.
    void set_not_found(Handler handler);
    // Selects the 404/405 envelope. Does not affect adapter-owned 401 bodies.
    void set_error_format(RouterErrorFormat format);

    // Streaming-capable dispatch used by WorkerRuntime.
    DispatchResult dispatch(const Request& request) const;
    // Compatibility view for callers that only register regular handlers.
    Response handle(const Request& request) const;

    // Number of exact method/path routes registered so far (diagnostics/tests).
    std::size_t route_count() const {
        return routes_.size() + prefix_routes_.size();
    }

private:
    struct Route {
        boost::beast::http::verb method;
        std::string path;
        Handler handler;
        StreamHandler stream_handler;
        AsyncHandler async_handler;
        bool stream = false;
        bool async = false;
        bool any_method = false;
        Dispatcher dispatcher;
        bool dispatch = false;
    };

    std::vector<Route> routes_;
    std::vector<Route> prefix_routes_;
    Handler not_found_;
    RouterErrorFormat error_format_ = RouterErrorFormat::compact;
};

} // namespace ol::worker_runtime
