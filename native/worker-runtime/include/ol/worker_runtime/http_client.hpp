#pragma once

#include <boost/beast/http/verb.hpp>

#include <chrono>
#include <string>
#include <utility>
#include <vector>

namespace ol::worker_runtime {

struct HttpRequest {
    boost::beast::http::verb method = boost::beast::http::verb::get;
    // http://host[:port][/path][?query]; TLS is not part of this increment.
    std::string url;
    std::vector<std::pair<std::string, std::string>> headers;
    std::string body;
    // Total connect/write/read deadline. Synchronous DNS resolution happens
    // before the deadline starts. Zero or negative disables the deadline.
    std::chrono::milliseconds timeout{5000};
};

struct HttpResponse {
    // true when the HTTP exchange completed and response headers were parsed;
    // 4xx/5xx statuses still set ok=true and report status.
    bool ok = false;
    int status = 0;
    std::string body;
    std::vector<std::pair<std::string, std::string>> headers;
    std::string error;
};

// Synchronous HTTP/1.1 client. Intended for registration, engine-job polling
// and management calls from worker background tasks. Serving request-path
// traffic stays on the async server.
class HttpClient {
public:
    static HttpResponse send(const HttpRequest& request);
};

} // namespace ol::worker_runtime
