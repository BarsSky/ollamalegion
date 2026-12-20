package i18n

// messages_balancer_load_failure — R973 (2026-12-20): тексты уведомлений
// балансера для уточнённых причин провала загрузки (VRAM/RAM).
//
// R900 P1: cppworker различает insufficient_vram и insufficient_ram, чтобы
// оператор видел ресурс и действие, а не общее «не хватило памяти».
var messagesBalancerLoadFailureR973 = map[string]map[Lang]string{
	"balancer.load_failure.insufficient_vram": {
		RU: "Не хватило VRAM для %s: уменьшите n_ctx, число GPU-слоёв или используйте меньшую модель.",
		EN: "Not enough VRAM for %s: reduce n_ctx, the number of GPU layers, or use a smaller model.",
	},
	"balancer.load_failure.insufficient_ram": {
		RU: "Не хватило RAM для %s: уменьшите n_ctx, число CPU-слоёв или освободите память узла.",
		EN: "Not enough RAM for %s: reduce n_ctx, the number of CPU layers, or free memory on the node.",
	},
	"balancer.load_failure.incomplete_split": {
		RU: "Модель %s — неполный набор split-GGUF: загрузите все части и повторите.",
		EN: "Model %s is an incomplete split GGUF set: upload all parts and retry.",
	},
	"balancer.load_failure.rpc_not_ready": {
		RU: "RPC-донор не готов для модели %s: проверьте rpc-server и доступность узла.",
		EN: "The RPC donor is not ready for model %s: check the rpc-server and node reachability.",
	},
	"balancer.load_failure.busy": {
		RU: "Модель %s занята: дождитесь завершения активных запросов или повторите позже.",
		EN: "Model %s is busy: wait for active requests to finish or retry later.",
	},
}

func init() { Register(messagesBalancerLoadFailureR973) }
