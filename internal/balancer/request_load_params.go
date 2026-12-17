// request_load_params.go — R909: load-поля inference-запроса.
//
// Клиент (OpenWebUI, Cline, OpenAI-совместимые клиенты) может явно прислать
// параметры, которые относятся не к текущему inference, а к загрузке модели:
// num_batch, num_gpu, parallel, kv_cache_type, flash_attn, use_mmap и advanced.
// Раньше auto-load переносил только num_ctx и gpuLayers, поэтому остальные поля
// молча терялись, а pinned-профиль мог перебить даже явные значения.
//
// Извлекатель намеренно не зависит от пути запроса: Ollama кладёт load-поля в
// options.*, OpenAI/совместимые — в корень тела. Оба варианта и оба вида
// алиасов поддерживаются; при конфликте options.* имеет приоритет (как и в
// ExtractNumCtxFromBody).
package balancer

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"

	"ollama-loadbalancer/pkg/types"
)

// RequestLoadParams — явные load-поля клиентского запроса.
// Указатели важны: false/0 могут быть осмысленным явным значением
// (use_mmap=false, flash_attn=0, num_gpu=0 → CPU-only).
type RequestLoadParams struct {
	BatchSize   *int
	GPULayers   *int
	Parallel    *int
	KVCacheType *string
	FlashAttn   *int
	UseMmap     *bool
	Advanced    *types.LlamaAdvanced
}

// ExtractRequestLoadParams разбирает тело inference-запроса. Ошибка/отсутствие
// поля означает «клиент не задал», а не отказ.
func ExtractRequestLoadParams(body []byte) RequestLoadParams {
	out := RequestLoadParams{}
	if len(body) == 0 {
		return out
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return out
	}
	scopes := make([]map[string]json.RawMessage, 0, 2)
	if raw, ok := root["options"]; ok {
		var opts map[string]json.RawMessage
		if json.Unmarshal(raw, &opts) == nil && len(opts) > 0 {
			scopes = append(scopes, opts)
		}
	}
	scopes = append(scopes, root)

	for _, scope := range scopes {
		if out.BatchSize == nil {
			out.BatchSize = intPtrFromScope(scope, "num_batch", "batch_size", "batchSize")
		}
		if out.GPULayers == nil {
			out.GPULayers = intPtrFromScope(scope, "num_gpu", "gpu_layers", "gpuLayers")
		}
		if out.Parallel == nil {
			out.Parallel = intPtrFromScope(scope, "parallel", "num_parallel")
		}
		if out.KVCacheType == nil {
			out.KVCacheType = stringPtrFromScope(scope, "kv_cache_type", "kvCacheType")
		}
		if out.FlashAttn == nil {
			out.FlashAttn = flashAttnPtrFromScope(scope, "flash_attn", "flashAttn")
		}
		if out.UseMmap == nil {
			out.UseMmap = boolPtrFromScope(scope, "use_mmap", "useMmap")
		}
		if out.Advanced == nil {
			out.Advanced = advancedFromScope(scope)
		}
	}
	return out
}

var advancedLoadJSONKeys = func() []string {
	t := reflect.TypeOf(types.LlamaAdvanced{})
	keys := make([]string, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("json")
		name := strings.Split(tag, ",")[0]
		if name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	return keys
}()

// advancedFromScope читает и вложенный объект advanced, и плоские поля вроде
// n_ubatch. Вложенный объект применяется поверх плоских полей.
func advancedFromScope(scope map[string]json.RawMessage) *types.LlamaAdvanced {
	if len(scope) == 0 {
		return nil
	}
	filtered := make(map[string]json.RawMessage)
	for _, key := range advancedLoadJSONKeys {
		if raw, ok := scope[key]; ok {
			filtered[key] = raw
		}
	}
	var adv types.LlamaAdvanced
	if len(filtered) > 0 {
		if b, err := json.Marshal(filtered); err == nil {
			_ = json.Unmarshal(b, &adv)
		}
	}
	if raw, ok := scope["advanced"]; ok {
		_ = json.Unmarshal(raw, &adv)
	}
	if adv.IsZero() {
		return nil
	}
	return &adv
}

func rawFromScope(scope map[string]json.RawMessage, keys ...string) (json.RawMessage, bool) {
	for _, key := range keys {
		if raw, ok := scope[key]; ok {
			return raw, true
		}
	}
	return nil, false
}

func intPtrFromScope(scope map[string]json.RawMessage, keys ...string) *int {
	raw, ok := rawFromScope(scope, keys...)
	if !ok {
		return nil
	}
	return decodeIntPtr(raw)
}

func stringPtrFromScope(scope map[string]json.RawMessage, keys ...string) *string {
	raw, ok := rawFromScope(scope, keys...)
	if !ok {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil
	}
	return &s
}

func boolPtrFromScope(scope map[string]json.RawMessage, keys ...string) *bool {
	raw, ok := rawFromScope(scope, keys...)
	if !ok {
		return nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil
	}
	return &b
}

func flashAttnPtrFromScope(scope map[string]json.RawMessage, keys ...string) *int {
	raw, ok := rawFromScope(scope, keys...)
	if !ok {
		return nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		v := 0
		if b {
			v = 1
		}
		return &v
	}
	if n := decodeIntPtr(raw); n != nil {
		return n
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "on", "true", "yes", "1":
			v := 1
			return &v
		case "off", "false", "no", "0":
			v := 0
			return &v
		case "auto", "-1":
			v := -1
			return &v
		}
	}
	return nil
}

func decodeIntPtr(raw json.RawMessage) *int {
	var n int
	if err := json.Unmarshal(raw, &n); err == nil {
		return &n
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		n = int(f)
		return &n
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return &n
		}
	}
	// json.Number строкой/числом с экспонентой.
	if num, err := strconv.ParseFloat(strings.TrimSpace(string(bytes.TrimSpace(raw))), 64); err == nil {
		n = int(num)
		return &n
	}
	return nil
}
