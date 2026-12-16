package types

// BackendPotential — R908 (2026-12-16): приблизительная оценка локального
// аппаратного потенциала бэкенда для генерации моделей.
//
// ЧТО ЭТО. Не измеренная производительность и не текущая загрузка, а
// нормированная сумма ключевых параметров железа: объём VRAM и RAM, полоса
// памяти, частота/число GPU и потоки CPU. Текущие utilization/температура/
// троттлинг в оценку НЕ входят: уровень должен быть стабильной
// характеристикой узла, а не меняться от того, что на нём сейчас запущено.
//
// ГРАНИЦА. Оценка описывает ТОЛЬКО локальное железо узла. Донорская VRAM/RAM
// и RPC-узлы в неё не входят: иначе слабый мастер с сильным донором получал бы
// высокий уровень и как раз притягивал бы тяжёлые модели (живой риск, который
// R908 должен предотвращать). Донор оценивается собственным уровнем.
//
// ЭТАП. В v2 поле только показывается в WebUI и не участвует в выборе
// бэкенда (shadow). Будущий этап использует Potential.Score/Level как ориентир
// размещения после калибровки по измерениям токенов/с; контракт и ограничения
// описаны в docs/architecture/backend-potential.ru.md.
type BackendPotential struct {
	// Version — версия формулы и её статуса. Потребитель обязан проверять
	// версию, прежде чем сравнивать значения, снятые разными релизами.
	Version string `json:"version"`

	// Known — есть ли достаточный набор данных хотя бы для одного компонента.
	// false означает «оценивать нечего», а не «потенциал равен нулю».
	Known bool `json:"known"`

	// Provisional — true для v2: коэффициент ещё не откалиброван на живых
	// замерах и не должен использоваться как жёсткое правило размещения.
	Provisional bool `json:"provisional"`

	// Score — сумма баллов известных компонентов, шкала 0..100. Неизвестный
	// компонент даёт 0 баллов, а его отсутствие видно по Confidence.
	Score float64 `json:"score"`

	// Level — буквенный уровень S/A/B/C/D по шкале Score. Пустая строка,
	// когда Known=false.
	Level string `json:"level"`

	// Confidence — доля максимальных весов компонентов, для которых есть
	// данные: 0..1. Это НЕ точность калибровки, а полнота входных данных.
	Confidence float64 `json:"confidence"`

	// Components — вклад каждого параметра: сколько баллов и из какого
	// максимума. Нужен WebUI для разложения оценки и будущему планировщику
	// для диагностики, почему узел получил уровень.
	Components []BackendPotentialComponent `json:"components"`

	// Inputs — нормализованные исходные значения, из которых собраны
	// компоненты. Хранятся отдельно, чтобы UI мог показать «24 ГиБ», «600
	// ГБ/с», имя GPU/CPU без повторного разбора сырых метрик.
	Inputs BackendPotentialInputs `json:"inputs"`
}

// BackendPotentialComponent — один слагаемый параметр оценки.
type BackendPotentialComponent struct {
	// Key — стабильный идентификатор: vram, ram, memory_speed, gpu_compute,
	// cpu. По нему WebUI берёт перевод, а будущий код — порог/политику.
	Key string `json:"key"`

	// Max — максимальный вес компонента в шкале Score.
	Max float64 `json:"max"`

	// Points — начисленные баллы (0..Max).
	Points float64 `json:"points"`

	// Known — были ли данные для этого компонента. false = баллы не
	// начислялись; это не измеренный ноль.
	Known bool `json:"known"`

	// Value и Unit — нормализованное значение для показа оператору.
	// Для GPU-вычислительного компонента v2 Value — эффективная частота
	// (cores * maxClock / referenceCores), а не физическая частота; исходные
	// cores/clock/архитектура видны в Inputs.GPU...
	Value float64 `json:"value,omitempty"`
	Unit  string  `json:"unit,omitempty"`
}

// BackendPotentialInputs — нормализованные входы формулы v2.
type BackendPotentialInputs struct {
	VRAMTotalMB uint64 `json:"vramTotalMB,omitempty"`
	RAMTotalMB  uint64 `json:"ramTotalMB,omitempty"`
	GPUModel    string `json:"gpuModel,omitempty"`
	GPUCount    int    `json:"gpuCount,omitempty"`
	GPUClockMHz int    `json:"gpuClockMHz,omitempty"`
	// GPUCores / ComputeCapability / GPUComputeMHz — R908 v2. GPUComputeMHz —
	// эффективная частота для Score: cores * GPUClockMHz / referenceCores;
	// при отсутствии cores равна GPUClockMHz. ComputeCapability хранится для
	// диагностики/калибровки и пока в баллы не входит.
	GPUCores          int     `json:"gpuCores,omitempty"`
	ComputeCapability string  `json:"computeCapability,omitempty"`
	GPUComputeMHz     float64 `json:"gpuComputeMHz,omitempty"`
	// GPUClockCurrentMHz / MemClockCurrentMHz — что было на карте в момент
	// опроса (может быть P8). GPUClockMHz/MemClockMHz выше — capability-
	// значения, использованные в Score (max, иначе текущее).
	GPUClockCurrentMHz int     `json:"gpuClockCurrentMHz,omitempty"`
	MemClockMHz        int     `json:"memClockMHz,omitempty"`
	MemClockCurrentMHz int     `json:"memClockCurrentMHz,omitempty"`
	MemoryBusWidthBits int     `json:"memoryBusWidthBits,omitempty"`
	MemoryBandwidthGBs float64 `json:"memoryBandwidthGBs,omitempty"`
	CPUModel           string  `json:"cpuModel,omitempty"`
	CPUCores           int     `json:"cpuCores,omitempty"`
	CPUThreads         int     `json:"cpuThreads,omitempty"`
}
