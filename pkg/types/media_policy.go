package types

// media_policy.go — R-Media (2026-11-25): чистое решение VRAM-гейта для
// медиа-генерации (музыка/3D).
//
// ЗАЧЕМ ОТДЕЛЬНО ОТ image_policy.go. Политика (balancing.media) переиспользует
// ту же модель ImageResourceSettings, но решение принимается по своим данным:
// у медиа-воркера нет «bundle» и gpuIndex-семантики image-пула, зато есть
// оценка VRAM от движка. Чистая функция здесь — чтобы правила были
// зафиксированы тестами до того, как их начнёт дёргать роутер (и чтобы не
// тащить в тесты весь Proxy).
//
// ИНВАРИАНТ: по умолчанию гейт МЯГКИЙ. Если оценка или свободная VRAM
// неизвестны, запрос разрешается (ровно как blockOnUnknownVramEstimate=false у
// image): «не знаю» не должно превращаться в отказ, иначе стенд без агента
// метрик перестаёт генерировать вовсе. Строгий режим — только opt-in оператора.

// MediaGateReason — машинный код решения (уходит в тело ошибки и метрики).
type MediaGateReason string

const (
	// MediaGateOK — запрос разрешён.
	MediaGateOK MediaGateReason = "ok"
	// MediaGateDisabled — гейт выключен оператором (gateDisabled=true).
	MediaGateDisabled MediaGateReason = "gate_disabled"
	// MediaGateUnknownEstimate — оценка объёма неизвестна, но строгий режим
	// требует её наличия (blockOnUnknownVramEstimate=true).
	MediaGateUnknownEstimate MediaGateReason = "unknown_vram_estimate"
	// MediaGateUnknownFree — свободная VRAM неизвестна, строгий режим.
	MediaGateUnknownFree MediaGateReason = "unknown_free_vram"
	// MediaGateInsufficientVRAM — оценка и свободная VRAM известны, не влезает.
	MediaGateInsufficientVRAM MediaGateReason = "insufficient_vram"
)

// MediaVRAMVerdict — решение гейта с числами для оператора.
type MediaVRAMVerdict struct {
	Allowed     bool            `json:"allowed"`
	ReasonCode  MediaGateReason `json:"reasonCode"`
	Message     string          `json:"message,omitempty"`
	Hint        string          `json:"hint,omitempty"`
	RequiredMB  int             `json:"requiredMb,omitempty"`
	FreeMB      int             `json:"freeMb,omitempty"`
	HeadroomMB  int             `json:"headroomMb,omitempty"`
	EstimateSrc string          `json:"estimateSource,omitempty"`
}

// mediaDefaultHeadroomMB — запас VRAM по умолчанию для медиа-движка.
//
// Почему больше, чем у image (512): у ACE-Step/Hunyuan3D пик включает не только
// веса, но и VAE/декодер и пиксельные буферы, которые появляются после загрузки
// модели. 1024 — консервативно и осознанно: лучше отказать заранее с числами,
// чем поймать OOM внутри движка (там сообщение хуже).
const mediaDefaultHeadroomMB = 1024

// MediaGateHint — подсказка «что делать», если модель не влезает. Тот же
// принцип, что у image-гейта: отказ обязан объяснять следующий шаг.
const MediaGateHint = "понизьте квант/разрешение движка, выгрузите текстовую модель " +
	"(POST /api/v1/backends/{id}/models {operation:\"unload\"}) или выключите гейт: " +
	"balancing.media.gateDisabled=true"

// DecideMediaVRAM — решение по (оценка, свободная VRAM, политика).
//
// requiredMB <= 0 означает «оценки нет». freeKnown=false означает «свободную
// VRAM измерить не удалось».
func DecideMediaVRAM(settings ImageResourceSettings, requiredMB int, freeKnown bool, freeMB int, estimateSource string) MediaVRAMVerdict {
	headroom := settings.VramHeadroomMB
	if headroom <= 0 {
		headroom = mediaDefaultHeadroomMB
	}
	v := MediaVRAMVerdict{
		Allowed:     true,
		ReasonCode:  MediaGateOK,
		RequiredMB:  requiredMB,
		FreeMB:      freeMB,
		HeadroomMB:  headroom,
		EstimateSrc: estimateSource,
	}

	if settings.GateDisabled {
		v.ReasonCode = MediaGateDisabled
		return v
	}

	// Оценки нет: по умолчанию разрешаем («не знаю» ≠ «не влезает»).
	if requiredMB <= 0 {
		if settings.BlockOnUnknownVRAMEstimate {
			v.Allowed = false
			v.ReasonCode = MediaGateUnknownEstimate
			v.Message = "объём VRAM для медиа-модели неизвестен, а строгий режим запрещает догадки"
			v.Hint = "задайте оценку в профиле движка (vramEstimateMb) или выключите балансировку"
			return v
		}
		return v
	}

	// Свободная VRAM неизвестна: та же логика мягкого отказа.
	if !freeKnown {
		if settings.BlockOnUnknownVRAMEstimate {
			v.Allowed = false
			v.ReasonCode = MediaGateUnknownFree
			v.Message = "свободная VRAM неизвестна, а строгий режим требует числа"
			v.Hint = "включите сбор метрик GPU на узле или установите blockOnUnknownVramEstimate=false"
			return v
		}
		return v
	}

	if requiredMB+headroom <= freeMB {
		return v
	}

	v.Allowed = false
	v.ReasonCode = MediaGateInsufficientVRAM
	v.Message = "медиа-модели не хватит VRAM на этой карте"
	v.Hint = MediaGateHint
	return v
}
