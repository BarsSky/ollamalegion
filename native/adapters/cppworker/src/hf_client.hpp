#pragma once

#include <string>
#include <string_view>

namespace ol::adapters::cppworker {

struct HfHttpResponse {
    bool ok = false;
    int status = 0;
    std::string body;
    std::string link;
    std::string error;
};

// Minimal authenticated HTTPS GET used by the native Hugging Face surfaces.
HfHttpResponse hf_http_get(const std::string& url,
                           const std::string& bearer_token);

// Configured HF base URL (CPPWORKER_HF_ENDPOINT, default huggingface.co).
std::string hf_endpoint();

std::string hf_url_encode(std::string_view value);

} // namespace ol::adapters::cppworker
