#pragma once

#include "ol/worker_runtime/api_auth.hpp"
#include "ol/worker_runtime/http_server.hpp"
#include "ol/worker_runtime/router.hpp"

#include <boost/asio/executor_work_guard.hpp>
#include <boost/asio/io_context.hpp>

#include <memory>
#include <optional>
#include <string>

namespace ol::worker_runtime {

// Engine/worker-specific adapter. The common runtime owns transport,
// lifecycle and routing; an adapter registers its routes and starts/stops its
// own engine work.
class WorkerAdapter {
public:
    virtual ~WorkerAdapter() = default;

    virtual std::string name() const = 0;

    // Called once by WorkerRuntime::start(), before the HTTP listener starts.
    // Health/version routes are adapter-owned so each worker can preserve its
    // existing response contract.
    virtual void register_routes(Router& router, const ApiAuth& auth) = 0;

    // Lifecycle hooks for engine clients/queues. Keep them fast and
    // non-throwing in normal operation.
    virtual void start() {}
    virtual void stop() noexcept {}
};

// One worker process: common HTTP/auth/runtime + one worker adapter.
class WorkerRuntime {
public:
    WorkerRuntime(boost::asio::io_context& io,
                  HttpServerOptions options,
                  ApiAuth auth,
                  std::unique_ptr<WorkerAdapter> adapter);
    ~WorkerRuntime();

    WorkerRuntime(const WorkerRuntime&) = delete;
    WorkerRuntime& operator=(const WorkerRuntime&) = delete;

    // Registers adapter routes, starts the adapter and the HTTP listener.
    // A work guard keeps io_context::run() alive until stop() has waited for
    // the adapter, so delayed requests can still complete.
    void start();
    void stop() noexcept;

    std::uint16_t port() const noexcept;
    Router& router() noexcept;
    const ApiAuth& auth() const noexcept;

private:
    boost::asio::io_context& io_;
    HttpServerOptions options_;
    ApiAuth auth_;
    std::unique_ptr<WorkerAdapter> adapter_;
    Router router_;
    std::unique_ptr<HttpServer> server_;
    std::optional<boost::asio::executor_work_guard<
        boost::asio::io_context::executor_type>> work_guard_;
    bool started_ = false;
    bool stopped_ = false;
};

} // namespace ol::worker_runtime
