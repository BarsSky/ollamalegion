#include "hf_client.hpp"

#include <algorithm>
#include <cctype>
#include <cstdlib>
#include <fstream>
#include <iterator>
#include <string>

#if defined(_WIN32)
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <winhttp.h>
#endif

namespace ol::adapters::cppworker {

std::string hf_url_encode(std::string_view value) {
    static constexpr char kHex[] = "0123456789ABCDEF";
    std::string out;
    out.reserve(value.size());
    for (const unsigned char ch : value) {
        if ((ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') ||
            (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.' ||
            ch == '~') {
            out.push_back(static_cast<char>(ch));
        } else {
            out.push_back('%');
            out.push_back(kHex[ch >> 4]);
            out.push_back(kHex[ch & 0x0F]);
        }
    }
    return out;
}

std::string hf_endpoint() {
    const char* env = std::getenv("CPPWORKER_HF_ENDPOINT");
    std::string base = env != nullptr ? env : "";
    while (!base.empty() &&
           (base.back() == '/' || base.back() == '\\')) {
        base.pop_back();
    }
    if (base.empty()) base = "https://huggingface.co";
    return base;
}

#if defined(_WIN32)
namespace {

struct WinHttpHandle {
    HINTERNET handle = nullptr;
    ~WinHttpHandle() {
        if (handle != nullptr) WinHttpCloseHandle(handle);
    }
};

std::wstring widen_utf8(const std::string& value) {
    if (value.empty()) return {};
    const int size = MultiByteToWideChar(
        CP_UTF8, MB_ERR_INVALID_CHARS, value.data(),
        static_cast<int>(value.size()), nullptr, 0);
    if (size <= 0) return {};
    std::wstring wide(static_cast<std::size_t>(size), L'\0');
    if (MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, value.data(),
                            static_cast<int>(value.size()), wide.data(),
                            size) <= 0) {
        return {};
    }
    return wide;
}

std::string narrow_utf8(const std::wstring& value) {
    if (value.empty()) return {};
    const int size = WideCharToMultiByte(CP_UTF8, 0, value.data(),
                                         static_cast<int>(value.size()),
                                         nullptr, 0, nullptr, nullptr);
    if (size <= 0) return {};
    std::string out(static_cast<std::size_t>(size), '\0');
    WideCharToMultiByte(CP_UTF8, 0, value.data(),
                        static_cast<int>(value.size()), out.data(), size,
                        nullptr, nullptr);
    return out;
}

std::string query_header(HINTERNET request, LPCWSTR name) {
    DWORD size = 0;
    WinHttpQueryHeaders(request, WINHTTP_QUERY_CUSTOM, name,
                        WINHTTP_NO_OUTPUT_BUFFER, &size,
                        WINHTTP_NO_HEADER_INDEX);
    if (size == 0) return {};
    std::wstring buffer(size / sizeof(wchar_t), L'\0');
    if (!WinHttpQueryHeaders(request, WINHTTP_QUERY_CUSTOM, name,
                             buffer.data(), &size,
                             WINHTTP_NO_HEADER_INDEX)) {
        return {};
    }
    buffer.resize(size / sizeof(wchar_t));
    return narrow_utf8(buffer);
}

bool contains_header_break(const std::string& value) {
    return value.find('\r') != std::string::npos ||
           value.find('\n') != std::string::npos;
}

} // namespace

HfHttpResponse hf_http_get(const std::string& url,
                           const std::string& bearer_token) {
    HfHttpResponse result;
    if (contains_header_break(bearer_token)) {
        result.error = "HF token contains a header line break";
        return result;
    }
    const std::wstring wide_url = widen_utf8(url);
    if (wide_url.empty()) {
        result.error = "HF URL is invalid";
        return result;
    }

    URL_COMPONENTS parts{};
    parts.dwStructSize = sizeof(parts);
    wchar_t host[256] = {};
    wchar_t path[4096] = {};
    wchar_t extra[4096] = {};
    parts.lpszHostName = host;
    parts.dwHostNameLength = static_cast<DWORD>(std::size(host));
    parts.lpszUrlPath = path;
    parts.dwUrlPathLength = static_cast<DWORD>(std::size(path));
    parts.lpszExtraInfo = extra;
    parts.dwExtraInfoLength = static_cast<DWORD>(std::size(extra));
    if (!WinHttpCrackUrl(wide_url.c_str(),
                         static_cast<DWORD>(wide_url.size()), 0, &parts)) {
        result.error = "HF URL parse failed";
        return result;
    }
    const bool secure = parts.nScheme == INTERNET_SCHEME_HTTPS;
    if (parts.nScheme != INTERNET_SCHEME_HTTPS &&
        parts.nScheme != INTERNET_SCHEME_HTTP) {
        result.error = "HF URL must use HTTP or HTTPS";
        return result;
    }
    std::wstring target(path);
    if (extra[0] != L'\0') target += extra;

    WinHttpHandle session;
    session.handle = WinHttpOpen(L"ollamalegion-cppworker-native/1.0",
                                 WINHTTP_ACCESS_TYPE_DEFAULT_PROXY,
                                 WINHTTP_NO_PROXY_NAME,
                                 WINHTTP_NO_PROXY_BYPASS, 0);
    if (session.handle == nullptr) {
        result.error = "WinHttpOpen failed";
        return result;
    }
    WinHttpSetTimeouts(session.handle, 30000, 30000, 60000, 60000);

    WinHttpHandle connection;
    connection.handle =
        WinHttpConnect(session.handle, host, parts.nPort, 0);
    if (connection.handle == nullptr) {
        result.error = "WinHttpConnect failed";
        return result;
    }

    WinHttpHandle request;
    request.handle = WinHttpOpenRequest(
        connection.handle, L"GET", target.c_str(), nullptr,
        WINHTTP_NO_REFERER, WINHTTP_DEFAULT_ACCEPT_TYPES,
        secure ? WINHTTP_FLAG_SECURE : 0);
    if (request.handle == nullptr) {
        result.error = "WinHttpOpenRequest failed";
        return result;
    }

    const std::wstring accept = L"Accept: application/json\r\n";
    WinHttpAddRequestHeaders(request.handle, accept.c_str(),
                             static_cast<DWORD>(-1),
                             WINHTTP_ADDREQ_FLAG_ADD |
                                 WINHTTP_ADDREQ_FLAG_REPLACE);
    if (!bearer_token.empty()) {
        const std::wstring auth =
            L"Authorization: Bearer " + widen_utf8(bearer_token) + L"\r\n";
        if (auth.size() <= 20 ||
            !WinHttpAddRequestHeaders(request.handle, auth.c_str(),
                                      static_cast<DWORD>(-1),
                                      WINHTTP_ADDREQ_FLAG_ADD |
                                          WINHTTP_ADDREQ_FLAG_REPLACE)) {
            result.error = "failed to set HF authorization header";
            return result;
        }
    }

    if (!WinHttpSendRequest(request.handle, WINHTTP_NO_ADDITIONAL_HEADERS,
                            0, WINHTTP_NO_REQUEST_DATA, 0, 0, 0) ||
        !WinHttpReceiveResponse(request.handle, nullptr)) {
        result.error = "HF HTTP request failed";
        return result;
    }

    DWORD status = 0;
    DWORD status_size = sizeof(status);
    if (!WinHttpQueryHeaders(
            request.handle,
            WINHTTP_QUERY_STATUS_CODE | WINHTTP_QUERY_FLAG_NUMBER,
            WINHTTP_HEADER_NAME_BY_INDEX, &status, &status_size,
            WINHTTP_NO_HEADER_INDEX)) {
        result.error = "HF HTTP status unavailable";
        return result;
    }
    result.status = static_cast<int>(status);
    result.link = query_header(request.handle, L"Link");

    DWORD available = 0;
    while (WinHttpQueryDataAvailable(request.handle, &available)) {
        if (available == 0) break;
        std::string chunk(static_cast<std::size_t>(available), '\0');
        DWORD read = 0;
        if (!WinHttpReadData(request.handle, chunk.data(), available, &read)) {
            result.error = "HF HTTP body read failed";
            return result;
        }
        if (read == 0) break;
        chunk.resize(read);
        result.body += chunk;
    }
    result.ok = result.status >= 200 && result.status < 300;
    if (!result.ok) {
        result.error = "HF HTTP status " + std::to_string(result.status);
    }
    return result;
}
HfDownloadResult hf_http_download(
    const std::string& url, const std::string& bearer_token,
    const std::string& destination, std::int64_t resume_from,
    const HfDownloadProgressCallback& progress) {
    HfDownloadResult result;
    if (resume_from < 0) resume_from = 0;
    if (contains_header_break(bearer_token)) {
        result.error = "HF token contains a header line break";
        return result;
    }
    const std::wstring wide_url = widen_utf8(url);
    if (wide_url.empty()) {
        result.error = "HF URL is invalid";
        return result;
    }
    URL_COMPONENTS parts{};
    parts.dwStructSize = sizeof(parts);
    wchar_t host[256] = {};
    wchar_t path[4096] = {};
    wchar_t extra[4096] = {};
    parts.lpszHostName = host;
    parts.dwHostNameLength = static_cast<DWORD>(std::size(host));
    parts.lpszUrlPath = path;
    parts.dwUrlPathLength = static_cast<DWORD>(std::size(path));
    parts.lpszExtraInfo = extra;
    parts.dwExtraInfoLength = static_cast<DWORD>(std::size(extra));
    if (!WinHttpCrackUrl(wide_url.c_str(),
                         static_cast<DWORD>(wide_url.size()), 0, &parts)) {
        result.error = "HF URL parse failed";
        return result;
    }
    if (parts.nScheme != INTERNET_SCHEME_HTTPS &&
        parts.nScheme != INTERNET_SCHEME_HTTP) {
        result.error = "HF URL must use HTTP or HTTPS";
        return result;
    }
    const bool secure = parts.nScheme == INTERNET_SCHEME_HTTPS;
    std::wstring target(path);
    if (extra[0] != L'\0') target += extra;

    WinHttpHandle session;
    session.handle = WinHttpOpen(L"ollamalegion-cppworker-native/1.0",
                                 WINHTTP_ACCESS_TYPE_DEFAULT_PROXY,
                                 WINHTTP_NO_PROXY_NAME,
                                 WINHTTP_NO_PROXY_BYPASS, 0);
    if (session.handle == nullptr) {
        result.error = "WinHttpOpen failed";
        return result;
    }
    WinHttpSetTimeouts(session.handle, 30000, 30000, 60000, 60000);
    WinHttpHandle connection;
    connection.handle =
        WinHttpConnect(session.handle, host, parts.nPort, 0);
    if (connection.handle == nullptr) {
        result.error = "WinHttpConnect failed";
        return result;
    }
    WinHttpHandle request;
    request.handle = WinHttpOpenRequest(
        connection.handle, L"GET", target.c_str(), nullptr,
        WINHTTP_NO_REFERER, WINHTTP_DEFAULT_ACCEPT_TYPES,
        secure ? WINHTTP_FLAG_SECURE : 0);
    if (request.handle == nullptr) {
        result.error = "WinHttpOpenRequest failed";
        return result;
    }

    const std::wstring accept = L"Accept: application/octet-stream\r\n";
    WinHttpAddRequestHeaders(request.handle, accept.c_str(),
                             static_cast<DWORD>(-1),
                             WINHTTP_ADDREQ_FLAG_ADD |
                                 WINHTTP_ADDREQ_FLAG_REPLACE);
    if (resume_from > 0) {
        const std::wstring range =
            L"Range: bytes=" + std::to_wstring(resume_from) + L"-\r\n";
        if (!WinHttpAddRequestHeaders(
                request.handle, range.c_str(), static_cast<DWORD>(-1),
                WINHTTP_ADDREQ_FLAG_ADD | WINHTTP_ADDREQ_FLAG_REPLACE)) {
            result.error = "failed to set HF Range header";
            return result;
        }
    }
    if (!bearer_token.empty()) {
        const std::wstring auth =
            L"Authorization: Bearer " + widen_utf8(bearer_token) + L"\r\n";
        if (auth.size() <= 20 ||
            !WinHttpAddRequestHeaders(request.handle, auth.c_str(),
                                      static_cast<DWORD>(-1),
                                      WINHTTP_ADDREQ_FLAG_ADD |
                                          WINHTTP_ADDREQ_FLAG_REPLACE)) {
            result.error = "failed to set HF authorization header";
            return result;
        }
    }

    if (!WinHttpSendRequest(request.handle, WINHTTP_NO_ADDITIONAL_HEADERS,
                            0, WINHTTP_NO_REQUEST_DATA, 0, 0, 0) ||
        !WinHttpReceiveResponse(request.handle, nullptr)) {
        result.error = "HF HTTP request failed";
        return result;
    }
    DWORD status = 0;
    DWORD status_size = sizeof(status);
    if (!WinHttpQueryHeaders(
            request.handle,
            WINHTTP_QUERY_STATUS_CODE | WINHTTP_QUERY_FLAG_NUMBER,
            WINHTTP_HEADER_NAME_BY_INDEX, &status, &status_size,
            WINHTTP_NO_HEADER_INDEX)) {
        result.error = "HF HTTP status unavailable";
        return result;
    }
    result.status = static_cast<int>(status);
    if (status != 200 && status != 206) {
        result.error = "HF HTTP status " + std::to_string(status);
        return result;
    }

    std::int64_t content_length = 0;
    const std::string length_text = query_header(request.handle, L"Content-Length");
    if (!length_text.empty()) {
        try {
            content_length = std::stoll(length_text);
        } catch (...) {
            content_length = 0;
        }
    }
    const bool append = status == 206 && resume_from > 0;
    result.total_bytes =
        content_length > 0
            ? content_length + (append ? resume_from : 0)
            : 0;
    result.downloaded_bytes = append ? resume_from : 0;

    std::ofstream out(destination,
                      std::ios::binary |
                          (append ? std::ios::app : std::ios::trunc));
    if (!out) {
        result.error = "failed to open download destination";
        return result;
    }

    DWORD available = 0;
    for (;;) {
        if (!WinHttpQueryDataAvailable(request.handle, &available)) {
            result.interrupted = true;
            result.error = "HF HTTP read availability failed";
            return result;
        }
        if (available == 0) break;
        const DWORD capacity = std::min<DWORD>(available, 256u * 1024u);
        std::string chunk(static_cast<std::size_t>(capacity), '\0');
        DWORD read = 0;
        if (!WinHttpReadData(request.handle, chunk.data(), capacity, &read)) {
            result.interrupted = true;
            result.error = "HF HTTP body read failed";
            return result;
        }
        if (read == 0) break;
        out.write(chunk.data(), static_cast<std::streamsize>(read));
        if (!out) {
            result.error = "failed to write download destination";
            return result;
        }
        result.downloaded_bytes += read;
        if (progress) {
            bool continue_download = true;
            try {
                continue_download =
                    progress(result.downloaded_bytes, result.total_bytes);
            } catch (const std::exception& error) {
                result.error =
                    std::string("download progress callback failed: ") +
                    error.what();
                return result;
            } catch (...) {
                result.error = "download progress callback failed";
                return result;
            }
            if (!continue_download) {
                result.cancelled = true;
                result.error = "cancelled";
                return result;
            }
        }
    }
    out.flush();
    if (!out) {
        result.error = "failed to flush download destination";
        return result;
    }
    if (result.total_bytes <= 0) {
        result.total_bytes = result.downloaded_bytes;
    }
    result.ok = true;
    return result;
}
#else
HfHttpResponse hf_http_get(const std::string&, const std::string&) {
    HfHttpResponse result;
    result.error =
        "Hugging Face HTTP client is only available in Windows builds";
    return result;
}

HfDownloadResult hf_http_download(
    const std::string&, const std::string&, const std::string&, std::int64_t,
    const HfDownloadProgressCallback&) {
    HfDownloadResult result;
    result.error =
        "Hugging Face HTTP client is only available in Windows builds";
    return result;
}
#endif

} // namespace ol::adapters::cppworker
