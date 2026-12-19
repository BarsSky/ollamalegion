package i18n

func init() { Register(messagesBackendBindingsR862) }

// messagesBackendBindingsR862 — R862: API явной связки «мастер → доноры»
// (internal/api/backend_bindings.go).
//
// Русские формулировки сохранены дословно: по ним оператор и WebUI разбирают
// причины отказов и предупреждения.
var messagesBackendBindingsR862 = map[string]map[Lang]string{
	"api.backend_bindings.load_failed": {
		RU: "bindings: не удалось прочитать backend-bindings.json",
		EN: "bindings: failed to read backend-bindings.json",
	},
	"api.backend_bindings.restored": {
		RU: "bindings: связки мастер↔донор восстановлены",
		EN: "bindings: master↔donor bindings restored",
	},
	"api.backend_bindings.save_failed": {
		RU: "bindings: не удалось сохранить backend-bindings.json",
		EN: "bindings: failed to save backend-bindings.json",
	},
	"api.backend_bindings.journal_save_failed": {
		RU: "bindings: не удалось записать историю применений",
		EN: "bindings: failed to write the apply history",
	},
	"api.backend_bindings.self_donor_hint": {
		RU: "узел не может быть донором сам себе — выберите другого донора",
		EN: "a node cannot be its own donor — choose another donor",
	},
	"api.backend_bindings.master_not_found": {
		RU: "мастер не найден",
		EN: "master not found",
	},
	"api.backend_bindings.master_not_llama": {
		RU: "узел не llama_cpp: раскладка на нём невозможна",
		EN: "the node is not llama_cpp: a layout on it is impossible",
	},
	"api.backend_bindings.self_donor": {
		RU: "узел не может быть донором сам себе",
		EN: "a node cannot be its own donor",
	},
	"api.backend_bindings.donor_already_bound": {
		RU: "донор уже привязан к мастеру %s в этом же запросе",
		EN: "the donor is already bound to master %s in the same request",
	},
	"api.backend_bindings.donor_not_found": {
		RU: "донор не найден",
		EN: "donor not found",
	},
	"api.backend_bindings.donor_not_llama": {
		RU: "узел не llama_cpp: отдать слои не может",
		EN: "the node is not llama_cpp: it cannot serve layers",
	},
	"api.backend_bindings.donor_is_main": {
		RU: "узел назначен мастером — сначала снимите с него роль main",
		EN: "the node is assigned as a master — remove its main role first",
	},
	"api.backend_bindings.build_mismatch": {
		RU: "сборки llama.cpp не совпадают с мастером (у мастера %q, у донора %q) — раскладка не поедет",
		EN: "llama.cpp builds do not match the master (master has %q, donor has %q) — the layout will not start",
	},
	"api.backend_bindings.donor_rpc_not_up": {
		RU: "bindings: rpc-server донора пока не поднят",
		EN: "bindings: the donor's rpc-server is not up yet",
	},
	"api.backend_bindings.warn_rpc_not_running": {
		RU: "%s: rpc-server не запущен — слои на него не лягут, пока узел не поднимется",
		EN: "%s: rpc-server is not running — layers will not be placed on it until the node comes up",
	},
	"api.backend_bindings.warn_rpc_port_not_listening": {
		RU: "%s: rpc-server запущен, но порт %d не слушается",
		EN: "%s: rpc-server is running, but port %d is not listening",
	},
	"api.backend_bindings.warn_rpc_unreachable": {
		RU: "%s: порт rpc-server не отвечает с балансера (сеть/фаервол)",
		EN: "%s: the rpc-server port does not respond from the balancer (network/firewall)",
	},
	"api.backend_bindings.warn_node_status": {
		RU: "%s: статус узла %q",
		EN: "%s: node status %q",
	},
	"api.backend_bindings.warn_build_unknown": {
		RU: "%s: сборка llama.cpp не сообщается — совместимость не подтверждена",
		EN: "%s: the llama.cpp build is not reported — compatibility is not confirmed",
	},
}
