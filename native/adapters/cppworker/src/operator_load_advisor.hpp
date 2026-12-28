#pragma once

#include <algorithm>
#include <cctype>
#include <cstdlib>
#include <cstdint>
#include <map>
#include <optional>
#include <string>
#include <vector>

namespace ol::adapters::cppworker {

struct OperatorAdvisorModel {
    bool moe = false;
    std::uint64_t size_bytes = 0;
    std::uint32_t n_layers = 0;
    std::uint32_t n_heads = 0;
    std::uint32_t n_kv_heads = 0;
    std::uint32_t key_length = 0;
    std::uint32_t value_length = 0;
    std::uint32_t nextn_layers = 0;
    std::string architecture;
};

struct OperatorAdvisorBudget {
    std::uint64_t free_vram_bytes = 0;
    std::uint64_t free_ram_bytes = 0;
};

struct OperatorAdvisorRecommendation {
    bool estimated = false;
    bool moe = false;
    bool local_fit = false;
    bool rpc_recommended = false;
    std::optional<std::int32_t> n_cpu_moe;
    std::optional<std::int32_t> moe_cache_mib;
    int recommended_gpu_layers = 0;
    std::string recommended_load_mode = "auto";
    std::string reason;
    std::string fit_reason;
    std::vector<std::string> warnings;
    std::map<std::string, std::uint64_t> budget;
};

inline bool mtp_feature_gate_enabled() {
    const char* env = std::getenv("CPPWORKER_ENABLE_MTP");
    if (env == nullptr) return false;
    std::string value(env);
    for (char& ch : value) {
        ch = static_cast<char>(std::tolower(static_cast<unsigned char>(ch)));
    }
    return value == "1" || value == "true";
}

inline OperatorAdvisorRecommendation recommend_operator_load(
    const OperatorAdvisorModel& model, const OperatorAdvisorBudget& budget,
    std::uint32_t context_size, const std::string& kv_cache_type,
    int base_gpu_layers) {
    OperatorAdvisorRecommendation out;
    out.estimated = true;
    out.moe = model.moe;
    out.recommended_gpu_layers = base_gpu_layers;
    out.local_fit = true;
    if (!model.moe) {
        out.reason = "not a MoE model; operatorLoad is not required";
        out.recommended_load_mode = "auto";
        return out;
    }
    if (model.size_bytes == 0 || model.n_layers == 0) {
        out.estimated = false;
        out.local_fit = false;
        out.warnings.push_back("model geometry is unknown (layers/size)");
        return out;
    }
    if (budget.free_vram_bytes == 0 || budget.free_ram_bytes == 0) {
        out.estimated = false;
        out.local_fit = false;
        out.warnings.push_back(
            "free VRAM/RAM budget is unavailable; no operatorLoad recommendation");
        return out;
    }
    constexpr std::uint64_t kMiB = 1024ull * 1024ull;
    const std::uint64_t size = model.size_bytes;
    const double trunk_fraction = size >= 20ull * 1024ull * 1024ull * 1024ull
                                      ? 0.10
                                      : 0.30;
    const std::uint64_t trunk_bytes =
        static_cast<std::uint64_t>(static_cast<double>(size) * trunk_fraction);
    const std::uint64_t expert_bytes = size - trunk_bytes;
    const std::uint32_t kv_layers = model.n_layers;
    const std::uint32_t kv_heads =
        model.n_kv_heads > 0 ? model.n_kv_heads : model.n_heads;
    const std::uint32_t key_length =
        model.key_length > 0 ? model.key_length : 0;
    const std::uint32_t value_length =
        model.value_length > 0 ? model.value_length : 0;
    double kv_bytes_per_element = 2.0;
    if (kv_cache_type == "q8_0") kv_bytes_per_element = 1.0;
    if (kv_cache_type == "q4_0") kv_bytes_per_element = 0.5;
    const std::uint64_t kv_bytes = static_cast<std::uint64_t>(
        static_cast<double>(context_size) * kv_layers * kv_heads *
        (static_cast<double>(key_length) + value_length) * kv_bytes_per_element);
    const std::uint64_t overhead = 1024ull * kMiB;
    const bool mtp_enabled =
        model.nextn_layers > 0 && mtp_feature_gate_enabled();
    const std::uint64_t mtp_reserve = mtp_enabled ? 256ull * kMiB : 0;
    const std::uint64_t safe_vram = static_cast<std::uint64_t>(
        static_cast<double>(budget.free_vram_bytes) * 0.85);
    const std::uint64_t safe_ram = static_cast<std::uint64_t>(
        static_cast<double>(budget.free_ram_bytes) * 0.50);
    out.budget = {
        {"freeVramMb", budget.free_vram_bytes / kMiB},
        {"freeRamMb", budget.free_ram_bytes / kMiB},
        {"safeVramMb", safe_vram / kMiB},
        {"safeRamMb", safe_ram / kMiB},
        {"trunkMb", trunk_bytes / kMiB},
        {"expertsMb", expert_bytes / kMiB},
        {"kvMb", kv_bytes / kMiB},
        {"overheadMb", overhead / kMiB},
        {"mtpReserveMb", mtp_reserve / kMiB},
        {"moeBlocks", model.n_layers},
    };
    int best_n = -1;
    int gpu_feasible_n = -1;
    for (std::uint32_t n = 0; n <= model.n_layers; ++n) {
        const std::uint64_t cpu_experts = static_cast<std::uint64_t>(
            static_cast<double>(expert_bytes) * n / model.n_layers);
        const std::uint64_t gpu_experts =
            expert_bytes >= cpu_experts ? expert_bytes - cpu_experts : 0;
        const std::uint64_t gpu_need =
            trunk_bytes + gpu_experts + kv_bytes + overhead + mtp_reserve;
        const std::uint64_t ram_need = cpu_experts + mtp_reserve;
        if (gpu_feasible_n < 0 && gpu_need <= safe_vram) {
            gpu_feasible_n = static_cast<int>(n);
        }
        if (gpu_need <= safe_vram && ram_need <= safe_ram) {
            best_n = static_cast<int>(n);
            break;
        }
    }
    if (best_n < 0) {
        out.local_fit = false;
        out.rpc_recommended = true;
        out.recommended_load_mode = "none";
        if (gpu_feasible_n >= 0) {
            best_n = gpu_feasible_n;
            out.fit_reason =
                "GPU fits, but CPU experts exceed the conservative RAM budget";
        } else {
            best_n = static_cast<int>(model.n_layers);
            out.fit_reason =
                "even with all experts on CPU, VRAM is insufficient";
        }
        out.warnings.push_back(
            "fit is an estimate; worker fit may refuse; use RPC or more RAM/VRAM");
    } else if (best_n > 0) {
        out.recommended_load_mode = "none";
    } else {
        out.recommended_load_mode = "auto";
    }
    out.n_cpu_moe = best_n;
    out.moe_cache_mib = 0;
    if (out.local_fit) {
        out.reason = "estimated fit: nCpuMoe=" + std::to_string(best_n) +
                     " (MoE cache starts at 0)";
    }
    if (out.n_cpu_moe && *out.n_cpu_moe > 0) {
        out.recommended_load_mode = "none";
    }
    if (model.nextn_layers > 0) {
        if (mtp_enabled) {
            out.warnings.push_back(
                "MTP feature gate is enabled; 256 MiB VRAM and 256 MiB RAM "
                "draft reserve is included in the single-sequence fit estimate");
        } else {
            out.warnings.push_back(
                "model has an MTP layer but the MTP feature gate is disabled "
                "(CPPWORKER_ENABLE_MTP=false)");
        }
    }
    out.warnings.push_back(
        "recommendation is an estimate; moeCacheMib starts at 0 and is tuned "
        "after a successful load");
    out.warnings.push_back(
        "MoE cache only caches GPU-assigned layers whose experts are all in CPU "
        "memory; nCpuMoe must cover those layers, otherwise the cache disables");
    return out;
}

}  // namespace ol::adapters::cppworker
