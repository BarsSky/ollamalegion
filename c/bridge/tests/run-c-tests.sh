#!/bin/sh
# run-c-tests.sh — сборка и запуск C-тестов моста (prefix cache, head_dim,
# kv_budget, window_fit, abort API, reasoning budget) в builder-образе llama.cpp.
#
# ЗАЧЕМ СКРИПТ. Тесты собираются CMake-проектом c/bridge/tests, который
# ожидает дерево llama.cpp рядом (../../llama.cpp). В builder-образе оно лежит
# в /build/llama.cpp, а не рядом с исходниками моста, поэтому создаём
# симлинки, повторяющие раскладку репозитория, и передаём include-пути.
#
# Запуск (из корня репозитория):
#   docker run --rm -v "$PWD/c/bridge:/c/bridge" -v "$PWD/build/ctest-out:/out" \
#     ollama-legion/llama-builder:r861 sh /c/bridge/tests/run-c-tests.sh
set -u

mkdir -p /r/c /out
ln -sfn /build/llama.cpp /r/c/llama.cpp
ln -sfn /c/bridge /r/c/bridge

INC="-I/r/c/llama.cpp/include -I/r/c/llama.cpp/ggml/include -I/r/c/llama.cpp/common -I/r/c/llama.cpp/build/common -I/r/c/llama.cpp/tools/mtmd -I/r/c/llama.cpp/src"

cmake -S /r/c/bridge/tests -B /tmp/t -DCMAKE_BUILD_TYPE=Release \
    -DCMAKE_C_FLAGS="$INC" -DCMAKE_CXX_FLAGS="$INC" > /out/cfg.log 2>&1
echo "CFG=$?" >> /out/report.txt

cmake --build /tmp/t -j4 > /out/build.log 2>&1
echo "BLD=$?" >> /out/report.txt
echo "ERRORS=$(grep -c 'error:' /out/build.log)" >> /out/report.txt

for t in test_prefix_cache test_head_dim test_kv_budget test_window_fit test_abort_api test_reasoning_budget; do
    if [ -x "/tmp/t/$t" ]; then
        "/tmp/t/$t" > "/out/$t.log" 2>&1
        echo "$t=$?" >> /out/report.txt
    else
        echo "$t=missing" >> /out/report.txt
    fi
done

cat /out/report.txt
