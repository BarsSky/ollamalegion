cmake_minimum_required(VERSION 3.20)

project(ol_sdworker_adapter LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)

option(OL_SDWORKER_ADAPTER_BUILD_TESTS "Build sdworker adapter tests" ON)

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

add_library(ol_sdworker_adapter STATIC
    src/sdworker_adapter.cpp
    src/sd_engine_client.cpp
    src/image_job_service.cpp
    src/engine_readiness_probe.cpp
    src/engine_process.cpp
)
target_include_directories(ol_sdworker_adapter PUBLIC
    "${CMAKE_CURRENT_SOURCE_DIR}/include"
)
target_link_libraries(ol_sdworker_adapter PUBLIC ol_worker_runtime)

if(OL_SDWORKER_ADAPTER_BUILD_TESTS)
    enable_testing()
    add_executable(ol_sdworker_adapter_tests tests/test_sdworker_adapter.cpp)
    target_link_libraries(ol_sdworker_adapter_tests PRIVATE ol_sdworker_adapter)
    add_test(NAME ol_sdworker_adapter COMMAND ol_sdworker_adapter_tests)

    add_executable(ol_sd_engine_client_tests tests/test_sd_engine_client.cpp)
    target_link_libraries(ol_sd_engine_client_tests PRIVATE ol_sdworker_adapter)
    add_test(NAME ol_sd_engine_client COMMAND ol_sd_engine_client_tests)

    add_executable(ol_sd_engine_jobs_tests tests/test_sd_engine_jobs.cpp)
    target_link_libraries(ol_sd_engine_jobs_tests PRIVATE ol_sdworker_adapter)
    add_test(NAME ol_sd_engine_jobs COMMAND ol_sd_engine_jobs_tests)

    add_executable(ol_sd_image_job_service_tests tests/test_image_job_service.cpp)
    target_link_libraries(ol_sd_image_job_service_tests PRIVATE ol_sdworker_adapter)
    add_test(NAME ol_sd_image_job_service COMMAND ol_sd_image_job_service_tests)

    add_executable(ol_sdworker_registration_tests tests/test_sdworker_registration.cpp)
    target_link_libraries(ol_sdworker_registration_tests PRIVATE ol_sdworker_adapter)
    add_test(NAME ol_sdworker_registration COMMAND ol_sdworker_registration_tests)

    add_executable(ol_sd_engine_readiness_tests tests/test_engine_readiness_probe.cpp)
    target_link_libraries(ol_sd_engine_readiness_tests PRIVATE ol_sdworker_adapter)
    add_test(NAME ol_sd_engine_readiness COMMAND ol_sd_engine_readiness_tests)

    add_executable(ol_sdworker_process_test_child tests/process_test_child.cpp)
    if(NOT WIN32)
        find_package(Threads REQUIRED)
        target_link_libraries(ol_sdworker_process_test_child PRIVATE Threads::Threads)
    endif()
    add_executable(ol_sdworker_process_tests tests/test_process_lifecycle.cpp)
    target_link_libraries(ol_sdworker_process_tests PRIVATE ol_sdworker_adapter)
    add_test(NAME ol_sdworker_process
             COMMAND ol_sdworker_process_tests
                     $<TARGET_FILE:ol_sdworker_process_test_child>)
endif()
