#pragma once

#include "ol/worker_runtime/stream.hpp"

#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/beast/http.hpp>

#include <atomic>
#include <chrono>
#include <cstdint>
#include <functional>
#include <memory>
#include <string>
#include <variant>

namespace ol::worker_runtime {

// Start of the current HTTP request read on the serving thread. Synchronous
// handlers can use it for coarse transfer timing; async handler threads do not
// inherit this thread-local value. Zero when no request is being served.
std::chrono::steady_clock::time_point current_request_started_at();

using Request = boost::beast::http::request<boost::beast::http::string_body>;
using Response = boost::beast::http::response<boost::beast::http::string_body>;
using Handler = std::function<Response(const Request&)>;

using ResponseCompletion = std::function<void(Response)>;

// Handler result for work completed on another thread. The callback may be
// invoked from any thread; the completion is posted back to the session's
// executor. A request stays active (and drain waits for it) until completion.
struct AsyncResponse {
    std::function<void(ResponseCompletion)> start;
    // Optional cooperative cancellation flag for non-stream requests. The
    // server sets it when the peer closes the connection before the handler
    // completes; handlers/schedulers may poll it to abort work.
    std::shared_ptr<std::atomic<bool>> cancel;
};

using AsyncHandler = std::function<AsyncResponse(const Request&)>;
using DispatchResult = std::variant<Response, StreamResponse, AsyncResponse>;
using Dispatcher = std::function<DispatchResult(const Request&)>;

// Tag selecting the Dispatcher constructor without making Handler lambdas
// ambiguous (a Response is convertible into DispatchResult).
struct DispatcherTag {};

struct HttpServerOptions {
    // Empty host means loopback only. Workers are local services by default.
    std::string host = "127.0.0.1";
    std::uint16_t port = 0;
    std::uint64_t max_body_bytes = 8 * 1024 * 1024;
};

// Minimal asynchronous HTTP/1.1 server used as the common worker transport.
// One io_context may be served by one or more threads; this first increment
// runs it on one thread. Streaming/auth/registration are added in later
// increments of R1119.
class HttpServer {
public:
    HttpServer(boost::asio::io_context& io,
               HttpServerOptions options,
               Handler handler);
    HttpServer(boost::asio::io_context& io,
               HttpServerOptions options,
               Dispatcher dispatcher,
               DispatcherTag);
    ~HttpServer();

    HttpServer(const HttpServer&) = delete;
    HttpServer& operator=(const HttpServer&) = delete;

    // Binds/listens synchronously and starts asynchronous accept.
    // Throws boost::system::system_error on listen errors.
    void start();

    // Schedules the listener close on the io_context. Keeping run() active
    // lets the close complete; stopping the io_context first cancels it and the
    // acceptor is released when the server state is destroyed. Active request
    // sessions finish on their own.
    void stop();

    // Stops accepting new connections and invokes on_drained on the io_context
    // after every in-flight request has completed. Requests that arrive on an
    // existing idle keep-alive connection after drain starts are rejected when
    // their read completes; idle connections themselves are not proactively
    // closed and are released when the io_context stops. The callback is
    // invoked at most once.
    void drain(std::function<void()> on_drained = {});

    // Actual bound port, useful with port == 0 in tests.
    std::uint16_t port() const noexcept;

private:
    struct State;

    static void do_accept(std::shared_ptr<State> state);

    std::shared_ptr<State> state_;
    std::uint16_t port_ = 0;
    bool started_ = false;
};

} // namespace ol::worker_runtime
