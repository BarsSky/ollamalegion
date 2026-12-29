#pragma once

#include <nlohmann/json.hpp>

#include <cstdint>
#include <string>

namespace ol::adapters::cppworker {

// Internal test seam for the pure KV-plan geometry used by the native
// adapter. Not part of the public worker API.
struct NativeKvPlanTestProbe {
    std::string architecture;
    std::uint64_t n_layers = 0;
    std::uint64_t nextn_predict_layers = 0;
    std::uint64_t full_attention_interval = 0;
    bool has_recurrent_layers = false;
    std::uint64_t explicit_kv_layers = 0;
    std::uint64_t indexer_key_length = 0;
    std::uint64_t n_embd = 0;
    std::uint64_t n_heads = 0;
    std::uint64_t n_kv_heads = 0;
    std::uint64_t key_length = 0;
    std::uint64_t value_length = 0;
    std::uint64_t sliding_window = 0;
    std::string swa_pattern;
    std::uint64_t swa_period = 0;
    std::uint64_t swa_key_length = 0;
    std::uint64_t swa_value_length = 0;
    std::uint64_t loop_count = 0;
    std::uint64_t loop_core_start = 0;
    std::uint64_t loop_core_end = 0;
};

nlohmann::json native_kv_plan_test_probe(const NativeKvPlanTestProbe& probe,
                                         std::uint32_t context,
                                         const std::string& kv_type);

}  // namespace ol::adapters::cppworker
