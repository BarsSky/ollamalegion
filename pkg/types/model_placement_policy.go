package types

import "strings"

// R906.1 (2026-12-17): политика размещения модели задаётся в профиле.
//
//		"":                     auto — прежний приоритет VRAM → локальная RAM → RAM доноров
//		"auto":                 то же самое явно
//		"require_full_vram":    веса и KV обязаны целиком поместиться в VRAM; RAM,
//	                         включая донорскую, и частичный offload запрещены
//		"allow_partial_offload": частичный offload разрешён (поведение auto)
const (
	PlacementPolicyAuto                = "auto"
	PlacementPolicyRequireFullVRAM     = "require_full_vram"
	PlacementPolicyAllowPartialOffload = "allow_partial_offload"
)

// NormalizePlacementPolicy приводит значение к каноническому виду.
// Пустое значение — auto. Неизвестное значение — пустая строка: вызывающий
// обязан отличить его от auto и отказать/предупредить.
func NormalizePlacementPolicy(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", PlacementPolicyAuto:
		return PlacementPolicyAuto
	case PlacementPolicyRequireFullVRAM:
		return PlacementPolicyRequireFullVRAM
	case PlacementPolicyAllowPartialOffload:
		return PlacementPolicyAllowPartialOffload
	default:
		return ""
	}
}

// IsValidPlacementPolicy — пустое значение допустимо и означает auto.
func IsValidPlacementPolicy(s string) bool {
	return NormalizePlacementPolicy(s) != ""
}

// RequiresFullVRAM — только явная политика require_full_vram.
func RequiresFullVRAM(s string) bool {
	return NormalizePlacementPolicy(s) == PlacementPolicyRequireFullVRAM
}
