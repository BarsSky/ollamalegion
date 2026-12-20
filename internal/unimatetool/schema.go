// schema.go — единственное описание model-facing инструментов UniMate.
//
// Пакет нейтрален: его читают и контракт API (GET /api/v1/unimate/contract),
// и балансер (инъекция инструментов в чат + их исполнение). Поэтому здесь нет
// ни HTTP-клиента, ни состояния кластера — только имена, описания и JSON-Schema.
// Пакет internal/unimate даёт лимиты, чтобы схема не разошлась с воркером.
package unimatetool

import "ollama-loadbalancer/internal/unimate"

const (
	NameList     = "list_animation_rigs"
	NameGenerate = "generate_animation"
	NameJob      = "get_animation_job"
)

// Tool — описание инструмента в общем виде (для контракта и для tools[]).
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Endpoint    string         `json:"endpoint"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Tools — три инструмента варианта B. Этот же набор публикует контракт этапа 1.
func Tools() []Tool {
	return []Tool{
		{
			Name:        NameList,
			Description: "List uploaded animation rigs. Use only assets with status=preprocessed as assetId for generate_animation. Does not touch the GPU.",
			Endpoint:    "/v1/unimate/assets",
			InputSchema: map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
		},
		{
			Name:        NameGenerate,
			Description: "Create an asynchronous animation job for one preprocessed rig. Returns a jobId immediately; poll get_animation_job for status, progress and artifact names.",
			Endpoint:    "/v1/unimate/jobs",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"assetId": map[string]any{"type": "string", "description": "Preprocessed rig id from list_animation_rigs."},
					"prompt": map[string]any{
						"type": "string", "minLength": 1, "maxLength": unimate.DefaultMaxPromptChars,
						"description": "Text prompt describing the desired motion.",
					},
					"model": map[string]any{"type": "string", "description": "Optional model id from capabilities."},
					"format": map[string]any{
						"type": "string", "enum": []string{"glb", "glb+fbx"},
						"description": "glb returns GLB and PNG preview; glb+fbx adds FBX.",
					},
					"numRepetitions": map[string]any{
						"type": "integer", "minimum": 1, "maximum": unimate.DefaultMaxRepetitions, "default": 1,
					},
					"seed":     map[string]any{"type": "integer", "default": 0},
					"cfgScale": map[string]any{"type": "number", "minimum": 1, "maximum": 10, "default": 3.0},
				},
				"required":             []string{"assetId", "prompt"},
				"additionalProperties": false,
			},
		},
		{
			Name:        NameJob,
			Description: "Read a queued, running, done, failed or cancelled animation job. Artifacts are listed with name, format and bytes.",
			Endpoint:    "/v1/unimate/jobs/{jobId}",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"jobId": map[string]any{"type": "string"},
				},
				"required":             []string{"jobId"},
				"additionalProperties": false,
			},
		},
	}
}

// OpenAITools — набор в форме OpenAI tools[] (для инъекции в запрос модели).
func OpenAITools() []map[string]interface{} {
	tools := Tools()
	out := make([]map[string]interface{}, 0, len(tools))
	for _, t := range tools {
		out = append(out, map[string]interface{}{
			"type": "function",
			"function": map[string]interface{}{
				"name":        t.Name,
				"description": t.Description,
				"parameters":  t.InputSchema,
			},
		})
	}
	return out
}

// Names — имена инструментов в порядке схемы.
func Names() []string {
	return []string{NameList, NameGenerate, NameJob}
}
