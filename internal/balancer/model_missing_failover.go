package balancer

// model_missing_failover_r1121.go — R1121 (2026-12-25): типизированная ошибка
// «модели нет на выбранном узле, но файл подтверждён на другом» и общий
// 404-ответ. Вынесено из proxy_request.go, чтобы файл не перешёл порог R628
// (>=1500 непустых строк).

import (
	"fmt"
	"net/http"
)

// ModelMissingFileErrorR1121 — autoload на выбранном узле вернул «модели нет»,
// но файл модели подтверждён на другом узле. Это НЕ терминальный 404: serveHTTP
// обязан освободить слот и повторить запрос на узле с файлом. Пишется отдельным
// типом, чтобы serveHTTP отличил «файла нет нигде» от «не туда выбрали узел».
type ModelMissingFileErrorR1121 struct {
	BackendID     string
	Model         string
	Err           error
	NodesWithFile []string
}

func (e *ModelMissingFileErrorR1121) Error() string {
	return fmt.Sprintf("model %q not found on backend %q: %v", e.Model, e.BackendID, e.Err)
}

func (e *ModelMissingFileErrorR1121) Unwrap() error { return e.Err }

// modelFileKnownOnOtherBackendR1121 — каталог подтверждает файл модели хотя бы
// на одном узле, отличном от backendID. Нужно, чтобы не отдавать терминальный
// 404, когда файл есть, но подходящий узел занят/недоступен.
func (p *Proxy) modelFileKnownOnOtherBackendR1121(model, backendID string) bool {
	for _, id := range p.backendsWithModelOnDiskR757(model) {
		if id != backendID {
			return true
		}
	}
	return false
}

// writeModelMissingOnBackendResponseR1121 — единый ответ 404 «модели нет»:
// называет узлы с файлом, чтобы оператор видел, куда ехать, а не искал в
// логах worker'а. Используется и generic-путём, и исчерпанным failover'ом.
func writeModelMissingOnBackendResponseR1121(w http.ResponseWriter, model string, loadErr error, nodesWithFile []string) {
	resp := map[string]interface{}{
		"error": fmt.Sprintf("model %q not found on backend: %v", model, loadErr),
		"model": model,
		"code":  "model_not_found",
	}
	if len(nodesWithFile) > 0 {
		resp["nodesWithFile"] = nodesWithFile
		resp["hint"] = fmt.Sprintf(
			"файл модели есть на узлах %v — выбор узла обязан был отдать один из них; "+
				"обновите каталог моделей (GET /api/v1/models/catalog) и повторите запрос",
			nodesWithFile)
	}
	writeJSON(w, http.StatusNotFound, resp)
}
