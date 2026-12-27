#include "ol/worker_runtime/http_client.hpp"

#include <boost/asio/connect.hpp>
#include <boost/asio/io_context.hpp>
#include <boost/asio/ip/tcp.hpp>
#include <boost/asio/steady_timer.hpp>
#include <boost/beast/core.hpp>
#include <boost/beast/http.hpp>

#include <chrono>
#include <exception>
#include <memory>
#include <string_view>
#include <utility>

namespace ol::worker_runtime {

namespace asio = boost::asio;
namespace beast = boost::beast;
namespace http = beast::http;
using tcp = asio::ip::tcp;

namespace {

struct ParsedUrl {
    std::string authority;
    std::string host;
    std::string port;
    std::string target;
};

bool parse_http_url(std::string_view url, ParsedUrl& out, std::string& error) {
    constexpr std::string_view scheme = "http://";
    if (url.size() <= scheme.size() || url.substr(0, scheme.size()) != scheme) {
        error = "only http:// URLs are supported in this increment";
        return false;
    }

    const std::string_view rest = url.substr(scheme.size());
    const auto slash = rest.find('/');
    const std::string_view authority = rest.substr(0, slash);
    if (authority.empty()) {
        error = "URL has no host";
        return false;
    }

    const std::string_view target =
        slash == std::string_view::npos ? std::string_view{"/"} : rest.substr(slash);
    out.authority = std::string{authority};
    out.target = std::string{target};

    const auto colon = authority.rfind(':');
    if (colon != std::string_view::npos) {
        if (authority.find(':') != colon) {
            error = "IPv6 URL literals are not supported";
            return false;
        }
        out.host = std::string{authority.substr(0, colon)};
        out.port = std::string{authority.substr(colon + 1)};
    } else {
        out.host = std::string{authority};
        out.port = "80";
    }

    if (out.host.empty() || out.port.empty()) {
        error = "URL has an empty host or port";
        return false;
    }
    return true;
}

// One blocking API exchange implemented with Asio async operations and a
// deadline timer. io_context::run() drives the exchange on the calling thread;
// the deadline closes the socket when connect/write/read exceed the budget.
class Exchange : public std::enable_shared_from_this<Exchange> {
public:
    Exchange(http::request<http::string_body> outgoing,
             tcp::endpoint endpoint,
             std::chrono::milliseconds timeout)
        : endpoint_(std::move(endpoint)),
          timeout_(timeout),
          request_(std::move(outgoing)) {}

    void start() {
        if (timeout_.count() > 0) {
            timer_ = std::make_unique<asio::steady_timer>(io_);
            timer_->expires_after(timeout_);
            auto self = shared_from_this();
            timer_->async_wait([self](const boost::system::error_code& ec) {
                if (ec || self->finished_) {
                    return;
                }
                self->timed_out_ = true;
                boost::system::error_code ignored;
                self->socket_.close(ignored);
            });
        }

        auto self = shared_from_this();
        socket_.async_connect(endpoint_, [self](const boost::system::error_code& ec) {
            if (ec) {
                self->fail("connect failed: " + ec.message());
                return;
            }
            self->do_write();
        });
    }

    asio::io_context io_;
    tcp::socket socket_{io_};
    std::unique_ptr<asio::steady_timer> timer_;
    tcp::endpoint endpoint_;
    std::chrono::milliseconds timeout_;
    http::request<http::string_body> request_;
    beast::flat_buffer buffer_;
    http::response_parser<http::string_body> parser_;
    http::response<http::string_body> response_;
    bool timed_out_ = false;
    bool finished_ = false;
    std::string error_;

private:
    void do_write() {
        auto self = shared_from_this();
        http::async_write(
            socket_, request_,
            [self](const boost::system::error_code& ec, std::size_t) {
                if (ec) {
                    self->fail("request write failed: " + ec.message());
                    return;
                }
                self->do_read();
            });
    }

    void do_read() {
        auto self = shared_from_this();
        if (request_.method() == http::verb::head) {
            http::async_read_header(
                socket_, buffer_, parser_,
                [self](const boost::system::error_code& ec, std::size_t) {
                    if (ec) {
                        self->fail("response read failed: " + ec.message());
                        return;
                    }
                    self->response_ = self->parser_.get();
                    self->succeed();
                });
            return;
        }
        http::async_read(
            socket_, buffer_, parser_,
            [self](const boost::system::error_code& ec, std::size_t) {
                if (ec) {
                    self->fail("response read failed: " + ec.message());
                    return;
                }
                self->response_ = self->parser_.release();
                self->succeed();
            });
    }

    void succeed() {
        if (finished_) {
            return;
        }
        finished_ = true;
        if (timer_) {
            timer_->cancel();
        }
        boost::system::error_code ignored;
        socket_.close(ignored);
    }

    void fail(std::string error) {
        if (finished_) {
            return;
        }
        finished_ = true;
        error_ = timed_out_ ? "request timed out" : std::move(error);
        if (timer_) {
            timer_->cancel();
        }
        boost::system::error_code ignored;
        socket_.close(ignored);
    }
};

} // namespace

HttpResponse HttpClient::send(const HttpRequest& request) {
    HttpResponse result;
    if (request.url.empty()) {
        result.error = "HTTP URL is empty";
        return result;
    }

    ParsedUrl url;
    if (!parse_http_url(request.url, url, result.error)) {
        return result;
    }

    try {
        asio::io_context resolve_io;
        tcp::resolver resolver(resolve_io);
        boost::system::error_code ec;
        auto endpoints = resolver.resolve(url.host, url.port, ec);
        if (ec) {
            result.error = "resolve failed: " + ec.message();
            return result;
        }

        http::request<http::string_body> outgoing{request.method, url.target, 11};
        outgoing.set(http::field::host, url.authority);
        for (const auto& header : request.headers) {
            if (beast::iequals(header.first, "Content-Length")) {
                continue;
            }
            outgoing.set(header.first, header.second);
        }
        outgoing.body() = request.body;
        outgoing.prepare_payload();
        outgoing.keep_alive(false);

        auto exchange = std::make_shared<Exchange>(
            std::move(outgoing), *endpoints.begin(), request.timeout);
        exchange->start();
        exchange->io_.run();

        if (!exchange->finished_) {
            result.error = "HTTP request did not complete";
            return result;
        }
        if (!exchange->error_.empty()) {
            result.error = exchange->error_;
            return result;
        }

        result.ok = true;
        result.status = exchange->response_.result_int();
        result.body = std::move(exchange->response_.body());
        for (const auto& field : exchange->response_) {
            result.headers.emplace_back(
                std::string{field.name_string().data(), field.name_string().size()},
                std::string{field.value().data(), field.value().size()});
        }
    } catch (const std::exception& ex) {
        result.ok = false;
        result.error = std::string{"HTTP exception: "} + ex.what();
    }
    return result;
}

} // namespace ol::worker_runtime
