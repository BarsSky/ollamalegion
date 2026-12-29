#include "llama.h"

#include "ggml-backend.h"

#include <cstddef>
#include <cstdlib>
#include <iostream>
#include <string>

#ifndef OL_CPPWORKER_LLAMA_EXPECT_GPU_OFFLOAD
#define OL_CPPWORKER_LLAMA_EXPECT_GPU_OFFLOAD 0
#endif

namespace {

const char* device_type_name(enum ggml_backend_dev_type type) {
    switch (type) {
        case GGML_BACKEND_DEVICE_TYPE_CPU:
            return "CPU";
        case GGML_BACKEND_DEVICE_TYPE_GPU:
            return "GPU";
        case GGML_BACKEND_DEVICE_TYPE_IGPU:
            return "IGPU";
        case GGML_BACKEND_DEVICE_TYPE_ACCEL:
            return "ACCEL";
        case GGML_BACKEND_DEVICE_TYPE_META:
            return "META";
    }
    return "UNKNOWN";
}

bool ascii_space(unsigned char value) {
    return value == ' ' || value == '\t' || value == '\r' || value == '\n';
}

std::string normalized_env_value(const char* raw) {
    std::string value{raw};
    std::size_t begin = 0;
    while (begin < value.size() &&
           ascii_space(static_cast<unsigned char>(value[begin]))) {
        ++begin;
    }
    std::size_t end = value.size();
    while (end > begin &&
           ascii_space(static_cast<unsigned char>(value[end - 1]))) {
        --end;
    }
    std::string result = value.substr(begin, end - begin);
    for (char& ch : result) {
        if (ch >= 'A' && ch <= 'Z') {
            ch = static_cast<char>(ch - 'A' + 'a');
        }
    }
    return result;
}

bool apply_env_expectation(bool& expected_gpu_offload) {
    const char* raw = std::getenv("OL_CPPWORKER_LLAMA_EXPECT_GPU_OFFLOAD");
    if (raw == nullptr) {
        return true;
    }
    const std::string value = normalized_env_value(raw);
    if (value == "1" || value == "true" || value == "yes" || value == "on") {
        expected_gpu_offload = true;
        return true;
    }
    if (value == "0" || value == "false" || value == "no" || value == "off") {
        expected_gpu_offload = false;
        return true;
    }
    return false;
}

} // namespace

int main() {
    bool expected_gpu_offload = OL_CPPWORKER_LLAMA_EXPECT_GPU_OFFLOAD != 0;
    if (!apply_env_expectation(expected_gpu_offload)) {
        std::cerr << "invalid OL_CPPWORKER_LLAMA_EXPECT_GPU_OFFLOAD; use "
                     "1/true/yes/on or 0/false/no/off\n";
        return 2;
    }

    llama_backend_init();

    const llama_model_params model_params = llama_model_default_params();
    const llama_context_params context_params = llama_context_default_params();
    const char* version = llama_version();
    const char* system_info = llama_print_system_info();
    const bool gpu_offload = llama_supports_gpu_offload();
    const bool rpc_offload = llama_supports_rpc();

    const std::size_t device_count = ggml_backend_dev_count();
    std::size_t gpu_device_count = 0;
    for (std::size_t i = 0; i < device_count; ++i) {
        ggml_backend_dev_t device = ggml_backend_dev_get(i);
        if (device == nullptr) {
            std::cout << "backend_device[" << i << "]=<null>\n";
            continue;
        }
        const enum ggml_backend_dev_type type = ggml_backend_dev_type(device);
        if (type == GGML_BACKEND_DEVICE_TYPE_GPU ||
            type == GGML_BACKEND_DEVICE_TYPE_IGPU) {
            ++gpu_device_count;
        }
        const char* name = ggml_backend_dev_name(device);
        const char* description = ggml_backend_dev_description(device);
        ggml_backend_reg_t registry = ggml_backend_dev_backend_reg(device);
        const char* backend =
            registry != nullptr ? ggml_backend_reg_name(registry) : nullptr;
        std::cout << "backend_device[" << i << "]="
                  << (name != nullptr ? name : "<null>")
                  << " backend=" << (backend != nullptr ? backend : "<null>")
                  << " type=" << device_type_name(type)
                  << " description="
                  << (description != nullptr ? description : "<null>") << '\n';
    }

    std::cout << "llama_version=" << (version != nullptr ? version : "<null>")
              << '\n';
    std::cout << "llama_system_info="
              << (system_info != nullptr ? system_info : "<null>") << '\n';
    std::cout << "model_defaults.n_gpu_layers=" << model_params.n_gpu_layers
              << '\n';
    std::cout << "context_defaults.n_ctx=" << context_params.n_ctx
              << " n_batch=" << context_params.n_batch
              << " n_ubatch=" << context_params.n_ubatch << '\n';
    std::cout << "expected_gpu_offload="
              << (expected_gpu_offload ? "true" : "false") << '\n';
    std::cout << "gpu_offload_supported=" << (gpu_offload ? "true" : "false")
              << " rpc_supported=" << (rpc_offload ? "true" : "false")
              << '\n';
    std::cout << "backend_device_count=" << device_count
              << " gpu_device_count=" << gpu_device_count << '\n';

    // CPU-only builds still link the RPC backend (the native worker is an RPC
    // client and now also builds the donor binary). llama_supports_gpu_offload()
    // deliberately reports true when RPC is available even with no local GPU
    // device, so accept that combination while keeping the GPU-device check for
    // CUDA/Vulkan builds.
    const bool visibility_ok =
        expected_gpu_offload
            ? (gpu_offload && gpu_device_count > 0 &&
               ggml_backend_dev_by_type(GGML_BACKEND_DEVICE_TYPE_GPU) != nullptr)
            : (gpu_device_count == 0 && (!gpu_offload || rpc_offload));
    const bool ok = version != nullptr && version[0] != '\0' &&
                    system_info != nullptr && system_info[0] != '\0' &&
                    context_params.n_ctx > 0 && context_params.n_batch > 0 &&
                    device_count > 0 && visibility_ok;

    llama_backend_free();

    if (!ok) {
        std::cerr << "llama.cpp smoke failed: expected_gpu_offload="
                  << (expected_gpu_offload ? "true" : "false")
                  << " gpu_offload_supported="
                  << (gpu_offload ? "true" : "false")
                  << " gpu_device_count=" << gpu_device_count << '\n';
        return 1;
    }
    return 0;
}
