package types

// train_policy.go — R-Train (2026-11-27): чистое решение VRAM-гейта тренера.
//
// ЗАЧЕМ СВОЁ РЕШЕНИЕ, А НЕ decideMediaVRAM. Правила те же по форме (мягкий гейт,
// запас сверх оценки, отказ только при известных числах), но другие по смыслу:
// у медиа-движка ОДНА модель на процесс и оценка берётся из каталога движков; у
// тренера оценка — это пик прогона (веса базы + адаптер + активации + оптимизатор),
// он зависит от метода (SFT/DPO), длины контекста и размера батча, и задаётся
// оператором. Переиспользовать чужую функцию значило бы протащить в тренер
// семантику медиа-каталога — ровно та ловушка, из-за которой «неизвестный тип
// уехал в ollama» (план §5.4, ловушка 1).
//
// ИНВАРИАНТ: по умолчанию гейт МЯГКИЙ. Если свободная VRAM неизвестна (на стенде
// без nvidia-smi, в CI, в контейнере без доступа к карте), прогон РАЗРЕШАЕТСЯ:
// «не знаю» не должно превращаться в отказ, иначе костяк тренера перестаёт
// работать там, где GPU вовсе нет. Строгий режим — только opt-in оператора
// (TRAINER_VRAM_STRICT=true).

// TrainGateReason — машинный код решения (уходит в тело ошибки и в capabilities).
type TrainGateReason string

const (
	// TrainGateOK — прогон разрешён.
	TrainGateOK TrainGateReason = "ok"
	// TrainGateDisabled — гейт выключен оператором (TRAINER_VRAM_GATE=false).
	TrainGateDisabled TrainGateReason = "gate_disabled"
	// TrainGateUnknownEstimate — потребность прогона не задана, строгий режим.
	TrainGateUnknownEstimate TrainGateReason = "unknown_vram_estimate"
	// TrainGateUnknownFree — свободная VRAM неизвестна, строгий режим.
	TrainGateUnknownFree TrainGateReason = "unknown_free_vram"
	// TrainGateInsufficientVRAM — числа известны, прогону не хватит карты.
	TrainGateInsufficientVRAM TrainGateReason = "insufficient_vram"
)

// TrainDefaultHeadroomMB — запас VRAM по умолчанию.
//
// Почему 1024, а не 0: пик обучения зависит от того, что делает torch в
// конкретный момент (аллокатор, фрагментация, cublas workspace), и «влезло по
// расчёту» без запаса регулярно заканчивается OOM на 300-м шаге — то есть после
// часа работы, а не сразу. Отказать заранее дешевле.
const TrainDefaultHeadroomMB = 1024

// TrainGateHint — «что делать», если карты не хватает. Отказ обязан объяснять
// следующий шаг, иначе оператор идёт читать исходники.
const TrainGateHint = "остановите текстовый воркер (docker compose stop cppworker-gpu), " +
	"уменьшите батч/контекст или перейдите на 4B-базу; потребность прогона задаётся " +
	"TRAINER_VRAM_REQUIRED_MB, строгий режим — TRAINER_VRAM_STRICT=true"

// TrainVRAMVerdict — решение гейта с числами для оператора.
type TrainVRAMVerdict struct {
	Allowed    bool            `json:"allowed"`
	ReasonCode TrainGateReason `json:"reasonCode"`
	Message    string          `json:"message,omitempty"`
	Hint       string          `json:"hint,omitempty"`
	RequiredMB int             `json:"requiredMb,omitempty"`
	FreeMB     int             `json:"freeMb,omitempty"`
	HeadroomMB int             `json:"headroomMb,omitempty"`
	Source     string          `json:"freeSource,omitempty"`
}

// DecideTrainVRAM — решение по (потребность прогона, свободная VRAM, политика).
//
// requiredMB <= 0 означает «потребность неизвестна». freeKnown=false означает
// «свободную VRAM измерить не удалось».
func DecideTrainVRAM(gateDisabled bool, strict bool, requiredMB int, headroomMB int, freeKnown bool, freeMB int, source string) TrainVRAMVerdict {
	if headroomMB <= 0 {
		headroomMB = TrainDefaultHeadroomMB
	}
	v := TrainVRAMVerdict{
		Allowed:    true,
		ReasonCode: TrainGateOK,
		RequiredMB: requiredMB,
		FreeMB:     freeMB,
		HeadroomMB: headroomMB,
		Source:     source,
	}

	if gateDisabled {
		v.ReasonCode = TrainGateDisabled
		return v
	}

	if requiredMB <= 0 {
		if strict {
			v.Allowed = false
			v.ReasonCode = TrainGateUnknownEstimate
			v.Message = "потребность прогона в VRAM не задана, а строгий режим запрещает догадки"
			v.Hint = "задайте TRAINER_VRAM_REQUIRED_MB по фактическому пику прогона или выключите строгий режим (TRAINER_VRAM_STRICT=false)"
			return v
		}
		return v
	}

	if !freeKnown {
		if strict {
			v.Allowed = false
			v.ReasonCode = TrainGateUnknownFree
			v.Message = "свободная VRAM неизвестна, а строгий режим требует числа"
			v.Hint = "включите nvidia-smi в контейнере/на узле, задайте TRAINER_FREE_VRAM_MB или выключите строгий режим"
			return v
		}
		return v
	}

	if requiredMB+headroomMB <= freeMB {
		return v
	}

	v.Allowed = false
	v.ReasonCode = TrainGateInsufficientVRAM
	v.Message = "прогону не хватит VRAM: потребность + запас больше свободной памяти карты"
	v.Hint = TrainGateHint
	return v
}
