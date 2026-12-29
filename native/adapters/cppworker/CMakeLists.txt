cmake_minimum_required(VERSION 3.20)

project(ol_cppworker_adapter LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)

option(OL_CPPWORKER_ADAPTER_BUILD_TESTS "Build cppworker adapter tests" ON)

# R1118 Stage 0/1b/2a opt-in direct llama.cpp slice: build llama.cpp as a static
# library (CPU by default; CUDA or Vulkan opt-in), the RAII native engine, a
# minimal single-model engine service wired into the adapter, and a bounded
# single-worker async generation queue. OFF keeps the default adapter build and
# its tests unchanged and makes the engine routes return 503.
option(OL_CPPWORKER_ENABLE_LLAMA "Build the opt-in direct llama.cpp engine slice" OFF)
# CUDA spike (Windows/MSVC only). Select the target architecture with
# CMAKE_CUDA_ARCHITECTURES; this module hardcodes none.
option(OL_CPPWORKER_LLAMA_CUDA
    "Build the opt-in llama.cpp CUDA backend (requires MSVC and OL_CPPWORKER_ENABLE_LLAMA=ON)"
    OFF)
# Vulkan spike (Windows/MSVC only), mutually exclusive with the CUDA spike.
option(OL_CPPWORKER_LLAMA_VULKAN
    "Build the opt-in llama.cpp Vulkan backend (requires MSVC and OL_CPPWORKER_ENABLE_LLAMA=ON)"
    OFF)
if(OL_CPPWORKER_LLAMA_CUDA AND NOT OL_CPPWORKER_ENABLE_LLAMA)
    message(FATAL_ERROR
        "OL_CPPWORKER_LLAMA_CUDA requires OL_CPPWORKER_ENABLE_LLAMA=ON")
endif()
if(OL_CPPWORKER_LLAMA_CUDA AND NOT MSVC)
    message(FATAL_ERROR
        "OL_CPPWORKER_LLAMA_CUDA supports MSVC only; MinGW+CUDA is not supported")
endif()
if(OL_CPPWORKER_LLAMA_VULKAN AND NOT OL_CPPWORKER_ENABLE_LLAMA)
    message(FATAL_ERROR
        "OL_CPPWORKER_LLAMA_VULKAN requires OL_CPPWORKER_ENABLE_LLAMA=ON")
endif()
if(OL_CPPWORKER_LLAMA_VULKAN AND NOT MSVC)
    message(FATAL_ERROR
        "OL_CPPWORKER_LLAMA_VULKAN supports MSVC only; MinGW+Vulkan is not supported")
endif()
if(OL_CPPWORKER_LLAMA_VULKAN AND OL_CPPWORKER_LLAMA_CUDA)
    message(FATAL_ERROR
        "OL_CPPWORKER_LLAMA_VULKAN and OL_CPPWORKER_LLAMA_CUDA are mutually exclusive")
endif()
set(OL_CPPWORKER_LLAMA_SOURCE_DIR
    "${CMAKE_CURRENT_SOURCE_DIR}/../../../c/llama.cpp"
    CACHE PATH "llama.cpp source tree used by OL_CPPWORKER_ENABLE_LLAMA"
)
mark_as_advanced(OL_CPPWORKER_LLAMA_SOURCE_DIR)

# The common runtime owns Boost.Beast/Asio resolution from
# OL_BOOST_INCLUDE_DIR (preferred) or BOOST_ROOT and exports the header-only
# include path (plus vendored nlohmann/json) through ol_worker_runtime. The
# adapter links no compiled Boost library and hardcodes no machine paths.
if(NOT TARGET ol_worker_runtime)
    # This adapter's test executables replace the common runtime's own tests.
    set(OL_WORKER_RUNTIME_BUILD_TESTS OFF)
    add_subdirectory(
        "${CMAKE_CURRENT_SOURCE_DIR}/../../worker-runtime"
        "${CMAKE_CURRENT_BINARY_DIR}/worker-runtime"
    )
endif()

# Adapter library: health/version, opt-in registration and engine route wiring.
# The default (LLAMA-OFF) build links no llama.cpp; with
# OL_CPPWORKER_ENABLE_LLAMA=ON the adapter links the owned engine service and
# engine library below.
add_library(ol_cppworker_adapter STATIC
    src/cppworker_adapter.cpp
    src/engine_service.cpp
    src/generation_scheduler.cpp
    src/reasoning_parser.cpp
    src/hf_client.cpp
    src/hf_download.cpp
    src/sha256/sha256.cpp
    src/rpc_server_child.cpp
)
target_include_directories(ol_cppworker_adapter PUBLIC
    "${CMAKE_CURRENT_SOURCE_DIR}/include"
)
target_include_directories(ol_cppworker_adapter PRIVATE
    "${CMAKE_CURRENT_SOURCE_DIR}/src"
)
target_link_libraries(ol_cppworker_adapter PUBLIC ol_worker_runtime)
if(WIN32)
    target_link_libraries(ol_cppworker_adapter PRIVATE winhttp ws2_32)
endif()

# Minimal standalone composition root: explicitly configured host/port, token
# and model catalog; no host/GPU/model defaults are inferred. An engine-enabled
# build exposes the same Stage 2b '/api/generate' surfaces.
add_executable(ol_cppworker src/main.cpp)
target_link_libraries(ol_cppworker PRIVATE ol_cppworker_adapter)
target_compile_features(ol_cppworker PRIVATE cxx_std_17)

if(OL_CPPWORKER_ENABLE_LLAMA)
    if(NOT EXISTS "${OL_CPPWORKER_LLAMA_SOURCE_DIR}/CMakeLists.txt")
        message(FATAL_ERROR
            "llama.cpp was not found at '${OL_CPPWORKER_LLAMA_SOURCE_DIR}'. "
            "Set OL_CPPWORKER_LLAMA_SOURCE_DIR to the c/llama.cpp checkout.")
    endif()

    if(NOT TARGET llama)
        # Keep the opt-in llama build self-contained: static llama/ggml and
        # the common chat-template library, CPU-only unless CUDA or Vulkan is
        # enabled, without tools/server/examples/tests/app/mtmd or other GPU
        # backends.
        set(BUILD_SHARED_LIBS OFF)
        set(LLAMA_BUILD_COMMON ON)
        set(LLAMA_BUILD_TESTS OFF)
        set(LLAMA_BUILD_EXAMPLES OFF)
        set(LLAMA_BUILD_TOOLS OFF)
        set(LLAMA_BUILD_SERVER OFF)
        set(LLAMA_BUILD_APP OFF)
        set(LLAMA_BUILD_UI OFF)
        set(LLAMA_BUILD_MTMD OFF)
        set(LLAMA_CONNECT OFF)
        set(LLAMA_USE_SYSTEM_GGML OFF)
        set(LLAMA_TOOLS_INSTALL OFF)
        set(LLAMA_TESTS_INSTALL OFF)

        set(GGML_BUILD_TESTS OFF)
        set(GGML_BUILD_EXAMPLES OFF)
        set(GGML_BACKEND_DL OFF)
        set(GGML_CCACHE OFF)
        set(GGML_CPU ON)
        set(GGML_BLAS OFF)
        if(OL_CPPWORKER_LLAMA_CUDA)
            set(GGML_CUDA ON)
            set(GGML_CUDA_NCCL OFF)
        else()
            set(GGML_CUDA OFF)
        endif()
        set(GGML_HIP OFF)
        set(GGML_METAL OFF)
        set(GGML_MUSA OFF)
        set(GGML_OPENCL OFF)
        set(GGML_RPC ON)
        set(GGML_SYCL OFF)
        if(OL_CPPWORKER_LLAMA_VULKAN)
            set(GGML_VULKAN ON)
        else()
            set(GGML_VULKAN OFF)
        endif()
        set(GGML_WEBGPU OFF)

        add_subdirectory(
            "${OL_CPPWORKER_LLAMA_SOURCE_DIR}"
            "${CMAKE_CURRENT_BINARY_DIR}/llama.cpp"
        )
    endif()

    # R1250/R1115 foundation: build the llama.cpp RPC donor binary next to the
    # native worker so a local rpc-server child/donor can be tested without a
    # separate image. The worker still owns its RPC client role until the
    # process supervisor is wired.
    if(EXISTS "${OL_CPPWORKER_LLAMA_SOURCE_DIR}/tools/rpc/CMakeLists.txt" AND TARGET ggml)
        add_subdirectory(
            "${OL_CPPWORKER_LLAMA_SOURCE_DIR}/tools/rpc"
            "${CMAKE_CURRENT_BINARY_DIR}/rpc-tools"
        )
    endif()

    if(MINGW AND TARGET ggml-cpu)
        # This MinGW-w64 header set advertises _WIN32_WINNT=0x0A00 but does
        # not provide THREAD_POWER_THROTTLING_STATE. Target the older guard in
        # ggml-cpu.c; the MSVC build keeps the Windows 11 optimization.
        target_compile_definitions(ggml-cpu PRIVATE _WIN32_WINNT=0x0601)
    endif()

    # Stage 1 native engine library. It is built only when the direct llama.cpp
    # integration is enabled and is linked into the adapter's owned single-model
    # service (Stage 1b); there is still no scheduler or implicit model load.
    add_library(ol_cppworker_llama_engine STATIC
        src/llama_engine.cpp
        "${CMAKE_CURRENT_SOURCE_DIR}/../../../c/bridge/csrc/mtp_helper.cpp"
        "${CMAKE_CURRENT_SOURCE_DIR}/../../../c/bridge/reasoning_budget.c"
    )
    set_source_files_properties(
        "${CMAKE_CURRENT_SOURCE_DIR}/../../../c/bridge/reasoning_budget.c"
        PROPERTIES LANGUAGE CXX
    )
    target_include_directories(ol_cppworker_llama_engine PUBLIC
        "${CMAKE_CURRENT_SOURCE_DIR}/src"
    )
    target_include_directories(ol_cppworker_llama_engine PRIVATE
        "${CMAKE_CURRENT_SOURCE_DIR}/../../../c/bridge"
    )
    target_link_libraries(ol_cppworker_llama_engine PRIVATE llama llama-common)
    target_compile_features(ol_cppworker_llama_engine PRIVATE cxx_std_17)

    # The adapter's owned engine service is compiled into the adapter library.
    # OFF builds compile the same service source with its unavailable path.
    target_compile_definitions(ol_cppworker_adapter
        PRIVATE OL_CPPWORKER_ENGINE_ENABLED=1)
    target_include_directories(ol_cppworker_adapter PRIVATE
        "${OL_CPPWORKER_LLAMA_SOURCE_DIR}/ggml/include")
    target_link_libraries(ol_cppworker_adapter
        PRIVATE ol_cppworker_llama_engine ggml)

    add_executable(ol_cppworker_llama_smoke tests/llama_smoke.cpp)
    target_link_libraries(ol_cppworker_llama_smoke PRIVATE llama)
    target_compile_features(ol_cppworker_llama_smoke PRIVATE cxx_std_17)
    if(OL_CPPWORKER_LLAMA_CUDA OR OL_CPPWORKER_LLAMA_VULKAN)
        target_compile_definitions(ol_cppworker_llama_smoke
            PRIVATE OL_CPPWORKER_LLAMA_EXPECT_GPU_OFFLOAD=1)
    else()
        target_compile_definitions(ol_cppworker_llama_smoke
            PRIVATE OL_CPPWORKER_LLAMA_EXPECT_GPU_OFFLOAD=0)
    endif()
endif()

if(OL_CPPWORKER_ADAPTER_BUILD_TESTS)
    enable_testing()
    add_executable(ol_cppworker_adapter_tests tests/test_cppworker_adapter.cpp)
    target_link_libraries(ol_cppworker_adapter_tests PRIVATE ol_cppworker_adapter)
    target_include_directories(ol_cppworker_adapter_tests
        PRIVATE "${CMAKE_CURRENT_SOURCE_DIR}/src")
    add_test(NAME ol_cppworker_adapter COMMAND ol_cppworker_adapter_tests)

    add_executable(ol_cppworker_slot_scheduler_tests
        tests/test_slot_scheduler.cpp)
    target_link_libraries(ol_cppworker_slot_scheduler_tests
        PRIVATE ol_cppworker_adapter)
    target_include_directories(ol_cppworker_slot_scheduler_tests
        PRIVATE "${CMAKE_CURRENT_SOURCE_DIR}/src")
    add_test(NAME ol_cppworker_slot_scheduler
        COMMAND ol_cppworker_slot_scheduler_tests)

    add_executable(ol_cppworker_reasoning_tests
        tests/test_reasoning_parser.cpp
        src/reasoning_parser.cpp)
    target_include_directories(ol_cppworker_reasoning_tests
        PRIVATE "${CMAKE_CURRENT_SOURCE_DIR}/src")
    target_compile_features(ol_cppworker_reasoning_tests PRIVATE cxx_std_17)
    add_test(NAME ol_cppworker_reasoning
        COMMAND ol_cppworker_reasoning_tests)

    add_test(NAME ol_cppworker_cli_help COMMAND ol_cppworker --help)

    add_executable(ol_cppworker_registration_tests
        tests/test_cppworker_registration.cpp)
    target_link_libraries(ol_cppworker_registration_tests
        PRIVATE ol_cppworker_adapter)
    add_test(NAME ol_cppworker_registration
        COMMAND ol_cppworker_registration_tests)

    if(OL_CPPWORKER_ENABLE_LLAMA)
        add_test(NAME ol_cppworker_llama_smoke
            COMMAND ol_cppworker_llama_smoke)

        # The async generation tests use a deterministic gate in the engine
        # worker (not a production hook). Only this opt-in test build sees it.
        target_compile_definitions(ol_cppworker_adapter
            PRIVATE OL_CPPWORKER_TEST_HOOKS=1)

        # Stage 1 engine test. The tiny GGUF fixture is generated deterministically
        # in the build tree by gguf-py; no model weights are checked in or
        # downloaded. The model path is passed only to the test executable.
        find_package(Python3 COMPONENTS Interpreter REQUIRED)
        set(OL_CPPWORKER_GGUF_PY_DIR
            "${OL_CPPWORKER_LLAMA_SOURCE_DIR}/gguf-py"
            CACHE PATH "llama.cpp gguf-py tree used to generate the tiny engine test model"
        )
        mark_as_advanced(OL_CPPWORKER_GGUF_PY_DIR)
        if(NOT EXISTS "${OL_CPPWORKER_GGUF_PY_DIR}/gguf/__init__.py")
            message(FATAL_ERROR
                "gguf-py was not found at '${OL_CPPWORKER_GGUF_PY_DIR}'. "
                "Set OL_CPPWORKER_GGUF_PY_DIR to the c/llama.cpp/gguf-py directory.")
        endif()
        set(OL_CPPWORKER_TINY_GGUF
            "${CMAKE_CURRENT_BINARY_DIR}/test-models/tiny_llama.gguf")
        set(OL_CPPWORKER_TINY_EOS_GGUF
            "${CMAKE_CURRENT_BINARY_DIR}/test-models/tiny_llama_eos.gguf")
        set(OL_CPPWORKER_TINY_SPECIAL_GGUF
            "${CMAKE_CURRENT_BINARY_DIR}/test-models/tiny_llama_special.gguf")
        set(OL_CPPWORKER_TINY_SWA_GGUF
            "${CMAKE_CURRENT_BINARY_DIR}/test-models/tiny_llama_swa.gguf")
        file(MAKE_DIRECTORY "${CMAKE_CURRENT_BINARY_DIR}/test-models")
        add_custom_command(
            OUTPUT
                "${OL_CPPWORKER_TINY_GGUF}"
                "${OL_CPPWORKER_TINY_EOS_GGUF}"
                "${OL_CPPWORKER_TINY_SPECIAL_GGUF}"
                "${OL_CPPWORKER_TINY_SWA_GGUF}"
            COMMAND "${Python3_EXECUTABLE}"
                "${CMAKE_CURRENT_SOURCE_DIR}/tests/make_tiny_llama_gguf.py"
                --gguf-py "${OL_CPPWORKER_GGUF_PY_DIR}"
                --output "${OL_CPPWORKER_TINY_GGUF}"
            COMMAND "${Python3_EXECUTABLE}"
                "${CMAKE_CURRENT_SOURCE_DIR}/tests/make_tiny_llama_gguf.py"
                --gguf-py "${OL_CPPWORKER_GGUF_PY_DIR}"
                --eos-token-id 0
                --output "${OL_CPPWORKER_TINY_EOS_GGUF}"
            COMMAND "${Python3_EXECUTABLE}"
                "${CMAKE_CURRENT_SOURCE_DIR}/tests/make_tiny_llama_gguf.py"
                --gguf-py "${OL_CPPWORKER_GGUF_PY_DIR}"
                --special-token-zero
                --chat-template "template without markers"
                --output "${OL_CPPWORKER_TINY_SPECIAL_GGUF}"
            COMMAND "${Python3_EXECUTABLE}"
                "${CMAKE_CURRENT_SOURCE_DIR}/tests/make_tiny_llama_gguf.py"
                --gguf-py "${OL_CPPWORKER_GGUF_PY_DIR}"
                --sliding-window 128
                --output "${OL_CPPWORKER_TINY_SWA_GGUF}"
            DEPENDS
                "${CMAKE_CURRENT_SOURCE_DIR}/tests/make_tiny_llama_gguf.py"
            COMMENT "Generating deterministic tiny Llama GGUF test fixtures"
            VERBATIM
        )
        add_custom_target(ol_cppworker_tiny_llama_gguf
            DEPENDS
                "${OL_CPPWORKER_TINY_GGUF}"
                "${OL_CPPWORKER_TINY_EOS_GGUF}"
                "${OL_CPPWORKER_TINY_SPECIAL_GGUF}"
                "${OL_CPPWORKER_TINY_SWA_GGUF}")

        add_executable(ol_cppworker_llama_engine_tests
            tests/test_llama_engine.cpp)
        target_link_libraries(ol_cppworker_llama_engine_tests
            PRIVATE ol_cppworker_llama_engine)
        target_compile_features(ol_cppworker_llama_engine_tests PRIVATE cxx_std_17)
        add_dependencies(ol_cppworker_llama_engine_tests
            ol_cppworker_tiny_llama_gguf)
        add_test(NAME ol_cppworker_llama_engine
            COMMAND ol_cppworker_llama_engine_tests
                "${OL_CPPWORKER_TINY_GGUF}"
                "${OL_CPPWORKER_TINY_EOS_GGUF}"
                "${OL_CPPWORKER_TINY_SPECIAL_GGUF}")

        # Stage 1b adapter route integration test: catalog, explicit load/unload,
        # tags/show, non-stream generate, auth and 503 unavailable behavior.
        add_executable(ol_cppworker_llama_routes_tests
            tests/test_cppworker_engine_routes.cpp)
        target_link_libraries(ol_cppworker_llama_routes_tests
            PRIVATE ol_cppworker_adapter)
        target_include_directories(ol_cppworker_llama_routes_tests
            PRIVATE "${CMAKE_CURRENT_SOURCE_DIR}/src")
        target_compile_features(ol_cppworker_llama_routes_tests PRIVATE cxx_std_17)
        add_dependencies(ol_cppworker_llama_routes_tests
            ol_cppworker_tiny_llama_gguf)
        add_test(NAME ol_cppworker_llama_routes
            COMMAND ol_cppworker_llama_routes_tests
                "${OL_CPPWORKER_TINY_GGUF}"
                "${OL_CPPWORKER_TINY_EOS_GGUF}"
                "${OL_CPPWORKER_TINY_SWA_GGUF}")

        # Stage 2a async generation/scheduler integration test: worker queue,
        # io-context responsiveness, queue limit, concurrent requests, load/
        # unload busy rejection and clean stop with queued/running work.
        add_executable(ol_cppworker_llama_async_tests
            tests/test_cppworker_async_generation.cpp)
        target_link_libraries(ol_cppworker_llama_async_tests
            PRIVATE ol_cppworker_adapter)
        target_compile_features(ol_cppworker_llama_async_tests PRIVATE cxx_std_17)
        target_include_directories(ol_cppworker_llama_async_tests
            PRIVATE "${CMAKE_CURRENT_SOURCE_DIR}/src")
        target_compile_definitions(ol_cppworker_llama_async_tests
            PRIVATE OL_CPPWORKER_TEST_HOOKS=1)
        add_dependencies(ol_cppworker_llama_async_tests
            ol_cppworker_tiny_llama_gguf)
        add_test(NAME ol_cppworker_llama_async
            COMMAND ol_cppworker_llama_async_tests
                "${OL_CPPWORKER_TINY_GGUF}"
                "${OL_CPPWORKER_TINY_EOS_GGUF}")
    endif()
endif()
