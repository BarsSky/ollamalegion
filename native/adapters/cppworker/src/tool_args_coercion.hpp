#pragma once

// R1253 native parity: nested JSON Schema scalar coercion for tool-call
// arguments. Only unambiguous string representations of integer/number/boolean
// are converted; unrecognized values stay untouched. This mirrors
// cmd/cppworker/tool_args_nested_r1253.go for the native parser boundary.

#include <nlohmann/json.hpp>

#include <cctype>
#include <cmath>
#include <cstdint>
#include <limits>
#include <optional>
#include <string>
#include <vector>

namespace ol::adapters::cppworker {

using JsonToolSchema = nlohmann::json;

inline bool tool_schema_type_matches(const std::string& type,
                                     const JsonToolSchema& value) {
    if (type == "null") return value.is_null();
    if (type == "boolean") return value.is_boolean();
    if (type == "string") return value.is_string();
    if (type == "array") return value.is_array();
    if (type == "object") return value.is_object();
    if (type == "integer") {
        if (value.is_number_integer() || value.is_number_unsigned()) return true;
        return value.is_number_float() && std::isfinite(value.get<double>()) &&
               std::floor(value.get<double>()) == value.get<double>();
    }
    if (type == "number") return value.is_number();
    return true;
}

inline bool tool_schema_value_valid(const JsonToolSchema& node,
                                    const JsonToolSchema& value);

inline bool tool_schema_type_set_valid(const JsonToolSchema& node,
                                       const JsonToolSchema& value) {
    if (!node.contains("type")) return true;
    const auto& type = node.at("type");
    if (type.is_string()) return tool_schema_type_matches(type.get<std::string>(), value);
    if (type.is_array()) {
        for (const auto& item : type) {
            if (item.is_string() &&
                tool_schema_type_matches(item.get<std::string>(), value)) {
                return true;
            }
        }
        return false;
    }
    return true;
}

inline bool tool_schema_value_valid(const JsonToolSchema& node,
                                    const JsonToolSchema& value) {
    if (!node.is_object()) return true;
    if (node.contains("anyOf") && node.at("anyOf").is_array()) {
        bool any = false;
        for (const auto& branch : node.at("anyOf")) {
            if (tool_schema_value_valid(branch, value)) {
                any = true;
                break;
            }
        }
        if (!any) return false;
    }
    if (node.contains("oneOf") && node.at("oneOf").is_array()) {
        int matches = 0;
        for (const auto& branch : node.at("oneOf")) {
            if (tool_schema_value_valid(branch, value)) ++matches;
        }
        if (matches != 1) return false;
    }
    if (!tool_schema_type_set_valid(node, value)) return false;
    if (node.contains("enum") && node.at("enum").is_array()) {
        bool found = false;
        for (const auto& item : node.at("enum")) {
            if (item == value) {
                found = true;
                break;
            }
        }
        if (!found) return false;
    }
    if (node.contains("const") && node.at("const") != value) return false;
    if (value.is_object()) {
        if (node.contains("required") && node.at("required").is_array()) {
            for (const auto& key : node.at("required")) {
                if (key.is_string() && !value.contains(key.get<std::string>())) {
                    return false;
                }
            }
        }
        if (node.contains("properties") && node.at("properties").is_object()) {
            for (auto it = node.at("properties").begin();
                 it != node.at("properties").end(); ++it) {
                if (value.contains(it.key()) &&
                    !tool_schema_value_valid(it.value(), value.at(it.key()))) {
                    return false;
                }
            }
        }
    }
    if (value.is_array() && node.contains("items")) {
        const auto& items = node.at("items");
        if (items.is_object()) {
            for (const auto& item : value) {
                if (!tool_schema_value_valid(items, item)) return false;
            }
        }
    }
    return true;
}

inline bool tool_schema_has_type(const std::vector<std::string>& types,
                                 const std::string& wanted) {
    for (const auto& type : types) {
        if (type == wanted) return true;
    }
    return false;
}

inline std::optional<JsonToolSchema> tool_schema_coerce_scalar(
    const std::vector<std::string>& types, const JsonToolSchema& value) {
    if (!value.is_string()) return std::nullopt;
    std::string text = value.get<std::string>();
    const auto first = text.find_first_not_of(" \t\r\n");
    if (first == std::string::npos) return std::nullopt;
    const auto last = text.find_last_not_of(" \t\r\n");
    text = text.substr(first, last - first + 1);
    if (text.empty()) return std::nullopt;
    if (tool_schema_has_type(types, "integer")) {
        try {
            std::size_t used = 0;
            const long long parsed = std::stoll(text, &used, 10);
            if (used == text.size()) return JsonToolSchema(parsed);
        } catch (...) {
        }
        try {
            std::size_t used = 0;
            const double parsed = std::stod(text, &used);
            if (used == text.size() && std::isfinite(parsed) &&
                std::floor(parsed) == parsed &&
                parsed >= -9.0e15 && parsed <= 9.0e15) {
                return JsonToolSchema(parsed);
            }
        } catch (...) {
        }
    }
    if (tool_schema_has_type(types, "number")) {
        try {
            std::size_t used = 0;
            const double parsed = std::stod(text, &used);
            if (used == text.size() && std::isfinite(parsed)) {
                return JsonToolSchema(parsed);
            }
        } catch (...) {
        }
    }
    if (tool_schema_has_type(types, "boolean")) {
        std::string lower = text;
        for (char& c : lower) {
            c = static_cast<char>(std::tolower(static_cast<unsigned char>(c)));
        }
        if (lower == "true") return JsonToolSchema(true);
        if (lower == "false") return JsonToolSchema(false);
    }
    return std::nullopt;
}

inline bool tool_schema_coerce_value(const JsonToolSchema& node,
                                     JsonToolSchema& value) {
    if (!node.is_object()) return false;
    if (node.contains("anyOf") && node.at("anyOf").is_array()) {
        if (tool_schema_value_valid(node, value)) return false;
        for (const auto& branch : node.at("anyOf")) {
            JsonToolSchema candidate = value;
            const bool changed = tool_schema_coerce_value(branch, candidate);
            if (tool_schema_value_valid(branch, candidate)) {
                if (changed) value = std::move(candidate);
                return changed;
            }
        }
        return false;
    }
    if (node.contains("oneOf") && node.at("oneOf").is_array()) {
        if (tool_schema_value_valid(node, value)) return false;
        int matches = 0;
        bool changed_any = false;
        JsonToolSchema candidate;
        for (const auto& branch : node.at("oneOf")) {
            JsonToolSchema trial = value;
            const bool changed = tool_schema_coerce_value(branch, trial);
            if (tool_schema_value_valid(branch, trial)) {
                ++matches;
                candidate = std::move(trial);
                if (changed) changed_any = true;
            }
        }
        if (matches == 1) {
            if (changed_any) value = std::move(candidate);
            return changed_any;
        }
        return false;
    }

    bool changed = false;
    if (node.contains("type")) {
        const auto& type = node.at("type");
        std::vector<std::string> types;
        if (type.is_string()) {
            types.push_back(type.get<std::string>());
        } else if (type.is_array()) {
            for (const auto& item : type) {
                if (item.is_string()) types.push_back(item.get<std::string>());
            }
        }
        if (!types.empty() && !tool_schema_type_set_valid(node, value)) {
            const auto coerced = tool_schema_coerce_scalar(types, value);
            if (coerced) {
                value = *coerced;
                changed = true;
            }
        }
    }
    if (value.is_object() && node.contains("properties") &&
        node.at("properties").is_object()) {
        for (auto it = node.at("properties").begin();
             it != node.at("properties").end(); ++it) {
            if (value.contains(it.key()) &&
                tool_schema_coerce_value(it.value(), value[it.key()])) {
                changed = true;
            }
        }
    }
    if (value.is_array() && node.contains("items") &&
        node.at("items").is_object()) {
        for (auto& item : value) {
            if (tool_schema_coerce_value(node.at("items"), item)) changed = true;
        }
    }
    return changed;
}

inline std::string coerce_nested_tool_arguments_r1253(
    const std::string& raw, const std::string& schema_text) {
    if (raw.empty() || schema_text.empty()) return raw;
    JsonToolSchema value = JsonToolSchema::parse(raw, nullptr, false);
    if (value.is_discarded()) return raw;
    JsonToolSchema schema = JsonToolSchema::parse(schema_text, nullptr, false);
    if (schema.is_discarded() || !schema.is_object()) return raw;
    if (!tool_schema_coerce_value(schema, value)) return raw;
    return value.dump();
}

}  // namespace ol::adapters::cppworker
