package i18n

// messages_balancer_unimate_tool — R960 (2026-12-20): сообщения
// model-facing инструментов UniMate (вариант B), файл
// internal/balancer/unimate_tool.go.
//
// Ключи добавлены отдельным файлом, чтобы не конфликтовать с параллельными
// правками общего каталога. RU — исходная формулировка, EN — тот же смысл с
// тем же набором fmt-глаголов (TestCatalogVerbParity).
var messagesBalancerUnimateTool = map[string]map[Lang]string{
	"balancer.unimate_tool.arg_asset_id_required": {
		RU: "assetId обязателен",
		EN: "assetId is required",
	},
	"balancer.unimate_tool.arg_prompt_required": {
		RU: "prompt обязателен",
		EN: "prompt is required",
	},
	"balancer.unimate_tool.arg_format_invalid": {
		RU: "format должен быть glb или glb+fbx",
		EN: "format must be glb or glb+fbx",
	},
	"balancer.unimate_tool.arg_repetitions_range": {
		RU: "numRepetitions должен быть от 1 до %d",
		EN: "numRepetitions must be between 1 and %d",
	},
	"balancer.unimate_tool.arg_cfg_range": {
		RU: "cfgScale должен быть от 1 до 10",
		EN: "cfgScale must be between 1 and 10",
	},
	"balancer.unimate_tool.arg_job_id_required": {
		RU: "jobId обязателен",
		EN: "jobId is required",
	},
	"balancer.unimate_tool.unknown_tool": {
		RU: "неизвестный инструмент %q",
		EN: "unknown tool %q",
	},
	"balancer.unimate_tool.int_required": {
		RU: "%s должен быть целым числом",
		EN: "%s must be an integer",
	},
	"balancer.unimate_tool.number_required": {
		RU: "%s должен быть числом",
		EN: "%s must be a number",
	},
	"balancer.unimate_tool.execute_unknown_tool": {
		RU: "неизвестный unimate-инструмент: %s",
		EN: "unknown unimate tool: %s",
	},
	"balancer.unimate_tool.prompt_too_long": {
		RU: "prompt длиннее %d символов",
		EN: "prompt is longer than %d characters",
	},
	"balancer.unimate_tool.repetitions_too_many": {
		RU: "numRepetitions больше допустимого (%d)",
		EN: "numRepetitions exceeds the allowed maximum (%d)",
	},
	"balancer.unimate_tool.missing_job_id": {
		RU: "unimateworker не вернул jobId",
		EN: "unimateworker did not return jobId",
	},
}

func init() { Register(messagesBalancerUnimateTool) }
