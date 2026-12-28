#include "ol/worker_runtime/http_server.hpp"

#include <boost/asio/error.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/asio/post.hpp>
#include <boost/asio/socket_base.hpp>
#include <boost/asio/write.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>
#include <boost/system/system_error.hpp>

#include <algorithm>
#include <array>
#include <atomic>
#include <cstdio>
#include <deque>
#include <memory>
#include <mutex>
#include <optional>
#include <utility>
#include <variant>
#include <vector>

namespace ol::worker_runtime {

namespace {

thread_local std::chrono::steady_clock::time_point tls_request_started_at{};

} // namespace

std::chrono::steady_clock::time_point current_request_started_at() {
    return tls_request_started_at;
}


namespace asio = boost::asio;
namespace beast = boost::beast;
namespace http = beast::http;
using tcp = asio::ip::tcp;

namespace {

void apply_cors_headers(Response& response) {
    response.set("Access-Control-Allow-Origin", "*");
    response.set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS");
    response.set("Access-Control-Allow-Headers",
                 "Content-Type, Authorization, X-HF-Token, X-API-Token, "
                 "X-Request-Id, X-User-Id");
    response.set("Access-Control-Expose-Headers",
                 "X-Model-Capabilities, X-Model-Max-Context, "
                 "X-Model-Architecture, X-Request-Id, "
                 "X-Model-Context-Warning, X-Model-Context-Suggestion, "
                 "X-Model-Adjusted-NPredict");
    response.set("Access-Control-Max-Age", "600");
}

void apply_cors_headers(StreamResponse& stream) {
    const auto set = [&stream](const char* name, const char* value) {
        for (const auto& header : stream.headers) {
            if (boost::beast::iequals(header.first, name)) return;
        }
        stream.headers.emplace_back(name, value);
    };
    set("Access-Control-Allow-Origin", "*");
    set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS");
    set("Access-Control-Allow-Headers",
        "Content-Type, Authorization, X-HF-Token, X-API-Token, X-Request-Id, "
        "X-User-Id");
    set("Access-Control-Expose-Headers",
        "X-Model-Capabilities, X-Model-Max-Context, X-Model-Architecture, "
        "X-Request-Id, X-Model-Context-Warning, X-Model-Context-Suggestion, "
        "X-Model-Adjusted-NPredict");
    set("Access-Control-Max-Age", "600");
}

std::string effective_request_id(const Request& request) {
    const auto found = request.find("X-Request-Id");
    if (found != request.end() && !found->value().empty()) {
        return std::string(found->value());
    }
    const auto stamp = std::chrono::duration_cast<std::chrono::nanoseconds>(
                           std::chrono::system_clock::now().time_since_epoch())
                           .count();
    return "req-" + std::to_string(stamp);
}

void ensure_request_id_header(Response& response, const std::string& id) {
    if (id.empty()) return;
    if (response.find("X-Request-Id") == response.end()) {
        response.set("X-Request-Id", id);
    }
}

void ensure_request_id_header(StreamResponse& stream, const std::string& id) {
    if (id.empty()) return;
    for (const auto& header : stream.headers) {
        if (boost::beast::iequals(header.first, "X-Request-Id")) return;
    }
    stream.headers.emplace_back("X-Request-Id", id);
}

class HttpSession : public std::enable_shared_from_this<HttpSession> {
public:
    HttpSession(tcp::socket socket, HttpServerOptions options, Dispatcher dispatcher,
                std::function<bool()> request_begin,
                std::function<void()> request_end,
                std::function<bool()> is_draining)
        : socket_(std::move(socket)),
          options_(std::move(options)),
          dispatcher_(std::move(dispatcher)),
          request_begin_(std::move(request_begin)),
          request_end_(std::move(request_end)),
          is_draining_(std::move(is_draining)) {}

    void run() {
        do_read();
    }

    // Called on the io_context while draining. An idle keep-alive session is
    // closed immediately; an active one lets its current request finish.
    void begin_drain() {
        if (!request_active_.load()) {
            close();
        }
    }

private:
    void do_read() {
        if (is_draining()) {
            close();
            return;
        }
        parser_.emplace();
        parser_->body_limit(options_.max_body_bytes);
        buffer_.consume(buffer_.size());

        tls_request_started_at = std::chrono::steady_clock::now();
        auto self = shared_from_this();
        http::async_read(socket_, buffer_, *parser_,
            [self](const boost::system::error_code& ec, std::size_t) {
                self->on_read(ec);
            });
    }

    void on_read(const boost::system::error_code& ec) {
        if (ec == http::error::body_limit) {
            if (!begin_request()) {
                close();
                return;
            }
            send_error(http::status::payload_too_large, "payload too large");
            return;
        }
        if (ec) {
            // Client closed or sent an invalid request; close this session.
            close();
            return;
        }

        Request request = parser_->release();
        parser_.reset();
        if (!begin_request()) {
            close();
            return;
        }
        head_request_ = request.method() == http::verb::head;
        request_version_ = request.version();
        request_keep_alive_ = request.keep_alive();
        request_id_ = effective_request_id(request);
        if (request.method() == http::verb::options) {
            Response response{http::status::no_content, request_version_};
            response.keep_alive(request_keep_alive_ && !is_draining());
            response.prepare_payload();
            send(std::move(response));
            return;
        }

        DispatchResult result;
        try {
            result = dispatcher_(request);
        } catch (...) {
            send_error(http::status::internal_server_error,
                       "internal server error");
            return;
        }
        if (auto* response = std::get_if<Response>(&result)) {
            response->version(request_version_);
            response->keep_alive(request_keep_alive_ && !is_draining());
            const bool explicit_head_length =
                head_request_ &&
                response->find(http::field::content_length) !=
                    response->end();
            if (!explicit_head_length) {
                response->prepare_payload();
            }
            send(std::move(*response));
            return;
        }
        if (auto* async = std::get_if<AsyncResponse>(&result)) {
            if (!async->start) {
                send_error(http::status::internal_server_error,
                           "async handler is not runnable");
                return;
            }
            auto self = shared_from_this();
            auto replied = std::make_shared<std::atomic<bool>>(false);
            if (async->cancel) {
                watch_disconnect(async->cancel);
            }
            try {
                async->start([self, replied](Response response) {
                    if (replied->exchange(true)) {
                        return;
                    }
                    asio::post(
                        self->socket_.get_executor(),
                        [self, response = std::move(response)]() mutable {
                            response.version(self->request_version_);
                            response.keep_alive(self->request_keep_alive_ &&
                                                !self->is_draining());
                            ensure_request_id_header(response, self->request_id_);
                            response.prepare_payload();
                            self->send(std::move(response));
                        });
                });
            } catch (...) {
                send_error(http::status::internal_server_error,
                           "internal server error");
                return;
            }
            return;
        }
        begin_stream(std::move(std::get<StreamResponse>(result)));
    }

    void watch_disconnect(std::shared_ptr<std::atomic<bool>> cancel) {
        auto self = shared_from_this();
        auto probe = std::make_shared<std::array<char, 1>>();
        socket_.async_receive(
            asio::buffer(*probe), asio::socket_base::message_peek,
            [self, cancel, probe](const boost::system::error_code& ec,
                                  std::size_t bytes) {
                if (ec == asio::error::eof ||
                    ec == asio::error::connection_reset ||
                    (!ec && bytes == 0)) {
                    cancel->store(true, std::memory_order_relaxed);
                }
            });
    }

    void send(Response&& response) {
        apply_cors_headers(response);
        ensure_request_id_header(response, request_id_);
        if (head_request_) {
            auto head = std::make_shared<http::response<http::empty_body>>();
            head->version(response.version());
            head->result(response.result());
            head->reason(response.reason());
            head->keep_alive(response.keep_alive());
            for (const auto& field : response) {
                if (beast::iequals(field.name_string(), "Content-Length") ||
                    beast::iequals(field.name_string(), "Transfer-Encoding") ||
                    beast::iequals(field.name_string(), "Connection")) {
                    continue;
                }
                head->set(field.name_string(), field.value());
            }
            if (response.result() != http::status::no_content &&
                response.result() != http::status::not_modified) {
                const auto length_it =
                    response.find(http::field::content_length);
                if (length_it != response.end()) {
                    std::uint64_t length = response.body().size();
                    try {
                        length = std::stoull(std::string(length_it->value()));
                    } catch (...) {
                    }
                    head->content_length(length);
                } else {
                    head->content_length(response.body().size());
                }
            }
            auto self = shared_from_this();
            http::async_write(
                socket_, *head,
                [self, head](const boost::system::error_code& ec, std::size_t) {
                    self->end_request();
                    if (ec) {
                        self->close();
                        return;
                    }
                    if (head->need_eof() || self->is_draining()) {
                        self->close_send();
                        return;
                    }
                    self->do_read();
                });
            return;
        }
        auto message = std::make_shared<Response>(std::move(response));
        auto self = shared_from_this();
        http::async_write(socket_, *message,
            [self, message](const boost::system::error_code& ec, std::size_t) {
                self->end_request();
                if (ec) {
                    self->close();
                    return;
                }
                if (message->need_eof() || self->is_draining()) {
                    self->close_send();
                    return;
                }
                self->do_read();
            });
    }

    void send_error(http::status status, const char* body) {
        Response response{status, 11};
        response.set(http::field::content_type, "text/plain");
        response.body() = body;
        response.keep_alive(false);
        response.prepare_payload();
        send(std::move(response));
    }

    StreamWriter make_stream_writer() {
        auto self = shared_from_this();
        return StreamWriter(
            [self](std::string chunk) { self->enqueue_stream_chunk(std::move(chunk)); },
            [self] { self->request_stream_finish(); },
            [self]() { return self->stream_closed(); });
    }

    void begin_stream(StreamResponse stream) {
        apply_cors_headers(stream);
        ensure_request_id_header(stream, request_id_);
        auto header = std::make_shared<http::response<http::empty_body>>();
        header->version(11);
        header->result(stream.status);
        header->keep_alive(false);
        header->chunked(true);
        if (!stream.content_type.empty()) {
            header->set(http::field::content_type, stream.content_type);
        }
        for (const auto& field : stream.headers) {
            if (beast::iequals(field.first, "Transfer-Encoding") ||
                beast::iequals(field.first, "Content-Length") ||
                beast::iequals(field.first, "Connection")) {
                continue;
            }
            header->set(field.first, field.second);
        }

        auto serializer =
            std::make_shared<http::response_serializer<http::empty_body>>(*header);
        auto self = shared_from_this();
        auto writer = make_stream_writer();
        auto start = std::move(stream.start);

        http::async_write_header(
            socket_,
            *serializer,
            [self, header, serializer, writer = std::move(writer),
             start = std::move(start)](const boost::system::error_code& ec,
                                       std::size_t) mutable {
                if (ec) {
                    self->close();
                    return;
                }
                {
                    std::lock_guard<std::mutex> lock(self->stream_mutex_);
                    self->stream_header_sent_ = true;
                }
                if (start) {
                    try {
                        start(writer);
                    } catch (...) {
                        self->close_stream();
                        return;
                    }
                } else {
                    self->request_stream_finish();
                }
                self->pump_stream();
            });
    }

    void enqueue_stream_chunk(std::string chunk) {
        if (chunk.empty()) {
            return;
        }
        bool overflow = false;
        {
            std::lock_guard<std::mutex> lock(stream_mutex_);
            if (stream_closed_ || stream_finished_) {
                return;
            }
            if (stream_queued_bytes_ + chunk.size() > kMaxStreamQueueBytes) {
                stream_closed_ = true;
                stream_queue_.clear();
                stream_queued_bytes_ = 0;
                overflow = true;
            } else {
                stream_queued_bytes_ += chunk.size();
                stream_queue_.push_back(std::move(chunk));
            }
        }
        auto self = shared_from_this();
        if (overflow) {
            asio::post(socket_.get_executor(), [self] { self->close_stream(); });
            return;
        }
        asio::post(socket_.get_executor(), [self] { self->pump_stream(); });
    }

    void request_stream_finish() {
        {
            std::lock_guard<std::mutex> lock(stream_mutex_);
            if (stream_closed_ || stream_finished_) {
                return;
            }
            stream_finished_ = true;
        }
        auto self = shared_from_this();
        asio::post(socket_.get_executor(), [self] { self->pump_stream(); });
    }

    bool stream_closed() {
        std::lock_guard<std::mutex> lock(stream_mutex_);
        return stream_closed_;
    }

    void pump_stream() {
        std::string payload;
        bool final = false;
        {
            std::lock_guard<std::mutex> lock(stream_mutex_);
            if (!stream_header_sent_ || stream_closed_ || stream_writing_) {
                return;
            }
            if (!stream_queue_.empty()) {
                payload = std::move(stream_queue_.front());
                stream_queue_.pop_front();
                stream_queued_bytes_ -= payload.size();
                stream_writing_ = true;
            } else if (stream_finished_) {
                final = true;
                stream_writing_ = true;
            } else {
                return;
            }
        }

        auto self = shared_from_this();
        auto data = std::make_shared<std::string>(
            final ? std::string{"0\r\n\r\n"} : encode_chunk(payload));
        asio::async_write(
            socket_,
            asio::buffer(*data),
            [self, data, final](const boost::system::error_code& ec, std::size_t) {
                if (ec) {
                    self->close_stream();
                    return;
                }
                if (final) {
                    {
                        std::lock_guard<std::mutex> lock(self->stream_mutex_);
                        self->stream_closed_ = true;
                        self->stream_queue_.clear();
                        self->stream_queued_bytes_ = 0;
                    }
                    self->close_send();
                    return;
                }
                {
                    std::lock_guard<std::mutex> lock(self->stream_mutex_);
                    self->stream_writing_ = false;
                }
                self->pump_stream();
            });
    }

    void close_stream() {
        {
            std::lock_guard<std::mutex> lock(stream_mutex_);
            stream_closed_ = true;
            stream_queue_.clear();
            stream_queued_bytes_ = 0;
        }
        close();
    }

    static std::string encode_chunk(const std::string& payload) {
        char header[32] = {};
        const int length = std::snprintf(header, sizeof(header), "%zx\r\n", payload.size());
        if (length <= 0) {
            return {};
        }
        std::string frame;
        frame.reserve(static_cast<std::size_t>(length) + payload.size() + 2);
        frame.append(header, static_cast<std::size_t>(length));
        frame.append(payload);
        frame.append("\r\n");
        return frame;
    }

    void close_send() {
        end_request();
        boost::system::error_code ignored;
        socket_.shutdown(tcp::socket::shutdown_send, ignored);
        socket_.close(ignored);
    }

    void close() {
        end_request();
        boost::system::error_code ignored;
        socket_.close(ignored);
    }

    bool begin_request() {
        if (!request_begin_ || !request_begin_()) {
            return false;
        }
        request_active_.store(true);
        return true;
    }

    void end_request() {
        if (request_active_.exchange(false) && request_end_) {
            request_end_();
        }
    }

    bool is_draining() const {
        return is_draining_ && is_draining_();
    }

    tcp::socket socket_;
    HttpServerOptions options_;
    Dispatcher dispatcher_;
    std::function<bool()> request_begin_;
    std::function<void()> request_end_;
    std::function<bool()> is_draining_;
    std::atomic<bool> request_active_{false};
    bool head_request_ = false;
    unsigned request_version_ = 11;
    bool request_keep_alive_ = true;
    std::string request_id_;
    beast::flat_buffer buffer_;
    std::optional<http::request_parser<http::string_body>> parser_;

    std::mutex stream_mutex_;
    std::deque<std::string> stream_queue_;
    std::size_t stream_queued_bytes_ = 0;
    bool stream_header_sent_ = false;
    bool stream_finished_ = false;
    bool stream_writing_ = false;
    bool stream_closed_ = false;
    static constexpr std::size_t kMaxStreamQueueBytes = 8 * 1024 * 1024;
};

} // namespace

StreamWriter::StreamWriter(WriteFunction write_function,
                           FinishFunction finish_function,
                           ClosedFunction closed_function)
    : write_(std::move(write_function)),
      finish_(std::move(finish_function)),
      closed_(std::move(closed_function)) {}

bool StreamWriter::closed() const {
    return closed_ && closed_();
}

void StreamWriter::write(std::string chunk) const {
    if (write_ && !chunk.empty()) {
        write_(std::move(chunk));
    }
}

void StreamWriter::finish() const {
    if (finish_) {
        finish_();
    }
}

StreamWriter::operator bool() const noexcept {
    return static_cast<bool>(write_) && static_cast<bool>(finish_);
}

struct HttpServer::State {
    State(boost::asio::io_context& io_context,
          HttpServerOptions server_options,
          Dispatcher server_dispatcher)
        : io(io_context),
          options(std::move(server_options)),
          dispatcher(std::move(server_dispatcher)),
          acceptor(io_context) {}

    bool begin_request() {
        std::lock_guard<std::mutex> lock(drain_mutex);
        if (draining) {
            return false;
        }
        ++active_requests;
        return true;
    }

    bool is_draining() {
        std::lock_guard<std::mutex> lock(drain_mutex);
        return draining;
    }

    void end_request() {
        std::function<void()> callback;
        {
            std::lock_guard<std::mutex> lock(drain_mutex);
            if (active_requests > 0) {
                --active_requests;
            }
            if (draining && session_drain_started && active_requests == 0 &&
                !drain_callback_taken) {
                drain_callback_taken = true;
                callback = std::move(on_drained);
            }
        }
        if (callback) {
            callback();
        }
    }

    void start_drain(std::function<void()> callback) {
        {
            std::lock_guard<std::mutex> lock(drain_mutex);
            if (draining) {
                return;
            }
            draining = true;
            on_drained = std::move(callback);
        }
    }

    void begin_session_drain() {
        std::vector<std::shared_ptr<HttpSession>> live;
        {
            std::lock_guard<std::mutex> lock(sessions_mutex);
            live.reserve(sessions.size());
            for (const auto& weak : sessions) {
                if (auto session = weak.lock()) {
                    live.push_back(std::move(session));
                }
            }
            sessions.clear();
        }
        for (const auto& session : live) {
            session->begin_drain();
        }

        std::function<void()> callback;
        {
            std::lock_guard<std::mutex> lock(drain_mutex);
            session_drain_started = true;
            if (active_requests == 0 && !drain_callback_taken) {
                drain_callback_taken = true;
                callback = std::move(on_drained);
            }
        }
        if (callback) {
            callback();
        }
    }

    boost::asio::io_context& io;
    HttpServerOptions options;
    Dispatcher dispatcher;
    tcp::acceptor acceptor;
    std::atomic<bool> stopped{false};
    std::mutex drain_mutex;
    bool draining = false;
    bool session_drain_started = false;
    std::size_t active_requests = 0;
    bool drain_callback_taken = false;
    std::function<void()> on_drained;
    std::mutex sessions_mutex;
    std::vector<std::weak_ptr<HttpSession>> sessions;
};

HttpServer::HttpServer(asio::io_context& io,
                       HttpServerOptions options,
                       Handler handler)
    : HttpServer(
          io,
          std::move(options),
          [handler = std::move(handler)](const Request& request) -> DispatchResult {
              return handler(request);
          },
          DispatcherTag{}) {}

HttpServer::HttpServer(asio::io_context& io,
                       HttpServerOptions options,
                       Dispatcher dispatcher,
                       DispatcherTag)
    : state_(std::make_shared<State>(io, std::move(options), std::move(dispatcher))) {}

HttpServer::~HttpServer() {
    stop();
}

void HttpServer::start() {
    if (started_) {
        return;
    }
    if (!state_ || state_->stopped.load()) {
        throw boost::system::system_error(
            boost::system::errc::make_error_code(boost::system::errc::operation_not_permitted),
            "HttpServer cannot be restarted after stop");
    }

    tcp::resolver resolver(state_->io);
    boost::system::error_code ec;
    auto endpoints = resolver.resolve(state_->options.host,
                                      std::to_string(state_->options.port), ec);
    if (ec) {
        throw boost::system::system_error(ec, "resolve listen address failed");
    }

    const tcp::endpoint endpoint = *endpoints.begin();
    state_->acceptor.open(endpoint.protocol(), ec);
    if (ec) {
        throw boost::system::system_error(ec, "open acceptor failed");
    }
    state_->acceptor.set_option(asio::socket_base::reuse_address(true), ec);
    if (ec) {
        throw boost::system::system_error(ec, "set reuse_address failed");
    }
    state_->acceptor.bind(endpoint, ec);
    if (ec) {
        throw boost::system::system_error(ec, "bind failed");
    }
    state_->acceptor.listen(asio::socket_base::max_listen_connections, ec);
    if (ec) {
        throw boost::system::system_error(ec, "listen failed");
    }

    port_ = state_->acceptor.local_endpoint().port();
    started_ = true;
    do_accept(state_);
}

void HttpServer::stop() {
    if (!state_ || state_->stopped.exchange(true)) {
        return;
    }
    // Serialize the acceptor close with async_accept on the io_context thread.
    // Keep State alive in the posted handler so a destroyed HttpServer cannot
    // leave a dangling acceptor.
    auto state = state_;
    asio::post(state->io, [state] {
        boost::system::error_code ignored;
        state->acceptor.close(ignored);
    });
}

void HttpServer::drain(std::function<void()> on_drained) {
    if (!state_) {
        return;
    }
    state_->start_drain(std::move(on_drained));
    stop();
    auto state = state_;
    asio::post(state->io, [state] { state->begin_session_drain(); });
}

std::uint16_t HttpServer::port() const noexcept {
    return port_;
}

void HttpServer::do_accept(std::shared_ptr<State> state) {
    if (state->stopped.load() || !state->acceptor.is_open()) {
        return;
    }
    // Capture by reference for the initiation expression; ownership moves into
    // the completion handler, keeping the acceptor alive for the operation.
    tcp::acceptor& acceptor = state->acceptor;
    acceptor.async_accept(
        [state = std::move(state)](const boost::system::error_code& ec, tcp::socket socket) {
            if (!ec) {
                if (state->is_draining()) {
                    boost::system::error_code ignored;
                    socket.close(ignored);
                } else {
                    auto session = std::make_shared<HttpSession>(
                        std::move(socket), state->options, state->dispatcher,
                        [state] { return state->begin_request(); },
                        [state] { state->end_request(); },
                        [state] { return state->is_draining(); });
                    {
                        std::lock_guard<std::mutex> lock(state->sessions_mutex);
                        state->sessions.erase(
                            std::remove_if(state->sessions.begin(),
                                           state->sessions.end(),
                                           [](const auto& weak) {
                                               return weak.expired();
                                           }),
                            state->sessions.end());
                        state->sessions.push_back(session);
                    }
                    session->run();
                }
            }
            if (ec == asio::error::operation_aborted || state->stopped.load() ||
                !state->acceptor.is_open()) {
                return;
            }
            HttpServer::do_accept(state);
        });
}

} // namespace ol::worker_runtime
