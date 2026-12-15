// memfit_adapter.go — адаптеры между cppbackend и internal/memfit.
//
// R83, шаги 2–3 миграции. Сначала это был мост для shadow-сравнения (считаем и
// старым кодом, и memfit, решение принимает старый). После переключения решений
// (шаг 3) shadow-машинерия удалена: и потолки n_ctx, и гейт загрузки, и раскладка
// слоёв на GPU считаются memfit, поэтому сравнивать больше не с чем.
//
// Здесь остаётся только сбор ВХОДНЫХ данных: снимок ресурсов (Budget) и описание
// модели (ModelSpec). Формулы и вердикт — в internal/memfit.
//
// Подробности: docs/plans/2026-09-25-memory-fit-subsystem.md.
package cppbackend

import (
	"os"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/memfit"
	"ollama-loadbalancer/pkg/logger"
)

// defaultRAMReserveMBForFit — системный резерв под ОС и runtime (как в
// CalculateResourceLimits). Задан здесь явно, а не четвёртым числом в коде.
const defaultRAMReserveMBForFit = 4096

// MemfitPolicy — политика решения о памяти.
//
// Одна скидка на ресурс: VRAM − 2 GiB (CUDA-контекст и буферы), RAM − 4 GiB
// (система и runtime). Дополнительная доля RAMUtil не применяется — см.
// memfit.Policy: сочетание 0.8 и резерва 4 GiB давало двойную скидку и отказывало
// в загрузке 27B на машине, где она физически грузится и работает.
func MemfitPolicy() memfit.Policy {
	return memfit.Policy{VRAMUtil: 1.0, RAMUtil: 1.0, UnknownIsFatal: false}
}

// MemfitPolicyForMmap — та же политика, но с учётом того, пойдут ли веса через
// mmap (R396, 2026-11-04).
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ, А НЕ ПОЛЕ В MemfitPolicy. Режим mmap — свойство
// КОНКРЕТНОЙ загрузки, а не глобальная настройка: гейт n_ctx, раскладка слоёв и
// справочные потолки обязаны считать его одинаково с той загрузкой, которую они
// оценивают. Одна общая политика означала бы, что решение «влезает» зависит от
// порядка вызовов, а не от запроса.
func MemfitPolicyForMmap(mmapWeights bool) memfit.Policy {
	p := MemfitPolicy()
	p.WeightsMmap = mmapWeights
	return p
}

// EffectiveUseMmapForMemfit — пойдёт ли загрузка этой модели с mmap: у
// загруженной модели — фактический режим, иначе дефолт конфига с учётом
// defaultNoMemoryMap.
//
// Нужен справочным потолкам (/api/models, карточка модели): они обещают окно,
// которое физически достижимо ИМЕННО в том режиме, в котором модель загрузится.
// Если считать потолки «как без mmap», WebUI продолжит показывать 82k и отказывать
// в 131k на модели, которую mmap поднимает (живой случай R396).
func (b *Backend) EffectiveUseMmapForMemfit(name string) bool {
	if b == nil {
		return false
	}
	if info, err := b.GetModel(name); err == nil && info != nil {
		return info.UseMmap
	}
	if b.cfg.DefaultNoMemoryMap {
		return false
	}
	return b.cfg.DefaultUseMmap
}

// EffectiveKVCacheType — какой тип KV-cache реально пойдёт в расчёт (per-request,
// иначе дефолт конфига). Экспортирован, чтобы решения принимались на тех же
// входных данных, что и прежний код: иначе f16 против q4_0 даёт разницу вчетверо.
func (b *Backend) EffectiveKVCacheType(perRequest string) string {
	if b == nil {
		return "f16"
	}
	return effectiveKVCacheType(perRequest, b.cfg.DefaultKVCacheType)
}

// MemfitKVType переводит строковый тип KV-cache в тип пакета memfit.
// Пустая строка и неизвестные значения → f16 (безопасный верх: наибольший KV).
func MemfitKVType(s string) memfit.KVType {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "q4_0":
		return memfit.KVQ4
	case "q8_0":
		return memfit.KVQ8
	default:
		return memfit.KVF16
	}
}

// rpcSnapshotForTest — точка подмены для тестов: в бою это b.rpcDeviceSnapshot.
//
// R131 (2026-10-16): нужна, чтобы доказать ГЛАВНОЕ свойство правки — справочный
// бюджет НЕ обращается к RPC-узлам вообще (в stub-сборке мост всегда возвращает
// nil, поэтому поведенчески это иначе не проверить).
var rpcSnapshotForTest = func(b *Backend) []bridge.DeviceInfo { return b.rpcDeviceSnapshot() }

// MemfitBudget — бюджет С учётом удалённых RPC-узлов: путь загрузки и планирования
// раскладки, где ёмкость донора влияет на решение о слоях.
func (b *Backend) MemfitBudget() memfit.Budget {
	return b.memfitBudget(true)
}

// MemfitBudgetLocal — бюджет ТОЛЬКО по локальной карте: ни опроса узлов, ни их кэша.
//
// R131 (2026-10-16), ЖИВОЙ ДЕФЕКТ. `GET /api/models` считал бюджет с RPC, отдавал
// недоступный узел в C-мост, и llama.cpp вызывал abort() — МАСТЕР ПАДАЛ ОТ ЧТЕНИЯ
// СПИСКА МОДЕЛЕЙ:
//
//	SIGABRT: abort (signal arrived during cgo execution)
//	  c/bridge.CollectDevices                 bridge.c:1094 (add_server)
//	  cppbackend.(*Backend).rpcDeviceSnapshot memfit_adapter.go:249
//	  cppbackend.(*Backend).MemfitBudget      memfit_adapter.go:141
//	  main.handleListModels                   ← GET /api/models
//
// Справочному ответу ёмкость донора НЕ НУЖНА: раскладку планирует путь загрузки,
// где есть явное намерение и гейт узлов. Гейт по TCP оказался недостаточен —
// удалённый опубликованный порт принимает соединение и молчит, как живой узел
// (замер: dead-end донора снаружи неотличим от rpc-server по connect+тишине).
// Поэтому единственная надёжная защита для read-only пути — НЕ ХОДИТЬ туда вовсе.
func (b *Backend) MemfitBudgetLocal() memfit.Budget {
	return b.memfitBudget(false)
}

// MemfitBudgetCached — бюджет по локальной карте ПЛЮС последний уже собранный
// снимок узлов; узлы при этом НЕ опрашиваются (R132, 2026-10-16).
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ВАРИАНТ. R131 отдал справочным ручкам «только локальную карту»,
// и это оказалось честно, но неполно: `available_vram_mb` в `GET /api/models` —
// это то, по чему балансер и WebUI решают, влезает ли модель в узел. С локальной
// картой мастер выглядел беднее, чем он есть: модель, которая раскладывается на
// донора, показывалась как «не влезает».
//
// Кэш (rpcDeviceTTL) обновляет путь загрузки, когда ёмкость узлов ему реально
// нужна. Если снимок свежий — справочный ответ его показывает (источник
// `+rpc-cached`), если снимка нет или он протух — считаем по локальной карте и
// говорим об этом полем `vram_remote_source` (значение `none`). Дозвона здесь нет
// ни при каком состоянии узла: именно дозвон отдаёт недоступный узел в C-мост.
func (b *Backend) MemfitBudgetCached() memfit.Budget {
	budget := b.memfitBudget(false)
	if free, total, n, fresh := b.cachedRemoteVRAM(); fresh && n > 0 {
		budget.VRAMTotal += memfit.Bytes(total)
		budget.VRAMFree += memfit.Bytes(free)
		budget.VRAMKnown = true
		budget.Source = budget.Source + "+rpc-cached"
	}
	if free, total, n, fresh := b.cachedRemoteRAM(); fresh && n > 0 {
		budget.RAMAvail += memfit.Bytes(free)
		budget.RAMTotal += memfit.Bytes(total)
		budget.RAMKnown = true
		budget.Source = budget.Source + "+rpc-cached-ram"
	}
	return budget
}

// CachedRemoteDeviceCount — сколько удалённых устройств в последнем собранном
// снимке (0 = снимка нет или он протух). Узлы при этом НЕ опрашиваются (R132).
//
// Нужен справочным путям, которые показывают «раскладку решения» (сколько узлов
// учтено в вердикте): RPCCapacityBytes для этого дозванивается, и на молчащем
// узле такой показ уходил в C-мост — ровно то, из-за чего `GET /api/models/effective`
// переставал отвечать (живая проверка r132).
func (b *Backend) CachedRemoteDeviceCount() int {
	_, _, n, fresh := b.cachedRemoteVRAM()
	if !fresh {
		return 0
	}
	return n
}

// cachedRemoteVRAM — вклад узлов из УЖЕ СОБРАННОГО снимка устройств.
//
// fresh=false означает «снимка нет или он старше rpcDeviceTTL»: тогда вклад узлов
// не учитывается вовсе, чтобы справочный ответ не выдавал вчерашнюю ёмкость за
// сегодняшнюю. Опрос узлов здесь не выполняется НИКОГДА — в этом весь смысл
// функции (см. MemfitBudgetCached).
func (b *Backend) cachedRemoteVRAM() (free, total uint64, devices int, fresh bool) {
	if b == nil {
		return 0, 0, 0, false
	}
	b.rpcDevMu.Lock()
	defer b.rpcDevMu.Unlock()
	if b.rpcDevices == nil || b.rpcDevAt.IsZero() {
		return 0, 0, 0, false
	}
	if time.Since(b.rpcDevAt) > rpcDeviceTTL {
		return 0, 0, 0, false
	}
	for _, dev := range b.rpcDevices {
		if !dev.IsRemote || dev.Type == 0 {
			continue
		}
		free += dev.MemoryFree
		total += dev.MemoryTotal
		devices++
	}
	return free, total, devices, devices > 0
}

// cachedRemoteRAM — R901: удалённая CPU-память из уже собранного снимка.
func (b *Backend) cachedRemoteRAM() (free, total uint64, devices int, fresh bool) {
	if b == nil {
		return 0, 0, 0, false
	}
	b.rpcDevMu.Lock()
	defer b.rpcDevMu.Unlock()
	if b.rpcDevices == nil || b.rpcDevAt.IsZero() || time.Since(b.rpcDevAt) > rpcDeviceTTL {
		return 0, 0, 0, false
	}
	for _, dev := range b.rpcDevices {
		if !dev.IsRemote || dev.Type != 0 {
			continue
		}
		free += dev.MemoryFree
		total += dev.MemoryTotal
		devices++
	}
	return free, total, devices, devices > 0
}

// lastKnownRemoteVRAM — ПОСЛЕДНИЙ известный вклад узлов раскладки: (свободно,
// всего, сколько устройств, возраст). Ничего не опрашивает (R348).
//
// Отличие от cachedRemoteVRAM: тот отдаёт данные только пока снимок свежий
// (rpcDeviceTTL), и это правильно для ЁМКОСТИ. Здесь — история для показа
// оператору: после TTL `vram_remote_*` обнуляются (R132: протухшее не выдаём за
// текущее), и без этой истории «7 ГБ донора, измеренные 10 минут назад»
// неотличимы от «узлов в раскладке нет».
//
// Порядок источников: снимок текущей раскладки (rpcDevices, свежий или нет), затем
// последний УСПЕШНЫЙ замер для ТОГО ЖЕ списка узлов (rpcDevGood, R174). Снимок для
// другого списка не годится: это была бы память машины, которой в раскладке нет.
func (b *Backend) lastKnownRemoteVRAM(servers []string) (free, total uint64, nodes int, age time.Duration) {
	if b == nil {
		return 0, 0, 0, 0
	}
	b.rpcDevMu.Lock()
	defer b.rpcDevMu.Unlock()

	sumRemote := func(devs []bridge.DeviceInfo) (f, t uint64, n int) {
		for _, dev := range devs {
			if !dev.IsRemote || dev.Type == 0 {
				continue
			}
			f += dev.MemoryFree
			t += dev.MemoryTotal
			n++
		}
		return f, t, n
	}

	if f, t, n := sumRemote(b.rpcDevices); n > 0 {
		snapshotAge := time.Duration(0)
		if !b.rpcDevAt.IsZero() {
			snapshotAge = time.Since(b.rpcDevAt)
			if snapshotAge < 0 {
				snapshotAge = 0
			}
		}
		return f, t, n, snapshotAge
	}

	good, goodAge, ok := b.lastGoodRPCSnapshotLocked(servers)
	if !ok {
		return 0, 0, 0, 0
	}
	if f, t, n := sumRemote(good); n > 0 {
		return f, t, n, goodAge
	}
	return 0, 0, 0, 0
}

// lastKnownRemoteRAM — R902: последний известный вклад удалённой CPU/RAM.
// Симметрично lastKnownRemoteVRAM: не выдаём историю за текущую ёмкость, но
// сохраняем её для планирования в занятом состоянии и для UI.
func (b *Backend) lastKnownRemoteRAM(servers []string) (free, total uint64, nodes int, age time.Duration) {
	if b == nil {
		return 0, 0, 0, 0
	}
	b.rpcDevMu.Lock()
	defer b.rpcDevMu.Unlock()
	sumRemote := func(devs []bridge.DeviceInfo) (f, t uint64, n int) {
		for _, dev := range devs {
			if !dev.IsRemote || dev.Type != 0 {
				continue
			}
			f += dev.MemoryFree
			t += dev.MemoryTotal
			n++
		}
		return f, t, n
	}
	if f, t, n := sumRemote(b.rpcDevices); n > 0 {
		snapshotAge := time.Duration(0)
		if !b.rpcDevAt.IsZero() {
			snapshotAge = time.Since(b.rpcDevAt)
			if snapshotAge < 0 {
				snapshotAge = 0
			}
		}
		return f, t, n, snapshotAge
	}
	good, goodAge, ok := b.lastGoodRPCSnapshotLocked(servers)
	if !ok {
		return 0, 0, 0, 0
	}
	if f, t, n := sumRemote(good); n > 0 {
		return f, t, n, goodAge
	}
	return 0, 0, 0, 0
}

// rpcLastKnownFallbackAllowed — R902: last-known разрешён только когда живой
// замер невозможен (идёт загрузка/инференс) или снимок уже явно помечен
// last-known. Свежий неуспешный опрос узлов (unreachable/guard) не должен
// подменяться старой ёмкостью: иначе план выглядел бы свежим, а опирался на
// донора, которого сейчас нет.
func (b *Backend) rpcLastKnownFallbackAllowed() bool {
	if b == nil {
		return false
	}
	if busy, _ := b.layoutBusy(); busy {
		return true
	}
	b.rpcDevMu.Lock()
	src := b.rpcDevSource
	b.rpcDevMu.Unlock()
	return src == "last-known"
}

// memfitBudget — общий расчёт; withRPC решает, спрашивать ли удалённые узлы.
func (b *Backend) memfitBudget(withRPC bool) memfit.Budget {
	budget := memfit.Budget{
		VRAMReserve: memfit.MiBOf(int64(vramOverheadMBConfig())),
		RAMReserve:  memfit.MiBOf(defaultRAMReserveMBForFit),
	}

	if b != nil {
		b.mu.Lock()
		// R83 (2026-09-29): НЕ зовём bridge.GetGPUInfo из горячего пути.
		//
		// ЗАЧЕМ. GetGPUInfo делает cudaMemGetInfo, а CUDA-вызовы сериализуются:
		// пока идёт генерация, вызов ждёт освобождения контекста. MemfitBudget
		// вызывается из CalculateResourceLimits, тот — из handleListModels, значит
		// GET /api/models ЗАВИСАЛ на всё время инференса.
		//
		// Живой симптом (2026-09-29, воспроизведено): во время генерации
		// /api/models и /api/info не отвечали 8+ секунд, тогда как /api/gpu и
		// /api/models/active-queries отвечали за 4-7 мс. Из-за этого балансер
		// (backendReachable с таймаутом 2 c) решал «cppworker недоступен» и на
		// ВТОРОЙ параллельный запрос отвечал 503 «model is not loaded and
		// auto-load failed: backend unreachable», хотя модель была загружена и
		// обслуживала первый запрос.
		//
		// Теперь берём УЖЕ СОБРАННЫЙ снимок b.gpuDevices (его обновляют
		// RefreshGPUDevices при загрузке/выгрузке и поллеры). Значения могут быть
		// на несколько секунд старше — для вердикта memfit это допустимо, потому
		// что решения принимаются перед загрузкой, а не во время генерации.
		var free, total uint64
		for _, dev := range b.gpuDevices {
			total += uint64(dev.VRAMTotalMB)
			free += uint64(dev.VRAMFreeMB)
		}
		b.mu.Unlock()

		if total > 0 {
			budget.VRAMTotal = memfit.MiBOf(int64(total))
			budget.VRAMFree = memfit.MiBOf(int64(free))
			budget.VRAMKnown = true
		}
	}

	pr := memfit.ProbeRAM()
	budget.RAMAvail = pr.Available
	budget.RAMTotal = pr.Total
	budget.RAMLimit = pr.Limit
	budget.RAMLimitKnown = pr.LimitKnown
	budget.RAMKnown = pr.Known
	budget.Source = pr.Source

	// R83 C1 (2026-09-27): ENV-переопределение VRAM должно быть видно и бюджету.
	//
	// ЧТО БЫЛО: budget.VRAMKnown выставлялся только из bridge/gpuDevices, поэтому
	// на стенде без видимого GPU (stub, отвалившийся NVML) CPPWORKER_VRAM_BYTES и
	// CPPWORKER_FREE_VRAM_BYTES игнорировались: вердикт считал VRAM неизвестной и
	// объявлял cpu_only, хотя оператор явно задал объём. Теперь обе переменные
	// (те же, что читает availableVRAMBytes/freeVRAMBytes в cppworker) имеют
	// приоритет: это явное намерение оператора и единственный способ проверить
	// GPU-сценарий без GPU.
	if !budget.VRAMKnown {
		if total, free, ok := vramEnvOverrideBytes(); ok {
			budget.VRAMTotal = memfit.Bytes(total)
			budget.VRAMFree = memfit.Bytes(free)
			budget.VRAMKnown = true
			budget.Source = budget.Source + "+env"
		}
	}

	// S1 (2026-10-13): ёмкость удалённых RPC-узлов. Без неё memfit считает
	// раскладку только по локальной карте и урезает план слоёв так, что
	// удалённый узел простаивает (живая проба: запрошено 48, вердикт 20,
	// llama.cpp получил «using device CUDA0 ... 7097 MiB free»).
	//
	// Устройства берём у моста — это тот же список, что уйдёт в
	// llama_model_params.devices, поэтому планировщик и загрузчик видят одно и то
	// же. Ничего не добавляем, пока RPC не настроен: поведение стенда без RPC
	// обязано остаться прежним.
	if withRPC {
		remoteFree, remoteTotal, n := b.remoteVRAMBytes()
		remoteRAMFree, remoteRAMTotal, nRAM := b.remoteRAMBytes()
		rpcSource := "+rpc"
		if n == 0 && b.cfg.RPCEnabled && len(b.cfg.RPCServers) > 0 && b.rpcLastKnownFallbackAllowed() {
			// R881g (2026-12-11): rpc-server обслуживает одно соединение за раз.
			// Пока модель загружена, живой замер ёмкости узла невозможен — и
			// прежний код молча планировал ТОЛЬКО по локальной карте, вынося
			// слои в CPU (живой дефект: 30/65 на GPU, донор 13 слоёв, 35 в CPU,
			// хотя у донора было ~7.7 ГБ свободно ДО загрузки).
			//
			// Для планирования перезагрузки берём ПОСЛЕДНИЙ УСПЕШНЫЙ замер для
			// того же списка узлов и явно помечаем источник. Это не «выдаём
			// старое за текущее»: возраст пишется в лог, а для решения «сколько
			// слоёв поднять» это лучше, чем ноль.
			if f, t, k, age := b.lastKnownRemoteVRAM(b.cfg.RPCServers); k > 0 {
				remoteFree, remoteTotal, n = f, t, k
				rpcSource = "+rpc-last-known"
				if logger.Get() != nil {
					logger.Get().Warnw("R881g: живой замер ёмкости RPC недоступен — бюджет по последнему известному",
						"rpc_devices", k,
						"remote_free_mb", f/(1024*1024),
						"snapshot_age_sec", int64(age.Seconds()),
						"servers", strings.Join(b.cfg.RPCServers, ","),
						"why", "rpc-server занят загруженной моделью; без этого план считался только по локальной карте")
				}
			}
		}
		rpcRAMSource := "+rpc-ram"
		if nRAM == 0 && b.cfg.RPCEnabled && len(b.cfg.RPCServers) > 0 && b.rpcLastKnownFallbackAllowed() {
			if f, t, k, age := b.lastKnownRemoteRAM(b.cfg.RPCServers); k > 0 {
				remoteRAMFree, remoteRAMTotal, nRAM = f, t, k
				rpcRAMSource = "+rpc-ram-last-known"
				if logger.Get() != nil {
					logger.Get().Warnw("R902: живой замер RPC RAM недоступен — бюджет по последнему известному",
						"rpc_ram_devices", k,
						"remote_ram_free_mb", f/(1024*1024),
						"snapshot_age_sec", int64(age.Seconds()),
						"servers", strings.Join(b.cfg.RPCServers, ","))
				}
			}
		}
		if n > 0 {
			budget.VRAMTotal += memfit.Bytes(remoteTotal)
			budget.VRAMFree += memfit.Bytes(remoteFree)
			budget.VRAMKnown = true
			budget.Source = budget.Source + rpcSource
			if logger.Get() != nil {
				logger.Get().Infow(i18n.T("cppbackend.memfit_adapter.rpc_capacity_added"),
					"rpc_devices", n,
					"remote_free_mb", remoteFree/(1024*1024),
					"remote_total_mb", remoteTotal/(1024*1024),
					"rpc_ram_devices", nRAM,
					"remote_ram_free_mb", remoteRAMFree/(1024*1024),
					"remote_ram_total_mb", remoteRAMTotal/(1024*1024),
					"vram_free_mb", budget.VRAMFree.MiB(),
					"vram_total_mb", budget.VRAMTotal.MiB(),
					"ram_avail_mb", budget.RAMAvail.MiB(),
					"rpc_source", rpcSource)
			}
		}
		// R901: удалённая CPU-память доноров — отдельный пул. Она добавляется
		// даже если GPU-устройств у RPC нет (CPU-only донор).
		if nRAM > 0 {
			budget.RAMAvail += memfit.Bytes(remoteRAMFree)
			budget.RAMTotal += memfit.Bytes(remoteRAMTotal)
			budget.RAMKnown = true
			budget.Source = budget.Source + rpcRAMSource
			if logger.Get() != nil {
				logger.Get().Infow("R901: RPC RAM учтена в бюджете",
					"rpc_ram_devices", nRAM,
					"remote_ram_free_mb", remoteRAMFree/(1024*1024),
					"remote_ram_total_mb", remoteRAMTotal/(1024*1024),
					"ram_avail_mb", budget.RAMAvail.MiB(),
					"ram_total_mb", budget.RAMTotal.MiB())
			}
		}
	}
	return budget
}

// rpcDeviceTTL — как долго живёт снимок устройств раскладки.
//
// 30 с: решения о загрузке принимаются минутами, а сам снимок — сетевой запрос
// к RPC-узлам (ggml_backend_dev_memory для RPC-устройства спрашивает память на
// удалённой машине). Держать его в горячем пути нельзя: R83 §3.2 уже показал,
// как CUDA-вызов в MemfitBudget подвешивал GET /api/models на время генерации.
const rpcDeviceTTL = 30 * time.Second

// setRPCSnapshotLocked — единственная точка записи снимка и его поколения.
// R902: планировочный lease привязан к rpcSnapshotSeq; любая пересборка снимка
// (включая last-known во время busy) меняет поколение и делает старый план
// недействительным. Вызывается под rpcDevMu.
func (b *Backend) setRPCSnapshotLocked(snapshot []bridge.DeviceInfo, source string) {
	b.rpcDevices = snapshot
	b.rpcDevAt = time.Now()
	b.rpcDevSource = source
	b.rpcSnapshotSeq++
}

// rpcDeviceSnapshot — список устройств раскладки (локальные + удалённые), как его
// видит llama.cpp, с кэшем rpcDeviceTTL.
//
// Возвращает nil, если RPC не настроен или ни один узел не подключился: тогда
// вызывающий обязан планировать по локальным GPU, как до S1.
//
// Порядок элементов = порядок в llama_model_params.devices (локальные первыми),
// поэтому по нему можно строить tensor_split.
func (b *Backend) rpcDeviceSnapshot() []bridge.DeviceInfo {
	// R115: только activeRPCServers — при выключенном флаге список узлов не
	// используется вовсе. И только ДОПУЩЕННЫЕ по версии: узел с другим коммитом
	// llama.cpp приводит к GGML_ABORT на мастере, поэтому несовпавший (или
	// неизвестный) узел из раскладки исключается, а не «пробуется».
	// R229 (2026-10-22): планирование по-прежнему НЕ ДОЗВАНИВАЕТСЯ до узлов (R115:
	// опрос памяти через RPC во время работы роняет мастер на GGML_ABORT). Мёртвый
	// донор исключается на пути ЗАГРУЗКИ (rpc_reach.go) и балансерским гардом,
	// который снимает узел из конфига — тогда список ниже меняется сам.
	servers := b.admittedRPCServers()
	if len(servers) == 0 {
		return nil
	}
	b.rpcDevMu.Lock()
	defer b.rpcDevMu.Unlock()
	// R229 (2026-10-22): состав узлов изменился (донор исключён/вернулся) — прежний
	// снимок недействителен: в нём устройства уже исключённого узла. Иначе
	// планировщик продолжал бы считать фантомную память мёртвого донора до
	// истечения TTL.
	if key := strings.Join(servers, ","); b.rpcDevKey != key {
		b.rpcDevices = nil
		b.rpcDevAt = time.Time{}
		b.rpcDevSource = ""
		b.rpcDevMeta = rpcSnapshotMetaR902{}
		b.rpcSnapshotSeq++
		b.rpcDevKey = key
	}
	if !b.rpcDevAt.IsZero() && time.Since(b.rpcDevAt) < rpcDeviceTTL {
		return b.rpcDevices
	}

	// R115: НЕ ДОЗВАНИВАЕМСЯ ДО УЗЛОВ, ПОКА ИДЁТ ЗАГРУЗКА ИЛИ ИНФЕРЕНС.
	//
	// Узел обслуживает соединения по одному, а запрос памяти устройства — такая же
	// RPC-команда, как передача тензора. Живое падение (обе машины на одном
	// образе и коммите!): буферы размещены (CPU 10993 + CUDA0 2116 + RPC0 2246),
	// затем `ggml-rpc.cpp:823` — а это `get_device_memory()`, то есть ОПРОС
	// ПАМЯТИ, а не загрузка весов. Значит, падал фоновый сбор бюджета, влезший в
	// занятое соединение: llama.cpp отвечает на неразобранный ответ
	// `RPC_STATUS_ASSERT` -> `GGML_ABORT`.
	//
	// Поэтому во время работы берём только УЖЕ СОБРАННЫЙ снимок, а если его нет —
	// локальные устройства без RPC (пустой RPCServers = мост к узлам не
	// подключается). Бюджет на это время считается по локальной карте: пусть
	// планировщик будет консервативнее, чем процесс упадёт.
	if busy, why := b.layoutBusy(); busy {
		if b.rpcDevices != nil && time.Since(b.rpcDevAt) < rpcDeviceTTL {
			return b.rpcDevices
		}
		// R174: занятость не должна СТИРАТЬ раскладку. Если есть последний
		// успешный снимок с узлами для того же списка узлов — планируем по нему.
		// Живой дефект: reload из WebUI терял RPC-слои (19 слоёв уезжали в RAM)
		// именно потому, что здесь оставался только локальный снимок.
		key := strings.Join(servers, ",")
		if good, age, ok := b.lastGoodRPCSnapshotLocked(servers); ok {
			if logger.Get() != nil && (b.rpcWarnAt.IsZero() || time.Since(b.rpcWarnAt) >= rpcDeviceTTL) {
				b.rpcWarnAt = time.Now()
				logger.Get().Infow(i18n.T("cppbackend.memfit_adapter.snapshot_from_last_good"),
					"reason", why, "age_sec", int(age.Seconds()),
					"servers", key)
			}
			b.rpcPeerManifests = b.rpcGoodManifests
			b.rpcDevMeta = b.rpcGoodMeta
			b.setRPCSnapshotLocked(good, "last-known")
			return b.rpcDevices
		}
		snapshot := bridge.CollectDevices(bridge.ModelConfig{
			SplitMode: b.cfg.DefaultSplitMode,
		})
		b.rpcPeerManifests = nil
		b.rpcDevMeta = rpcSnapshotMetaR902{Classification: "none"}
		b.setRPCSnapshotLocked(snapshot, "local-busy")
		if logger.Get() != nil && (b.rpcWarnAt.IsZero() || time.Since(b.rpcWarnAt) >= rpcDeviceTTL) {
			b.rpcWarnAt = time.Now()
			logger.Get().Warnw(i18n.T("cppbackend.memfit_adapter.snapshot_without_rpc"),
				"reason", why, "servers", key)
		}
		return snapshot
	}

	// R114 (2026-10-13): ПРОВЕРКА УЗЛОВ ДО ОБРАЩЕНИЯ К МОСТУ.
	//
	// Живой факт (стек abort'а на стенде): этот снимок берётся из
	// `MemfitBudget` → `bridge.CollectDevices` → `ggml_backend_rpc_add_server`,
	// и если узел к этому моменту мёртв, llama.cpp вызывает `abort()` — процесс
	// умирает целиком. Триггером был обычный GET /api/models (обработчик списка
	// моделей считает бюджет), то есть МАСТЕР ПАДАЛ ОТ ЧТЕНИЯ СПИСКА, а не от
	// инференса.
	//
	// Поэтому недоступный узел в RPC-часть не идёт: собираем снимок ЛОКАЛЬНЫХ
	// устройств (пустой RPCServers = мост к узлам не подключается), планировщик
	// считает только локальную карту, а лог объясняет, почему.
	if bad := unreachableRPCServers(servers, RPCHealthDialTimeout); len(bad) > 0 {
		if b.rpcWarnAt.IsZero() || time.Since(b.rpcWarnAt) >= rpcDeviceTTL {
			b.rpcWarnAt = time.Now()
			logger.Get().Errorw(i18n.T("cppbackend.memfit_adapter.node_unreachable_snapshot"),
				"unreachable", strings.Join(bad, ","),
				"servers", strings.Join(servers, ","))
		}
		snapshot := bridge.CollectDevices(bridge.ModelConfig{
			SplitMode: b.cfg.DefaultSplitMode,
		})
		b.rpcPeerManifests = nil
		b.rpcDevMeta = rpcSnapshotMetaR902{Classification: "none"}
		b.setRPCSnapshotLocked(snapshot, "local-unreachable")
		return snapshot
	}

	// R382 (2026-11-01): ПРЕДОХРАНИТЕЛЬ ОТ ЦИКЛА ПАДЕНИЙ.
	//
	// Проверка reachability выше ловит только МЁРТВЫЙ узел. Живой случай
	// стенда: узел принимает TCP, но его единственный слот занят чужим
	// соединением — handshake не проходит, и llama.cpp внутри
	// ggml_backend_rpc_add_server падает SIGSEGV'ом (стек: bridge_collect_devices
	// → ggml_backend_rpc_add_server). Go этого не перехватывает: умирает процесс,
	// контейнер перезапускается, следующая попытка снова падает — цикл.
	//
	// Маркер ставится ПЕРЕД вызовом и снимается после успешного возврата. Маркер
	// на месте = прошлая попытка не вернулась → RPC-перечисление пропускаем на
	// время остывания и планируем только по локальной карте.
	// R382: сам вызов идёт под предохранителем (см. rpc_enum_guard.go).
	snapshot, skipped := collectDevicesWithGuardR382(bridge.ModelConfig{
		SplitMode:  b.cfg.DefaultSplitMode,
		RPCServers: servers,
	}, servers)
	// R901/R902: RPC-протокол не сообщает CPU/GPU; донорский worker отдаёт
	// control-plane манифест устройств. Меняем Type только в планировочном
	// снимке, не трогая тип устройства внутри llama.cpp. Манифесты сохраняем и
	// для детектора stale RPC-реестра.
	var manifests map[string][]string
	manifestStatus := rpcSnapshotMetaR902{Classification: "none"}
	if !skipped {
		snapshot, manifests, manifestStatus = b.applyRPCPeerManifestsR902(snapshot)
	} else {
		manifestStatus = rpcManifestStatusR902(snapshot, nil)
	}
	b.rpcPeerManifests = manifests
	b.rpcDevMeta = manifestStatus
	source := "fresh"
	if skipped {
		source = "local-guard"
	}
	b.setRPCSnapshotLocked(snapshot, source)
	if skipped {
		// Предохранитель после падения: RPC-устройств в снимке нет, планировщик
		// считает только локальную карту. В лог причина уже ушла (R382).
		return snapshot
	}
	// R174: запоминаем УСПЕШНЫЙ замер с узлами — им планируем во время работы.
	if len(snapshot) > 0 {
		b.rpcDevGood = snapshot
		b.rpcDevGoodAt = time.Now()
		b.rpcDevGoodKey = strings.Join(servers, ",")
		b.rpcGoodManifests = manifests
		b.rpcGoodMeta = manifestStatus
	}
	return snapshot
}

// remoteVRAMBytes — суммарная память удалённых RPC-устройств: (свободно, всего,
// сколько устройств). Ноль устройств = планировщик считает только локальную карту.
// R901: удалённое CPU-устройство — это RAM донора, а не VRAM. Раньше все
// удалённые устройства складывались в VRAM; при подключении CPU это завышало бы
// GPU-бюджет и скрывало реальную RAM.
func (b *Backend) remoteVRAMBytes() (free, total uint64, devices int) {
	for _, dev := range rpcSnapshotForTest(b) {
		if !dev.IsRemote || dev.Type == 0 {
			continue
		}
		free += dev.MemoryFree
		total += dev.MemoryTotal
		devices++
	}
	return free, total, devices
}

// remoteRAMBytes — удалённая CPU-память доноров, отдельно от VRAM.
func (b *Backend) remoteRAMBytes() (free, total uint64, devices int) {
	for _, dev := range rpcSnapshotForTest(b) {
		if !dev.IsRemote || dev.Type != 0 {
			continue
		}
		free += dev.MemoryFree
		total += dev.MemoryTotal
		devices++
	}
	return free, total, devices
}

// remoteDevices — только удалённые устройства из снимка (для tensor_split).
//
// R115 (пункт «больше двух машин»): узел с НУЛЕВОЙ свободной памятью в раскладку
// не идёт. Живой дефект, найденный тестом: узел, у которого память уже занята,
// всё равно получал минимальную долю 5% (комментарий в CalculateTensorSplitWithRPC:
// «узел не должен выпасть из раскладки») — и llama.cpp пытался положить на него
// слои, которых он не вмещает. Минимум 5% осмыслен для МАЛЕНЬКОГО устройства, но
// не для устройства без памяти вовсе: доля, которую нельзя исполнить, превращает
// раскладку в падение при загрузке. Нота: ноль здесь означает «свободной памяти
// нет», а не «неизвестно» — недоступные узлы отсекаются раньше, в
// rpcDeviceSnapshot (снимок без RPC-части), поэтому сюда ноль попадает только от
// живого устройства.
func remoteDevices(list []bridge.DeviceInfo) []bridge.DeviceInfo {
	out := make([]bridge.DeviceInfo, 0, len(list))
	for _, dev := range list {
		if !dev.IsRemote {
			continue
		}
		if dev.MemoryFree == 0 {
			if logger.Get() != nil {
				logger.Get().Warnw(i18n.T("cppbackend.memfit_adapter.rpc_node_no_free_vram"),
					"device", dev.Name,
					"memory_total_mb", dev.MemoryTotal/(1024*1024))
			}
			continue
		}
		out = append(out, dev)
	}
	return out
}

// RPCCapacityBytes — S1 (2026-10-13): свободная и полная память удалённых
// RPC-устройств плюс их число (0 = RPC не настроен или узлы не подключились).
//
// Экспортирован для второго планировщика — адаптивного
// (cmd/cppworker/adaptive_loader.go, EnvironmentProfile): он решает ту же задачу,
// что memfit, но по своему снимку VRAM, и без ёмкости узлов урезает число слоёв
// по локальной карте. Живая проба S1: «applying partial offload:
// requested_gpu_layers=48, reduced_gpu_layers=16».
func (b *Backend) RPCCapacityBytes() (free, total uint64, devices int) {
	return b.remoteVRAMBytes()
}

// MemfitBudgetFor — бюджет для решения о загрузке/ПЕРЕзагрузке модели name.
// R83-фикс (2026-10-01): если эта модель уже загружена, её собственная VRAM
// возвращается в бюджет — при перезагрузке она освобождается. Без этого решение
// принималось по «свободно 4.7 ГБ, из них минус резерв 2 ГБ», модель
// раскладывалась на GPU лишь частично (18-20 слоёв из 43), 25 слоёв считались
// на CPU, и prefill 22.6k токенов занимал ~300 с — клиент (Cline, лимит 300 с)
// не дожидался первого токена.
//
// Живой замер (2026-10-01, gemma-4 Q4_K_M на RTX 3070 8 GB):
//
//	memfit: requestedGPULayers=40 → optimal=18, vramAvailableMB=2671;
//	фактически после загрузки 18 слоёв: used=3476 МБ, свободно 4715 МБ.
//
// То есть ~4.7 ГБ простаивало, а половина модели считалась на CPU.
func (b *Backend) MemfitBudgetFor(reclaimModel string) memfit.Budget {
	budget := b.MemfitBudget()
	if b == nil || strings.TrimSpace(reclaimModel) == "" || !budget.VRAMKnown {
		return budget
	}

	// Сколько занимает СЕЙЧАС загруженный экземпляр этой модели: веса на GPU +
	// KV-кэш. Считаем по тем же величинам, которыми оперирует memfit.
	//
	// R493e (2026-11-17): копию ModelInfo снимаем ПОД b.mu.RLock. Раньше указатель
	// брали под замком, а сам info читали уже после RUnlock — и это была гонка с
	// загрузчиком, который пишет inst.info (живой красный CI: ListModels vs
	// LoadModelWithOpts).
	b.mu.RLock()
	inst, ok := b.models[reclaimModel]
	var info ModelInfo
	if ok && inst != nil {
		info = inst.info
	}
	b.mu.RUnlock()
	if !ok || inst == nil {
		return budget
	}
	if info.SizeBytes == 0 || info.NLayers <= 0 || info.GPULayers == 0 {
		return budget
	}

	reclaim := WeightsOnGPUBytes(int64(info.SizeBytes), info.GPULayers, info.NLayers)
	if kv, real := b.KVCacheBytesForModel(reclaimModel, info.ContextSize, info.KVCacheType,
		info.NLayers, info.NEmbd, info.NHeads, info.NKvHeads); kv > 0 && real {
		reclaim += uint64(kv)
	}
	if reclaim == 0 {
		return budget
	}

	before := budget.VRAMFree
	// Bytes — базовый целочисленный тип, сложение напрямую.
	budget.VRAMFree = budget.VRAMFree + memfit.Bytes(reclaim)
	if budget.VRAMTotal > 0 && budget.VRAMFree > budget.VRAMTotal {
		budget.VRAMFree = budget.VRAMTotal
	}
	if logger.Get() != nil {
		logger.Get().Debugw(i18n.T("cppbackend.memfit_adapter.reclaim_returned"),
			"model", reclaimModel,
			"reclaim_mb", reclaim/(1024*1024),
			"free_before_mb", before.MiB(),
			"free_after_mb", budget.VRAMFree.MiB(),
			"total_mb", budget.VRAMTotal.MiB())
	}
	return budget
}

// оператором). Возвращает (total, free, ok); free по умолчанию равен total.
func vramEnvOverrideBytes() (total, free int64, ok bool) {
	parse := func(name string) (int64, bool) {
		v := strings.TrimSpace(os.Getenv(name))
		if v == "" {
			return 0, false
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return 0, false
		}
		return n, true
	}
	if t, hasTotal := parse("CPPWORKER_VRAM_BYTES"); hasTotal {
		total = t
		free = t
		if f, hasFree := parse("CPPWORKER_FREE_VRAM_BYTES"); hasFree {
			free = f
		}
		return total, free, true
	}
	if f, hasFree := parse("CPPWORKER_FREE_VRAM_BYTES"); hasFree {
		return f, f, true
	}
	return 0, 0, false
}

// WeightsOnGPUBytes — сколько байт весов модели уедет на GPU при gpuLayers слоях
// из totalLayers.
//
// R83 §9.4 (2026-09-26): это та же пропорция, которой пользуется
// memfit.computeSplit (`ModelSpec.SizeBytes.Scale(g, n_layers)`), вынесенная для
// вызывающих, которым нужна ОЦЕНКА ЧИСЛА, а не вердикт: выбор бэкенда, warmup и
// scoring сравнивают байты, чтобы принять решение о маршрутизации.
//
// Заменяет legacy EstimateGPUMemoryForModel в части весов: та формула брала
// «70% модели» (×0.7) — занижение, из-за которого на 8 GB карте планировалось
// меньше слоёв, чем помещается, и модель уходила в CPU-only.
//
// gpuLayers: 0 = CPU-only (весов на GPU нет), -1 = «все слои» (как в llama.cpp),
// >= totalLayers = тоже все. Важно: 0 и -1 — РАЗНЫЕ случаи, и legacy-функция,
// которую эта замена закрывает, различала их так же.
func WeightsOnGPUBytes(sizeBytes int64, gpuLayers, totalLayers int) uint64 {
	if sizeBytes <= 0 || totalLayers <= 0 {
		return 0
	}
	if gpuLayers == 0 {
		return 0
	}
	if gpuLayers < 0 || gpuLayers >= totalLayers {
		return uint64(sizeBytes)
	}
	return uint64(int64(sizeBytes) * int64(gpuLayers) / int64(totalLayers))
}

// MemfitSpec собирает описание модели по внешнему имени (включая «qwen3.8:latest»).
// Резолв — тем же путём, что и сама загрузка.
func (b *Backend) MemfitSpec(name string) (memfit.ModelSpec, bool) {
	if b == nil || strings.TrimSpace(name) == "" {
		return memfit.ModelSpec{}, false
	}
	mm := b.ModelManager()
	if mm == nil {
		return memfit.ModelSpec{}, false
	}
	meta, err := mm.GetModelMetaResolved(name)
	if err != nil || meta == nil {
		return memfit.ModelSpec{}, false
	}
	return MemfitSpecFromMeta(name, meta), true
}

// MemfitSpecFromMeta — сборка ModelSpec из метаданных GGUF, включая параметры
// реального KV-кэша (число слоёв с KV и head_dim KV). Без них memfit считал бы KV
// по block_count и n_embd/n_heads, то есть завышал бы его в разы (kv_layers.go).
func MemfitSpecFromMeta(name string, meta *GGUFModelMeta) memfit.ModelSpec {
	if meta == nil {
		return memfit.ModelSpec{}
	}
	plan := meta.KVPlan()
	kvLayers := plan.KVLayers()
	if kvLayers == 0 {
		kvLayers, _ = meta.KVLayers()
	}
	spec := MemfitSpecFromValues(name, meta.SizeBytes, meta.NLayers, meta.NHeads, meta.NKvHeads,
		meta.NEmbd, meta.ContextLength, kvLayers, meta.KVHeadDim())
	// R83 (2026-10-01): оконные слои (gemma4/gemma3n) держат только окно токенов,
	// поэтому их KV не растёт с n_ctx. Без этого memfit считал «все слои × n_ctx»
	// и отказывал в полном оффлоаде (замер стенда: 35/42 слоёв, 5-9 tok/s).
	spec.KVSWALayers = plan.SWALayers
	spec.SWAWindow = plan.SWAWindow
	spec.SWAHeadDim = plan.SWAHeadDim
	spec.IndexerLayers = plan.IndexerLayers
	spec.IndexerHeadDim = plan.IndexerHeadDim
	spec.IndexerRowSlots = plan.IndexerRowSlots
	if plan.GlobalHeadDim > 0 {
		spec.KVHeadDim = plan.GlobalHeadDim
	}
	// R760: loop-схема. Без неё memfit считает визиты равными блокам с весами, и
	// план из 24 «слоёв» уходит в n_gpu_layers как 24 из 48 визитов — при отсчёте
	// llama.cpp с конца это ноль блоков на GPU.
	applyLoopSchemaToSpec(&spec, meta.Architecture, meta.LoopCount, meta.LoopCoreStart, meta.LoopCoreEnd)
	return spec
}

// KVLayersForModel — параметры РЕАЛЬНОГО KV-кэша модели по внешнему имени.
//
// R83 §9.4 шаг 2 (2026-09-27). Зачем отдельно от MemfitSpec: legacy-фоллбэк
// auto_offload (когда memfit не может собрать полный ModelSpec — например, в
// метаданных нет обучающего контекста) считал KV по block_count и
// n_embd/n_heads. На Qwen3.8-27B это 64 слоя × 213 = 13 632 «пары» против
// реальных 16 слоёв × 256 = 4 096, то есть завышение в 3.3 раза — ровно тот
// дефект, из-за которого исторически планировалось gpu_layers=0.
//
// Достаточно именно этих двух чисел: они не требуют TrainCtx, поэтому доступны
// и там, где полный ModelSpec ещё «неполный». ok=false — метаданных нет,
// вызывающий обязан взять консервативную верхнюю оценку и сказать об этом в лог.
func (b *Backend) KVLayersForModel(name string) (layers, headDim int, ok bool) {
	if b == nil || strings.TrimSpace(name) == "" {
		return 0, 0, false
	}
	mm := b.ModelManager()
	if mm == nil {
		return 0, 0, false
	}
	meta, err := mm.GetModelMetaResolved(name)
	if err != nil || meta == nil {
		return 0, 0, false
	}
	kvLayers, _ := meta.KVLayers()
	headDim = meta.KVHeadDim()
	if kvLayers <= 0 || headDim <= 0 {
		// Частичные метаданные: отдаём то, что знаем, но помечаем «неточно» —
		// вызывающий решит, доверять ли (см. auto_offload).
		return kvLayers, headDim, false
	}
	return kvLayers, headDim, true
}

// applyKVPlanToSpec — R83/v52 (2026-10-01): перенести раскладку KV-кэша из
// метаданных модели в спецификацию памяти.
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ. checkVRAMForModel собирал spec вручную и брал из
// метаданных только «слоёв с кэшем» + head_dim. Для gemma-4 этого мало: 24 слоя
// с кэшем, но 20 из них живут в окне 512 токенов, и без оконных полей memfit
// снова считал KV как «все слои × n_ctx» (3.17 GB вместо 294 MiB на 65536) и
// оставлял 7 слоёв из 42 на CPU — генерация 5-9 tok/s вместо 30+. Ошибку ловит
// TestApplyKVPlanToSpec_Gemma4.
func applyKVPlanToSpec(spec *memfit.ModelSpec, meta *GGUFModelMeta) {
	if spec == nil || meta == nil {
		return
	}
	plan := meta.KVPlan()
	if l := plan.KVLayers(); l > 0 {
		spec.KVLayers = l
	}
	if hd := plan.GlobalHeadDim; hd > 0 {
		spec.KVHeadDim = hd
	}
	spec.KVSWALayers = plan.SWALayers
	spec.SWAWindow = plan.SWAWindow
	spec.SWAHeadDim = plan.SWAHeadDim
	spec.IndexerLayers = plan.IndexerLayers
	spec.IndexerHeadDim = plan.IndexerHeadDim
	spec.IndexerRowSlots = plan.IndexerRowSlots
	// R760: loop-схема — та же метаинформация, что и раскладка KV, поэтому
	// переносится здесь же: иначе memfit считал бы визиты равными блокам, а это
	// ровно то расхождение единиц, из-за которого модель уезжала на CPU.
	applyLoopSchemaToSpec(spec, meta.Architecture, meta.LoopCount, meta.LoopCoreStart, meta.LoopCoreEnd)
}

// applyLoopSchemaToSpec — R760: перенести loop-схему в спецификацию памяти.
//
// Архитектура + три ключа (<arch>.num_loops / loop.core_start / loop.core_end) —
// всё, что нужно memfit.LayerMap, чтобы отличить «блоки с весами» от «визитов».
// Пустая архитектура или единичный проход оставляют спеку как есть (обычная модель).
func applyLoopSchemaToSpec(spec *memfit.ModelSpec, arch string, loopCount, loopCoreStart, loopCoreEnd int) {
	if spec == nil {
		return
	}
	spec.Arch = arch
	spec.LoopCount = loopCount
	spec.LoopCoreStart = loopCoreStart
	spec.LoopCoreEnd = loopCoreEnd
}

// MemfitSpecFromValues — сборка ModelSpec из уже известных чисел (например, из
// GGUF-заголовка, прочитанного в checkVRAMForModel: там файл повторно не читается).
// kvLayers/kvHeadDim = 0 означают «неизвестно» → memfit берёт верхнюю оценку.
func MemfitSpecFromValues(name string, sizeBytes int64, nLayers, nHeads, nKvHeads, nEmbd, trainCtx, kvLayers, kvHeadDim int) memfit.ModelSpec {
	return memfit.ModelSpec{
		Name:      name,
		SizeBytes: memfit.Bytes(sizeBytes),
		NLayers:   nLayers,
		KVLayers:  kvLayers,
		NHeads:    nHeads,
		NKvHeads:  nKvHeads,
		NEmbd:     nEmbd,
		KVHeadDim: kvHeadDim,
		TrainCtx:  trainCtx,
	}
}

// KVCacheBytesForModel — размер KV-кэша модели на n_ctx токенов по РЕАЛЬНЫМ
// метаданным, с явным флагом достоверности.
//
// R83 §9.4 шаг 2, продолжение (2026-09-27). Зачем отдельная функция: после того
// как раскладка слоёв стала считать KV из метаданных, в cppworker остались ещё
// пять мест со «своей» консервативной формулой (n_layers = block_count,
// head_dim = n_embd/n_heads). Из них два меняют КОНФИГУРАЦИЮ, а не только текст:
//
//   - AutoTuneNCtx — подбирает n_ctx и gpu_layers при reload на больший контекст;
//   - SelectStrategy (adaptive_loader) — свой выбор n_ctx/gpu_layers.
//
// Завышенный KV в них означает заниженный контекст: оператор просит 65536, а
// получает меньше, хотя железо позволяет (и гейт n_ctx это подтвердил).
//
// Реализация — ровно наоборот безопасная: реальные числа берутся, только если
// метаданные ЕСТЬ и полны (kvLayers>0, kvHeadDim>0). Иначе возвращается прежняя
// консервативная оценка и real=false, чтобы вызывающий мог сказать об этом в лог.
// Компромисс здесь выбран осознанно: KV, посчитанный по block_count, завышает
// (безопасно), а выдуманный «на глазок» — может занизить (опасно, переподписка).
func (b *Backend) KVCacheBytesForModel(name string, nCtx int, kvCacheType string,
	nLayers, nEmbd, nHeads, nKvHeads int) (bytes int64, real bool) {
	if b == nil || strings.TrimSpace(name) == "" {
		return 0, false
	}
	mm := b.ModelManager()
	if mm == nil {
		return 0, false
	}
	meta, err := mm.GetModelMetaResolved(name)
	if err != nil || meta == nil {
		return 0, false
	}
	plan := meta.KVPlan()
	headDim := plan.GlobalHeadDim
	if headDim <= 0 {
		headDim = meta.KVHeadDim()
	}
	heads := plan.GlobalKVHeads
	if heads <= 0 {
		heads = meta.NKvHeads
	}
	if heads <= 0 {
		heads = nKvHeads
	}
	if heads <= 0 {
		heads = nHeads
	}
	if plan.KVLayers() <= 0 || headDim <= 0 || heads <= 0 || nCtx <= 0 {
		return 0, false
	}
	// R707 (2026-11-25): байты считает ТА ЖЕ раскладка, что и у ComputeFeasible
	// (KVPlan → memfit.KVShape), а не отдельная формула. Прежняя копия брала
	// «2 × head_dim» (K = V) и одну ширину на все классы: для gemma-4 оконные
	// слои считались шириной 512 вместо 256, а value_length игнорировался.
	// Дозаполнение нулевых полей — приёмами ComputeFeasible (withFallbackWidthsR707),
	// чтобы модели без <arch>.attention.key_length давали прежнюю оценку.
	plan = plan.withFallbackWidthsR707(headDim, headDim, heads)
	total := plan.KVBytesAtCtx(kvCacheType, nCtx)
	if total <= 0 {
		return 0, false
	}
	return total, true
}

// lastGoodRPCSnapshot — последний УСПЕШНЫЙ снимок устройств с узлами раскладки.
//
// R174 (2026-10-18). Нужен там, где к узлу обращаться нельзя (идёт загрузка или
// инференс: запрос памяти влезает в единственное соединение узла и роняет
// клиента по GGML_ABORT — см. rpcDeviceSnapshot). Отдаём снимок только если он
// снят для ТОГО ЖЕ списка узлов: после смены узлов старый снимок — это план по
// машине, которой в раскладке больше нет.
//
// Возвращает (устройства, возраст снимка, нашли ли).
func (b *Backend) lastGoodRPCSnapshot(servers []string) ([]bridge.DeviceInfo, time.Duration, bool) {
	if b == nil {
		return nil, 0, false
	}
	b.rpcDevMu.Lock()
	defer b.rpcDevMu.Unlock()
	return b.lastGoodRPCSnapshotLocked(servers)
}

// lastGoodRPCSnapshotLocked — то же, но БЕЗ замка: вызывающий уже держит rpcDevMu.
//
// ЗАЧЕМ ОТДЕЛЬНАЯ ФУНКЦИЯ (живая ошибка в этот же день): rpcDeviceSnapshot держит
// rpcDevMu и звал вариант с замком — sync.Mutex не реентрантный, пакет тестов
// повис на взаимоблокировке (полный прогон поймал это паникой по таймауту).
func (b *Backend) lastGoodRPCSnapshotLocked(servers []string) ([]bridge.DeviceInfo, time.Duration, bool) {
	if b == nil || len(servers) == 0 {
		return nil, 0, false
	}
	if len(b.rpcDevGood) == 0 || b.rpcDevGoodKey == "" {
		return nil, 0, false
	}
	if b.rpcDevGoodKey != strings.Join(servers, ",") {
		return nil, 0, false
	}
	age := time.Duration(0)
	if !b.rpcDevGoodAt.IsZero() {
		age = time.Since(b.rpcDevGoodAt)
	}
	return b.rpcDevGood, age, true
}
