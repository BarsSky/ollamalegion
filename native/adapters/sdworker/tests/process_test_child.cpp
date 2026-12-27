#include <chrono>
#include <fstream>
#include <string>
#include <thread>

int main(int argc, char** argv) {
    if (argc < 2) {
        return 2;
    }
    if (argc >= 3 && std::string(argv[2]) == "exit-now") {
        return 7;
    }
    std::ofstream marker(argv[1], std::ios::binary);
    marker << "started";
    marker.close();
    std::this_thread::sleep_for(std::chrono::seconds(60));
    return 0;
}
