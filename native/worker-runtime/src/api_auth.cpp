#include "ol/worker_runtime/api_auth.hpp"

#include <boost/beast/core/string_type.hpp>
#include <boost/beast/http.hpp>

#include <string_view>
#include <utility>

namespace ol::worker_runtime {

namespace http = boost::beast::http;
namespace beast = boost::beast;

namespace {

beast::string_view trim(beast::string_view value) {
    while (!value.empty() && (value.front() == ' ' || value.front() == '\t')) {
        value.remove_prefix(1);
    }
    while (!value.empty() && (value.back() == ' ' || value.back() == '\t')) {
        value.remove_suffix(1);
    }
    return value;
}

bool ascii_iequals(beast::string_view lhs, beast::string_view rhs) {
    if (lhs.size() != rhs.size()) {
        return false;
    }
    for (std::size_t i = 0; i < lhs.size(); ++i) {
        const auto a = static_cast<unsigned char>(lhs[i]);
        const auto b = static_cast<unsigned char>(rhs[i]);
        const auto lower_a = (a >= 'A' && a <= 'Z') ? static_cast<unsigned char>(a + ('a' - 'A')) : a;
        const auto lower_b = (b >= 'A' && b <= 'Z') ? static_cast<unsigned char>(b + ('a' - 'A')) : b;
        if (lower_a != lower_b) {
            return false;
        }
    }
    return true;
}

bool constant_time_equal(std::string_view lhs, std::string_view rhs) {
    if (lhs.size() != rhs.size()) {
        return false;
    }
    unsigned char diff = 0;
    for (std::size_t i = 0; i < lhs.size(); ++i) {
        diff |= static_cast<unsigned char>(lhs[i] ^ rhs[i]);
    }
    return diff == 0;
}

std::string bearer_token(const Request& request) {
    const beast::string_view authorization = request[http::field::authorization];
    constexpr beast::string_view bearer = "Bearer ";
    if (authorization.size() >= bearer.size() &&
        authorization.substr(0, bearer.size()) == bearer) {
        const auto token = trim(authorization.substr(bearer.size()));
        if (!token.empty()) {
            return std::string{token.data(), token.size()};
        }
    }
    return {};
}

std::string x_api_token(const Request& request) {
    for (const auto& field : request) {
        if (ascii_iequals(field.name_string(), "X-API-Token")) {
            const auto value = trim(field.value());
            if (!value.empty()) {
                return std::string{value.data(), value.size()};
            }
        }
    }
    return {};
}

} // namespace

ApiAuth::ApiAuth(std::string token,
                 ApiAuthOrder order,
                 bool before_routing,
                 UnauthorizedFormat unauthorized_format)
    : token_(std::move(token)),
      order_(order),
      before_routing_(before_routing),
      unauthorized_format_(unauthorized_format) {}

bool ApiAuth::allows(const Request& request) const {
    if (token_.empty()) {
        return true;
    }
    const std::string client = extract_client_token(request, order_);
    return !client.empty() && constant_time_equal(client, token_);
}

ApiAuthOrder ApiAuth::order() const noexcept {
    return order_;
}

bool ApiAuth::before_routing() const noexcept {
    return before_routing_;
}

UnauthorizedFormat ApiAuth::unauthorized_format() const noexcept {
    return unauthorized_format_;
}

Response ApiAuth::make_unauthorized_response() const {
    return unauthorized_response(unauthorized_format_);
}

Handler ApiAuth::wrap(Handler handler) const {
    ApiAuth auth = *this;
    return [auth = std::move(auth), handler = std::move(handler)](const Request& request) {
        if (!auth.allows(request)) {
            return auth.make_unauthorized_response();
        }
        return handler(request);
    };
}

AsyncHandler ApiAuth::wrap_async(AsyncHandler handler) const {
    ApiAuth auth = *this;
    return [auth = std::move(auth), handler = std::move(handler)](
               const Request& request) -> AsyncResponse {
        if (auth.allows(request)) {
            return handler(request);
        }
        Response unauthorized = auth.make_unauthorized_response();
        return AsyncResponse{
            [unauthorized = std::move(unauthorized)](ResponseCompletion done) {
                done(std::move(unauthorized));
            }};
    };
}

StreamHandler ApiAuth::wrap_stream(StreamHandler handler) const {
    ApiAuth auth = *this;
    return [auth = std::move(auth), handler = std::move(handler)](
               const Request& request) -> StreamResponse {
        if (auth.allows(request)) {
            return handler(request);
        }
        Response unauthorized = auth.make_unauthorized_response();
        StreamResponse response;
        response.status = unauthorized.result();
        response.content_type =
            std::string(unauthorized[http::field::content_type]);
        for (const auto& field : unauthorized) {
            const auto name = field.name_string();
            if (beast::iequals(name, "Content-Type") ||
                beast::iequals(name, "Content-Length") ||
                beast::iequals(name, "Transfer-Encoding")) {
                continue;
            }
            response.headers.emplace_back(std::string(name),
                                          std::string(field.value()));
        }
        std::string body = unauthorized.body();
        response.start = [body = std::move(body)](StreamWriter writer) {
            if (!body.empty()) {
                writer.write(body);
            }
            writer.finish();
        };
        return response;
    };
}

std::string ApiAuth::extract_client_token(const Request& request) {
    return extract_client_token(request, ApiAuthOrder::bearer_first);
}

std::string ApiAuth::extract_client_token(const Request& request, ApiAuthOrder order) {
    if (order == ApiAuthOrder::x_api_token_first) {
        if (std::string token = x_api_token(request); !token.empty()) {
            return token;
        }
        return bearer_token(request);
    }
    if (std::string token = bearer_token(request); !token.empty()) {
        return token;
    }
    return x_api_token(request);
}

Response ApiAuth::unauthorized_response(UnauthorizedFormat format) {
    Response response{http::status::unauthorized, 11};
    response.set(http::field::content_type, "application/json; charset=utf-8");
    if (format == UnauthorizedFormat::genapi) {
        // Go genapi writeError(w, 401, "unauthorized", "нужен заголовок X-API-Token").
        response.body() =
            "{\"error\":{\"code\":\"unauthorized\",\"message\":\""
            "\xD0\xBD\xD1\x83\xD0\xB6\xD0\xB5\xD0\xBD "
            "\xD0\xB7\xD0\xB0\xD0\xB3\xD0\xBE\xD0\xBB\xD0\xBE\xD0\xB2\xD0\xBE\xD0\xBA "
            "X-API-Token\"}}";
    } else {
        response.body() = R"({"error":"unauthorized"})";
    }
    return response;
}

} // namespace ol::worker_runtime
