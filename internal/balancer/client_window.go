// client_window.go — R858 (2026-12-04): окно отдельного клиента.
//
// МОДЕЛЬ, ФИЗИЧЕСКИ ЗАГРУЖЕННАЯ МОДЕЛЬ И КЛИЕНТ — ТРИ РАЗНЫХ ЧИСЛА.
//
//   - model_max_context  — максимум модели (например 262144), неизменен;
//   - loaded_per_seq     — физически загруженное окно слота (например 131072);
//   - client_window      — окно, которое клиент заявил под СЕБЯ (например 65356).
//
// Первые два — capacity инстанса. Третье — предел КОНКРЕТНОГО запроса: если
// клиент прислал num_ctx=65356, балансер не имеет права молча обслуживать его
// в 131072 и не имеет права отказывать только на 131072. Он обязан применить
// 65356 как предел запроса и отдать клиенту именно это число.
package balancer

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// setClientWindowHeaderR858 — сообщить клиенту действующее окно ЕГО запроса,
// отдельно от максимума модели и физически загруженного окна.
func setClientWindowHeaderR858(w http.ResponseWriter, meta *RequestMeta) {
	if w == nil || meta == nil || meta.ClientWindowNCtx <= 0 {
		return
	}
	w.Header().Set("X-Client-Context-Window", strconv.Itoa(meta.ClientWindowNCtx))
}

// refreshLoadedWindowHeaderR858 — выставить X-Model-Context-Length по факту.
// Метрики поллера после reload могут отставать, поэтому при requested > loaded
// делается короткий запрос /api/models воркера.
func (p *Proxy) refreshLoadedWindowHeaderR858(w http.ResponseWriter, backendID, modelName string, body []byte) {
	if w == nil || backendID == "" || modelName == "" {
		return
	}
	loaded := p.loadedPerSeqNCtx(backendID, modelName)
	if p.nctxReload != nil {
		if last := p.nctxReload.LastKnownNCtxForModel(backendID, modelName); last > loaded {
			loaded = last
		}
	}
	if requested := ExtractNumCtxFromBody(body); requested > loaded {
		if actual := p.actualLoadedPerSeqR858(backendID, modelName); actual > loaded {
			loaded = actual
		}
	}
	if loaded > 0 {
		w.Header().Set("X-Model-Context-Length", strconv.Itoa(loaded))
	}
}

// actualLoadedPerSeqR858 — фактическое окно слота из /api/models воркера.
//
// Нужен только для заголовка X-Model-Context-Length после reload: метрики
// балансера обновляются поллером раз в ~30 с и могут ещё показывать старое
// окно (живой прогон: модель уже 16384, заголовок 8192). Запрос делается лишь
// при расхождении, с коротким таймаутом; ошибка = 0, заголовок не ставим.
func (p *Proxy) actualLoadedPerSeqR858(backendID, modelName string) int {
	if p == nil || backendID == "" || modelName == "" {
		return 0
	}
	backend := p.GetBackend(backendID)
	if backend == nil {
		return 0
	}
	port := p.getBackendPort(backend)
	if port <= 0 {
		return 0
	}
	req, err := http.NewRequest(http.MethodGet,
		fmt.Sprintf("http://%s:%d/api/models", backend.Host, port), nil)
	if err != nil {
		return 0
	}
	for _, key := range []string{"CPPWORKER_API_TOKEN", "LB_API_TOKEN"} {
		if tok := strings.TrimSpace(os.Getenv(key)); tok != "" {
			req.Header.Set("X-API-Token", tok)
			break
		}
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	var data struct {
		Models []struct {
			Name          string `json:"name"`
			ContextPerSeq int    `json:"context_per_seq"`
			ContextSize   int    `json:"context_size"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&data); err != nil {
		return 0
	}
	for _, m := range data.Models {
		if !modelNameMatches(m.Name, modelName) {
			continue
		}
		if m.ContextPerSeq > 0 {
			return m.ContextPerSeq
		}
		return m.ContextSize
	}
	return 0
}
