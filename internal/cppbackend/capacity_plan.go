package cppbackend

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/logger"
)

// R902: planning-контракт для решений о загрузке.
//
// /api/models остаётся справочным (read-only, без RPC). Решения «влезет ли
// модель» и «сколько слоёв поднимать» должны приниматься по свежему снимку,
// который собирается только под явным намерением загрузки; если живой замер
// невозможен (занятость/недоступность), R902 возвращает busy/stale, а не
// last-known. Планировочный ответ выдаёт одноразовый lease: он привязан к
// поколению RPC-снимка, поколению ёмкости и (необязательно) модели. Загрузка с
// plan_id проверяет lease до старта; любая загрузка/выгрузка/RPC-конфиг
// инвалидирует старые планы.
const (
	capacityPlanTTLR902 = 5 * time.Minute

	CapacityPlanCodeBusy          = "capacity_plan_busy"
	CapacityPlanCodeRegistryStale = "rpc_registry_stale"
)

// CapacityPlanErrorR902 — типизированный отказ планирования. HTTP-слой
// превращает его в 409 с машинным кодом и retry_after_sec.
type CapacityPlanErrorR902 struct {
	Code          string
	Message       string
	RetryAfterSec int
}

func (e *CapacityPlanErrorR902) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	return e.Code
}

// IsCapacityPlanCodeR902 — проверка кода без строкового сравнения с текстом.
func IsCapacityPlanCodeR902(err error, code string) bool {
	var ce *CapacityPlanErrorR902
	return errors.As(err, &ce) && ce.Code == code
}

type capacityPlanLeaseR902 struct {
	ID            string
	Model         string
	ExpiresAt     time.Time
	SnapshotSeq   uint64
	CapacityEpoch uint64
}

// CapacityPlanEvidenceR902 — результат свежего планировочного снимка. Budget и
// Layout принадлежат одному снимку; HTTP-слой сериализует их в поля, которые
// уже понимает балансер, плюс метаданные происхождения/lease.
type CapacityPlanEvidenceR902 struct {
	PlanID string

	Fresh          bool
	Source         string
	SnapshotAgeSec int64
	SnapshotSeq    uint64
	CapacityEpoch  uint64
	ExpiresAt      time.Time

	RegistryStale        bool
	RegistryExpected     int
	RegistryActual       int
	DeviceClassification string
	RPCReady             bool

	// R1138: какие RPC-серверы настроены и какие исключены version gate.
	// RPC-версия и протокол проверяются ОТДЕЛЬНО от MoE/MTP-capability;
	// пустая карта = исключённых нет (не «версия неизвестна»).
	RPCServers  []string
	RPCExcluded map[string]string

	Budget memfit.Budget
	Layout LayoutBreakdown
}

// BuildCapacityPlanR902 собирает свежий planning-снимок.
//
// lease=true создаёт одноразовый план для последующей загрузки; lease=false
// используется предпроверками (fit/reclaim), которым нужен только ответ и
// которые не собираются передавать plan_id. Last-known здесь запрещён
// всегда: для вспомогательной очистки есть отдельный BuildReclaimCapacityPlanR902.
func (b *Backend) BuildCapacityPlanR902(model string, lease bool) (CapacityPlanEvidenceR902, error) {
	return b.buildCapacityPlanR902(model, lease, false)
}

// BuildReclaimCapacityPlanR902 — единственная дверь для last-known. Она
// используется только reclaim'ом idle-моделей: при занятой раскладке живой
// замер RPC невозможен, но выгрузить idle-копии всё равно нужно. Ответ всегда
// lease=false, Fresh=false/Source=last-known; загрузочный lease отсюда получить
// нельзя.
func (b *Backend) BuildReclaimCapacityPlanR902(model string) (CapacityPlanEvidenceR902, error) {
	return b.buildCapacityPlanR902(model, false, true)
}

func (b *Backend) buildCapacityPlanR902(model string, lease, allowLastKnown bool) (CapacityPlanEvidenceR902, error) {
	allowStale := allowLastKnown && !lease
	var out CapacityPlanEvidenceR902
	if b == nil {
		return out, &CapacityPlanErrorR902{Code: CapacityPlanCodeBusy, Message: "backend is not initialized"}
	}
	servers := b.ActiveRPCServers()
	rpcConfigured := b.RPCEnabled() && len(servers) > 0
	busy, why := b.layoutBusy()

	// Во время загрузки/инференса RPC-перечисление запрещено (R115): оно
	// занимает единственное соединение донора и может уронить процесс.
	// Обычное planning-решение в этот момент получает busy; только явный
	// вспомогательный запрос reclaim может взять last-known (Fresh=false).
	if rpcConfigured && busy {
		if !allowStale {
			return out, &CapacityPlanErrorR902{
				Code:          CapacityPlanCodeBusy,
				Message:       "fresh RPC capacity is unavailable while the layout is busy: " + why,
				RetryAfterSec: 2,
			}
		}
		if _, _, ok := b.lastGoodRPCSnapshot(servers); !ok {
			return out, &CapacityPlanErrorR902{
				Code:          CapacityPlanCodeBusy,
				Message:       "last-known RPC capacity is unavailable while the layout is busy: " + why,
				RetryAfterSec: 2,
			}
		}
	}
	if rpcConfigured && !busy {
		// Планирование — явное намерение: не довольствуемся 30-секундным
		// кэшем. Сбрасываем только сам снимок, но не last-good: аварийный
		// fallback во время следующей занятости должен остаться.
		b.rpcDevMu.Lock()
		b.rpcDevices = nil
		b.rpcDevAt = time.Time{}
		b.rpcDevMu.Unlock()
	}

	budget := b.MemfitBudget()
	layout := b.LayoutBreakdownCached()
	// Собираем разбивку из ТЕХ ЖЕ remote-значений, которые memfit добавил в
	// бюджет. Для обычного planning это только свежий замер. Last-known
	// добавляем лишь по явному allowStale (reclaim при занятой раскладке);
	// такой ответ помечается Fresh=false и не может быть lease-планом.
	if rpcConfigured {
		fallbackAllowed := allowStale && b.rpcLastKnownFallbackAllowed()
		vf, vt, vn := b.remoteVRAMBytes()
		if vn == 0 && fallbackAllowed {
			if f, t, k, _ := b.lastKnownRemoteVRAM(servers); k > 0 {
				vf, vt, vn = f, t, k
			}
		}
		rf, rt, rn := b.remoteRAMBytes()
		if rn == 0 && fallbackAllowed {
			if f, t, k, _ := b.lastKnownRemoteRAM(servers); k > 0 {
				rf, rt, rn = f, t, k
			}
		}
		layout.RemoteFree, layout.RemoteTotal, layout.Nodes = vf, vt, vn
		layout.RemoteRAMFree, layout.RemoteRAMTotal, layout.RemoteRAMNodes = rf, rt, rn
		layout.LayoutFree = layout.LocalFree + vf
		layout.LayoutTotal = layout.LocalTotal + vt
		if vn > 0 || rn > 0 {
			layout.RemoteSource = RemoteSourceCache
			layout.Known = true
		}
	}
	meta := b.capacityPlanSnapshotMetaR902()

	// Разные ответы /api/models и планировочного пути запрещены: если RPC
	// настроен, а манифест донора говорит о другом числе устройств, чем видит
	// llama.cpp, не строим план по неполной картине. Это закрывает случай
	// обновления донора GPU-only → GPU+CPU без перезапуска мастера.
	if rpcConfigured && meta.RegistryStale {
		return out, &CapacityPlanErrorR902{
			Code: CapacityPlanCodeRegistryStale,
			Message: fmt.Sprintf("RPC device registry is stale: manifest expects %d device(s), llama.cpp sees %d; restart the worker to refresh the RPC registry",
				meta.RegistryExpected, meta.RegistryActual),
			RetryAfterSec: 30,
		}
	}
	if rpcConfigured && (meta.Source == "last-known" || meta.Source == "local-busy") && !allowStale {
		return out, &CapacityPlanErrorR902{
			Code:          CapacityPlanCodeBusy,
			Message:       "fresh RPC capacity snapshot was not obtained; refusing a stale plan",
			RetryAfterSec: 2,
		}
	}

	out = CapacityPlanEvidenceR902{
		Fresh:                true,
		Source:               "local",
		SnapshotAgeSec:       int64(meta.Age.Seconds()),
		SnapshotSeq:          meta.SnapshotSeq,
		CapacityEpoch:        b.capacityEpochR902(),
		RegistryStale:        meta.RegistryStale,
		RegistryExpected:     meta.RegistryExpected,
		RegistryActual:       meta.RegistryActual,
		DeviceClassification: meta.Classification,
		RPCReady:             (layout.Nodes > 0 || layout.RemoteRAMNodes > 0),
		RPCServers:           append([]string(nil), servers...),
		RPCExcluded:          b.rpcExcludedServersR1138(servers),
		Budget:               budget,
		Layout:               layout,
	}
	if rpcConfigured {
		out.Source = "fresh-rpc"
		switch {
		case busy || meta.Source == "last-known":
			out.Fresh = false
			out.Source = "last-known"
		case meta.Source != "fresh" || (layout.Nodes == 0 && layout.RemoteRAMNodes == 0):
			out.Source = "local-rpc-unavailable"
		}
	}
	if lease {
		now := time.Now()
		expires := now.Add(capacityPlanTTLR902)
		b.capacityPlanMu.Lock()
		// Поколение фиксируем под тем же замком, под которым выдаём lease:
		// иначе параллельный load/unload мог бы сделать план сразу устаревшим.
		out.CapacityEpoch = b.capacityEpoch
		b.capacityPlanSeq++
		id := fmt.Sprintf("cap-%d-%d", now.UnixNano(), b.capacityPlanSeq)
		b.activeCapacityPlan = &capacityPlanLeaseR902{
			ID:            id,
			Model:         normalizeCapacityPlanModelR902(model),
			ExpiresAt:     expires,
			SnapshotSeq:   out.SnapshotSeq,
			CapacityEpoch: out.CapacityEpoch,
		}
		b.capacityPlanMu.Unlock()
		out.PlanID = id
		out.ExpiresAt = expires
	}
	if logger.Get() != nil {
		logger.Get().Infow("R902: capacity plan built",
			"plan_id", out.PlanID, "model", model, "lease", lease,
			"fresh", out.Fresh, "source", out.Source,
			"snapshot_age_sec", out.SnapshotAgeSec,
			"rpc_ready", out.RPCReady,
			"device_classification", out.DeviceClassification,
			"registry_stale", out.RegistryStale,
			"vram_free_mb", budget.VRAMFree.MiB(),
			"ram_avail_mb", budget.RAMAvail.MiB())
	}
	return out, nil
}

// ValidateAndConsumeCapacityPlanR902 проверяет lease и сжигает его. Вызывается
// только из обработчиков явной загрузки. Пустой planID не проверяется — это
// путь без плана, где воркер сам обновит MemfitBudget.
func (b *Backend) ValidateAndConsumeCapacityPlanR902(planID, model string) error {
	if b == nil || strings.TrimSpace(planID) == "" {
		return nil
	}
	planID = strings.TrimSpace(planID)

	b.capacityPlanMu.Lock()
	lease := b.activeCapacityPlan
	b.capacityPlanMu.Unlock()
	if lease == nil || lease.ID != planID {
		return &CapacityPlanErrorR902{Code: "capacity_plan_stale", Message: "capacity plan is no longer active"}
	}
	if time.Now().After(lease.ExpiresAt) {
		return &CapacityPlanErrorR902{Code: "capacity_plan_stale", Message: "capacity plan has expired"}
	}
	if lease.Model != "" && normalizeCapacityPlanModelR902(model) != "" &&
		normalizeCapacityPlanModelR902(model) != lease.Model {
		return &CapacityPlanErrorR902{Code: "capacity_plan_model_mismatch", Message: "capacity plan was issued for another model"}
	}

	meta := b.capacityPlanSnapshotMetaR902()
	if meta.RegistryStale {
		return &CapacityPlanErrorR902{
			Code: CapacityPlanCodeRegistryStale,
			Message: fmt.Sprintf("RPC device registry is stale: manifest expects %d device(s), llama.cpp sees %d",
				meta.RegistryExpected, meta.RegistryActual),
		}
	}
	if meta.SnapshotSeq != lease.SnapshotSeq {
		return &CapacityPlanErrorR902{Code: "capacity_plan_stale", Message: "RPC capacity snapshot changed after planning"}
	}

	// Проверяем поколение ёмкости под тем же мьютексом, под которым сжигаем
	// lease: иначе два параллельных load могли бы оба пройти проверку.
	b.capacityPlanMu.Lock()
	defer b.capacityPlanMu.Unlock()
	if b.activeCapacityPlan == nil || b.activeCapacityPlan.ID != planID {
		return &CapacityPlanErrorR902{Code: "capacity_plan_stale", Message: "capacity plan was superseded"}
	}
	if b.capacityEpoch != lease.CapacityEpoch {
		return &CapacityPlanErrorR902{Code: "capacity_plan_stale", Message: "capacity changed after planning"}
	}
	b.activeCapacityPlan = nil
	// Сжигание lease — изменение состояния ёмкости: старые снимки/планы больше
	// не могут считаться действительными.
	b.capacityEpoch++
	return nil
}

// CheckRPCRegistryReadyR902 — дешёвая проверка для путей без plan_id: stale
// реестр RPC нельзя тихо использовать для загрузки, даже если конкретный план
// не передавался.
func (b *Backend) CheckRPCRegistryReadyR902() error {
	if b == nil {
		return nil
	}
	servers := b.ActiveRPCServers()
	if !b.RPCEnabled() || len(servers) == 0 {
		return nil
	}
	meta := b.capacityPlanSnapshotMetaR902()
	if !meta.RegistryStale {
		return nil
	}
	return &CapacityPlanErrorR902{
		Code: CapacityPlanCodeRegistryStale,
		Message: fmt.Sprintf("RPC device registry is stale: manifest expects %d device(s), llama.cpp sees %d; restart the worker to refresh the RPC registry",
			meta.RegistryExpected, meta.RegistryActual),
		RetryAfterSec: 30,
	}
}

// InvalidateCapacityPlansR902 — явная инвалидация активного плана. Нужна при
// любом изменении, способном поменять свободную ёмкость: load, unload, смена
// RPC-конфига. Поколение увеличивается всегда, даже если активного плана нет.
func (b *Backend) InvalidateCapacityPlansR902(reason string) {
	if b == nil {
		return
	}
	b.capacityPlanMu.Lock()
	b.capacityEpoch++
	hadPlan := b.activeCapacityPlan != nil
	b.activeCapacityPlan = nil
	b.capacityPlanMu.Unlock()
	if hadPlan && logger.Get() != nil {
		logger.Get().Infow("R902: capacity plans invalidated", "reason", reason)
	}
}

func (b *Backend) capacityEpochR902() uint64 {
	b.capacityPlanMu.Lock()
	defer b.capacityPlanMu.Unlock()
	return b.capacityEpoch
}

// rpcSnapshotMetaR902 — снимок manifest-проверки, зафиксированный в момент
// сборки RPC-снимка. C-карта endpoint'ов (bridge.RPCEndpointForDeviceR901)
// живёт только до следующей загрузки/сброса; вычислять по ней stale позже
// нельзя (R902: живой ложный stale после успешной загрузки).
type rpcSnapshotMetaR902 struct {
	Classification string
	Expected       int
	Actual         int
	Peers          int
	Stale          bool
}

type rpcCapacityPlanMetaR902 struct {
	Source           string
	Age              time.Duration
	SnapshotSeq      uint64
	RegistryStale    bool
	RegistryExpected int
	RegistryActual   int
	Classification   string
	RemoteDevices    int
	RemoteRAMDevices int
}

// RPCSnapshotInfoR902 — read-only метаданные последнего RPC-снимка для
// /api/models. Никаких опросов узлов: только уже собранное состояние.
type RPCSnapshotInfoR902 struct {
	Age              time.Duration
	Seq              uint64
	Source           string
	RemoteDevices    int
	RemoteRAMDevices int
	RegistryStale    bool
	RegistryExpected int
	RegistryActual   int
	Classification   string
}

// RPCSnapshotInfoR902 возвращает происхождение/возраст/полноту последнего
// снимка. Используется только для наблюдаемости; решения о загрузке должны
// идти через BuildCapacityPlanR902.
func (b *Backend) RPCSnapshotInfoR902() RPCSnapshotInfoR902 {
	if b == nil {
		return RPCSnapshotInfoR902{}
	}
	meta := b.capacityPlanSnapshotMetaR902()
	return RPCSnapshotInfoR902{
		Age:              meta.Age,
		Seq:              meta.SnapshotSeq,
		Source:           meta.Source,
		RemoteDevices:    meta.RemoteDevices,
		RemoteRAMDevices: meta.RemoteRAMDevices,
		RegistryStale:    meta.RegistryStale,
		RegistryExpected: meta.RegistryExpected,
		RegistryActual:   meta.RegistryActual,
		Classification:   meta.Classification,
	}
}

// LastKnownRPCRAMCapacityR902 — только для показа: последний известный RAM
// RPC-узлов. В решениях не участвует.
func (b *Backend) LastKnownRPCRAMCapacityR902() (free, total uint64, nodes int, age time.Duration) {
	if b == nil {
		return 0, 0, 0, 0
	}
	return b.lastKnownRemoteRAM(b.ActiveRPCServers())
}

// capacityPlanSnapshotMetaR902 читает только уже собранный снимок. Никаких
// RPC-вызовов: вызывается в том числе из ValidateAndConsume.
func (b *Backend) capacityPlanSnapshotMetaR902() rpcCapacityPlanMetaR902 {
	b.rpcDevMu.Lock()
	defer b.rpcDevMu.Unlock()
	meta := rpcCapacityPlanMetaR902{
		Source:      b.rpcDevSource,
		SnapshotSeq: b.rpcSnapshotSeq,
	}
	if !b.rpcDevAt.IsZero() {
		meta.Age = time.Since(b.rpcDevAt)
	}
	remote, remoteRAM := 0, 0
	for _, dev := range b.rpcDevices {
		if !dev.IsRemote {
			continue
		}
		if dev.Type == 0 {
			remoteRAM++
		} else {
			remote++
		}
	}
	meta.RemoteDevices = remote
	meta.RemoteRAMDevices = remoteRAM
	if b.rpcDevices != nil {
		meta.RegistryStale = b.rpcDevMeta.Stale
		meta.RegistryExpected = b.rpcDevMeta.Expected
		meta.RegistryActual = b.rpcDevMeta.Actual
		meta.Classification = b.rpcDevMeta.Classification
	}
	if meta.Classification == "" {
		if remote+remoteRAM > 0 {
			meta.Classification = "fallback-gpu"
		} else {
			meta.Classification = "none"
		}
	}
	return meta
}

// rpcExcludedServersR1138 — карта «endpoint → причина исключения» из
// version gate. Нужна планировщику/диагностике: иначе при живом donor'е и
// несовпавшем build/proto оператор видел только rpc_ready=false и не понимал,
// почему ёмкость не учтена. Узлы с неизвестной версией, допущенные по
// умолчанию, в карту не попадают.
func (b *Backend) rpcExcludedServersR1138(servers []string) map[string]string {
	if b == nil || len(servers) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string)
	for _, ep := range servers {
		if ok, reason := b.nodeBuildMatches(ep); !ok {
			out[ep] = reason
		}
	}
	return out
}

func normalizeCapacityPlanModelR902(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, ".gguf")
	return strings.ToLower(s)
}
