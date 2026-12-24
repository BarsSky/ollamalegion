// load_fit.go — R188 (2026-10-20): ОТКАЗ ДО ЗАГРУЗКИ, если модель заведомо
// не влезает в свободную память бэкенда.
//
// ЖИВОЙ РАЗБОР (заметки оператора). Балансер ставил тяжёлую модель на бэкенд, где
// уже жила другая модель, и запускал загрузку, которая заведомо не могла
// поместиться. Снаружи это выглядело так:
//   - «загрузил модель к бэкенду с загруженной моделью»;
//   - «попытался поднять на другом бэкенде тяжёлую модель, но из-за места не смог»;
//   - слот и очередь занимались на десятки минут, клиент (Cline) терял ход.
//
// Причина: выбор бэкенда (llamacpp_backend_helpers.go, шаг «файл модели есть на
// диске») не смотрит на свободную память, а сама загрузка стартует без
// предварительной проверки. Здесь — проверка ПЕРЕД загрузкой по данным, которые
// воркер уже отдаёт: /api/models сообщает available_ram_mb / available_vram_mb и
// (если раскладка включена) свободную память узлов.
//
// Правило: если размер модели больше суммарной свободной памяти — загрузку НЕ
// начинаем, отдаём терминальный отказ с числами и что делать. Всё, что не
// доказано (нет размера модели, нет ответа воркера, size=0) — НЕ блокируем:
// предпроверка не должна становиться новым источником отказов.
package balancer

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
)

// loadFitProbeTimeout — предпроверка, а не полезная работа.
const loadFitProbeTimeout = 2500 * time.Millisecond

// workerCapacity — то, что нам нужно из /api/models про свободную память.
type workerCapacity struct {
	Models         []workerModelCapacity `json:"models"`
	AvailableRAMMB int64                 `json:"available_ram_mb"`
	RAMLocalFreeMB int64                 `json:"ram_local_avail_mb"`
	// R1115 A+: worker-visible effective/usable RAM (cgroup/VM-aware).
	RAMEffectiveAvailMB int64    `json:"ram_effective_avail_mb"`
	RAMUsableMB         int64    `json:"ram_usable_mb"`
	RAMRemoteFreeMB     int64    `json:"ram_remote_free_mb"`
	RAMRemoteTotalMB    int64    `json:"ram_remote_total_mb"`
	AvailableVRAMMB     int64    `json:"available_vram_mb"`
	TotalRAMMB          int64    `json:"total_ram_mb"`
	TotalVRAMMB         int64    `json:"total_vram_mb"`
	VRAMLayoutFreeMB    int64    `json:"vram_layout_free_mb"`
	VRAMLocalFreeMB     int64    `json:"vram_local_free_mb"`
	VRAMRemoteFreeMB    int64    `json:"vram_remote_free_mb"`
	VRAMRemoteNodes     int64    `json:"vram_remote_nodes"`
	VRAMLayoutTotalMB   int64    `json:"vram_layout_total_mb"`
	RPCEnabled          bool     `json:"rpc_enabled"`
	RPCServersActive    []string `json:"rpc_servers_active"`
	AvailableRAMKnown   bool     `json:"-"`
	AvailableVRAMKnown  bool     `json:"-"`
	RAMRemoteKnown      bool     `json:"ram_remote_known"`
}

// localRAMForPlanR906 — локальная RAM по контракту R906. Старый воркер не
// отдаёт ram_local_avail_mb и складывает доноров в available_ram_mb; для него
// сохраняем прежнее значение, чтобы не потерять данные.
func (c workerCapacity) localRAMForPlanR906() int64 {
	// R1115 A+: сначала эффективный worker-visible бюджет (учитывает cgroup),
	// затем старый локальный/сырой контракт.
	if c.RAMUsableMB > 0 {
		return c.RAMUsableMB
	}
	if c.RAMEffectiveAvailMB > 0 {
		return c.RAMEffectiveAvailMB
	}
	if c.RAMLocalFreeMB > 0 {
		return c.RAMLocalFreeMB
	}
	return c.AvailableRAMMB
}

// totalRAMForPlanR906 — локальная RAM + донорская RAM только если воркер
// подтвердил новый контракт (ram_local_avail_mb/ram_remote_known). Для старого
// воркера available_ram_mb уже включает доноров — не удваиваем.
func (c workerCapacity) totalRAMForPlanR906() int64 {
	local := c.localRAMForPlanR906()
	if c.RAMLocalFreeMB > 0 && c.RAMRemoteKnown {
		return local + c.RAMRemoteFreeMB
	}
	return local
}

// workerModelCapacity — минимальная запись /api/models для reclaim при
// перезагрузке той же модели. Размер уже занятой копии не надо считать
// «чужим»: после unload он вернётся в бюджет (R900 reload race).
type workerModelCapacity struct {
	Name      string `json:"name"`
	State     string `json:"state"`
	SizeVRAM  uint64 `json:"size_vram"`
	VRAMUsage uint64 `json:"vram_usage"`
	// ActiveQueries — R901: nil = поле не пришло (старый воркер/неизвестно).
	// Такие модели не считаем автоматически свободными для вытеснения.
	ActiveQueries *int `json:"active_queries,omitempty"`
}

// reclaimableVRAMMBFor — VRAM, которую освободит unload текущей копии модели
// name. Только loaded/loading и только при совпадении имени: чужую модель
// возвращать в бюджет нельзя.
func (c workerCapacity) reclaimableVRAMMBFor(modelName string) int64 {
	if strings.TrimSpace(modelName) == "" {
		return 0
	}
	for _, m := range c.Models {
		if !modelNameMatches(m.Name, modelName) {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(m.State)) {
		case "loaded", "loading":
		default:
			continue
		}
		if m.SizeVRAM > 0 {
			return int64(m.SizeVRAM / (1024 * 1024))
		}
		if m.VRAMUsage > 0 {
			return int64(m.VRAMUsage)
		}
	}
	return 0
}

// reclaimableIdleModelsR901 — загруженные НЕзакреплённые модели без активных
// запросов, которые можно выгрузить, чтобы тяжёлая модель не уходила в RAM.
// Возвращает кандидатов по убыванию освобождаемой VRAM.
func (p *Proxy) reclaimableIdleModelsR901(cap workerCapacity, target string) []workerModelCapacity {
	return p.reclaimableIdleModelsForBackendR910(cap, target, "")
}

// reclaimableIdleModelsForBackendR910 — то же, но с учётом бэкенда и аренды
// владельца. R910: модель, у которой ещё жив owner-lease, не вытесняем даже при
// нулевых active_queries: чат может продолжать работу, а его активность могла
// быть только что. После истечения аренды копия снова обычный idle-кандидат.
func (p *Proxy) reclaimableIdleModelsForBackendR910(cap workerCapacity, target, backendID string) []workerModelCapacity {
	out := make([]workerModelCapacity, 0)
	for _, m := range cap.Models {
		state := strings.ToLower(strings.TrimSpace(m.State))
		if state != "loaded" {
			continue
		}
		if modelNameMatches(m.Name, target) {
			continue
		}
		// Неизвестная занятость (старый воркер) — не рискуем чужой генерацией.
		if m.ActiveQueries == nil || *m.ActiveQueries > 0 {
			continue
		}
		if p != nil {
			if _, pinned := p.GetPinnedModelProfile(m.Name); pinned {
				continue
			}
			if backendID != "" {
				if owner, ok := p.ModelOwnershipR910(backendID, m.Name); ok &&
					ownershipModeOfR910(owner) == modelOwnershipModeExclusiveR1109 &&
					owner.LeaseUntil.After(time.Now()) {
					continue
				}
			}
		}
		if m.SizeVRAM == 0 && m.VRAMUsage == 0 {
			continue
		}
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool {
		vi := out[i].SizeVRAM
		if vi == 0 {
			vi = out[i].VRAMUsage
		}
		vj := out[j].SizeVRAM
		if vj == 0 {
			vj = out[j].VRAMUsage
		}
		return vi > vj
	})
	return out
}

// capacityForLoad — свободная память бэкенда по его же /api/models.
//
// ok=false, если ответа нет или воркер старый (полей нет) — тогда проверку
// влезания не делаем.
func (p *Proxy) capacityForLoad(host string, port int, token string) (workerCapacity, bool) {
	var cap workerCapacity
	if host == "" || port <= 0 {
		return cap, false
	}
	url := fmt.Sprintf("http://%s:%d/api/models", host, port)
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return cap, false
	}
	if token != "" {
		req.Header.Set("X-API-Token", token)
	}
	client := &http.Client{Timeout: loadFitProbeTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return cap, false
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return cap, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return cap, false
	}
	if err := json.Unmarshal(raw, &cap); err != nil {
		return cap, false
	}
	if cap.AvailableRAMMB <= 0 && cap.AvailableVRAMMB <= 0 && cap.VRAMLayoutFreeMB <= 0 {
		return cap, false
	}
	cap.AvailableRAMKnown = cap.AvailableRAMMB > 0 || cap.RAMLocalFreeMB > 0 || cap.RAMRemoteKnown
	cap.AvailableVRAMKnown = cap.AvailableVRAMMB > 0 || cap.VRAMLayoutFreeMB > 0
	return cap, true
}

// freeCapacityMB — сколько всего свободно (VRAM локальная + узлы раскладки + RAM).
func (c workerCapacity) freeCapacityMB() int64 {
	vram := c.AvailableVRAMMB
	if c.VRAMLayoutFreeMB > vram {
		vram = c.VRAMLayoutFreeMB
	}
	return c.totalRAMForPlanR906() + vram
}

// loadFitRefusal — нужно ли отказать в загрузке по нехватке памяти.
//
// Возвращает (отказать, текст для клиента). Пустой/неизвестный размер модели
// отказа не даёт: без факта мы не имеем права блокировать загрузку.
func (p *Proxy) loadFitRefusal(backendID, modelName, host string, port int, token string) (bool, string) {
	if p == nil || modelName == "" {
		return false, ""
	}
	sizeBytes := p.getModelSizeBytes(modelName)
	if sizeBytes <= 0 {
		return false, ""
	}
	// R902: предпроверка «не влезает» — тоже решение о загрузке. Берём свежий
	// planning-снимок, а не кэш /api/models. Для старого воркера без
	// capacity/plan RPC-бэкенд не проверяем вовсе: пусть решает воркер на
	// пути загрузки, а не устаревшие нули.
	var cap workerCapacity
	var ok bool
	if p.GetBackend(backendID) != nil {
		plan, planOK, planErr := p.capacityPlanOptionalForBackendR902(backendID, modelName, false)
		if planErr != nil {
			return false, ""
		}
		if planOK {
			if !plan.Fresh {
				// last-known под занятостью: не делаем терминальный отказ по
				// устаревшей картине; загрузчик проверит фактическую ёмкость.
				return false, ""
			}
			cap = plan.workerCapacity
			ok = true
		}
	}
	if !ok {
		// Старый воркер/незарегистрированный бэкенд: fallback на /api/models
		// только для RPC-off. RPC-решение по кэшу не принимаем.
		cap, ok = p.capacityForLoad(host, port, token)
		if !ok {
			return false, ""
		}
		if cap.RPCEnabled && len(cap.RPCServersActive) > 0 {
			return false, ""
		}
	}
	sizeMB := int64(sizeBytes / (1024 * 1024))
	free := cap.freeCapacityMB()
	// Запас 5%: свободная память меняется между опросом и загрузкой, и ложный
	// отказ на границе хуже, чем попытка (её и так делает воркер).
	limit := free - free/20
	if sizeMB <= limit {
		if logger.Get() != nil {
			logger.Get().Debugw(i18n.T("balancer.load_fit.fits_debug"),
				"backend", backendID, "model", modelName,
				"size_mb", sizeMB, "free_mb", free,
				"ram_mb", cap.totalRAMForPlanR906(), "local_ram_mb", cap.localRAMForPlanR906(),
				"remote_ram_mb", cap.RAMRemoteFreeMB, "vram_mb", cap.AvailableVRAMMB,
				"layout_free_mb", cap.VRAMLayoutFreeMB)
		}
		return false, ""
	}
	reason := i18n.T("balancer.load_fit.not_fit_reason",
		modelName, sizeMB, backendID, free,
		cap.totalRAMForPlanR906(), cap.AvailableVRAMMB, cap.VRAMLayoutFreeMB, cap.VRAMRemoteNodes,
		loadFitRefusalCode)
	return true, reason
}

// loadFitRefusalCode — машинный код отказа по нехватке памяти.
const loadFitRefusalCode = "model_does_not_fit"

// LoadFitRefusalCode — машинный код отказа по нехватке памяти (для API-слоя).
const LoadFitRefusalCode = loadFitRefusalCode

// IsLoadFitRefusalText — текст ошибки означает терминальный отказ «не влезает».
func IsLoadFitRefusalText(s string) bool {
	return strings.Contains(s, loadFitRefusalCode)
}

// rpcLayoutActive — у бэкенда есть АКТИВНЫЕ узлы раскладки (мастер+донор).
//
// ЗАЧЕМ (R191, 2026-10-20). Живой случай: загрузка gemma с раскладкой на донора
// (RPC0 = 19 слоёв) заняла больше окна ожидания, балансер отдал клиенту
// `500 "model not ready after 2m26.408s"` — хотя модель догрузилась и работала
// (layout_degraded=false). Оценка загрузки от воркера не учитывает сетевой узел:
// к времени загрузки добавляется передача весов и инициализация RPC.
//
// Возвращает true, если раскладка активна (тогда окно ожидания расширяется).
func (p *Proxy) rpcLayoutActive(host string, port int, token string) bool {
	cap, ok := p.capacityForLoad(host, port, token)
	if !ok {
		return false
	}
	return cap.RPCEnabled && len(cap.RPCServersActive) > 0
}
