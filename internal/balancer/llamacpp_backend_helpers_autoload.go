// llamacpp_backend_helpers_autoload.go — R628: небольшие helper'ы авто-загрузки,
// вынесенные из llamacpp_backend_helpers.go, чтобы держать файл ниже порога 1500.
package balancer

import (
	"os"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
)

// buildAutoLoadRequest — R83-фикс (2026-10-01): сборка запроса авто-загрузки.
//
// Единицы измерения важны: `contextSize` у cppworker — СУММАРНОЕ окно модели,
// `contextPerSeq` — окно НА КЛИЕНТА (cppworker сам умножит его на число слотов
// и прибавит выравнивание 256). Клиентский `num_ctx` — всегда второе, поэтому
// вызывающий передаёт его именно в ctxPerSeq. Вынесено в функцию, чтобы правило
// было покрыто тестом.
// loadWaitDeadline / loadWaitExpired — R83/v62 (2026-10-02): ожидание загрузки
// модели больше НЕ ограничено жёсткими 5 минутами.
//
// БЫЛО: три цикла ожидания готовности (concurrent load, poll после ошибки
// «model is loading», финальная синхронизация после async-load) считали
// pollDeadline = now + 5 min. Для больших моделей (A10 24 GB, qwen3.8 15.7 ГБ)
// загрузка+mmap занимает больше пяти минут, и запрос падал «на ровном месте»
// таймером, а не ошибкой бэкенда — ровно тот класс дефектов, который вычищаем.
//
// СТАЛО: ждём терминального состояния (loaded/error) и недоступности бэкенда —
// это уже есть в циклах. Кап возможен только как явный opt-in оператора
// (LB_ALLOW_LOAD_WAIT_CAP_SEC), и при взведении печатается громкий WARN.
func loadWaitDeadline() time.Time {
	v := strings.TrimSpace(os.Getenv("LB_ALLOW_LOAD_WAIT_CAP_SEC"))
	if v == "" {
		return time.Time{}
	}
	sec, err := strconv.Atoi(v)
	if err != nil || sec <= 0 {
		return time.Time{}
	}
	if logger.Get() != nil {
		logger.Get().Warnw("armed load wait cap (operator opt-in)",
			"cap_sec", sec, "source", "LB_ALLOW_LOAD_WAIT_CAP_SEC",
			"hint", i18n.T("balancer.llamacpp_backend_helpers.load_wait_cap_hint"))
	}
	return time.Now().Add(time.Duration(sec) * time.Second)
}

// loadWaitExpired — true, если оператор взвёл кап и он истёк.
func loadWaitExpired(deadline time.Time) bool {
	return !deadline.IsZero() && time.Now().After(deadline)
}

func buildAutoLoadRequest(modelName string, ctxSize, ctxPerSeq, gpuLayers *int) ModelOpRequest {
	return ModelOpRequest{
		Operation:     "load",
		ModelName:     modelName,
		ContextSize:   ctxSize,
		ContextPerSeq: ctxPerSeq,
		GPULayers:     gpuLayers,
	}
}
