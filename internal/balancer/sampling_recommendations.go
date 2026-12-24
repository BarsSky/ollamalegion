package balancer

import (
	"bytes"
	"encoding/json"
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

// R1092: per-model sampling recommendations are request-time defaults from the
// model profile. They are injected into text-inference request bodies only when
// the client did not explicitly set the corresponding parameter. Explicit
// client values (including explicit 0) always win.
//
// Native/Ollama options.* uses 0 as "not specified" (Cline sends zeros), so a
// zero there is not an explicit override. An explicit zero is possible through
// top-level temperature (and through OpenAI's top-level fields / recommendation
// values set by the operator in WebUI).
type samplingSurfaceR1092 int

const (
	samplingSurfaceNoneR1092 samplingSurfaceR1092 = iota
	samplingSurfaceNativeChatR1092
	samplingSurfaceNativeGenerateR1092
	samplingSurfaceOpenAIR1092
)

func samplingSurfaceForPathR1092(path string) samplingSurfaceR1092 {
	switch strings.TrimSpace(path) {
	case "/api/chat":
		return samplingSurfaceNativeChatR1092
	case "/api/generate":
		return samplingSurfaceNativeGenerateR1092
	case "/v1/chat/completions", "/v1/completions":
		return samplingSurfaceOpenAIR1092
	default:
		return samplingSurfaceNoneR1092
	}
}

func samplingJSONPresentR1092(obj map[string]json.RawMessage, key string) bool {
	if obj == nil {
		return false
	}
	raw, ok := obj[key]
	if !ok {
		return false
	}
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && !bytes.Equal(raw, []byte("null"))
}

func samplingJSONMapR1092(raw json.RawMessage) map[string]json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func samplingJSONNonZeroR1092(raw json.RawMessage) bool {
	var n float64
	if err := json.Unmarshal(raw, &n); err != nil {
		return false
	}
	return n != 0
}

func samplingSetJSONR1092(obj map[string]json.RawMessage, key string, value interface{}) bool {
	encoded, err := json.Marshal(value)
	if err != nil {
		return false
	}
	current, ok := obj[key]
	if ok && bytes.Equal(bytes.TrimSpace(current), bytes.TrimSpace(encoded)) {
		return false
	}
	obj[key] = encoded
	return true
}

// applyRecommendedSamplingR1092 mutates a parsed request body to fill missing
// sampling fields from the model profile. It returns the new body and whether
// anything changed. It preserves all other fields and never evaluates or
// rewrites tools/messages.
func (p *Proxy) applyRecommendedSamplingR1092(model, path string, body []byte) ([]byte, bool) {
	if p == nil || len(body) == 0 {
		return body, false
	}
	surface := samplingSurfaceForPathR1092(path)
	if surface == samplingSurfaceNoneR1092 {
		return body, false
	}
	profile, ok := p.GetModelProfile(model)
	if !ok || profile.RecommendedSampling == nil || profile.RecommendedSampling.Empty() {
		return body, false
	}
	rec := profile.RecommendedSampling

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil || obj == nil {
		return body, false
	}
	changed := false
	applied := make([]string, 0, 3)

	switch surface {
	case samplingSurfaceOpenAIR1092:
		// OpenAI-compatible surfaces expose all three fields at top level and
		// use pointer types in cppworker, so presence (including 0) is explicit.
		if rec.Temperature != nil && !samplingJSONPresentR1092(obj, "temperature") {
			if samplingSetJSONR1092(obj, "temperature", *rec.Temperature) {
				changed = true
				applied = append(applied, "temperature")
			}
		}
		if rec.TopP != nil && !samplingJSONPresentR1092(obj, "top_p") {
			if samplingSetJSONR1092(obj, "top_p", *rec.TopP) {
				changed = true
				applied = append(applied, "top_p")
			}
		}
		if rec.TopK != nil && !samplingJSONPresentR1092(obj, "top_k") {
			if samplingSetJSONR1092(obj, "top_k", *rec.TopK) {
				changed = true
				applied = append(applied, "top_k")
			}
		}

	case samplingSurfaceNativeChatR1092:
		// /api/chat is Ollama-native: top-level temperature is a pointer, while
		// top_p/top_k live in options.*. options.*=0 means "not specified" for
		// native clients (Cline sends zero placeholders).
		opts := samplingJSONMapR1092(obj["options"])
		tempExplicit := samplingJSONPresentR1092(obj, "temperature") ||
			(opts != nil && samplingJSONNonZeroR1092(opts["temperature"]))
		if rec.Temperature != nil && !tempExplicit {
			if samplingSetJSONR1092(obj, "temperature", *rec.Temperature) {
				changed = true
				applied = append(applied, "temperature")
			}
		}
		optsChanged := false
		if rec.TopP != nil && !(opts != nil && samplingJSONNonZeroR1092(opts["top_p"])) {
			if opts == nil {
				opts = map[string]json.RawMessage{}
			}
			if samplingSetJSONR1092(opts, "top_p", *rec.TopP) {
				optsChanged = true
				changed = true
				applied = append(applied, "top_p")
			}
		}
		if rec.TopK != nil && !(opts != nil && samplingJSONNonZeroR1092(opts["top_k"])) {
			if opts == nil {
				opts = map[string]json.RawMessage{}
			}
			if samplingSetJSONR1092(opts, "top_k", *rec.TopK) {
				optsChanged = true
				changed = true
				applied = append(applied, "top_k")
			}
		}
		if optsChanged && opts != nil {
			if encoded, err := json.Marshal(opts); err == nil {
				obj["options"] = encoded
			}
		}

	case samplingSurfaceNativeGenerateR1092:
		// /api/generate already supports top-level temperature/topP/topK
		// pointers (camelCase) plus legacy options.*.
		opts := samplingJSONMapR1092(obj["options"])
		top := func(key, optKey string) bool {
			return samplingJSONPresentR1092(obj, key) ||
				(opts != nil && samplingJSONNonZeroR1092(opts[optKey]))
		}
		if rec.Temperature != nil && !top("temperature", "temperature") {
			if samplingSetJSONR1092(obj, "temperature", *rec.Temperature) {
				changed = true
				applied = append(applied, "temperature")
			}
		}
		if rec.TopP != nil && !top("topP", "top_p") {
			if samplingSetJSONR1092(obj, "topP", *rec.TopP) {
				changed = true
				applied = append(applied, "topP")
			}
		}
		if rec.TopK != nil && !top("topK", "top_k") {
			if samplingSetJSONR1092(obj, "topK", *rec.TopK) {
				changed = true
				applied = append(applied, "topK")
			}
		}
	}

	if !changed {
		return body, false
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return body, false
	}
	logger.Get().Infow("sampling recommendation applied",
		"model", model, "path", path, "fields", strings.Join(applied, ","))
	return encoded, true
}
