package balancer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// R902: клиент свежего planning-контракта cppworker.
//
// /api/models — только наблюдаемость (может быть устаревшей). Все решения о
// загрузке (R900, loadFitRefusal, reclaim, RAM fallback) должны получать
// ёмкость отсюда. Endpoint сам обновляет RPC-снимок под явным намерением и
// возвращает lease, привязанный к поколению снимка/ёмкости.
const capacityPlanPathR902 = "/api/v1/cppworker/capacity/plan"

var (
	errCapacityPlanUnsupportedR902 = errors.New("worker does not support capacity/plan")
)

type capacityPlanErrorR902 struct {
	Code          string
	Message       string
	RetryAfterSec int
}

func (e *capacityPlanErrorR902) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

func isCapacityPlanUnsupportedR902(err error) bool {
	return errors.Is(err, errCapacityPlanUnsupportedR902)
}

// capacityPlanR902 — ответ planning-ручки. Встраивает workerCapacity, чтобы
// вызывающий код мог использовать те же поля, что и раньше.
type capacityPlanR902 struct {
	workerCapacity
	PlanID   string `json:"plan_id"`
	Fresh    bool   `json:"fresh"`
	Source   string `json:"capacity_source"`
	RPCReady bool   `json:"rpc_ready"`
}

func (p *Proxy) capacityPlanForBackendR902(backendID, model string, lease bool) (capacityPlanR902, error) {
	return p.requestCapacityPlanR902(backendID, model, lease, false)
}

// capacityPlanForReclaimR902 — отдельная дверь для reclaim: lease=false,
// allow_last_known=true. Решающие пути (R900/loadFit/probe) её не используют.
func (p *Proxy) capacityPlanForReclaimR902(backendID, model string) (capacityPlanR902, error) {
	return p.requestCapacityPlanR902(backendID, model, false, true)
}

func (p *Proxy) requestCapacityPlanR902(backendID, model string, lease, allowLastKnown bool) (capacityPlanR902, error) {
	var out capacityPlanR902
	if p == nil || strings.TrimSpace(backendID) == "" {
		return out, fmt.Errorf("backend id is empty")
	}
	base, token, ok := p.backendEndpointSnapshot(backendID)
	if !ok {
		return out, fmt.Errorf("backend %q not found or has no reachable endpoint", backendID)
	}
	body, err := json.Marshal(map[string]interface{}{
		"model": model, "lease": lease, "allow_last_known": allowLastKnown,
	})
	if err != nil {
		return out, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+capacityPlanPathR902, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-API-Token", token)
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 12 * time.Second}).Do(req)
	if err != nil {
		return out, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return out, err
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return out, errCapacityPlanUnsupportedR902
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var eb struct {
			Error         string `json:"error"`
			Code          string `json:"code"`
			RetryAfterSec int    `json:"retry_after_sec"`
		}
		_ = json.Unmarshal(raw, &eb)
		if eb.Code == "" {
			eb.Code = "capacity_plan_error"
		}
		if eb.Error == "" {
			eb.Error = fmt.Sprintf("capacity/plan returned HTTP %d", resp.StatusCode)
		}
		return out, &capacityPlanErrorR902{Code: eb.Code, Message: eb.Error, RetryAfterSec: eb.RetryAfterSec}
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("decode capacity/plan: %w", err)
	}
	if lease && strings.TrimSpace(out.PlanID) == "" {
		return out, fmt.Errorf("capacity/plan returned no plan_id")
	}
	out.AvailableRAMKnown = out.AvailableRAMMB > 0 || out.RAMLocalFreeMB > 0 || out.RAMRemoteKnown
	out.AvailableVRAMKnown = out.AvailableVRAMMB > 0 || out.VRAMLayoutFreeMB > 0
	return out, nil
}

// capacityPlanOptionalForBackendR902 — попытка получить свежий план; если
// старый воркер не умеет capacity/plan, возвращает (zero, false). Ошибки
// свежего контракта (busy/stale) не маскируются: вызывающий должен решить
// явно, а не откатываться к /api/models.
func (p *Proxy) capacityPlanOptionalForBackendR902(backendID, model string, lease bool) (capacityPlanR902, bool, error) {
	plan, err := p.capacityPlanForBackendR902(backendID, model, lease)
	return capacityPlanOptionalResultR902(plan, err)
}

func (p *Proxy) capacityPlanOptionalForReclaimR902(backendID, model string) (capacityPlanR902, bool, error) {
	plan, err := p.capacityPlanForReclaimR902(backendID, model)
	return capacityPlanOptionalResultR902(plan, err)
}

func capacityPlanOptionalResultR902(plan capacityPlanR902, err error) (capacityPlanR902, bool, error) {
	if err == nil {
		return plan, true, nil
	}
	if isCapacityPlanUnsupportedR902(err) {
		return capacityPlanR902{}, false, nil
	}
	return plan, false, err
}
