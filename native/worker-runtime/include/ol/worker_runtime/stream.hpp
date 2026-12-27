#pragma once

#include <boost/beast/http/status.hpp>

#include <functional>
#include <string>
#include <utility>
#include <vector>

namespace ol::worker_runtime {

// Thread-safe writer for a chunked HTTP response. Adapters may call write()
// and finish() from any thread; the transport serializes frames on the
// io_context. A writer only becomes usable after the server has sent headers.
class StreamWriter {
public:
    using WriteFunction = std::function<void(std::string)>;
    using FinishFunction = std::function<void()>;
    using ClosedFunction = std::function<bool()>;

    StreamWriter() = default;
    StreamWriter(WriteFunction write_function, FinishFunction finish_function,
                 ClosedFunction closed_function = {});

    // True once the transport has closed this stream (for example after a
    // client disconnect/write error). Adapters can use this to request
    // cooperative cancellation of a streaming generation.
    bool closed() const;

    void write(std::string chunk) const;
    void finish() const;

    explicit operator bool() const noexcept;

private:
    WriteFunction write_;
    FinishFunction finish_;
    ClosedFunction closed_;
};

// Route result that turns into a chunked response. start receives a writer and
// may return immediately while it produces chunks from another thread.
struct StreamResponse {
    boost::beast::http::status status =
        boost::beast::http::status::ok;
    std::string content_type = "text/plain; charset=utf-8";
    std::vector<std::pair<std::string, std::string>> headers;
    std::function<void(StreamWriter)> start;
};

} // namespace ol::worker_runtime
