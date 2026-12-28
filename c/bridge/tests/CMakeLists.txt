# tests/CMakeLists.txt — regression tests для c/bridge.
#
# Эти тесты компилируются в c/llama.cpp build (parent CMakeLists) через
# enable_testing() и add_subdirectory(common/tests) — но c/bridge — отдельный
# subproject со своим CMakeLists.txt.
#
# R66d (2026-09-22): теперь все тесты зарегистрированы через add_test(), и CI
# (job test-c-bridge) запускает их ОДНОЙ командой `ctest --output-on-failure`.
# Раньше job собирал и запускал только test_batch_n_tokens, а test_batched_batch,
# test_abort_api, test_embeddings_mode и abort_syntax_test не запускались вообще —
# регрессии в abort API и в batched-батче проходили мимо CI.
#
# Локальный запуск:
#   cmake -DCOMMON_LIB=... -DLLAMA_LIB=... -DGGML_LIBS=... ..
#   make && ctest --output-on-failure

cmake_minimum_required(VERSION 3.14)
# R248/B2: CXX нужен, потому что тесты, компилирующие ../bridge.c, должны
# компилировать и csrc/vision_mtmd.cpp — bridge.c вызывает bridge_mtmd_*,
# и без этой пары линковка падает на undefined reference.
project(bridge_tests C CXX)

enable_testing()

# Same compile-time probe as production bridge: v1.0.0 has no chat-specials API.
include(${CMAKE_CURRENT_SOURCE_DIR}/../llama_features.cmake)
if(BRIDGE_LLAMA_HAS_CHAT_SPECIALS)
    add_compile_definitions(BRIDGE_LLAMA_HAS_CHAT_SPECIALS=1)
endif()

# R66c (2026-09-22): заголовки llama.cpp для таргетов, компилирующих ../bridge.c.
# bridge_internal.h делает `#include "llama.h"`, а конфигурация запускается из
# c/bridge/tests/build — относительный путь сам не разрешается, и сборка падала:
#   bridge_internal.h:13:10: fatal error: llama.h: No such file or directory
# (прогон 35738576072, job test-c-bridge: путь к libllama-common.a уже починен,
# после чего компиляция дошла до этой ошибки).
# От c/bridge/tests до c/llama.cpp — два уровня вверх.
set(LLAMA_CPP_INCLUDE_DIRS
    ${CMAKE_CURRENT_SOURCE_DIR}/../../llama.cpp/include
    ${CMAKE_CURRENT_SOURCE_DIR}/../../llama.cpp/ggml/include
    # R248/B2: mtmd.h (mmproj passthrough) — нужен csrc/vision_mtmd.cpp.
    ${CMAKE_CURRENT_SOURCE_DIR}/../../llama.cpp/tools/mtmd
    # R705-fix (CI, 2026-11-24): приватные заголовки llama.cpp (src/llama-model.h,
    # src/llama-hparams.h) нужны csrc/model_hparams.cpp — ровно как в
    # c/bridge/CMakeLists.txt. Без этого шаг «Build c/bridge regression test»
    # падал уже на КОМПИЛЯЦИИ (после того как файл добавили в списки целей):
    #   model_hparams.cpp:31:10: fatal error: llama-model.h: No such file or directory
    # (прогон 45307667015).
    ${CMAKE_CURRENT_SOURCE_DIR}/../../llama.cpp/src
)

# bridge_link_llama — линковка теста, который дергает llama.cpp.
#
# R66c (2026-09-22): libllama-common.a НЕ содержит ядра: llama_batch_init/
# llama_batch_free/llama_get_memory/llama_memory_clear живут в libllama.a
# (+ libggml*.a). Линкуем их одной группой — у статических библиотек llama.cpp
# циклические зависимости. stdc++ нужен, потому что llama.cpp написан на C++,
# а тест — на C; gomp — потому что ggml-cpu собран с OpenMP
# (иначе undefined reference на GOMP_barrier/GOMP_parallel/omp_get_*).
#
# R66d (2026-09-22): вынесено в функцию, потому что test_batched_batch линковался
# только с ${COMMON_LIB} — при первом же прогоне в CI (после включения всех
# тестов) это дало бы тот же класс ошибок, что раньше у test_batch_n_tokens:
# undefined reference to `llama_batch_free', `ggml_*', `GOMP_*'.
function(bridge_link_llama target)
    # R248/B2: libmtmd.a — её требуют символы bridge_mtmd_* из
    # csrc/vision_mtmd.cpp, который тесты компилируют вместе с ../bridge.c.
    # MTMD_LIB приходит извне (CI/Docker); иначе ищем в build-дереве llama.cpp.
    if(DEFINED MTMD_LIB)
        set(_bridge_mtmd_lib "${MTMD_LIB}")
    else()
        find_library(_bridge_mtmd_lib mtmd
            PATHS ${CMAKE_CURRENT_SOURCE_DIR}/../../llama.cpp/build/tools/mtmd
            NO_DEFAULT_PATH
        )
    endif()
    if(NOT _bridge_mtmd_lib)
        message(FATAL_ERROR "libmtmd.a not found: pass -DMTMD_LIB=/path/to/libmtmd.a (R248/B2)")
    endif()

    # R248/B3: libmtmd ссылается на vendor-hash (sha256 id bitmap'ов).
    if(DEFINED VENDOR_HASH_LIB)
        set(_bridge_vendor_hash_lib "${VENDOR_HASH_LIB}")
    else()
        find_library(_bridge_vendor_hash_lib vendor-hash
            PATHS ${CMAKE_CURRENT_SOURCE_DIR}/../../llama.cpp/build/vendor/hash
            NO_DEFAULT_PATH
        )
    endif()
    if(NOT _bridge_vendor_hash_lib)
        message(FATAL_ERROR "libvendor-hash.a not found: pass -DVENDOR_HASH_LIB=/path/to/libvendor-hash.a (R248/B3)")
    endif()

    # v1.2.0: libmtmd decodes images through Wuffs. Older refs have no
    # libvendor-wuffs.a, so this is optional and only linked when present.
    if(DEFINED VENDOR_WUFFS_LIB)
        set(_bridge_vendor_wuffs_lib "${VENDOR_WUFFS_LIB}")
    else()
        find_library(_bridge_vendor_wuffs_lib vendor-wuffs
            PATHS ${CMAKE_CURRENT_SOURCE_DIR}/../../llama.cpp/build/vendor/wuffs
            NO_DEFAULT_PATH
        )
    endif()
    if(NOT _bridge_vendor_wuffs_lib)
        set(_bridge_vendor_wuffs_lib "")
    endif()

    # R867: libllama-common-base.a содержит build-info (llama_build_target,
    # llama_commit, llama_compiler, llama_build_number). Тест, который тянет
    # common.cpp.o (наш test_chat_parse_r867 зовёт common_chat_*), без неё не
    # линкуется: именно это уронило CI job test-c-bridge после R867.
    if(DEFINED COMMON_BASE_LIB)
        set(_bridge_common_base_lib "${COMMON_BASE_LIB}")
    else()
        find_library(_bridge_common_base_lib llama-common-base
            PATHS ${CMAKE_CURRENT_SOURCE_DIR}/../../llama.cpp/build/common
            NO_DEFAULT_PATH
        )
    endif()

    if(DEFINED COMMON_LIB)
        if(DEFINED LLAMA_LIB)
            target_link_libraries(${target} PRIVATE
                -Wl,--start-group ${_bridge_common_base_lib} ${_bridge_vendor_hash_lib} ${_bridge_vendor_wuffs_lib} ${_bridge_mtmd_lib} ${COMMON_LIB} ${LLAMA_LIB} ${GGML_LIBS} -Wl,--end-group
                stdc++ m pthread gomp)
        else()
            target_link_libraries(${target} PRIVATE ${_bridge_common_base_lib} ${_bridge_vendor_hash_lib} ${_bridge_vendor_wuffs_lib} ${_bridge_mtmd_lib} ${COMMON_LIB})
        endif()
        return()
    endif()

    # Fallback: попробуй auto-detect (для разработки вне Docker)
    find_library(COMMON_LIB_AUTO llama-common
        PATHS
        ${CMAKE_CURRENT_SOURCE_DIR}/../../llama.cpp/build/common
        ${CMAKE_CURRENT_SOURCE_DIR}/../../build/common
        NO_DEFAULT_PATH
    )
    if(COMMON_LIB_AUTO)
        target_link_libraries(${target} PRIVATE ${_bridge_vendor_hash_lib} ${_bridge_vendor_wuffs_lib} ${_bridge_mtmd_lib} ${COMMON_LIB_AUTO})
        message(STATUS "${target}: auto-detected libllama-common.a at ${COMMON_LIB_AUTO}")
    else()
        message(WARNING "${target}: libllama-common.a not found, link may fail")
    endif()
endfunction()

# ============================================================
# test_batch_n_tokens — regression test для Round 13 build_batch_with_seq bug
# (batch.n_tokens не выставлен → llama_decode fails).
#
# Линкуется против libllama-common.a + libllama.a + ggml и против
# c/bridge/bridge.c напрямую (для доступа к build_batch_with_seq через
# bridge_internal.h).
# ============================================================
add_executable(test_batch_n_tokens
    test_batch_n_tokens.c
    ../bridge.c
    # R493: bridge.c ссылается на bridge_prefix_* — без этого файла линковка падает.
    ../prefix_cache.c
    ../window_fit.c
    # R705: bridge_get_model_metadata решает ширину головы через head_dim.c.
    ../head_dim.c
    # R248/B2: bridge.c вызывает bridge_mtmd_* (mmproj) — компилируем обёртку.
    ../csrc/vision_mtmd.cpp
    # R867-fix: bridge.c зовёт bridge_reasoning_budget_* (R784) — без этого файла
    # линковка теста падала: undefined reference to `bridge_reasoning_budget_init`.
    ../reasoning_budget.c
    # R705-fix (CI, 2026-11-24): bridge.c зовёт ollamalegion_model_head_dim_*_full
    # из csrc/model_hparams.cpp. В c/bridge/CMakeLists.txt файл был, а в тестах —
    # нет, и CI-джоба «C-bridge regression test» падала на линковке:
    #   bridge.c:(.text+0x7cc5): undefined reference to
    #   `ollamalegion_model_head_dim_v_full'
    ../csrc/model_hparams.cpp
)
target_include_directories(test_batch_n_tokens PRIVATE
    ${CMAKE_SOURCE_DIR}/..
    ${CMAKE_CURRENT_SOURCE_DIR}/../..
    ${LLAMA_CPP_INCLUDE_DIRS}
)
bridge_link_llama(test_batch_n_tokens)
target_compile_features(test_batch_n_tokens PRIVATE c_std_99 cxx_std_17)

# ============================================================
# R493 (2026-11-15, обновление llama.cpp до 1.0.0): compile-only проверка
# ВСЕХ исходников моста — ровно как их собирает образ (bridge.c + оба csrc/*.cpp).
#
# ЗАЧЕМ. До этого CI компилировал только bridge.c и csrc/vision_mtmd.cpp, а
# csrc/chat_thinking.cpp — нет. Из-за этого смена типа
# `common_chat_params::prompt` (std::string → common_chat_prompt) в 1.0.0
# всплыла ТОЛЬКО на релизной сборке образа (`no match for operator!=`), то есть
# в самом дорогом месте и уже после смены пина. Цель без линковки и без main():
# её единственная задача — не дать такому расхождению пройти мимо CI.
# ============================================================
add_library(bridge_compile_all OBJECT
    ../bridge.c
    ../prefix_cache.c
    ../window_fit.c
    # R705: см. test_batch_n_tokens — bridge.c зовёт bridge_head_dim_resolve.
    ../head_dim.c
    ../csrc/chat_thinking.cpp
    ../csrc/vision_mtmd.cpp
    # R705-fix: см. test_batch_n_tokens — без этого файла линковка/компиляция
    # моста не сходится с тем, что реально собирает образ.
    ../csrc/model_hparams.cpp
    # R867 (2026-12-09): структурный разбор ответа (common_chat_session).
    # Без этой строки файл собирается только в docker-образе: расхождение с
    # llama.cpp/chat.h всплывало бы лишь на релизной сборке (так уже было с
    # chat_thinking.cpp при обновлении до 1.0.0).
    ../csrc/chat_parse.cpp
    # R1237: MTP helper входит в образ, но выпал из compile-only цели тестов.
    # Держим тот же список, что production c/bridge/CMakeLists.txt.
    ../csrc/mtp_helper.cpp
)
target_include_directories(bridge_compile_all PRIVATE
    ${CMAKE_SOURCE_DIR}/..
    ${CMAKE_CURRENT_SOURCE_DIR}/../..
    ${LLAMA_CPP_INCLUDE_DIRS}
    # R493: chat_thinking.cpp включает "chat.h" (c/llama.cpp/common) — в образе этот
    # каталог даёт CMake моста, а здесь его надо назвать явно (CI-падение 826e607c:
    # `fatal error: chat.h: No such file or directory`).
    ${CMAKE_CURRENT_SOURCE_DIR}/../../llama.cpp/common
)
target_compile_features(bridge_compile_all PRIVATE c_std_99 cxx_std_17)

# ============================================================
# test_batched_batch — Round 15.1 regression test для build_batched_batch
# (true batched parallel inference — N sequences в ОДНОМ llama_batch).
# ============================================================
add_executable(test_batched_batch
    test_batched_batch.c
    ../bridge.c
    # R493: см. test_batch_n_tokens.
    ../prefix_cache.c
    ../window_fit.c
    # R705: см. test_batch_n_tokens.
    ../head_dim.c
    # R248/B2: см. test_batch_n_tokens.
    ../csrc/vision_mtmd.cpp
    # R705-fix: см. test_batch_n_tokens.
    ../csrc/model_hparams.cpp
    # R867-fix: bridge.c зовёт bridge_reasoning_budget_* — см. test_batch_n_tokens.
    ../reasoning_budget.c
)
target_include_directories(test_batched_batch PRIVATE
    ${CMAKE_SOURCE_DIR}/..
    ${CMAKE_CURRENT_SOURCE_DIR}/../..
    ${LLAMA_CPP_INCLUDE_DIRS}
)
bridge_link_llama(test_batched_batch)
target_compile_features(test_batched_batch PRIVATE c_std_99 cxx_std_17)

# ============================================================
# test_abort_api — Round 31 #6: standalone unit tests для abort API.
#
# Standalone (без libllama): gcc -DTEST_ABORT_STANDALONE -o test_abort_api test_abort_api.c -lpthread
# Покрывает T1, T2, T7, T8, T9, T10, T11 (не требует libllama).
#
# С libllama (для T3-T6 — abort during long gen, abort+retry, 10 concurrent,
# 100 goroutines race): линковать с bridge.c + libllama-common.a.
# В standalone-режиме T3-T6 помечены как #if 0.
# ============================================================
add_executable(test_abort_api
    test_abort_api.c
)
target_include_directories(test_abort_api PRIVATE
    ${CMAKE_SOURCE_DIR}/..
    ${CMAKE_CURRENT_SOURCE_DIR}/../..
)
# Standalone build (по умолчанию). T3-T6 требуют libllama.
target_compile_definitions(test_abort_api PRIVATE TEST_ABORT_STANDALONE)
target_link_libraries(test_abort_api PRIVATE pthread)
target_compile_features(test_abort_api PRIVATE c_std_99)

# ============================================================
# test_embeddings_mode — R60/Round 39: standalone unit tests для
# bridge_set_embeddings_mode API.
#
# Standalone (без libllama): gcc -o test_embeddings_mode test_embeddings_mode.c
# Покрывает T1 (NULL handle), T2 (defensive: NULL+valid mode). Реальный
# toggle chat↔embedding покрыт e2e test tests/cppworker_embeddings_mode_e2e.py
# (требует running cppworker + log scraping).
# ============================================================
add_executable(test_embeddings_mode
    test_embeddings_mode.c
)
target_compile_features(test_embeddings_mode PRIVATE c_std_99)

# ============================================================
# abort_syntax_test — Round 5c: standalone-проверка, что abort API
# (bridge_request_abort / bridge_is_aborted / BRIDGE_ERR_ABORTED) объявлен
# ровно так, как ожидает Go-сторона (abort_syntax_check.h — шим-объявление).
#
# R66d (2026-09-22): раньше файл лежал в tests/ БЕЗ цели в CMake, то есть не
# собирался и не запускался ни разу (ни локально, ни в CI).
# ============================================================
add_executable(abort_syntax_test
    abort_syntax_test.c
)
target_include_directories(abort_syntax_test PRIVATE
    ${CMAKE_CURRENT_SOURCE_DIR}
    ${CMAKE_SOURCE_DIR}/..
)
target_compile_features(abort_syntax_test PRIVATE c_std_99)

# ============================================================
# test_prefix_cache — R493 (2026-11-16): standalone-тест кэша префилла.
#
# Без libllama: проверяет только чистую логику (общий префикс токенов и
# env-выключатель). Само переиспользование KV требует llama_memory_seq_rm и
# проверяется живьём (см. docs/plans/archive/2026-11-16-second-stand-qwen38-speed.md).
# ============================================================
add_executable(test_prefix_cache
    test_prefix_cache.c
    ../prefix_cache.c
    ../window_fit.c
)
target_include_directories(test_prefix_cache PRIVATE
    ${CMAKE_CURRENT_SOURCE_DIR}/..
)
target_compile_features(test_prefix_cache PRIVATE c_std_99)

# ============================================================
# test_chat_parse_r867 — R867 (2026-12-09): структурный разбор ответа на
# РЕАЛЬНОМ chat-шаблоне модели (без загрузки весов).
#
# ЗАЧЕМ. Границы content / reasoning / tool_calls обязан называть шаблон модели
# (PEG-парсер llama.cpp), а не наш текстовый парсер: на архиве A10 2026-12-09
# 8 ходов из 33 отдали клиенту 2 байта при 1.1-1.6 КБ накопленного текста, во
# всех 33 final_content_len=0. Тест грузит шаблон Qwen3.8 (тот же, что на
# стенде) через common_chat_templates_init(nullptr, source) и проверяет каналы
# на строках-фикстурах из архива: stop-ход, ход с вызовом инструмента, длинные
# размышления, обрыв по бюджету, а также контракт «сумма дельт = итоговое поле».
#
# Ссылки: docs/architecture/ (R867), c/bridge/csrc/chat_parse.cpp.
# ============================================================
add_executable(test_chat_parse_r867
    test_chat_parse_r867.cpp
)
target_include_directories(test_chat_parse_r867 PRIVATE
    ${CMAKE_SOURCE_DIR}/..
    ${CMAKE_CURRENT_SOURCE_DIR}/../..
    ${LLAMA_CPP_INCLUDE_DIRS}
    # chat.h (common_chat_session) — как у bridge_compile_all ниже.
    ${CMAKE_CURRENT_SOURCE_DIR}/../../llama.cpp/common
)
target_compile_definitions(test_chat_parse_r867 PRIVATE
    TEST_CHAT_TEMPLATE_R867="${CMAKE_CURRENT_SOURCE_DIR}/../testdata/qwen38_9b_chat_template.jinja"
)
bridge_link_llama(test_chat_parse_r867)
target_compile_features(test_chat_parse_r867 PRIVATE cxx_std_17)
add_test(NAME test_chat_parse_r867 COMMAND test_chat_parse_r867)

# ============================================================
# Регистрация в ctest — единая точка входа для CI.
# ============================================================
# test_window_fit — R493 (2026-11-17): pure-логика окна слота и текст отказа
# декода. Без libllama: проверяются арифметика (окно слота vs суммарное),
# классификация (reload / too_long / ok), урезание батча и текст ошибки.
# Живой факт, ради которого это есть: prompt 80878 при окне 131072 падал
# generic-кодом с «current_n_ctx=0» — см. window_fit.h.
add_executable(test_window_fit
    test_window_fit.c
    ../window_fit.c
)
target_include_directories(test_window_fit PRIVATE
    ${CMAKE_CURRENT_SOURCE_DIR}/..
)
target_compile_features(test_window_fit PRIVATE c_std_99)
add_test(NAME test_window_fit COMMAND test_window_fit)

# test_kv_budget — R590 (2026-11-19): арифметика KV-cache и потолка n_ctx по
# свободной VRAM. Без libllama: только числа. Живой факт, ради которого это есть
# (2026-11-19, RTX 3070, 4B, KV f16): мост печатал kv_per_token=2359296, а
# llama.cpp выделял 4608 MiB на 32768 ячеек = 147456 B/токен — в 16 раз меньше.
# См. c/bridge/kv_budget.h.
add_executable(test_kv_budget
    test_kv_budget.c
    ../kv_budget.c
)
target_include_directories(test_kv_budget PRIVATE
    ${CMAKE_CURRENT_SOURCE_DIR}/..
)
target_compile_features(test_kv_budget PRIVATE c_std_99)
add_test(NAME test_kv_budget COMMAND test_kv_budget)

# test_head_dim — R705 (2026-11-24): решение «ширина головы K/V из модели или
# формулой». Без libllama: bridge_head_dim_resolve принимает уже прочитанные
# значения (hparams из csrc/model_hparams.cpp и наличие attention.key_length), а
# тест проверяет РЕШЕНИЕ и его источники на числах реальных моделей стенда.
#
# Живой факт: мост публиковал head_dim_k = n_embd/n_heads — Qwen3-4B 80 вместо 128,
# gemma-4-E4B 320 вместо 512, Inkling-2-Mini 96 вместо 128. KV/токен занижался
# (Qwen3-4B — на 60 %), и балансер (R659/AutoTune) строил решения на этом числе.
add_executable(test_head_dim
    test_head_dim.c
    ../head_dim.c
)
target_include_directories(test_head_dim PRIVATE
    ${CMAKE_CURRENT_SOURCE_DIR}/..
)
target_compile_features(test_head_dim PRIVATE c_std_99)
add_test(NAME test_head_dim COMMAND test_head_dim)

# test_reasoning_budget — R784 (2026-11-27): бюджет размышлений с принудительным
# закрытием блока. Без libllama: контроллер работает с последовательностями
# токенов, поэтому проверяется на абстрактных числах.
#
# Почему это важно: механизм ВМЕШИВАЕТСЯ в генерацию (подменяет токены), и ошибка
# здесь выглядит как «модель испортила ответ», а не как сбой. Живая причина
# появления — маленький клиентский num_predict при включённых размышлениях давал
# пустой ответ (1752 символа размышлений, 0 видимого текста).
add_executable(test_reasoning_budget
    test_reasoning_budget.c
    ../reasoning_budget.c
)
target_include_directories(test_reasoning_budget PRIVATE
    ${CMAKE_CURRENT_SOURCE_DIR}/..
)
target_compile_features(test_reasoning_budget PRIVATE c_std_99)
add_test(NAME test_reasoning_budget COMMAND test_reasoning_budget)

add_test(NAME test_prefix_cache COMMAND test_prefix_cache)
add_test(NAME test_batch_n_tokens COMMAND test_batch_n_tokens)
add_test(NAME test_batched_batch COMMAND test_batched_batch)
add_test(NAME test_abort_api COMMAND test_abort_api)
add_test(NAME test_embeddings_mode COMMAND test_embeddings_mode)
add_test(NAME abort_syntax_test COMMAND abort_syntax_test)

# Smoke target: собрать и прогнать всё одной командой `make bridge-tests`.
# R66d: в DEPENDS раньше не было test_abort_api — при параллельной сборке
# (`make -j`) бинарь мог не успеть собраться до запуска.
add_custom_target(bridge-tests
    COMMAND ${CMAKE_CTEST_COMMAND} --output-on-failure
    DEPENDS test_prefix_cache test_batch_n_tokens test_batched_batch test_abort_api
            test_embeddings_mode abort_syntax_test test_window_fit test_kv_budget test_head_dim test_reasoning_budget
            test_chat_parse_r867
    WORKING_DIRECTORY ${CMAKE_BINARY_DIR}
    COMMENT "Running bridge regression tests (ctest)"
)
