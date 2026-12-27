cmake_minimum_required(VERSION 3.20)

project(ol_mediaworker_adapter LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)

option(OL_MEDIAWORKER_ADAPTER_BUILD_TESTS "Build mediaworker adapter tests" ON)

# The common runtime owns Boost.Beast/Asio resolution from
# OL_BOOST_INCLUDE_DIR (preferred) or BOOST_ROOT and exports the header-only
# include path through ol_worker_runtime. The adapter links no compiled Boost
# library and hardcodes no machine paths.
if(NOT TARGET ol_worker_runtime)
    # This adapter's test executable replaces the common runtime's own tests.
    set(OL_WORKER_RUNTIME_BUILD_TESTS OFF)
    add_subdirectory(
        "${CMAKE_CURRENT_SOURCE_DIR}/../../worker-runtime"
        "${CMAKE_CURRENT_BINARY_DIR}/worker-runtime"
    )
endif()

add_library(ol_mediaworker_adapter STATIC
    src/mediaworker_adapter.cpp
    src/media_builtin_engines.cpp
    src/media_artifact.cpp
    src/media_job_service.cpp
)
target_include_directories(ol_mediaworker_adapter PUBLIC
    "${CMAKE_CURRENT_SOURCE_DIR}/include"
)
target_link_libraries(ol_mediaworker_adapter PUBLIC ol_worker_runtime)

if(OL_MEDIAWORKER_ADAPTER_BUILD_TESTS)
    enable_testing()
    add_executable(ol_mediaworker_adapter_tests tests/test_mediaworker_adapter.cpp)
    target_link_libraries(ol_mediaworker_adapter_tests PRIVATE ol_mediaworker_adapter)
    add_test(NAME ol_mediaworker_adapter COMMAND ol_mediaworker_adapter_tests)

    add_executable(ol_mediaworker_registration_tests tests/test_mediaworker_registration.cpp)
    target_link_libraries(ol_mediaworker_registration_tests PRIVATE ol_mediaworker_adapter)
    add_test(NAME ol_mediaworker_registration COMMAND ol_mediaworker_registration_tests)

    add_executable(ol_mediaworker_jobs_tests tests/test_mediaworker_jobs.cpp)
    target_link_libraries(ol_mediaworker_jobs_tests PRIVATE ol_mediaworker_adapter)
    add_test(NAME ol_mediaworker_jobs COMMAND ol_mediaworker_jobs_tests)
endif()
