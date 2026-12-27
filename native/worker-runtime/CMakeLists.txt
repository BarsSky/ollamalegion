cmake_minimum_required(VERSION 3.20)

project(ol_worker_runtime LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 17)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)

option(OL_WORKER_RUNTIME_BUILD_TESTS "Build worker runtime tests" ON)

# Boost.Beast/Asio are used header-only. Do not link a compiled Boost library.
find_path(OL_BOOST_INCLUDE_DIR boost/beast.hpp
    HINTS ENV BOOST_ROOT
    PATH_SUFFIXES include
)
if(NOT OL_BOOST_INCLUDE_DIR)
    message(FATAL_ERROR "Boost.Beast headers not found. Set BOOST_ROOT or OL_BOOST_INCLUDE_DIR.")
endif()
message(STATUS "Boost headers: ${OL_BOOST_INCLUDE_DIR}")

add_library(ol_worker_runtime STATIC
    src/http_server.cpp
    src/api_auth.cpp
    src/router.cpp
    src/worker_runtime.cpp
    src/registration.cpp
    src/registration_session.cpp
    src/job_store.cpp
    src/http_client.cpp
    src/process_supervisor.cpp
)
target_include_directories(ol_worker_runtime
    PUBLIC
        ${CMAKE_CURRENT_SOURCE_DIR}/include
        ${CMAKE_CURRENT_SOURCE_DIR}/third_party
        ${OL_BOOST_INCLUDE_DIR}
)

if(WIN32)
    target_compile_definitions(ol_worker_runtime PUBLIC _WIN32_WINNT=0x0A00 NOMINMAX)
    target_link_libraries(ol_worker_runtime PUBLIC ws2_32 mswsock)
else()
    find_package(Threads REQUIRED)
    target_link_libraries(ol_worker_runtime PUBLIC Threads::Threads)
endif()

if(OL_WORKER_RUNTIME_BUILD_TESTS)
    enable_testing()
    add_executable(ol_worker_runtime_http_tests tests/test_http_server.cpp)
    target_link_libraries(ol_worker_runtime_http_tests PRIVATE ol_worker_runtime)
    add_test(NAME ol_worker_runtime_http COMMAND ol_worker_runtime_http_tests)

    add_executable(ol_worker_runtime_router_auth_tests tests/test_router_auth.cpp)
    target_link_libraries(ol_worker_runtime_router_auth_tests PRIVATE ol_worker_runtime)
    add_test(NAME ol_worker_runtime_router_auth COMMAND ol_worker_runtime_router_auth_tests)

    add_executable(ol_worker_runtime_composition_tests tests/test_worker_runtime.cpp)
    target_link_libraries(ol_worker_runtime_composition_tests PRIVATE ol_worker_runtime)
    add_test(NAME ol_worker_runtime_composition COMMAND ol_worker_runtime_composition_tests)

    add_executable(ol_worker_runtime_registration_tests tests/test_registration.cpp)
    target_link_libraries(ol_worker_runtime_registration_tests PRIVATE ol_worker_runtime)
    add_test(NAME ol_worker_runtime_registration COMMAND ol_worker_runtime_registration_tests)

    add_executable(ol_worker_runtime_job_store_tests tests/test_job_store.cpp)
    target_link_libraries(ol_worker_runtime_job_store_tests PRIVATE ol_worker_runtime)
    add_test(NAME ol_worker_runtime_job_store COMMAND ol_worker_runtime_job_store_tests)

    add_executable(ol_worker_runtime_http_client_tests tests/test_http_client.cpp)
    target_link_libraries(ol_worker_runtime_http_client_tests PRIVATE ol_worker_runtime)
    add_test(NAME ol_worker_runtime_http_client COMMAND ol_worker_runtime_http_client_tests)

    add_executable(ol_worker_runtime_streaming_tests tests/test_streaming.cpp)
    target_link_libraries(ol_worker_runtime_streaming_tests PRIVATE ol_worker_runtime)
    add_test(NAME ol_worker_runtime_streaming COMMAND ol_worker_runtime_streaming_tests)

    add_executable(ol_worker_runtime_registration_session_tests tests/test_registration_session.cpp)
    target_link_libraries(ol_worker_runtime_registration_session_tests PRIVATE ol_worker_runtime)
    add_test(NAME ol_worker_runtime_registration_session COMMAND ol_worker_runtime_registration_session_tests)

    add_executable(ol_worker_runtime_drain_tests tests/test_drain.cpp)
    target_link_libraries(ol_worker_runtime_drain_tests PRIVATE ol_worker_runtime)
    add_test(NAME ol_worker_runtime_drain COMMAND ol_worker_runtime_drain_tests)

    add_executable(ol_worker_runtime_async_tests tests/test_async_response.cpp)
    target_link_libraries(ol_worker_runtime_async_tests PRIVATE ol_worker_runtime)
    add_test(NAME ol_worker_runtime_async COMMAND ol_worker_runtime_async_tests)

    add_executable(ol_worker_runtime_process_test_child tests/process_test_child.cpp)
    add_executable(ol_worker_runtime_process_tests tests/test_process_supervisor.cpp)
    target_link_libraries(ol_worker_runtime_process_tests PRIVATE ol_worker_runtime)
    add_test(NAME ol_worker_runtime_process
             COMMAND ol_worker_runtime_process_tests
                     $<TARGET_FILE:ol_worker_runtime_process_test_child>)
endif()
