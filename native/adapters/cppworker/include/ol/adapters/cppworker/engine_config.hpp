#pragma once

#include <cstdint>
#include <string>
#include <vector>

namespace ol::adapters::cppworker {

// One explicitly configured local model. The catalog is supplied by the
// composition root; the module ships no default model path or name. Names are
// the stable identifiers used by the HTTP surfaces and must be unique.
struct CppWorkerModelSpec {
    std::string name;
    std::string path;
};

// Optional direct llama.cpp engine/model service. Disabled by default and
// only operational when the module is built with OL_CPPWORKER_ENABLE_LLAMA=ON
// and this config is enabled with a valid catalog. The model catalog, default
// model and GPU offload choice have no implicit host/model-derived values.
struct CppWorkerEngineConfig {
    bool enabled = false;

    std::vector<CppWorkerModelSpec> models;
    // Optional directory backing the model catalog (used by /api/models/files).
    // The catalog itself remains the explicit configured list.
    std::string models_dir;
    // Optional; used when a request omits the model/name. Must name one of
    // `models` when non-empty.
    std::string default_model;

    // Model offload: 0 keeps the model on CPU. A positive value or -1 is
    // explicit opt-in; nothing is inferred from the host or GPU.
    std::int32_t n_gpu_layers = 0;

    // Optional RPC layout: only active when enabled and rpc_servers is non-empty.
    // Endpoints are explicit "host:port" strings; nothing is inferred.
    bool rpc_enabled = false;
    std::vector<std::string> rpc_servers;
    // Expected donor identity for the optional RPC version/proto gate.
    std::string rpc_llama_build;
    std::string rpc_proto;

    // Optional local llama.cpp rpc-server donor child. Explicitly enabled and
    // explicitly configured; nothing is inferred from the host. The worker's
    // RPC client endpoints remain rpc_servers above.
    bool rpc_server_enabled = false;
    std::string rpc_server_bin;
    std::string rpc_server_bind = "0.0.0.0";
    std::uint16_t rpc_server_port = 50052;
    std::vector<std::string> rpc_server_devices;
    bool rpc_server_restart = true;
    bool rpc_server_debug = false;
    // R901 parity: when no explicit devices are configured, advertise local
    // GPU devices plus CPU to the local RPC child. Default on.
    bool rpc_server_include_cpu = true;
    // Optional externally managed donor address (host:port). When set the
    // worker does not spawn a child; status probes this address and marks
    // itself external.
    std::string rpc_server_external_addr;

    // Context parameters. n_ctx == 0 uses the model's training context.
    // llama.cpp may round effective values; /api/show reports the actual ones.
    // Thread counts of 0 leave the llama.cpp defaults in place.
    std::uint32_t n_ctx = 512;
    std::uint32_t n_batch = 2048;
    std::uint32_t n_ubatch = 512;
    std::uint32_t n_seq_max = 1;
    std::int32_t n_threads = 0;
    std::int32_t n_threads_batch = 0;
    bool check_tensors = false;

    // Bounded greedy generation default when the HTTP request does not carry
    // one. A request-supplied value always wins; 0 is invalid.
    std::uint32_t default_max_tokens = 32;

    // Cooperative engine-execution timeout for generation requests. 0 disables
    // it. The timer starts when the engine call begins (queue wait excluded)
    // and is checked between generated tokens.
    std::uint32_t generation_timeout_ms = 0;

    // Maximum time a generation may wait in the queue before it is completed
    // with 504 (0 disables). A separate timeout worker expires queued jobs even
    // while the active generation is still running.
    std::uint32_t generation_queue_timeout_ms = 0;

    // Cooperative model-load timeout (0 = off). Checked from llama.cpp's
    // progress callback; the load fails with a timeout error when exceeded.
    std::uint32_t load_timeout_ms = 0;

    // Maximum number of generation requests that may wait behind the single
    // active generation. The active request is not counted. Zero (the default)
    // means no waiting queue: one request can run and additional requests get
    // an explicit backpressure response until the slot is free. This is an
    // explicit configuration value, not derived from the host or CPU count.
    std::uint32_t generation_queue_limit = 0;
};

}  // namespace ol::adapters::cppworker
