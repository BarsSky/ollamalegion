// tool_args_nested_r1253.go — R1253: nested JSON Schema coercion for tool-call
// arguments.
//
// R1253 reproduces the Cline `read_files.files[].start_line` schema:
//
//	"start_line": {"anyOf":[{"type":"integer"},{"type":"null"}]}
//
// Cline's runtime uses z.coerce.number(), so a model-emitted numeric string
// ("3") is accepted by the client. The worker's V1 schema validator rejected it
// before the client could coerce it, producing:
//
//	Tool call arguments do not match the declared JSON Schema:
//	read_files: arguments.files[0].start_line: не соответствует ни одной ветке anyOf
//
// This is structural coercion at the model-output parser boundary, not a
// semantic rewrite of tool arguments. Non-numeric strings remain untouched and
// still get an explicit schema error. The top-level coercion stays in
// tool_args_schema.go; this file handles values below it.
package main

import (
	"encoding/json"
	"strconv"
	"strings"
)

// coerceNestedArgumentsR1253 applies schema-driven scalar coercion below the
// top-level arguments object. raw is the already-coerced object JSON.
func coerceNestedArgumentsR1253(raw string, node *jsonSchemaNode) string {
	if node == nil || strings.TrimSpace(raw) == "" {
		return raw
	}
	var value interface{}
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return raw
	}
	changed, out := coerceNestedValueR1253(node, value)
	if !changed {
		return raw
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return string(encoded)
}

func schemaValueValidR1253(node *jsonSchemaNode, value interface{}) bool {
	if node == nil {
		return true
	}
	var violations []string
	validateNode(node, value, "arguments", &violations)
	return len(violations) == 0
}

// coerceNestedValueR1253 walks a value with its schema. It returns the
// (possibly) changed value and whether a change was made. It only converts
// representations that are unambiguous: numeric strings for integer/number
// and "true"/"false" for boolean. It never invents a missing field.
func coerceNestedValueR1253(node *jsonSchemaNode, value interface{}) (bool, interface{}) {
	if node == nil {
		return false, value
	}
	if len(node.AnyOf) > 0 {
		// If the value already satisfies one branch, preserve its original
		// representation (notably anyOf [string, integer] with "1" stays a string).
		if schemaValueValidR1253(node, value) {
			return false, value
		}
		for _, branch := range node.AnyOf {
			changed, candidate := coerceNestedValueR1253(branch, value)
			if schemaValueValidR1253(branch, candidate) {
				return changed, candidate
			}
		}
		return false, value
	}
	if len(node.OneOf) > 0 {
		if schemaValueValidR1253(node, value) {
			return false, value
		}
		var candidate interface{}
		matches := 0
		changedAny := false
		for _, branch := range node.OneOf {
			changed, cand := coerceNestedValueR1253(branch, value)
			if schemaValueValidR1253(branch, cand) {
				matches++
				candidate = cand
				if changed {
					changedAny = true
				}
			}
		}
		if matches == 1 {
			return changedAny, candidate
		}
		return false, value
	}

	changed := false
	if node.HasType {
		if !valueMatchesSchemaTypes(node.Types, value) {
			if converted, ok := coerceScalarForTypesR1253(node.Types, value); ok {
				value = converted
				changed = true
			}
		}
	}
	// Even if the container type is right, nested fields/items may carry
	// stringified numbers. Recurse into the value with the corresponding
	// schema nodes.
	if obj, ok := value.(map[string]interface{}); ok && node.Properties != nil {
		for key, sub := range node.Properties {
			if sub == nil {
				continue
			}
			child, exists := obj[key]
			if !exists {
				continue
			}
			childChanged, newChild := coerceNestedValueR1253(sub, child)
			if childChanged {
				obj[key] = newChild
				changed = true
			}
		}
	}
	if arr, ok := value.([]interface{}); ok && node.Items != nil {
		for i, child := range arr {
			childChanged, newChild := coerceNestedValueR1253(node.Items, child)
			if childChanged {
				arr[i] = newChild
				changed = true
			}
		}
	}
	return changed, value
}

func coerceScalarForTypesR1253(types []string, value interface{}) (interface{}, bool) {
	s, ok := value.(string)
	if !ok {
		return value, false
	}
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return value, false
	}
	hasType := func(name string) bool {
		for _, t := range types {
			if t == name {
				return true
			}
		}
		return false
	}
	if hasType("integer") {
		if n, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			return float64(n), true
		}
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil && f == float64(int64(f)) {
			return f, true
		}
	}
	if hasType("number") {
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return f, true
		}
	}
	if hasType("boolean") {
		switch strings.ToLower(trimmed) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return value, false
}
