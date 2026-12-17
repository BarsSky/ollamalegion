package main

import (
	"net/http"
	"strings"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/types"
)

// resolvePlacementPolicyR906 — R906.1: явное поле запроса > профиль модели > auto.
// Второй результат false означает неизвестное значение: вызывающий обязан
// отказать загрузке, а не молча трактовать его как auto.
func resolvePlacementPolicyR906(explicit *string, profilePolicy string) (string, bool) {
	raw := profilePolicy
	if explicit != nil {
		raw = *explicit
	}
	if strings.TrimSpace(raw) == "" {
		return types.PlacementPolicyAuto, true
	}
	policy := types.NormalizePlacementPolicy(raw)
	if policy == "" {
		return "", false
	}
	return policy, true
}

func writeInvalidPlacementPolicy(w http.ResponseWriter, raw, where string) {
	writeError(w, http.StatusBadRequest,
		"invalid "+where+" placementPolicy: "+raw+
			" (valid: auto, require_full_vram, allow_partial_offload)")
}

// writePlacementPolicyRefusalR909 — R909: отказ по политике require_full_vram
// — это не «внутренняя ошибка сервера» (500), а семантически понятный отказ
// 422. memfit кладёт причину в текст ошибки загрузки; распознаём её здесь,
// чтобы не менять типы ошибок по всему стеку.
func writePlacementPolicyRefusalR909(w http.ResponseWriter, action string, err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	if !strings.Contains(low, "require_full_vram") {
		return false
	}
	if !strings.Contains(low, "политик") && !strings.Contains(low, "policy") {
		return false
	}
	if action == "" {
		action = "load"
	}
	writeError(w, http.StatusUnprocessableEntity,
		action+" refused by placementPolicy: "+err.Error())
	return true
}

// applyRequestPlacementPolicyR906 — перенести явную политику тела в opts.
func applyRequestPlacementPolicyR906(w http.ResponseWriter, explicit *string, opts *cppbackend.LoadModelOpts) bool {
	if explicit == nil || *explicit == "" {
		return true
	}
	policy, ok := resolvePlacementPolicyR906(explicit, "")
	if !ok {
		writeInvalidPlacementPolicy(w, *explicit, "request")
		return false
	}
	opts.PlacementPolicy = policy
	return true
}

// applyProfilePlacementPolicyR906 — если запрос не задал политику, взять её из
// профиля. Явный запрос (opts.PlacementPolicy != "") всегда главнее.
func applyProfilePlacementPolicyR906(w http.ResponseWriter, profilePolicy string, opts *cppbackend.LoadModelOpts) bool {
	if opts.PlacementPolicy != "" || profilePolicy == "" {
		return true
	}
	policy, ok := resolvePlacementPolicyR906(nil, profilePolicy)
	if !ok {
		writeInvalidPlacementPolicy(w, profilePolicy, "profile")
		return false
	}
	opts.PlacementPolicy = policy
	return true
}
