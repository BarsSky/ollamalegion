#pragma once

#include "engine_service.hpp"

#include <string>
#include <vector>

namespace ol::adapters::cppworker {

struct FallbackToolCallParseResult {
    bool parsed = false;
    std::string text;
    std::vector<EngineToolCall> tool_calls;
};

// Qwen/Hermes-style <tool_call> blocks (JSON or <function=...> XML).
FallbackToolCallParseResult parse_fallback_tool_calls(std::string text);

}  // namespace ol::adapters::cppworker
