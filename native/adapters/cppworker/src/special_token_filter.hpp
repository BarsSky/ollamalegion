#pragma once

#include <algorithm>
#include <cstddef>
#include <string>
#include <string_view>
#include <utility>
#include <vector>

namespace ol::adapters::cppworker {

// R1124/R1126 data-driven special-marker filter. drop_tokens are tokenizer
// special-token texts not referenced by the active chat template. A reserved
// <SPECIAL_n> placeholder is dropped unless the template references it.
// Streaming callers hold back a suffix that is a prefix of a dropped token or
// of <SPECIAL_n>; Flush returns it at successful completion.
class SpecialMarkerFilter {
public:
    SpecialMarkerFilter(std::string template_text,
                        std::vector<std::string> drop_tokens)
        : template_(std::move(template_text)),
          drop_(std::move(drop_tokens)) {
        drop_.erase(
            std::remove_if(drop_.begin(), drop_.end(),
                           [this](const std::string& token) {
                               return token.empty() ||
                                      template_.find(token) !=
                                          std::string::npos;
                           }),
            drop_.end());
        std::sort(drop_.begin(), drop_.end(),
                  [](const std::string& lhs, const std::string& rhs) {
                      if (lhs.size() != rhs.size()) return lhs.size() > rhs.size();
                      return lhs < rhs;
                  });
        drop_.erase(std::unique(drop_.begin(), drop_.end()), drop_.end());
    }

    std::string feed(std::string_view chunk) {
        if (template_.empty()) return std::string(chunk);
        pending_.append(chunk.data(), chunk.size());
        std::string out;
        for (;;) {
            const Candidate candidate = next_candidate();
            if (!candidate.found) break;
            if (candidate.placeholder &&
                template_.find(candidate.marker) != std::string::npos) {
                out.append(pending_, 0, candidate.end);
                pending_.erase(0, candidate.end);
                continue;
            }
            out.append(pending_, 0, candidate.start);
            pending_.erase(0, candidate.end);
        }
        const std::size_t hold = partial_suffix_len();
        if (hold > 0) {
            out.append(pending_, 0, pending_.size() - hold);
            pending_.erase(0, pending_.size() - hold);
        } else {
            out.append(pending_);
            pending_.clear();
        }
        return out;
    }

    std::string flush() {
        if (template_.empty()) return {};
        std::string out = std::move(pending_);
        pending_.clear();
        return out;
    }

private:
    struct Candidate {
        bool found = false;
        bool placeholder = false;
        std::size_t start = 0;
        std::size_t end = 0;
        std::string marker;
    };

    Candidate next_candidate() const {
        Candidate best;
        for (const auto& token : drop_) {
            if (token.empty()) continue;
            const std::size_t start = pending_.find(token);
            if (start == std::string::npos) continue;
            const std::size_t end = start + token.size();
            if (!best.found || start < best.start ||
                (start == best.start && end > best.end)) {
                best.found = true;
                best.placeholder = false;
                best.start = start;
                best.end = end;
                best.marker = token;
            }
        }
        std::size_t search = 0;
        while (true) {
            const std::size_t start = pending_.find("<SPECIAL_", search);
            if (start == std::string::npos) break;
            std::size_t end = start + 9;
            std::size_t digits = 0;
            while (end < pending_.size() && pending_[end] >= '0' &&
                   pending_[end] <= '9') {
                ++end;
                ++digits;
            }
            if (digits > 0 && end < pending_.size() && pending_[end] == '>') {
                const std::size_t marker_end = end + 1;
                if (!best.found || start < best.start ||
                    (start == best.start && marker_end > best.end)) {
                    best.found = true;
                    best.placeholder = true;
                    best.start = start;
                    best.end = marker_end;
                    best.marker = pending_.substr(start, marker_end - start);
                }
                break;
            }
            search = start + 1;
        }
        return best;
    }

    std::size_t partial_suffix_len() const {
        std::size_t best = 0;
        for (const auto& token : drop_) {
            if (token.size() <= 1) continue;
            const std::size_t max_len =
                std::min(token.size() - 1, pending_.size());
            for (std::size_t len = max_len; len > best; --len) {
                if (pending_.compare(pending_.size() - len, len, token, 0,
                                     len) == 0) {
                    best = len;
                    break;
                }
            }
        }
        const std::size_t lt = pending_.rfind('<');
        if (lt != std::string::npos) {
            const std::string_view tail(pending_.data() + lt,
                                        pending_.size() - lt);
            constexpr std::string_view prefix = "<SPECIAL_";
            if (prefix.rfind(tail, 0) == 0) {
                best = std::max(best, tail.size());
            } else if (tail.rfind(prefix, 0) == 0) {
                const std::string_view rest = tail.substr(prefix.size());
                if (rest.empty()) {
                    best = std::max(best, tail.size());
                } else {
                    bool digits = true;
                    for (const char c : rest) {
                        if (c < '0' || c > '9') {
                            digits = false;
                            break;
                        }
                    }
                    if (digits) best = std::max(best, tail.size());
                }
            }
        }
        return best;
    }

    std::string template_;
    std::string pending_;
    std::vector<std::string> drop_;
};

}  // namespace ol::adapters::cppworker
