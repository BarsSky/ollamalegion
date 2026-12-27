#pragma once

#include "ol/worker_runtime/router.hpp"

#include <string>

namespace ol::worker_runtime {

// API token handling compatible with the Go workers. The two worker families
// use different header precedence:
//   - cppworker: Authorization: Bearer before X-API-Token;
//   - genapi workers (media/unimate/trainer): X-API-Token before Bearer.
enum class ApiAuthOrder {
    bearer_first,
    x_api_token_first,
};

// genapi returns a nested error envelope; cppworker-style surfaces use the
// compact one. The 401 status is the same.
enum class UnauthorizedFormat {
    generic,
    genapi,
};

// An empty configured token disables auth (loopback/dev mode). before_routing
// copies genapi's precondition: every non-/health request is authenticated
// before route/method lookup, so unknown paths and wrong methods return 401
// until a valid token is supplied.
class ApiAuth {
public:
    explicit ApiAuth(std::string token = {},
                     ApiAuthOrder order = ApiAuthOrder::bearer_first,
                     bool before_routing = false,
                     UnauthorizedFormat unauthorized_format = UnauthorizedFormat::generic);

    bool allows(const Request& request) const;
    ApiAuthOrder order() const noexcept;
    bool before_routing() const noexcept;
    UnauthorizedFormat unauthorized_format() const noexcept;
    Response make_unauthorized_response() const;

    // Wraps a handler with the auth check. Adapters that need a different
    // 401 body/surface can use allows() directly.
    Handler wrap(Handler handler) const;

    // Streaming counterpart of wrap(). A rejected request becomes a 401
    // StreamResponse carrying the same authorization body/content type; the
    // transport still sends it as a chunked response.
    StreamHandler wrap_stream(StreamHandler handler) const;

    // Async counterpart of wrap(). Rejections complete immediately with the
    // normal 401 Response; allowed requests delegate to the async handler.
    AsyncHandler wrap_async(AsyncHandler handler) const;

    static std::string extract_client_token(const Request& request);
    static std::string extract_client_token(const Request& request, ApiAuthOrder order);
    static Response unauthorized_response(
        UnauthorizedFormat format = UnauthorizedFormat::generic);

private:
    std::string token_;
    ApiAuthOrder order_;
    bool before_routing_;
    UnauthorizedFormat unauthorized_format_;
};

} // namespace ol::worker_runtime
