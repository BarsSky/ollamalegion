#include "ol/worker_runtime/process_supervisor.hpp"

#include <chrono>
#include <cerrno>
#include <cstring>
#include <string>
#include <system_error>
#include <thread>
#include <utility>

#ifdef _WIN32
#ifndef NOMINMAX
#define NOMINMAX
#endif
#include <windows.h>
#else
#include <csignal>
#include <fcntl.h>
#include <sys/types.h>
#include <sys/wait.h>
#include <unistd.h>
#endif

namespace ol::worker_runtime {

namespace {

#ifdef _WIN32

std::wstring utf8_to_wide(const std::string& text, std::string& error) {
    if (text.empty()) {
        return {};
    }
    const int size = MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS,
                                         text.data(),
                                         static_cast<int>(text.size()),
                                         nullptr, 0);
    if (size <= 0) {
        error = "invalid UTF-8 process argument";
        return {};
    }
    std::wstring result(static_cast<std::size_t>(size), L'\0');
    if (MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, text.data(),
                            static_cast<int>(text.size()), result.data(),
                            size) <= 0) {
        error = "invalid UTF-8 process argument";
        return {};
    }
    return result;
}

std::wstring quote_windows_arg(const std::wstring& arg) {
    if (arg.empty()) {
        return L"\"\"";
    }
    if (arg.find_first_of(L" \t\"") == std::wstring::npos) {
        return arg;
    }
    std::wstring out = L"\"";
    std::size_t backslashes = 0;
    for (const wchar_t ch : arg) {
        if (ch == L'\\') {
            ++backslashes;
        } else if (ch == L'"') {
            out.append(backslashes * 2 + 1, L'\\');
            out.push_back(L'"');
            backslashes = 0;
        } else {
            out.append(backslashes, L'\\');
            backslashes = 0;
            out.push_back(ch);
        }
    }
    out.append(backslashes * 2, L'\\');
    out.push_back(L'"');
    return out;
}

std::string windows_error(const char* operation, unsigned long code) {
    std::error_code ec(static_cast<int>(code), std::system_category());
    return std::string(operation) + " failed: " + ec.message();
}

HANDLE as_handle(void* value) {
    return static_cast<HANDLE>(value);
}

#else

void write_exec_error(int fd, int value) {
    const ssize_t ignored = ::write(fd, &value, sizeof(value));
    (void)ignored;
}

#endif

} // namespace

ProcessSupervisor::ProcessSupervisor(ProcessSpec spec)
    : spec_(std::move(spec)) {}

ProcessSupervisor::~ProcessSupervisor() {
    stop();
}

bool ProcessSupervisor::start(std::string& error) {
    std::lock_guard<std::mutex> lock(mutex_);
    if (started_) {
        error = "process already started";
        return false;
    }
    if (spec_.executable.empty()) {
        error = "process executable is empty";
        return false;
    }

#ifdef _WIN32
    std::string conversion_error;
    const std::wstring executable =
        utf8_to_wide(spec_.executable, conversion_error);
    if (!conversion_error.empty()) {
        error = conversion_error;
        return false;
    }
    std::wstring command_line = quote_windows_arg(executable);
    for (const std::string& argument : spec_.arguments) {
        const std::wstring wide = utf8_to_wide(argument, conversion_error);
        if (!conversion_error.empty()) {
            error = conversion_error;
            return false;
        }
        command_line.push_back(L' ');
        command_line.append(quote_windows_arg(wide));
    }

    std::wstring working_directory = utf8_to_wide(spec_.working_directory,
                                                  conversion_error);
    if (!conversion_error.empty()) {
        error = conversion_error;
        return false;
    }

    STARTUPINFOW startup{};
    startup.cb = sizeof(startup);
    PROCESS_INFORMATION process{};
    if (CreateProcessW(executable.c_str(), command_line.data(), nullptr,
                       nullptr, FALSE, CREATE_NO_WINDOW, nullptr,
                       working_directory.empty() ? nullptr
                                                 : working_directory.c_str(),
                       &startup, &process) == 0) {
        error = windows_error("CreateProcessW", GetLastError());
        return false;
    }
    CloseHandle(process.hThread);
    process_handle_ = static_cast<void*>(process.hProcess);
    pid_value_ = process.dwProcessId;
#else
    std::vector<std::string> argument_storage;
    argument_storage.reserve(spec_.arguments.size() + 1);
    argument_storage.push_back(spec_.executable);
    argument_storage.insert(argument_storage.end(), spec_.arguments.begin(),
                            spec_.arguments.end());
    std::vector<char*> argv;
    argv.reserve(argument_storage.size() + 1);
    for (std::string& argument : argument_storage) {
        argv.push_back(argument.data());
    }
    argv.push_back(nullptr);

    int exec_pipe[2] = {-1, -1};
    if (pipe(exec_pipe) != 0) {
        error = std::string("pipe failed: ") + std::strerror(errno);
        return false;
    }
    for (const int fd : exec_pipe) {
        const int flags = fcntl(fd, F_GETFD);
        if (flags >= 0) {
            fcntl(fd, F_SETFD, flags | FD_CLOEXEC);
        }
    }

    const pid_t child = fork();
    if (child < 0) {
        error = std::string("fork failed: ") + std::strerror(errno);
        close(exec_pipe[0]);
        close(exec_pipe[1]);
        return false;
    }
    if (child == 0) {
        close(exec_pipe[0]);
        if (!spec_.working_directory.empty() &&
            chdir(spec_.working_directory.c_str()) != 0) {
            const int child_errno = errno;
            write_exec_error(exec_pipe[1], child_errno);
            _exit(126);
        }
        execvp(argument_storage[0].c_str(), argv.data());
        const int child_errno = errno;
        write_exec_error(exec_pipe[1], child_errno);
        _exit(127);
    }

    close(exec_pipe[1]);
    int child_errno = 0;
    ssize_t read_result = 0;
    do {
        read_result = read(exec_pipe[0], &child_errno, sizeof(child_errno));
    } while (read_result < 0 && errno == EINTR);
    close(exec_pipe[0]);
    if (read_result > 0) {
        const int reported = read_result == static_cast<ssize_t>(sizeof(child_errno))
                                 ? child_errno
                                 : EIO;
        int status = 0;
        while (waitpid(child, &status, 0) < 0 && errno == EINTR) {
        }
        error = "exec failed: " + std::string(std::strerror(reported));
        return false;
    }
    if (read_result < 0) {
        error = std::string("exec status read failed: ") + std::strerror(errno);
        int status = 0;
        while (waitpid(child, &status, 0) < 0 && errno == EINTR) {
        }
        return false;
    }

    pid_ = static_cast<long long>(child);
    pid_value_ = static_cast<std::uint64_t>(child);
#endif

    started_ = true;
    exited_ = false;
    stopped_ = false;
    exit_code_ = -1;
    return true;
}

bool ProcessSupervisor::observe_locked(std::string* error) {
    if (!started_ || exited_) {
        return false;
    }

#ifdef _WIN32
    HANDLE handle = as_handle(process_handle_);
    if (handle == nullptr) {
        exited_ = true;
        return false;
    }
    const DWORD wait = WaitForSingleObject(handle, 0);
    if (wait == WAIT_TIMEOUT) {
        return true;
    }
    if (wait == WAIT_OBJECT_0) {
        DWORD code = 0;
        if (GetExitCodeProcess(handle, &code) == 0) {
            if (error != nullptr) {
                *error = windows_error("GetExitCodeProcess", GetLastError());
            }
            return false;
        }
        exited_ = true;
        exit_code_ = static_cast<int>(code);
        return false;
    }
    if (error != nullptr) {
        *error = windows_error("WaitForSingleObject", GetLastError());
    }
    return false;
#else
    if (pid_ <= 0) {
        exited_ = true;
        return false;
    }
    int status = 0;
    for (;;) {
        const pid_t result = waitpid(static_cast<pid_t>(pid_), &status, WNOHANG);
        if (result == 0) {
            return true;
        }
        if (result == static_cast<pid_t>(pid_)) {
            exited_ = true;
            if (WIFEXITED(status)) {
                exit_code_ = WEXITSTATUS(status);
            } else if (WIFSIGNALED(status)) {
                exit_code_ = 128 + WTERMSIG(status);
            } else {
                exit_code_ = -1;
            }
            return false;
        }
        if (result < 0 && errno == EINTR) {
            continue;
        }
        if (error != nullptr) {
            *error = std::string("waitpid failed: ") + std::strerror(errno);
        }
        return false;
    }
#endif
}

bool ProcessSupervisor::running() {
    std::lock_guard<std::mutex> lock(mutex_);
    return observe_locked(nullptr);
}

bool ProcessSupervisor::wait_for(std::chrono::milliseconds timeout,
                                 std::string& error) {
    {
        std::lock_guard<std::mutex> lock(mutex_);
        if (!started_) {
            error = "process not started";
            return false;
        }
    }
    const auto deadline = std::chrono::steady_clock::now() + timeout;
    for (;;) {
        {
            std::lock_guard<std::mutex> lock(mutex_);
            std::string local_error;
            const bool alive = observe_locked(&local_error);
            if (!local_error.empty()) {
                error = local_error;
                return false;
            }
            if (!alive) {
                error.clear();
                return true;
            }
        }
        if (std::chrono::steady_clock::now() >= deadline) {
            error.clear();
            return false;
        }
        std::this_thread::sleep_for(std::chrono::milliseconds{10});
    }
}

void ProcessSupervisor::close_handles_locked() noexcept {
#ifdef _WIN32
    if (process_handle_ != nullptr) {
        CloseHandle(as_handle(process_handle_));
        process_handle_ = nullptr;
    }
#endif
}

void ProcessSupervisor::stop() noexcept {
    std::lock_guard<std::mutex> lock(mutex_);
    if (!started_ || stopped_) {
        return;
    }
    observe_locked(nullptr);
    if (!exited_) {
#ifdef _WIN32
        HANDLE handle = as_handle(process_handle_);
        if (handle != nullptr) {
            TerminateProcess(handle, 1);
            WaitForSingleObject(handle, 5000);
            DWORD code = 0;
            if (GetExitCodeProcess(handle, &code) != 0) {
                exit_code_ = static_cast<int>(code);
            }
            exited_ = true;
        }
#else
        if (pid_ > 0) {
            kill(static_cast<pid_t>(pid_), SIGTERM);
            const auto deadline =
                std::chrono::steady_clock::now() + std::chrono::milliseconds{2000};
            int status = 0;
            for (;;) {
                const pid_t result =
                    waitpid(static_cast<pid_t>(pid_), &status, WNOHANG);
                if (result == static_cast<pid_t>(pid_)) {
                    if (WIFEXITED(status)) {
                        exit_code_ = WEXITSTATUS(status);
                    } else if (WIFSIGNALED(status)) {
                        exit_code_ = 128 + WTERMSIG(status);
                    }
                    exited_ = true;
                    break;
                }
                if (std::chrono::steady_clock::now() >= deadline) {
                    kill(static_cast<pid_t>(pid_), SIGKILL);
                    if (waitpid(static_cast<pid_t>(pid_), &status, 0) ==
                        static_cast<pid_t>(pid_)) {
                        exit_code_ =
                            WIFSIGNALED(status) ? 128 + WTERMSIG(status) : -1;
                    }
                    exited_ = true;
                    break;
                }
                std::this_thread::sleep_for(std::chrono::milliseconds{10});
            }
        }
#endif
    }
    close_handles_locked();
    exited_ = true;
    stopped_ = true;
}

bool ProcessSupervisor::started() const noexcept {
    std::lock_guard<std::mutex> lock(mutex_);
    return started_;
}

int ProcessSupervisor::exit_code() const noexcept {
    std::lock_guard<std::mutex> lock(mutex_);
    return exit_code_;
}

std::uint64_t ProcessSupervisor::pid() const noexcept {
    std::lock_guard<std::mutex> lock(mutex_);
    return pid_value_;
}

const ProcessSpec& ProcessSupervisor::spec() const noexcept {
    return spec_;
}

} // namespace ol::worker_runtime
