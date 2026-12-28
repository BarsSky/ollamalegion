#pragma once

#include <string>
#include <string_view>
#include <utility>

namespace ol::adapters::cppworker {

// Port of the non-stream reasoning splitter in cmd/cppworker/reasoning_content.go.
// All known think/channel tag pairs are data, not model-name heuristics.
struct ReasoningSplit {
    std::string reasoning;
    std::string content;
    bool has_reasoning = false;
};

ReasoningSplit split_reasoning_content(std::string_view text);
ReasoningSplit split_reasoning_content_from_prompt(std::string_view prompt,
                                                   std::string_view text);
ReasoningSplit split_reasoning_content_implied(std::string_view text);

// True when the prompt itself ends inside an open reasoning block.
bool prompt_opens_reasoning(std::string_view prompt);

// Returns the currently open reasoning tag pair in `text`, if any.
bool reasoning_open_pair(std::string_view text, std::string& open,
                         std::string& close);

// Incremental splitter used by streaming chat/OpenAI/generate paths. It
// re-splits the accumulated text (O(N^2), same trade-off as the Go worker) and
// holds back a trailing partial tag until it can be resolved.
class ReasoningStreamState {
public:
    void set_implied_open(bool implied_open) { implied_open_ = implied_open; }

    std::pair<std::string, std::string> feed(std::string_view chunk);
    std::pair<std::string, std::string> finalize();
    std::pair<std::string, std::string> finalize_for_stream();

private:
    std::pair<std::string, std::string> finalize_impl(bool allow_unclosed_fallback);
    std::pair<std::string, std::string> split(std::string_view text) const;

    bool implied_open_ = false;
    std::string full_;
    std::string reasoning_all_;
    std::string content_all_;
};

}  // namespace ol::adapters::cppworker
