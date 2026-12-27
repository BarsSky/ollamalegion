#include "ol/worker_runtime/api_auth.hpp"
#include "ol/worker_runtime/router.hpp"

#include <boost/beast/http.hpp>

#include <cstdlib>
#include <iostream>
#include <string>

namespace http = boost::beast::http;

namespace {

using ol::worker_runtime::ApiAuth;
using ol::worker_runtime::ApiAuthOrder;
using ol::worker_runtime::UnauthorizedFormat;
using ol::worker_runtime::Handler;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;
using ol::worker_runtime::Router;
using ol::worker_runtime::RouterErrorFormat;
using ol::worker_runtime::StreamHandler;
using ol::worker_runtime::StreamResponse;
using ol::worker_runtime::StreamWriter;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

Request make_request(http::verb method, const std::string& target) {
    return Request{method, target, 11};
}

Response ok_handler(const Request&) {
    Response response{http::status::ok, 11};
    response.body() = "ok";
    return response;
}

void test_router() {
    Router router;
    router.get("/health", [](const Request&) {
        Response response{http::status::ok, 11};
        response.body() = "health";
        return response;
    });
    router.post("/echo", [](const Request& request) {
        Response response{http::status::ok, 11};
        response.body() = request.body();
        return response;
    });

    Request health = make_request(http::verb::get, "/health");
    if (router.handle(health).result() != http::status::ok) {
        fail("router GET /health failed");
    }

    Request with_query = make_request(http::verb::get, "/health?check=1");
    if (router.handle(with_query).result() != http::status::ok) {
        fail("router query handling failed");
    }

    Request wrong_method = make_request(http::verb::post, "/health");
    const Response method_not_allowed = router.handle(wrong_method);
    if (method_not_allowed.result() != http::status::method_not_allowed) {
        fail("router did not return 405");
    }
    if (method_not_allowed[http::field::allow] != "GET") {
        fail("router Allow header is wrong");
    }

    Request missing = make_request(http::verb::get, "/missing");
    if (router.handle(missing).result() != http::status::not_found) {
        fail("router did not return 404");
    }

    router.set_not_found([](const Request&) {
        Response response{http::status::unauthorized, 11};
        response.body() = "custom";
        return response;
    });
    if (router.handle(missing).result() != http::status::unauthorized) {
        fail("router custom not-found handler failed");
    }
}

void test_any_method_router() {
    Router router;
    router.add_any("/health", ok_handler);
    for (const auto method : {http::verb::get, http::verb::post,
                              http::verb::delete_, http::verb::head}) {
        if (router.handle(make_request(method, "/health")).result() !=
            http::status::ok) {
            fail("add_any route did not accept every method");
        }
    }
    if (router.handle(make_request(http::verb::post, "/missing")).result() !=
        http::status::not_found) {
        fail("add_any route changed unknown-path handling");
    }
}

void test_dispatch_route() {
    Router router;
    router.add_dispatch(http::verb::post, "/dynamic",
                        [](const Request&) -> ol::worker_runtime::DispatchResult {
        Response response{http::status::ok, 11};
        response.body() = "dynamic-ok";
        return response;
    });
    const Response response =
        router.handle(make_request(http::verb::post, "/dynamic"));
    if (response.result() != http::status::ok ||
        response.body() != "dynamic-ok") {
        fail("add_dispatch route did not return its Response");
    }
    if (router.handle(make_request(http::verb::get, "/dynamic")).result() !=
        http::status::method_not_allowed) {
        fail("add_dispatch route lost method enforcement");
    }
}

void test_genapi_error_format() {
    Router router;
    router.set_error_format(RouterErrorFormat::genapi);
    router.get("/health", ok_handler);

    const Response missing =
        router.handle(make_request(http::verb::get, "/missing"));
    if (missing.result() != http::status::not_found ||
        missing.body().find("\"code\":\"not_found\"") == std::string::npos ||
        missing.body().find("\"message\":\"неизвестный путь\"") ==
            std::string::npos ||
        missing[http::field::content_type] !=
            "application/json; charset=utf-8") {
        fail("genapi 404 envelope is wrong");
    }

    const Response wrong_method =
        router.handle(make_request(http::verb::post, "/health"));
    if (wrong_method.result() != http::status::method_not_allowed ||
        wrong_method.body().find("\"code\":\"method_not_allowed\"") ==
            std::string::npos ||
        wrong_method[http::field::allow] != "GET") {
        fail("genapi 405 envelope is wrong");
    }

    Router compact;
    compact.get("/health", ok_handler);
    const Response compact_missing =
        compact.handle(make_request(http::verb::get, "/missing"));
    if (compact_missing.body() != R"({"error":"not_found"})") {
        fail("compact 404 envelope changed");
    }
}

void test_prefix_router() {
    Router router;
    router.add_prefix(http::verb::get, "/jobs/", [](const Request&) {
        Response response{http::status::ok, 11};
        response.body() = "job-prefix";
        return response;
    });
    router.add_prefix(http::verb::get, "/jobs/special/", [](const Request&) {
        Response response{http::status::ok, 11};
        response.body() = "special-prefix";
        return response;
    });

    Request job = make_request(http::verb::get, "/jobs/job-1?wait=1");
    const Response job_response = router.handle(job);
    if (job_response.result() != http::status::ok ||
        job_response.body() != "job-prefix") {
        fail("prefix route did not match /jobs/...");
    }

    Request special = make_request(http::verb::get, "/jobs/special/abc");
    if (router.handle(special).body() != "special-prefix") {
        fail("longest prefix route did not win");
    }

    Request wrong_method = make_request(http::verb::post, "/jobs/job-1");
    const Response method_not_allowed = router.handle(wrong_method);
    if (method_not_allowed.result() != http::status::method_not_allowed) {
        fail("prefix route did not return 405");
    }
    if (method_not_allowed[http::field::allow] != "GET") {
        fail("prefix route Allow header is wrong");
    }

    Request no_slash = make_request(http::verb::get, "/jobs");
    if (router.handle(no_slash).result() != http::status::not_found) {
        fail("prefix must not match a path without its trailing slash");
    }
}

void test_auth_order_and_envelope() {
    ApiAuth x_first("secret-token", ApiAuthOrder::x_api_token_first);
    Request x_priority = make_request(http::verb::get, "/secret");
    x_priority.set("X-API-Token", "wrong");
    x_priority.set(http::field::authorization, "Bearer secret-token");
    if (x_first.allows(x_priority)) {
        fail("x_api_token_first accepted a request with a wrong X-API-Token");
    }

    Request x_fallback = make_request(http::verb::get, "/secret");
    x_fallback.set(http::field::authorization, "Bearer secret-token");
    if (!x_first.allows(x_fallback)) {
        fail("x_api_token_first did not fall back to Bearer when X-API-Token is absent");
    }

    Request x_wins = make_request(http::verb::get, "/secret");
    x_wins.set("X-API-Token", "secret-token");
    x_wins.set(http::field::authorization, "Bearer wrong");
    if (!x_first.allows(x_wins)) {
        fail("x_api_token_first did not prefer X-API-Token");
    }

    if (ApiAuth::extract_client_token(x_wins, ApiAuthOrder::x_api_token_first) !=
        "secret-token") {
        fail("x_api_token_first extraction failed");
    }
    if (ApiAuth::extract_client_token(x_wins) != "wrong") {
        fail("default Bearer-first extraction must remain unchanged");
    }

    const Response genapi = ApiAuth::unauthorized_response(UnauthorizedFormat::genapi);
    if (genapi.result() != http::status::unauthorized ||
        genapi.body().find("\"code\":\"unauthorized\"") == std::string::npos ||
        genapi.body().find("X-API-Token") == std::string::npos) {
        fail("genapi unauthorized envelope is wrong");
    }
}

void test_auth() {
    const Request no_header = make_request(http::verb::get, "/secret");
    ApiAuth disabled;
    if (!disabled.allows(no_header)) {
        fail("empty token must disable auth");
    }

    ApiAuth auth("secret-token");
    if (auth.allows(no_header)) {
        fail("auth accepted a request without a token");
    }

    Request bearer = make_request(http::verb::get, "/secret");
    bearer.set(http::field::authorization, "Bearer secret-token");
    if (!auth.allows(bearer)) {
        fail("Bearer token was rejected");
    }
    if (ApiAuth::extract_client_token(bearer) != "secret-token") {
        fail("Bearer token extraction failed");
    }

    Request x_header = make_request(http::verb::get, "/secret");
    x_header.set("X-API-Token", "secret-token");
    if (!auth.allows(x_header)) {
        fail("X-API-Token was rejected");
    }

    Request lower_header = make_request(http::verb::get, "/secret");
    lower_header.set("x-api-token", "secret-token");
    if (!auth.allows(lower_header)) {
        fail("case-insensitive X-API-Token lookup failed");
    }

    Request bearer_priority = make_request(http::verb::get, "/secret");
    bearer_priority.set(http::field::authorization, "Bearer wrong");
    bearer_priority.set("X-API-Token", "secret-token");
    if (auth.allows(bearer_priority)) {
        fail("wrong Bearer must not fall back to X-API-Token");
    }

    Request fallback = make_request(http::verb::get, "/secret");
    fallback.set(http::field::authorization, "Token ignored");
    fallback.set("X-API-Token", "secret-token");
    if (!auth.allows(fallback)) {
        fail("wrong Authorization scheme must fall back to X-API-Token");
    }

    Request empty_bearer = make_request(http::verb::get, "/secret");
    empty_bearer.set(http::field::authorization, "Bearer ");
    empty_bearer.set("X-API-Token", "secret-token");
    if (!auth.allows(empty_bearer)) {
        fail("empty Bearer must fall back to X-API-Token");
    }

    Handler protected_handler = auth.wrap(ok_handler);
    const Response denied = protected_handler(no_header);
    if (denied.result() != http::status::unauthorized) {
        fail("wrapped handler did not return 401");
    }
    if (denied.body() != R"({"error":"unauthorized"})") {
        fail("wrapped handler 401 body is wrong");
    }
    if (protected_handler(bearer).result() != http::status::ok) {
        fail("wrapped handler rejected a valid token");
    }
}

void test_stream_auth() {
    ApiAuth auth("secret-token");
    const StreamHandler inner = [](const Request&) {
        StreamResponse response;
        response.start = [](StreamWriter writer) {
            writer.write("stream-ok");
            writer.finish();
        };
        return response;
    };
    const StreamHandler wrapped = auth.wrap_stream(inner);

    Request no_header = make_request(http::verb::get, "/stream");
    StreamResponse denied = wrapped(no_header);
    if (denied.status != http::status::unauthorized ||
        denied.content_type.find("application/json") == std::string::npos) {
        fail("wrapped stream did not return JSON 401");
    }
    std::string denied_body;
    int denied_finishes = 0;
    StreamWriter denied_writer(
        [&](std::string chunk) { denied_body += chunk; },
        [&] { ++denied_finishes; });
    denied.start(denied_writer);
    if (denied_body.find("unauthorized") == std::string::npos ||
        denied_finishes != 1) {
        fail("wrapped stream 401 body/finish is wrong");
    }

    Request bearer = make_request(http::verb::get, "/stream");
    bearer.set(http::field::authorization, "Bearer secret-token");
    StreamResponse allowed = wrapped(bearer);
    if (allowed.status != http::status::ok) {
        fail("wrapped stream rejected a valid token");
    }
    std::string allowed_body;
    int allowed_finishes = 0;
    StreamWriter allowed_writer(
        [&](std::string chunk) { allowed_body += chunk; },
        [&] { ++allowed_finishes; });
    allowed.start(allowed_writer);
    if (allowed_body != "stream-ok" || allowed_finishes != 1) {
        fail("wrapped stream did not invoke the inner handler");
    }

    ApiAuth genapi("secret-token", ApiAuthOrder::x_api_token_first, true,
                   UnauthorizedFormat::genapi);
    StreamResponse genapi_denied = genapi.wrap_stream(inner)(no_header);
    std::string genapi_body;
    int genapi_finishes = 0;
    StreamWriter genapi_writer(
        [&](std::string chunk) { genapi_body += chunk; },
        [&] { ++genapi_finishes; });
    genapi_denied.start(genapi_writer);
    if (genapi_denied.status != http::status::unauthorized ||
        genapi_body.find("\"code\":\"unauthorized\"") == std::string::npos ||
        genapi_finishes != 1) {
        fail("wrapped stream genapi 401 envelope is wrong");
    }
}

} // namespace

int main() {
    test_router();
    test_any_method_router();
    test_dispatch_route();
    test_genapi_error_format();
    test_prefix_router();
    test_auth_order_and_envelope();
    test_auth();
    test_stream_auth();
    std::cout << "PASS: router/auth\n";
    return 0;
}
