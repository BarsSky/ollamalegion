#include "reasoning_parser.hpp"

#include <algorithm>
#include <array>
#include <vector>

namespace ol::adapters::cppworker {

namespace {

struct TagPair {
    std::string_view open;
    std::string_view close;
};

const std::array<TagPair, 14>& tag_pairs() {
    static const std::array<TagPair, 14> pairs = {{
        {"<think>", "</think>"},
        {"<thought>", "</thought>"},
        {"<|begin_of_thought|>", "<|end_of_thought|>"},
        {"<|thought|>", "<|/thought|>"},
        {"<thinking>", "</thinking>"},
        {"<reasoning>", "</reasoning>"},
        {"<analysis>", "</analysis>"},
        {"<|channel>thought\n", "\n<channel|>"},
        {"<|channel>thought", "<channel|>"},
        {"<|channel>analysis\n", "\n<channel|>"},
        {"<|channel>analysis", "<channel|>"},
        {"<|think>", "<think|>"},
        {"<|channel>", "<channel|>"},
        {"<|content_thinking|>\n", "<|end_message|>"},
    }};
    return pairs;
}

const std::array<std::string_view, 3>& neutral_tags() {
    static const std::array<std::string_view, 3> tags = {
        "<|message_model|>", "<|content_text|>", "<|end_message|>"};
    return tags;
}

void replace_all(std::string& text, std::string_view needle, std::string_view value) {
    if (needle.empty()) return;
    std::size_t pos = 0;
    while ((pos = text.find(needle, pos)) != std::string::npos) {
        text.replace(pos, needle.size(), value);
        pos += value.size();
    }
}

std::string strip_reasoning_markers(std::string_view value) {
    std::string result(value);
    for (const auto& pair : tag_pairs()) {
        replace_all(result, pair.open, {});
        replace_all(result, pair.close, {});
    }
    for (const auto tag : neutral_tags()) {
        replace_all(result, tag, {});
    }
    return result;
}

struct OpenTag {
    bool found = false;
    std::size_t start = 0;
    std::size_t end = 0;
    int kind = -1;
};

OpenTag find_open_tag(std::string_view text, std::size_t from) {
    OpenTag best;
    const auto& pairs = tag_pairs();
    for (std::size_t i = 0; i < pairs.size(); ++i) {
        const std::size_t pos = text.find(pairs[i].open, from);
        if (pos == std::string_view::npos) continue;
        if (!best.found || pos < best.start) {
            best.found = true;
            best.start = pos;
            best.end = pos + pairs[i].open.size();
            best.kind = static_cast<int>(i);
        }
    }
    return best;
}

struct CloseTag {
    bool found = false;
    std::size_t start = 0;
    std::size_t end = 0;
};

CloseTag find_close_tag(std::string_view text, std::size_t from, int kind) {
    const auto& pairs = tag_pairs();
    if (kind >= 0 && static_cast<std::size_t>(kind) < pairs.size()) {
        const auto& pair = pairs[static_cast<std::size_t>(kind)];
        const std::size_t pos = text.find(pair.close, from);
        if (pos != std::string_view::npos) {
            return CloseTag{true, pos, pos + pair.close.size()};
        }
        for (const auto& alt : pairs) {
            if (alt.close == pair.close) continue;
            const std::size_t alt_pos = text.find(alt.close, from);
            if (alt_pos != std::string_view::npos) {
                return CloseTag{true, alt_pos, alt_pos + alt.close.size()};
            }
        }
        return {};
    }
    for (const auto& pair : pairs) {
        const std::size_t pos = text.find(pair.close, from);
        if (pos != std::string_view::npos) {
            return CloseTag{true, pos, pos + pair.close.size()};
        }
    }
    return {};
}

CloseTag first_orphan_close(std::string_view text) {
    CloseTag best;
    for (const auto& pair : tag_pairs()) {
        const std::size_t pos = text.find(pair.close);
        if (pos == std::string_view::npos) continue;
        if (!best.found || pos < best.start) {
            best = CloseTag{true, pos, pos + pair.close.size()};
        }
    }
    return best;
}

bool is_blank(std::string_view text) {
    return std::all_of(text.begin(), text.end(), [](unsigned char c) {
        return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' ||
               c == '\v';
    });
}

std::pair<std::string, std::string> split_implied_open(std::string_view text) {
    const CloseTag close = first_orphan_close(text);
    if (close.found) {
        return {std::string(text.substr(0, close.start)),
                strip_reasoning_markers(text.substr(close.end))};
    }
    if (is_blank(text)) return {};
    return {std::string(text), {}};
}

std::size_t max_tag_len() {
    std::size_t max = 0;
    for (const auto& pair : tag_pairs()) {
        max = std::max(max, pair.open.size());
        max = std::max(max, pair.close.size());
    }
    return max;
}

bool is_proper_tag_prefix(std::string_view suffix) {
    if (suffix.empty()) return false;
    for (const auto& pair : tag_pairs()) {
        if (suffix.size() < pair.open.size() &&
            pair.open.substr(0, suffix.size()) == suffix) {
            return true;
        }
        if (suffix.size() < pair.close.size() &&
            pair.close.substr(0, suffix.size()) == suffix) {
            return true;
        }
    }
    return false;
}

std::size_t trailing_tag_prefix_len(std::string_view text) {
    if (text.empty()) return 0;
    std::size_t max_len = max_tag_len();
    if (max_len > 0) --max_len;
    if (max_len > text.size()) max_len = text.size();
    for (std::size_t n = max_len; n >= 1; --n) {
        if (is_proper_tag_prefix(text.substr(text.size() - n, n))) {
            return n;
        }
    }
    return 0;
}

}  // namespace

ReasoningSplit split_reasoning_content(std::string_view text) {
    ReasoningSplit result;
    if (text.empty()) return result;

    std::string reasoning;
    std::string content;
    std::size_t pos = 0;
    bool found_any = false;
    while (pos < text.size()) {
        const OpenTag open = find_open_tag(text, pos);
        if (!open.found) {
            content.append(text.substr(pos));
            break;
        }
        content.append(text.substr(pos, open.start - pos));
        const CloseTag close = find_close_tag(text, open.end, open.kind);
        if (!close.found) {
            reasoning.append(text.substr(open.end));
            found_any = true;
            break;
        }
        // Nested markers inside a reasoning block are stripped below.
        reasoning.append(text.substr(open.end, close.start - open.end));
        found_any = true;
        pos = close.end;
    }

    if (!found_any) {
        const CloseTag orphan = first_orphan_close(content);
        if (orphan.found && orphan.start > 0) {
            result.reasoning = strip_reasoning_markers(
                std::string_view(content).substr(0, orphan.start));
            result.content = strip_reasoning_markers(
                std::string_view(content).substr(orphan.end));
            result.has_reasoning = true;
            return result;
        }
    }

    result.reasoning = strip_reasoning_markers(reasoning);
    result.content = strip_reasoning_markers(content);
    result.has_reasoning = found_any;
    return result;
}

ReasoningSplit split_reasoning_content_from_prompt(std::string_view prompt,
                                                   std::string_view text) {
    if (!prompt_opens_reasoning(prompt)) {
        return split_reasoning_content(text);
    }
    const CloseTag close = first_orphan_close(text);
    if (close.found) {
        ReasoningSplit result;
        result.reasoning = std::string(text.substr(0, close.start));
        result.content = strip_reasoning_markers(text.substr(close.end));
        result.has_reasoning = true;
        return result;
    }
    ReasoningSplit result;
    result.reasoning = std::string(text);
    result.has_reasoning = !is_blank(text);
    return result;
}

ReasoningSplit split_reasoning_content_implied(std::string_view text) {
    const CloseTag close = first_orphan_close(text);
    if (close.found) {
        ReasoningSplit result;
        result.reasoning = std::string(text.substr(0, close.start));
        result.content = strip_reasoning_markers(text.substr(close.end));
        result.has_reasoning = true;
        return result;
    }
    ReasoningSplit result;
    result.reasoning = std::string(text);
    result.has_reasoning = !is_blank(text);
    return result;
}

bool prompt_opens_reasoning(std::string_view prompt) {
    if (prompt.empty()) return false;
    std::size_t last_open_end = 0;
    std::size_t last_close_end = 0;
    for (const auto& pair : tag_pairs()) {
        const std::size_t open_pos = prompt.rfind(pair.open);
        if (open_pos != std::string_view::npos) {
            last_open_end = std::max(last_open_end, open_pos + pair.open.size());
        }
        const std::size_t close_pos = prompt.rfind(pair.close);
        if (close_pos != std::string_view::npos) {
            last_close_end =
                std::max(last_close_end, close_pos + pair.close.size());
        }
    }
    return last_open_end > last_close_end;
}

bool reasoning_open_pair(std::string_view text, std::string& open,
                         std::string& close) {
    if (text.empty()) return false;
    std::size_t best_open = std::string_view::npos;
    std::size_t best_open_end = 0;
    std::size_t best_close_end = 0;
    const TagPair* best = nullptr;
    for (const auto& pair : tag_pairs()) {
        const std::size_t open_pos = text.rfind(pair.open);
        if (open_pos == std::string_view::npos) continue;
        const std::size_t open_end = open_pos + pair.open.size();
        if (best == nullptr || open_pos > best_open) {
            best_open = open_pos;
            best_open_end = open_end;
            best_close_end = 0;
            const std::size_t close_pos = text.rfind(pair.close);
            if (close_pos != std::string_view::npos) {
                best_close_end = close_pos + pair.close.size();
            }
            best = &pair;
        }
    }
    if (best == nullptr || best_close_end > best_open_end) return false;
    open = std::string(best->open);
    close = std::string(best->close);
    return true;
}

std::pair<std::string, std::string> ReasoningStreamState::split(
    std::string_view text) const {
    if (implied_open_) return split_implied_open(text);
    const ReasoningSplit parsed = split_reasoning_content(text);
    return {parsed.reasoning, parsed.content};
}

std::pair<std::string, std::string> ReasoningStreamState::feed(
    std::string_view chunk) {
    if (chunk.empty()) return {};
    full_.append(chunk);
    const std::size_t hold = trailing_tag_prefix_len(full_);
    const std::string_view safe =
        std::string_view(full_).substr(0, full_.size() - hold);
    auto [reasoning, content] = split(safe);

    std::string reasoning_delta;
    std::string content_delta;
    if (reasoning.size() >= reasoning_all_.size()) {
        reasoning_delta = reasoning.substr(reasoning_all_.size());
    }
    if (content.size() >= content_all_.size()) {
        content_delta = content.substr(content_all_.size());
    }
    reasoning_all_ = std::move(reasoning);
    content_all_ = std::move(content);
    return {reasoning_delta, content_delta};
}

std::pair<std::string, std::string> ReasoningStreamState::finalize_impl(
    bool allow_unclosed_fallback) {
    if (full_.empty()) return {};
    auto [reasoning, content] = split(full_);
    std::string reasoning_delta;
    std::string content_delta;
    if (reasoning.size() >= reasoning_all_.size()) {
        reasoning_delta = reasoning.substr(reasoning_all_.size());
    }
    if (content.size() >= content_all_.size()) {
        content_delta = content.substr(content_all_.size());
    }
    if (allow_unclosed_fallback && !implied_open_ && is_blank(content) &&
        !is_blank(reasoning)) {
        content_delta = reasoning;
    }
    reasoning_all_ = std::move(reasoning);
    content_all_ = std::move(content);
    return {reasoning_delta, content_delta};
}

std::pair<std::string, std::string> ReasoningStreamState::finalize() {
    return finalize_impl(true);
}

std::pair<std::string, std::string>
ReasoningStreamState::finalize_for_stream() {
    return finalize_impl(false);
}

}  // namespace ol::adapters::cppworker
