#include "ol/adapters/mediaworker/media_artifact.hpp"

#include <cstdint>
#include <filesystem>
#include <fstream>
#include <string>
#include <utility>

namespace ol::adapters::mediaworker {

namespace {

namespace fs = std::filesystem;

void put_le16(std::string& buffer, std::size_t offset, std::uint16_t value) {
    buffer[offset] = static_cast<char>(value & 0xFFU);
    buffer[offset + 1] = static_cast<char>((value >> 8) & 0xFFU);
}

void put_le32(std::string& buffer, std::size_t offset, std::uint32_t value) {
    buffer[offset] = static_cast<char>(value & 0xFFU);
    buffer[offset + 1] = static_cast<char>((value >> 8) & 0xFFU);
    buffer[offset + 2] = static_cast<char>((value >> 16) & 0xFFU);
    buffer[offset + 3] = static_cast<char>((value >> 24) & 0xFFU);
}

void put_ascii(std::string& buffer, std::size_t offset, const char* text) {
    for (std::size_t i = 0; text[i] != '\0'; ++i) {
        buffer[offset + i] = text[i];
    }
}

MediaArtifactResult write_file(const fs::path& path,
                               const std::string& name,
                               const std::string& format,
                               const std::string& bytes) {
    std::ofstream out(path, std::ios::binary | std::ios::trunc);
    if (!out) {
        return MediaArtifactResult{
            false, {}, "cannot open artifact for writing: " + path.string()};
    }
    out.write(bytes.data(), static_cast<std::streamsize>(bytes.size()));
    out.close();
    if (!out) {
        return MediaArtifactResult{
            false, {}, "cannot write artifact: " + path.string()};
    }
    ol::worker_runtime::Artifact artifact;
    artifact.name = name;
    artifact.format = format;
    artifact.size = static_cast<std::int64_t>(bytes.size());
    artifact.path = path.string();
    return MediaArtifactResult{true, std::move(artifact), {}};
}

} // namespace

MediaArtifactResult write_media_wav(const std::string& dir, const std::string& name) {
    // genartifact.WriteWAV: 44-byte canonical header + one second of silence,
    // mono, 16-bit PCM, 44100 Hz. Size is 88244 bytes.
    constexpr std::uint32_t sample_rate = 44100;
    constexpr std::uint32_t seconds = 1;
    constexpr std::uint32_t samples = sample_rate * seconds;
    constexpr std::uint32_t data_size = samples * 2; // mono, 16-bit

    std::string bytes(44 + data_size, '\0');
    put_ascii(bytes, 0, "RIFF");
    put_le32(bytes, 4, 36 + data_size);
    put_ascii(bytes, 8, "WAVE");
    put_ascii(bytes, 12, "fmt ");
    put_le32(bytes, 16, 16);
    put_le16(bytes, 20, 1); // PCM
    put_le16(bytes, 22, 1); // mono
    put_le32(bytes, 24, sample_rate);
    put_le32(bytes, 28, sample_rate * 2);
    put_le16(bytes, 32, 2);
    put_le16(bytes, 34, 16);
    put_ascii(bytes, 36, "data");
    put_le32(bytes, 40, data_size);

    return write_file(fs::path(dir) / name, name, "wav", bytes);
}

MediaArtifactResult write_media_glb(const std::string& dir, const std::string& name) {
    // genartifact.WriteGLB: magic "glTF", version 2, one padded JSON chunk.
    std::string json =
        R"({"asset":{"version":"2.0"},"scene":0,"scenes":[{"nodes":[]}],"nodes":[]})";
    if (json.size() % 4 != 0) {
        json.append(4 - (json.size() % 4), ' ');
    }

    const std::size_t total = 12 + 8 + json.size();
    std::string bytes(total, '\0');
    put_le32(bytes, 0, 0x46546C67U); // "glTF"
    put_le32(bytes, 4, 2);
    put_le32(bytes, 8, static_cast<std::uint32_t>(total));
    put_le32(bytes, 12, static_cast<std::uint32_t>(json.size()));
    put_le32(bytes, 16, 0x4E4F534AU); // "JSON"
    for (std::size_t i = 0; i < json.size(); ++i) {
        bytes[20 + i] = json[i];
    }

    return write_file(fs::path(dir) / name, name, "glb", bytes);
}

std::string media_artifact_content_type(const std::string& format) {
    if (format == "wav") {
        return "audio/wav";
    }
    if (format == "glb") {
        return "model/gltf-binary";
    }
    return "application/octet-stream";
}

} // namespace ol::adapters::mediaworker
