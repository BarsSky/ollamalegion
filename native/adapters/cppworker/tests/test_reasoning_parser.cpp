#include "reasoning_parser.hpp"

#include <cstdlib>
#include <iostream>
#include <string>

namespace {

using ol::adapters::cppworker::ReasoningSplit;
using ol::adapters::cppworker::ReasoningStreamState;

[[noreturn]] void fail(const std::string& why) {
    std::cerr << "FAIL: " << why << '\n';
    std::exit(1);
}

void check(bool condition, const std::string& why) {
    if (!condition) fail(why);
}

void check_split(const std::string& input, const std::string& reasoning,
                 const std::string& content, bool has) {
    const ReasoningSplit got = ol::adapters::cppworker::split_reasoning_content(input);
    check(got.reasoning == reasoning && got.content == content &&
              got.has_reasoning == has,
          "split mismatch for [" + input + "]: reasoning=[" + got.reasoning +
              "] content=[" + got.content + "] has=" +
              (got.has_reasoning ? "true" : "false"));
}

}  // namespace

int main() {
    check_split("hello", "", "hello", false);
    check_split("<think>r1</think>ans", "r1", "ans", true);
    check_split("<think>r1</think>ans<think>r2</think>final", "r1r2", "ansfinal",
                true);
    check_split("<think>unclosed", "unclosed", "", true);
    check_split("<think><thinking>x</thinking></think>", "x", "", true);
    check_split("answer</think>", "answer", "", true);
    check_split("<reasoning>why</reasoning><|content_text|>visible",
                "why", "visible", true);

    ReasoningStreamState state;
    auto [r1, c1] = state.feed("<thi");
    check(r1.empty() && c1.empty(), "partial opening tag must be held");
    auto [r2, c2] = state.feed("nk>reason");
    check(r2 == "reason" && c2.empty(), "reasoning delta after opening tag");
    auto [r3, c3] = state.feed("ing</th");
    check(r3 == "ing" && c3.empty(), "reasoning delta before split closer");
    auto [r4, c4] = state.feed("ink>answer");
    check(r4.empty() && c4 == "answer", "content delta after closing tag");
    auto [r5, c5] = state.finalize_for_stream();
    check(r5.empty() && c5.empty(), "stream finalize has no pending tail");

    ReasoningStreamState tail;
    auto [rt0, ct0] = tail.feed("hello<thi");
    check(rt0.empty() && ct0 == "hello",
          "stream feed emits resolved text before a held partial tag");
    auto [rt, ct] = tail.finalize_for_stream();
    check(rt.empty() && ct == "<thi",
          "stream finalize releases a held non-tag tail");

    ReasoningStreamState fallback;
    fallback.feed("<think>only reasoning");
    auto [rf, cf] = fallback.finalize();
    check(rf.empty() && cf == "only reasoning",
          "non-stream finalize exposes unclosed reasoning as content");
    auto [rf2, cf2] = fallback.finalize_for_stream();
    check(rf2.empty() && cf2.empty(),
          "second finalize must not duplicate the fallback");

    {
        const auto implied = ol::adapters::cppworker::split_reasoning_content_implied(
            "inside</think>visible");
        check(implied.reasoning == "inside" && implied.content == "visible" &&
                  implied.has_reasoning,
              "implied-open splitter must handle an orphan close");
        const auto all = ol::adapters::cppworker::split_reasoning_content_implied(
            "inside only");
        check(all.reasoning == "inside only" && all.content == "" &&
                  all.has_reasoning,
              "implied-open splitter must keep all text as reasoning");
    }
    check(ol::adapters::cppworker::prompt_opens_reasoning("<think>"),
          "prompt ending with <think> opens reasoning");
    check(!ol::adapters::cppworker::prompt_opens_reasoning("plain prompt"),
          "plain prompt must not open reasoning");
    std::cout << "cppworker reasoning parser tests passed\n";
    return 0;
}
