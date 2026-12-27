#include "job_http.hpp"

#include "http_json.hpp"

#include <boost/beast/http.hpp>

#include <algorithm>
#include <filesystem>
#include <fstream>
#include <string>
#include <string_view>
#include <system_error>
#include <utility>

namespace ol::adapters::unimateworker::detail {

namespace {

namespace http = boost::beast::http;
namespace fs = std::filesystem;
using json = nlohmann::json;
using ol::worker_runtime::Job;
using ol::worker_runtime::JobStats;
using ol::worker_runtime::Request;
using ol::worker_runtime::Response;

std::string string_from_view(boost::beast::string_view value) {
    return std::string{value.data(), value.size()};
}

std::string path_of(std::string_view target) {
    const auto query = target.find('?');
    return std::string{target.substr(0, query)};
}

std::string trim_slashes(std::string value) {
    std::size_t begin = 0;
    while (begin < value.size() && value[begin] == '/') {
        ++begin;
    }
    std::size_t end = value.size();
    while (end > begin && value[end - 1] == '/') {
        --end;
    }
    return value.substr(begin, end - begin);
}

int hex_value(char value) {
    if (value >= '0' && value <= '9') {
        return value - '0';
    }
    if (value >= 'a' && value <= 'f') {
        return value - 'a' + 10;
    }
    if (value >= 'A' && value <= 'F') {
        return value - 'A' + 10;
    }
    return -1;
}

bool percent_decode(std::string_view input, std::string& output,
                    bool plus_as_space) {
    output.clear();
    output.reserve(input.size());
    for (std::size_t i = 0; i < input.size(); ++i) {
        const char current = input[i];
        if (current == '+' && plus_as_space) {
            output.push_back(' ');
            continue;
        }
        if (current != '%') {
            output.push_back(current);
            continue;
        }
        if (i + 2 >= input.size()) {
            return false;
        }
        const int high = hex_value(input[i + 1]);
        const int low = hex_value(input[i + 2]);
        if (high < 0 || low < 0) {
            return false;
        }
        output.push_back(static_cast<char>((high << 4) | low));
        i += 2;
    }
    return true;
}

std::string query_param(std::string_view target, const std::string& wanted) {
    const auto query_start = target.find('?');
    if (query_start == std::string_view::npos) {
        return {};
    }
    std::string_view query = target.substr(query_start + 1);
    while (!query.empty()) {
        const auto ampersand = query.find('&');
        const std::string_view pair =
            ampersand == std::string_view::npos ? query
                                                : query.substr(0, ampersand);
        const auto equals = pair.find('=');
        const std::string_view raw_key =
            equals == std::string_view::npos ? pair : pair.substr(0, equals);
        const std::string_view raw_value =
            equals == std::string_view::npos ? std::string_view{}
                                             : pair.substr(equals + 1);
        std::string key;
        std::string value;
        if (percent_decode(raw_key, key, true) &&
            percent_decode(raw_value, value, true) && key == wanted) {
            return value;
        }
        if (ampersand == std::string_view::npos) {
            break;
        }
        query.remove_prefix(ampersand + 1);
    }
    return {};
}

bool parse_job_id(const std::string& jobs_base, const Request& request,
                  std::string& id) {
    const std::string path = path_of(string_from_view(request.target()));
    const std::string prefix = jobs_base + "/";
    if (path.compare(0, prefix.size(), prefix) != 0) {
        return false;
    }
    const std::string rest = trim_slashes(path.substr(prefix.size()));
    if (rest.empty() || rest.find('/') != std::string::npos) {
        return false;
    }
    id = rest;
    return true;
}

struct ArtifactPath {
    bool ok = false;
    int error_status = 404;
    std::string error_code;
    std::string error_message;
    std::string job_id;
    std::string name;
};

ArtifactPath parse_artifact_path(const std::string& artifacts_base,
                                 const Request& request) {
    ArtifactPath result;
    const std::string path = path_of(string_from_view(request.target()));
    const std::string prefix = artifacts_base + "/";
    if (path.compare(0, prefix.size(), prefix) != 0) {
        result.error_status = 404;
        result.error_code = "not_found";
        result.error_message = "unknown path";
        return result;
    }
    const std::string rest = trim_slashes(path.substr(prefix.size()));
    const auto slash = rest.find('/');
    if (slash == std::string::npos || slash == 0 || slash + 1 >= rest.size()) {
        result.error_status = 404;
        result.error_code = "not_found";
        result.error_message = "need /artifacts/{job}/{name}";
        return result;
    }
    const std::string raw_job = rest.substr(0, slash);
    const std::string raw_name = rest.substr(slash + 1);
    if (!percent_decode(raw_job, result.job_id, false) ||
        !percent_decode(raw_name, result.name, false)) {
        result.error_status = 400;
        result.error_code = "bad_artifact_name";
        result.error_message = "invalid percent-encoding in artifact path";
        return result;
    }
    if (result.name.empty() || result.name == "." || result.name == ".." ||
        result.name.find('/') != std::string::npos ||
        result.name.find('\\') != std::string::npos ||
        result.name.find('\0') != std::string::npos) {
        result.error_status = 400;
        result.error_code = "bad_artifact_name";
        result.error_message = "artifact name must not contain a path";
        return result;
    }
    if (result.job_id.empty() || result.job_id == "." ||
        result.job_id == ".." ||
        result.job_id.find('/') != std::string::npos ||
        result.job_id.find('\\') != std::string::npos ||
        result.job_id.find('\0') != std::string::npos) {
        result.error_status = 404;
        result.error_code = "job_not_found";
        result.error_message = "job not found";
        return result;
    }
    result.ok = true;
    return result;
}

Response read_artifact_response(const ol::worker_runtime::Artifact& artifact) {
    std::error_code error;
    const fs::path path{artifact.path};
    if (!fs::is_regular_file(path, error) || error) {
        return error_response(410, "artifact_missing",
                              "artifact file is missing");
    }
    const auto size = fs::file_size(path, error);
    if (error) {
        return error_response(410, "artifact_missing",
                              "artifact file is missing");
    }
    std::ifstream input(path, std::ios::binary);
    if (!input) {
        return error_response(410, "artifact_missing",
                              "artifact file is missing");
    }
    std::string body(static_cast<std::size_t>(size), '\0');
    if (size > 0) {
        input.read(body.data(), static_cast<std::streamsize>(size));
        if (!input) {
            return error_response(500, "artifact_read_failed",
                                  "artifact file could not be read");
        }
    }
    Response response{http::status::ok, 11};
    response.set(http::field::content_type,
                 unimate_artifact_content_type(artifact.format));
    response.body() = std::move(body);
    return response;
}

} // namespace

Response handle_jobs_collection(UnimateJobService& jobs,
                                const std::string& jobs_base,
                                const Request& request) {
    if (request.method() == http::verb::get) {
        const std::string status_filter =
            query_param(string_from_view(request.target()), "status");
        json list = json::array();
        for (const auto& job : jobs.list()) {
            if (!unimate_job_matches_status(job, status_filter)) {
                continue;
            }
            list.push_back(unimate_job_view(job));
            if (list.size() >= kUnimateJobListLimit) {
                break;
            }
        }
        const std::size_t count = list.size();
        const JobStats stats = jobs.stats();
        return ok_json(json{
            {"jobs", std::move(list)},
            {"count", count},
            {"stats", json{
                          {"total", stats.total},
                          {"queued", stats.queued},
                          {"running", stats.running},
                          {"completed", stats.completed},
                          {"failed", stats.failed},
                          {"canceled", stats.canceled},
                      }},
        });
    }
    if (request.method() == http::verb::post) {
        const auto result = jobs.submit(request.body());
        if (!result.ok) {
            return error_response(result.status == 0 ? 500 : result.status,
                                  result.code, result.message, result.hint,
                                  result.fields);
        }
        Response response =
            json_response(http::status::accepted, unimate_job_view(result.job));
        response.set(http::field::location,
                     jobs_base + "/" + result.job.id);
        return response;
    }
    Response response = error_response(405, "method_not_allowed",
                                       "GET or POST");
    response.set(http::field::allow, "GET, POST");
    return response;
}

Response handle_job_item_get(UnimateJobService& jobs,
                             const std::string& jobs_base,
                             const Request& request) {
    std::string id;
    if (!parse_job_id(jobs_base, request, id)) {
        return error_response(404, "not_found", "need /jobs/{id}");
    }
    const auto job = jobs.get(id);
    if (!job.has_value()) {
        return error_response(404, "job_not_found", "job not found");
    }
    return ok_json(unimate_job_view(*job));
}

Response handle_job_item_delete(UnimateJobService& jobs,
                                const std::string& jobs_base,
                                const Request& request) {
    std::string id;
    if (!parse_job_id(jobs_base, request, id)) {
        return error_response(404, "not_found", "need /jobs/{id}");
    }
    const auto result = jobs.cancel(id);
    switch (result) {
        case ol::worker_runtime::CancelResult::not_found:
            return error_response(404, "job_not_found", "job not found");
        case ol::worker_runtime::CancelResult::already_finished:
            return error_response(409, "job_finished",
                                  "job is already finished");
        case ol::worker_runtime::CancelResult::canceled:
        case ol::worker_runtime::CancelResult::cancel_requested: {
            const auto job = jobs.get(id);
            if (!job.has_value()) {
                return error_response(404, "job_not_found", "job not found");
            }
            return ok_json(unimate_job_view(*job));
        }
    }
    return error_response(500, "cancel_failed", "failed to cancel job");
}

Response handle_artifact_get(UnimateJobService& jobs,
                             const std::string& artifacts_base,
                             const Request& request) {
    const ArtifactPath parsed = parse_artifact_path(artifacts_base, request);
    if (!parsed.ok) {
        return error_response(parsed.error_status, parsed.error_code,
                              parsed.error_message);
    }
    const auto job = jobs.get(parsed.job_id);
    if (!job.has_value()) {
        return error_response(404, "job_not_found", "job not found");
    }
    for (const auto& artifact : job->artifacts) {
        if (artifact.name != parsed.name) {
            continue;
        }
        if (artifact.path.empty()) {
            break;
        }
        return read_artifact_response(artifact);
    }
    return error_response(404, "artifact_not_found",
                          "artifact not found in job");
}

} // namespace ol::adapters::unimateworker::detail
