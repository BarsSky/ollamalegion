# llama_features.cmake — compile-time feature probes for the bundled llama.cpp.
#
# The bridge supports both the current submodule pin (v1.1.x) and v1.0.0.
# Some chat-parser APIs were added after v1.0.0; use a CMake compile probe
# instead of a version macro because llama.h/chat.h do not expose one.
include_guard(GLOBAL)

include(CheckCXXSourceCompiles)

if(NOT DEFINED BRIDGE_LLAMA_HAS_CHAT_SPECIALS)
    set(_bridge_llama_cpp_root "${CMAKE_CURRENT_LIST_DIR}/../llama.cpp")

    set(_bridge_saved_required_includes "${CMAKE_REQUIRED_INCLUDES}")
    set(_bridge_saved_required_flags "${CMAKE_REQUIRED_FLAGS}")
    set(_bridge_saved_try_compile_target_type "${CMAKE_TRY_COMPILE_TARGET_TYPE}")

    set(CMAKE_REQUIRED_INCLUDES
        "${_bridge_llama_cpp_root}/include;${_bridge_llama_cpp_root}/ggml/include;${_bridge_llama_cpp_root}/common;${_bridge_llama_cpp_root}/src")
    if(CMAKE_CXX_COMPILER_ID MATCHES "GNU|Clang")
        set(CMAKE_REQUIRED_FLAGS "${CMAKE_REQUIRED_FLAGS} -std=c++17")
    endif()
    # chat.h pulls inline code from jinja/json headers; compile the probe as a
    # static library so no llama.cpp/common symbols are needed at link time.
    set(CMAKE_TRY_COMPILE_TARGET_TYPE STATIC_LIBRARY)

    # Unevaluated decltype checks both the function declaration and the
    # common_peg_tokens type without linking a llama.cpp library.
    check_cxx_source_compiles([=[
#include "chat.h"
using bridge_specials_t = common_peg_tokens;
using bridge_set_specials_t = decltype(&common_chat_templates_set_specials);
int main() { return 0; }
]=] BRIDGE_LLAMA_HAS_CHAT_SPECIALS)

    set(CMAKE_REQUIRED_INCLUDES "${_bridge_saved_required_includes}")
    set(CMAKE_REQUIRED_FLAGS "${_bridge_saved_required_flags}")
    if("${_bridge_saved_try_compile_target_type}" STREQUAL "")
        set(CMAKE_TRY_COMPILE_TARGET_TYPE EXECUTABLE)
    else()
        set(CMAKE_TRY_COMPILE_TARGET_TYPE "${_bridge_saved_try_compile_target_type}")
    endif()
endif()

if(BRIDGE_LLAMA_HAS_CHAT_SPECIALS)
    message(STATUS "llama.cpp chat-specials API: yes")
else()
    message(STATUS "llama.cpp chat-specials API: no")
endif()
