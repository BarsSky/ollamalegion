#pragma once

#include <string>
#include <string_view>

#include <cstdint>
#include <functional>

namespace ol::adapters::cppworker {

struct HfHttpResponse {
    bool ok = false;
    int status = 0;
    std::string body;
    std::string link;
    std::string error;
};

struct HfDownloadResult {
    bool ok = false;
    bool cancelled = false;
    bool interrupted = false;
    int status = 0;
    std::int64_t total_bytes = 0;
    std::int64_t downloaded_bytes = 0;
    std::string error;
};

using HfDownloadProgressCallback =
    std::function<bool(std::int64_t downloaded, std::int64_t total)>;

// Minimal authenticated HTTPS GET used by the native Hugging Face surfaces.
HfHttpResponse hf_http_get(const std::string& url,
                           const std::string& bearer_token);

// Streaming HTTPS GET to a local file, optionally resuming with Range.
HfDownloadResult hf_http_download(const std::string& url,
                                  const std::string& bearer_token,
                                  const std::string& destination,
                                  std::int64_t resume_from,
                                  const HfDownloadProgressCallback& progress);

// Configured HF base URL (CPPWORKER_HF_ENDPOINT, default huggingface.co).
std::string hf_endpoint();

std::string hf_url_encode(std::string_view value);

} // namespace ol::adapters::cppworker
