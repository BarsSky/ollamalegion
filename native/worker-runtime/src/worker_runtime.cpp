#include "ol/worker_runtime/worker_runtime.hpp"

#include <boost/beast/core/string_type.hpp>

#include <stdexcept>
#include <string_view>
#include <utility>

namespace ol::worker_runtime {

namespace {

bool is_health_path(const Request& request) {
    const boost::beast::string_view target = request.target();
    const auto query = target.find('?');
    const auto path = target.substr(0, query);
    return path.size() == 7 &&
           std::string_view{path.data(), path.size()} == "/health";
}

} // namespace

WorkerRuntime::WorkerRuntime(boost::asio::io_context& io,
                             HttpServerOptions options,
                             ApiAuth auth,
                             std::unique_ptr<WorkerAdapter> adapter)
    : io_(io),
      options_(std::move(options)),
      auth_(std::move(auth)),
      adapter_(std::move(adapter)) {
    if (!adapter_) {
        throw std::invalid_argument("WorkerRuntime requires a non-null adapter");
    }
}

WorkerRuntime::~WorkerRuntime() {
    stop();
}

void WorkerRuntime::start() {
    if (started_) {
        return;
    }
    if (stopped_) {
        throw std::logic_error("WorkerRuntime cannot be restarted after stop");
    }

    adapter_->register_routes(router_, auth_);
    server_ = std::make_unique<HttpServer>(
        io_,
        options_,
        [this](const Request& request) -> DispatchResult {
            if (auth_.before_routing() && !is_health_path(request) &&
                !auth_.allows(request)) {
                return auth_.make_unauthorized_response();
            }
            return router_.dispatch(request);
        },
        DispatcherTag{});

    // Keep io_context::run() alive while the adapter and HTTP listener are
    // stopping, so an async completion posted by adapter stop can still be
    // delivered.
    work_guard_.emplace(boost::asio::make_work_guard(io_));
    try {
        adapter_->start();
        server_->start();
    } catch (...) {
        work_guard_.reset();
        throw;
    }
    started_ = true;
}

void WorkerRuntime::stop() noexcept {
    if (stopped_) {
        return;
    }
    stopped_ = true;
    if (server_) {
        server_->stop();
    }
    if (adapter_) {
        adapter_->stop();
    }
    // The adapter has joined its workers and any queued async completions are
    // now posted; release the guard after that so run() can process them and
    // then exit.
    work_guard_.reset();
}

std::uint16_t WorkerRuntime::port() const noexcept {
    return server_ ? server_->port() : 0;
}

Router& WorkerRuntime::router() noexcept {
    return router_;
}

const ApiAuth& WorkerRuntime::auth() const noexcept {
    return auth_;
}

} // namespace ol::worker_runtime
