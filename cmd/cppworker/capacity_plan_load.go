package main

import (
	"errors"
	"net/http"
	"strings"

	"ollama-loadbalancer/internal/cppbackend"
)

// validateLoadCapacityPlanR902 — общая проверка для обеих дверей загрузки.
//
// С plan_id: одноразовый lease должен быть активен, не просрочен, относиться к
// этой модели и к тому же поколению RPC-снимка/ёмкости. Иначе 409 — загрузка не
// должна исполнять план, построенный по устаревшей картине.
//
// Без plan_id: путь остаётся совместимым (ручная загрузка/старый балансер), но
// stale RPC-реестр всё равно запрещает загрузку, а активные планы других
// запросов инвалидируются, чтобы ручная загрузка не оставила старый lease.
func validateLoadCapacityPlanR902(w http.ResponseWriter, planID, modelName string) bool {
	if planID = strings.TrimSpace(planID); planID != "" {
		if err := backend.ValidateAndConsumeCapacityPlanR902(planID, modelName); err != nil {
			writeCapacityPlanErrorR902(w, err)
			return false
		}
		return true
	}
	if err := backend.CheckRPCRegistryReadyR902(); err != nil {
		writeCapacityPlanErrorR902(w, err)
		return false
	}
	backend.InvalidateCapacityPlansR902("load without plan")
	return true
}

func writeCapacityPlanErrorR902(w http.ResponseWriter, err error) {
	code, msg := "capacity_plan_stale", err.Error()
	retry := 0
	var ce *cppbackend.CapacityPlanErrorR902
	if errors.As(err, &ce) {
		if ce.Code != "" {
			code = ce.Code
		}
		if ce.Message != "" {
			msg = ce.Message
		}
		retry = ce.RetryAfterSec
	}
	body := map[string]interface{}{"error": msg, "code": code}
	if retry > 0 {
		body["retry_after_sec"] = retry
	}
	writeJSON(w, http.StatusConflict, body)
}
