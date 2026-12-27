cmake_minimum_required(VERSION 3.20)

project(ol_unimateworker_adapter LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)

option(OL_UNIMATEWORKER_ADAPTER_BUILD_TESTS "Build unimateworker adapter tests" ON)

# The common runtime resolves header-only Boost.Beast/Asio from
# OL_BOOST_INCLUDE_DIR (preferred) or BOOST_ROOT and exports the include path
# through ol_worker_runtime. The adapter links no compiled Boost library and
# hardcodes no machine paths.
if(NOT TARGET ol_worker_runtime)
    # This adapter's test executable replaces the common runtime's own tests.
    set(OL_WORKER_RUNTIME_BUILD_TESTS OFF)
    add_subdirectory(
        "${CMAKE_CURRENT_SOURCE_DIR}/../../worker-runtime"
        "${CMAKE_CURRENT_BINARY_DIR}/worker-runtime"
    )
endif()

add_library(ol_unimateworker_adapter STATIC
    src/unimateworker_adapter.cpp
    src/asset_store.cpp
    src/asset_http.cpp
    src/unimate_builtin_engine.cpp
    src/unimate_job_service.cpp
    src/job_http.cpp
)
target_include_directories(ol_unimateworker_adapter PUBLIC
    "${CMAKE_CURRENT_SOURCE_DIR}/include"
)
target_link_libraries(ol_unimateworker_adapter PUBLIC ol_worker_runtime)

if(OL_UNIMATEWORKER_ADAPTER_BUILD_TESTS)
    enable_testing()
    add_executable(ol_unimateworker_adapter_tests tests/test_unimateworker_adapter.cpp)
    target_link_libraries(ol_unimateworker_adapter_tests PRIVATE ol_unimateworker_adapter)
    add_test(NAME ol_unimateworker_adapter COMMAND ol_unimateworker_adapter_tests)

    add_executable(ol_unimateworker_registration_tests tests/test_unimateworker_registration.cpp)
    target_link_libraries(ol_unimateworker_registration_tests PRIVATE ol_unimateworker_adapter)
    add_test(NAME ol_unimateworker_registration COMMAND ol_unimateworker_registration_tests)

    add_executable(ol_unimateworker_assets_tests tests/test_unimateworker_assets.cpp)
    target_link_libraries(ol_unimateworker_assets_tests PRIVATE ol_unimateworker_adapter)
    add_test(NAME ol_unimateworker_assets COMMAND ol_unimateworker_assets_tests)

    add_executable(ol_unimateworker_jobs_tests tests/test_unimateworker_jobs.cpp)
    target_link_libraries(ol_unimateworker_jobs_tests PRIVATE ol_unimateworker_adapter)
    add_test(NAME ol_unimateworker_jobs COMMAND ol_unimateworker_jobs_tests)
endif()
