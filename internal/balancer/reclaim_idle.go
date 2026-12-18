package balancer

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// reclaimIdleModelsForLoadR901 — R901: если для новой модели не хватает
// свободной VRAM, выгрузить незакреплённые загруженные модели без активных
// запросов. RAM/CPU остаются fallback'ом, но тогда, когда реально нет
// reclaimable-памяти. Закреплённые (Pinned) модели и модели с неизвестной
// занятостью не трогаем.
// ReclaimIdleModelsForLoadR901 — экспортированная дверь для API ручного apply:
// перед загрузкой модели освободить idle-копии, если VRAM не хватает.
func (p *Proxy) ReclaimIdleModelsForLoadR901(backendID, modelName string) {
	if p == nil {
		return
	}
	p.reclaimIdleModelsForLoadR901(backendID, modelName, p.GetBackend(backendID))
}

func (p *Proxy) reclaimIdleModelsForLoadR901(backendID, modelName string, b *types.Backend) {
	if p == nil || b == nil || modelName == "" || b.Host == "" || b.CppWorkerPort <= 0 {
		return
	}
	sizeBytes := p.getModelSizeBytes(modelName)
	if sizeBytes <= 0 {
		return
	}
	// R902: reclaim — тоже решение о загрузке. Берём свежий planning-снимок
	// (без lease), а к кэшу /api/models откатываемся только для RPC-off/старого
	// локального воркера.
	plan, planOK, planErr := p.capacityPlanOptionalForReclaimR902(backendID, modelName)
	if planErr != nil {
		return
	}
	var cap workerCapacity
	if planOK {
		// Для reclaim допустим явный last-known: при занятой раскладке живой
		// замер RPC запрещён, а idle-копии всё равно нужно освободить. R900,
		// loadFit и lease=true такой ответ не принимают.
		cap = plan.workerCapacity
	} else {
		var ok bool
		cap, ok = p.capacityForLoad(b.Host, b.CppWorkerPort, b.CppWorkerApiToken)
		if !ok {
			return
		}
		if cap.RPCEnabled && len(cap.RPCServersActive) > 0 {
			// Старый воркер + RPC: не вытесняем по устаревшей картине.
			return
		}
	}
	// Если целевая модель уже загружена/грузится, вытеснять под неё нечего.
	for _, m := range cap.Models {
		if !modelNameMatches(m.Name, modelName) {
			continue
		}
		if strings.EqualFold(m.State, "loaded") || strings.EqualFold(m.State, "loading") {
			return
		}
	}
	needMB := int64(sizeBytes / (1024 * 1024))
	vramFree := cap.AvailableVRAMMB
	if cap.VRAMLayoutFreeMB > vramFree {
		vramFree = cap.VRAMLayoutFreeMB
	}
	if vramFree >= needMB {
		return
	}
	candidates := p.reclaimableIdleModelsForBackendR910(cap, modelName, backendID)
	for _, m := range candidates {
		if vramFree >= needMB {
			break
		}
		freed := int64(m.SizeVRAM / (1024 * 1024))
		if freed <= 0 {
			freed = int64(m.VRAMUsage)
		}
		if err := p.unloadIdleModelR901(b, m.Name); err != nil {
			logger.Get().Warnw("R901: не удалось выгрузить idle-модель для освобождения VRAM",
				"backend", backendID, "target", modelName, "victim", m.Name, "error", err)
			continue
		}
		// R910: явная выгрузка снимает владение (аренда больше не указывает на
		// существующую копию). При reload той же модели этого не делаем — владелец
		// остаётся тем же чатом.
		p.ReleaseModelOwnershipR910(backendID, m.Name)
		// Пересчитываем только после успешного unload: воркер мог вернуть 409
		// (активные запросы) или 404 (уже выгружена).
		if c2, err := p.capacityPlanForReclaimR902(backendID, modelName); err == nil {
			vramFree = c2.AvailableVRAMMB
			if c2.VRAMLayoutFreeMB > vramFree {
				vramFree = c2.VRAMLayoutFreeMB
			}
		} else if err != nil && !isCapacityPlanUnsupportedR902(err) {
			vramFree += freed
		} else if c2, ok2 := p.capacityForLoad(b.Host, b.CppWorkerPort, b.CppWorkerApiToken); ok2 {
			vramFree = c2.AvailableVRAMMB
			if c2.VRAMLayoutFreeMB > vramFree {
				vramFree = c2.VRAMLayoutFreeMB
			}
		} else {
			vramFree += freed
		}
		logger.Get().Infow("R901: idle-модель выгружена ради VRAM новой модели",
			"backend", backendID, "target", modelName, "victim", m.Name,
			"freed_vram_mb", freed, "vram_free_mb", vramFree, "need_mb", needMB)
	}
}

func (p *Proxy) unloadIdleModelR901(b *types.Backend, modelName string) error {
	url := fmt.Sprintf("http://%s:%d/api/models/unload?name=%s", b.Host, b.CppWorkerPort, url.QueryEscape(modelName))
	req, err := http.NewRequest(http.MethodPost, url, nil)
	if err != nil {
		return err
	}
	if b.CppWorkerApiToken != "" {
		req.Header.Set("X-API-Token", b.CppWorkerApiToken)
		req.Header.Set("Authorization", "Bearer "+b.CppWorkerApiToken)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unload returned %d", resp.StatusCode)
	}
	return nil
}
