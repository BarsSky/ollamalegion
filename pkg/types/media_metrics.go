package types

// media_metrics.go — R-Media (2026-11-27): агрегат медиа-запросов для состояния
// кластера и метрик.
//
// ЗАЧЕМ ОТДЕЛЬНЫЙ ТИП, А НЕ map[string]int64. Счётчики читают два потребителя:
// `GET /api/v1/cluster` (Monitor рисует строку) и `GET /api/v1/metrics`
// (внешние наблюдатели). У map ключ опечаткой не поймать ни компилятором, ни
// тестом панели: панель просто нарисует «—» там, где счётчик есть. Явные поля
// делают контракт именем, а не договорённостью.
//
// ПОЧЕМУ ЭТО ПОВТОРЯЕТ ImagePoolMetrics, А НЕ ПЕРЕИСПОЛЬЗУЕТ ЕГО. У image-пула
// есть лента последних запросов и время выполнения (там генерация синхронная и
// запрос = HTTP-вызов). У медиа контракт асинхронный: запрос ставит задание в
// очередь, а «время» живёт в карточке задания. Смешивать несравнимые вещи в один
// агрегат значило бы показывать оператору средние по разным операциям.

// MediaPoolMetrics — агрегат медиа-запросов по всему пулу (все типы media_gen).
type MediaPoolMetrics struct {
	// Backends — сколько media_gen-бэкендов в кластере (включая нездоровые).
	// Считается по ВСЕМ бэкендам, а не по отфильтрованному списку: иначе на
	// смешанном стенде (текст + медиа) панель исчезала бы вместе с фильтром.
	Backends int `json:"backends"`
	// Requests — счётчики по пулу. Nil означает «счётчиков ещё нет» (первый
	// запрос после старта процесса); это не ошибка и не повод скрывать панель.
	Requests *MediaRequestCounters `json:"requests,omitempty"`
	// Gate — действующая политика VRAM-гейта медиа (видно, что гейт включён и
	// с каким запасом; иначе «rejected» выглядит unexplained).
	Gate *MediaGateState `json:"gate,omitempty"`
}

// MediaRequestCounters — счётчики медиа-запросов.
//
// total — запросы, дошедшие до воркера; ok — с успешным ответом; failed —
// транспортная ошибка до воркера; rejected — отказ гейта (нет бэкенда,
// недостаточно VRAM, карта занята), при котором воркер не вызывался.
// Инвариант: rejected НЕ входит в total (RPS не должен врать), а
// total = ok + failed на момент снимка (единственное исключение — запрос в
// полёте: total уже вырос, исход ещё нет).
type MediaRequestCounters struct {
	Total    int64 `json:"total"`
	OK       int64 `json:"ok"`
	Failed   int64 `json:"failed"`
	Rejected int64 `json:"rejected"`
}

// MediaGateState — действующая политика медиа-гейта (balancing.media).
type MediaGateState struct {
	// GateDisabled — гейт выключен оператором: любые отказы по VRAM ожидаемы.
	GateDisabled bool `json:"gateDisabled"`
	// HeadroomMB — запас VRAM, который гейт требует сверх оценки модели.
	HeadroomMB int `json:"headroomMb"`
	// BlockOnUnknownVramEstimate — строгий режим (отказ при неизвестных числах).
	BlockOnUnknownVramEstimate bool `json:"blockOnUnknownVramEstimate"`
	// ActiveGpuLocks — сколько ключей карт сейчас удерживается локом гейта.
	// Растёт после каждого POST /v1/media/jobs и живёт окно queueWaitTimeoutSec:
	// вторая генерация на той же карте получает 429 media_gpu_busy.
	ActiveGpuLocks int `json:"activeGpuLocks"`
}
