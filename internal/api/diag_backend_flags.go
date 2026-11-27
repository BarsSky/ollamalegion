// diag_backend_flags.go — R786 (2026-11-27): флаги бэкендов в диагностике.
//
// Имя файла — по теме, без номера раунда (страж R506): раунд живёт в комментариях
// и в CHANGELOG, а имя боевого файла должно говорить, что в нём лежит.
// ЗАЧЕМ. Владелец проекта: «в диагностике расположить как и флаги стенда, только
// флаги бэкендов; по ним пройтись и проверить, нет ли перебивания одними
// переменными других». До этой правки в архиве лежал `env.json` воркера из 4-5
// переменных (узкий белый список), а действующий конфиг (окно, KV, слои, mmap,
// parallel, политика размышлений) не был виден нигде: вопросы «почему модель
// загрузилась не так» и «какой флаг главнее» разбирались вручную.
//
// ЧТО ДЕЛАЕМ. Опрашиваем новый эндпоинт воркера
// `/api/v1/cppworker/flags` (см. cmd/cppworker/flags_dump.go):
//   - в сводку `/api/v1/diag/summary` кладём секцию `backend_flags` (её рисует
//     WebUI рядом с флагами стенда);
//   - в архив — файл `backends/<id>.flags.json` рядом с архивом воркера.
//
// Таймаут короткий: диагностика не должна висеть из-за одного молчащего узла.
// Причина недоступности пишется в ответ строкой `error` — «нет данных» и «узел
// не ответил» не должны выглядеть одинаково (тот же принцип, что R715).
package api

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// diagBackendFlagsTimeoutR786 — сколько ждать один воркер при снятии флагов.
const diagBackendFlagsTimeoutR786 = 3 * time.Second

// diagBackendFlagsPathR786 — путь эндпоинта флагов у cppworker.
const diagBackendFlagsPathR786 = "/api/v1/cppworker/flags"

// diagBackendFlagsR786 — снимок флагов всех llama_cpp бэкендов.
//
// Ключ — id бэкенда, значение — либо разобранный снапшот воркера, либо объект с
// полем error (причина недоступности) и базовым URL. Только llama_cpp: у
// image-воркера другая поверхность (sdworker), и его «флаги» — это профили
// моделей, они уже есть в сводке.
func (s *Server) diagBackendFlagsR786() map[string]interface{} {
	out := map[string]interface{}{}
	if s.proxy == nil {
		return out
	}
	backends := s.proxy.GetAllBackends()
	sort.Slice(backends, func(i, j int) bool { return backends[i].ID < backends[j].ID })
	for _, b := range backends {
		if b.Type != types.BackendTypeLlamaCpp {
			continue
		}
		out[b.ID] = s.diagBackendFlagsOneR786(b)
	}
	return out
}

// diagBackendFlagsOneR786 — флаги одного бэкенда.
func (s *Server) diagBackendFlagsOneR786(b types.Backend) map[string]interface{} {
	base := ""
	if s.proxy != nil {
		base = s.proxy.BackendHTTPBaseURLR476(b)
	}
	if base == "" {
		base = fmt.Sprintf("http://%s:%d", b.Host, b.OllamaPort)
	}
	url := base + diagBackendFlagsPathR786
	body, err := diagBundleHTTPGetTimeoutR715(url, b.CppWorkerApiToken, diagBackendFlagsTimeoutR786)
	if err != nil {
		return map[string]interface{}{
			"error":    err.Error(),
			"url":      url,
			"hint":     "воркер старой сборки (нет /api/v1/cppworker/flags) или не отвечает",
			"backend":  b.ID,
			"host":     b.Host,
			"type":     string(b.Type),
		}
	}
	var parsed map[string]interface{}
	if jsonErr := json.Unmarshal(body, &parsed); jsonErr != nil {
		return map[string]interface{}{
			"error":   "ответ не JSON: " + jsonErr.Error(),
			"url":     url,
			"backend": b.ID,
		}
	}
	return parsed
}

// diagBackendFlagsFileR786 — тело файла `backends/<id>.flags.json` для архива.
//
// Отличается от сводки тем, что при недоступности воркера в файл всё равно
// пишется объект с причиной — файл обязан существовать, иначе оператор снова
// читает «нет файла» как «нет данных вообще».
func (s *Server) diagBackendFlagsFileR786(b types.Backend) []byte {
	payload := s.diagBackendFlagsOneR786(b)
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return []byte("{\"error\":\"не удалось сериализовать: " + err.Error() + "\"}\n")
	}
	return append(body, '\n')
}

