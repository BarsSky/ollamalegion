# CMakeLists.txt — сборка bridge (C-обёртка над llama.cpp)
# Линкуется с libllama.a + libggml.a + libcommon.a из c/llama.cpp/build
#
# Round 14a (2026-07-28): добавлен C++ wrapper chat_thinking.cpp для
# native enable_thinking через common::chat. Project type изменён
# с C на CXX (mixed C/C++ source). CXX standard 17 требуется для
# std::string_view, std::variant, и других возможностей используемых
# в c/llama.cpp/common/.

cmake_minimum_required(VERSION 3.14)
project(ollamalegion_bridge CXX)

# Round 14a: enable both C and C++ standards.
# C source (bridge.c) использует C11 — CMAKE_C_STANDARD.
# C++ source (chat_thinking.cpp) использует C++17 (std::string, std::vector).
set(CMAKE_C_STANDARD 11)
set(CMAKE_C_STANDARD_REQUIRED ON)
set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)

# llama.cpp exposes some chat-parser APIs only after v1.0.0; probe the headers.
include(${CMAKE_CURRENT_SOURCE_DIR}/llama_features.cmake)
if(BRIDGE_LLAMA_HAS_CHAT_SPECIALS)
    add_compile_definitions(BRIDGE_LLAMA_HAS_CHAT_SPECIALS=1)
endif()

set(CMAKE_POSITION_INDEPENDENT_CODE ON)

# Пути к llama.cpp
set(LLAMA_CPP_ROOT "${CMAKE_CURRENT_SOURCE_DIR}/../llama.cpp")
set(LLAMA_BUILD_DIR "${LLAMA_CPP_ROOT}/build")

# Ищем llama в сборочной директории
find_library(LLAMA_LIB llama PATHS "${LLAMA_BUILD_DIR}" "${LLAMA_BUILD_DIR}/src" NO_DEFAULT_PATH)
find_library(GGML_LIB ggml PATHS "${LLAMA_BUILD_DIR}" "${LLAMA_BUILD_DIR}/ggml/src" NO_DEFAULT_PATH)
find_library(GGML_CPU_LIB ggml-cpu PATHS "${LLAMA_BUILD_DIR}" "${LLAMA_BUILD_DIR}/ggml/src" NO_DEFAULT_PATH)
find_library(GGML_BASE_LIB ggml-base PATHS "${LLAMA_BUILD_DIR}" "${LLAMA_BUILD_DIR}/ggml/src" NO_DEFAULT_PATH)
# Round 14a: libllama-common.a — для C++ API common_chat_templates_apply и др.
# ВНИМАНИЕ: имя файла libllama-common.a (CMake target `llama-common`),
# find_library берёт basename без префикса "lib" и расширения.
find_library(COMMON_LIB llama-common PATHS "${LLAMA_BUILD_DIR}/common" "${LLAMA_BUILD_DIR}" NO_DEFAULT_PATH)
# R248/B2: libmtmd.a — mmproj passthrough (vision). Собирается в llama-builder
# (cmake --build собирает все targets, включая tools/mtmd) и копируется в
# bridge-builder Dockerfile-стадией.
find_library(MTMD_LIB mtmd PATHS "${LLAMA_BUILD_DIR}/tools/mtmd" NO_DEFAULT_PATH)
# R248/B3: libmtmd.a сама ссылается на vendor-hash (sha256 для id bitmap'ов),
# поэтому линковать надо оба архива — иначе undefined reference на
# hash_sha256_hex при финальной Go-линковке.
find_library(VENDOR_HASH_LIB vendor-hash PATHS "${LLAMA_BUILD_DIR}/vendor/hash" NO_DEFAULT_PATH)
# v1.2.0: libmtmd uses Wuffs for image decoding. Optional for older refs.
find_library(VENDOR_WUFFS_LIB vendor-wuffs PATHS "${LLAMA_BUILD_DIR}/vendor/wuffs" NO_DEFAULT_PATH)

# Если библиотеки не найдены, пробуем без NO_DEFAULT_PATH
if(NOT LLAMA_LIB)
    find_library(LLAMA_LIB llama PATHS "${LLAMA_BUILD_DIR}" "${LLAMA_BUILD_DIR}/src")
endif()
if(NOT GGML_LIB)
    find_library(GGML_LIB ggml PATHS "${LLAMA_BUILD_DIR}" "${LLAMA_BUILD_DIR}/ggml/src")
endif()
if(NOT GGML_CPU_LIB)
    find_library(GGML_CPU_LIB ggml-cpu PATHS "${LLAMA_BUILD_DIR}" "${LLAMA_BUILD_DIR}/ggml/src")
endif()
if(NOT GGML_BASE_LIB)
    find_library(GGML_BASE_LIB ggml-base PATHS "${LLAMA_BUILD_DIR}" "${LLAMA_BUILD_DIR}/ggml/src")
endif()
if(NOT COMMON_LIB)
    find_library(COMMON_LIB llama-common PATHS "${LLAMA_BUILD_DIR}/common" "${LLAMA_BUILD_DIR}")
endif()
if(NOT MTMD_LIB)
    find_library(MTMD_LIB mtmd PATHS "${LLAMA_BUILD_DIR}/tools/mtmd")
endif()
if(NOT VENDOR_HASH_LIB)
    find_library(VENDOR_HASH_LIB vendor-hash PATHS "${LLAMA_BUILD_DIR}/vendor/hash")
endif()
if(NOT VENDOR_WUFFS_LIB)
    find_library(VENDOR_WUFFS_LIB vendor-wuffs PATHS "${LLAMA_BUILD_DIR}/vendor/wuffs")
endif()

message(STATUS "LLAMA_LIB: ${LLAMA_LIB}")
message(STATUS "GGML_LIB: ${GGML_LIB}")
message(STATUS "GGML_CPU_LIB: ${GGML_CPU_LIB}")
message(STATUS "GGML_BASE_LIB: ${GGML_BASE_LIB}")
message(STATUS "COMMON_LIB (Round 14a): ${COMMON_LIB}")
message(STATUS "MTMD_LIB (R248/B2): ${MTMD_LIB}")
message(STATUS "VENDOR_HASH_LIB (R248/B3): ${VENDOR_HASH_LIB}")
message(STATUS "VENDOR_WUFFS_LIB (v1.2.0): ${VENDOR_WUFFS_LIB}")
if(NOT MTMD_LIB)
    message(FATAL_ERROR "libmtmd.a not found — R248/B2 требует mtmd; соберите llama.cpp с tools/mtmd")
endif()
if(NOT VENDOR_HASH_LIB)
    message(FATAL_ERROR "libvendor-hash.a not found — libmtmd ссылается на hash_sha256_hex (R248/B3)")
endif()

# Проверка наличия CUDA
find_package(CUDAToolkit QUIET)
if(CUDAToolkit_FOUND)
    message(STATUS "CUDA found: ${CUDAToolkit_VERSION}")
    add_compile_definitions(GGML_USE_CUDA)
    set(CUDA_LIBS CUDA::cudart CUDA::cuda_driver)
else()
    message(STATUS "CUDA not found — building CPU-only bridge")
    set(CUDA_LIBS "")
endif()

# Исходники bridge
# Round 14a: добавлен csrc/chat_thinking.cpp (C++ wrapper для native enable_thinking).
# bridge.c остаётся C, csrc/chat_thinking.cpp — C++. Project type CXX (см. выше).
#
# csrc/ подпапка нужна чтобы Go build не пытался скомпилировать .cpp как
# Go source (Go сканирует все .go/.c/.cpp в package directory).
set(BRIDGE_SOURCES
    bridge.c
    # R493 (2026-11-16): чистая логика кэша префилла (без llama.cpp) — в
    # отдельном файле, чтобы её можно было прогнать standalone-тестом в CI.
    prefix_cache.c
    window_fit.c
    # R590 (2026-11-19): арифметика KV-cache и потолка n_ctx по свободной VRAM.
    # Вынесена из bridge.c, чтобы её проверял standalone-тест: в ней жила
    # регрессия «f16 в 16 раз больше» (см. kv_budget.h).
    kv_budget.c
    # R705 (2026-11-24): решение «ширина головы K/V из модели или формулой» —
    # чистая логика, которую проверяет c/bridge/tests/test_head_dim.c.
    head_dim.c
    # R784 (2026-11-27): бюджет размышлений с принудительным закрытием блока.
    # Чистая логика (без llama.cpp) — проверяется tests/test_reasoning_budget.c.
    reasoning_budget.c
    csrc/chat_thinking.cpp
    # R867 (2026-12-09): структурный разбор ответа (common_chat_session,
    # auto-parser шаблона). Без этого файла Go-обёртка падает на линковке
    # undefined reference bridge_chat_parse_session_*.
    csrc/chat_parse.cpp
    csrc/vision_mtmd.cpp
    # R705 (2026-11-24): реальная ширина головы K/V из llama_hparams. В публичном
    # include/llama.h нет аксессоров n_embd_head_k/v, поэтому читаем приватный
    # src/llama-model.h из C++-файла (см. csrc/model_hparams.cpp).
    csrc/model_hparams.cpp
    # R1142: изолированный MTP draft-контекст/common_speculative helper.
    csrc/mtp_helper.cpp
)

# Заголовки
set(BRIDGE_HEADERS
    bridge.h
    head_dim.h
    prefix_cache.h
    window_fit.h
    kv_budget.h
    kv_budget_ggml.h
    reasoning_budget.h
    mtp_helper.h
)

# Собираем статическую библиотеку bridge
add_library(ollamalegion_bridge STATIC ${BRIDGE_SOURCES} ${BRIDGE_HEADERS})

# Include пути
target_include_directories(ollamalegion_bridge PUBLIC
    "${CMAKE_CURRENT_SOURCE_DIR}"
    "${CMAKE_CURRENT_SOURCE_DIR}/csrc"
    "${LLAMA_CPP_ROOT}/include"
    # R705: приватные заголовки llama.cpp (src/llama-model.h, src/llama-hparams.h)
    # нужны csrc/model_hparams.cpp. Стадия bridge-builder в Dockerfile копирует src/.
    "${LLAMA_CPP_ROOT}/src"
    "${LLAMA_CPP_ROOT}/ggml/include"
    "${LLAMA_CPP_ROOT}/common"
    "${LLAMA_CPP_ROOT}/tools/mtmd"
)

# Линковка
set(LINK_LIBS "")
# R248/B2: mtmd идёт ПЕРВОЙ — bridge.a ссылается на неё, mtmd ссылается
# на llama/ggml и vendor-hash. Для статических библиотек порядок важен.
if(VENDOR_HASH_LIB)
    list(APPEND LINK_LIBS ${VENDOR_HASH_LIB})
endif()
if(VENDOR_WUFFS_LIB)
    list(APPEND LINK_LIBS ${VENDOR_WUFFS_LIB})
endif()
if(MTMD_LIB)
    list(APPEND LINK_LIBS ${MTMD_LIB})
endif()
if(LLAMA_LIB)
    list(APPEND LINK_LIBS ${LLAMA_LIB})
endif()
if(GGML_LIB)
    list(APPEND LINK_LIBS ${GGML_LIB})
endif()
if(GGML_CPU_LIB)
    list(APPEND LINK_LIBS ${GGML_CPU_LIB})
endif()
if(GGML_BASE_LIB)
    list(APPEND LINK_LIBS ${GGML_BASE_LIB})
endif()
# Round 14a: libcommon.a содержит common_chat_templates_apply и другие
# C++ API для native enable_thinking support. Если common library не
# найдена (например, llama.cpp собран без неё), wrapper не компилируется
# — guard в самом начале CMakeLists (если нужен) мог бы skip target,
# но сейчас мы требуем наличие common для Round 14a.
if(COMMON_LIB)
    list(APPEND LINK_LIBS ${COMMON_LIB})
endif()
if(CUDA_LIBS)
    list(APPEND LINK_LIBS ${CUDA_LIBS})
endif()

# Стандартные библиотеки
if(UNIX)
    list(APPEND LINK_LIBS m pthread dl)
elseif(WIN32)
    list(APPEND LINK_LIBS ws2_32)
endif()

target_link_libraries(ollamalegion_bridge PUBLIC ${LINK_LIBS})

# Установка
install(TARGETS ollamalegion_bridge ARCHIVE DESTINATION lib)
install(FILES ${BRIDGE_HEADERS} DESTINATION include/ollamalegion)