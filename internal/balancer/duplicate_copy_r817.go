// duplicate_copy_r817.go — R817 (2026-11-30): вторая копия модели — только если
// она встанет на свободном узле БЕЗ деградации.
//
// ВОПРОС, НА КОТОРЫЙ ЭТО ОТВЕТ. Когда копия модели занята, а рядом есть свободный
// узел с файлом на диске, балансер выбирал «поднять вторую копию» (R493 этап 3b,
// R552) — вместо ожидания слота у занятой копии. На 27B это значит: веса 15.7 ГБ
// занимают ~93 % 24-гигабайтной карты (живой архив A10-126: 20831 из 22502 МБ),
// то есть две копии = обе карты забиты и третью модель поднять некуда.
//
// РЕШЕНИЕ ОПЕРАТОРА (2026-11-30): вариант C —«копия только если влезает без
// деградации». Основание — живой случай ASTRA-I9: там вторая копия 9B поднялась
// с 13/32 слоёв на GPU (часть весов в RAM) и выдавала 248 с на ответ, после чего
// клиент обрывался. Такая копия не даёт параллелизма: она даёт ожидание и обрыв,
// но занимает память.
//
// ПОЧЕМУ НЕ «ВСЕГДА ЖДАТЬ» (вариант B). R552 появился по прямой жалобе «балансер
// не грузит модель на свободный узел, а ждёт». Холодный кластер (копий нет вовсе)
// обязан грузить — иначе клиент ждёт копию, которую никто не создаст. Поэтому
// правило касается ТОЛЬКО случая «копия уже есть, просто занята».
//
// ПОЛИТИКА НАСТРАИВАЕТСЯ (LB_DUPLICATE_COPY_POLICY):
//
//	fit_only — по умолчанию: дубль разрешён, только если веса влезают в свободную
//	           VRAM узла (без частичной выгрузки в RAM);
//	always   — прежнее поведение (дубль на любом свободном узле с файлом);
//	never    — дубль запрещён: заявка ждёт слот существующей копии.
package balancer

import (
	"os"
	"strings"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// Политики дублирования копий.
const (
	duplicateCopyPolicyFitOnlyR817 = "fit_only"
	duplicateCopyPolicyAlwaysR817  = "always"
	duplicateCopyPolicyNeverR817   = "never"
)

// duplicateCopyPolicyR817 — действующая политика из окружения.
//
// Читается на каждом решении, а не кэшируется при старте: значение меняется в
// deployments/.env и перезапуск балансера и так делается для любой правки env;
// лишнего состояния между двумя правками не заводим.
func duplicateCopyPolicyR817() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LB_DUPLICATE_COPY_POLICY"))) {
	case duplicateCopyPolicyAlwaysR817:
		return duplicateCopyPolicyAlwaysR817
	case duplicateCopyPolicyNeverR817:
		return duplicateCopyPolicyNeverR817
	default:
		return duplicateCopyPolicyFitOnlyR817
	}
}

// duplicateCopyAllowedR817 — можно ли поднимать ВТОРУЮ копию на этом узле.
//
// Возвращает (true, "") если можно, иначе (false, причина) со стабильным кодом:
//   - "cold_start_no_copy"   — копий нет вовсе: грузим (правило R552), это не дубль;
//   - "duplicate_disabled"   — оператор запретил дубли (политика never);
//   - "duplicate_would_degrade" — дубль встанет частично в RAM (часть слоёв в CPU):
//     такая копия не даёт параллелизма, а даёт медленный ответ и обрыв.
func (p *Proxy) duplicateCopyAllowedR817(backendID, model string, allowedTypes []types.BackendType) (bool, string) {
	if p == nil || backendID == "" || model == "" {
		return false, "no_backend"
	}
	if !p.modelLoadedSomewhereR493(model, allowedTypes) {
		// Копий нет: это холодный старт, а не дубль. Загрузка обязана начаться.
		return true, "cold_start_no_copy"
	}
	switch duplicateCopyPolicyR817() {
	case duplicateCopyPolicyAlwaysR817:
		return true, ""
	case duplicateCopyPolicyNeverR817:
		return false, "duplicate_disabled"
	}
	// fit_only: сравниваем размер весов с запасом 5 % и свободную VRAM узла —
	// те же числа, что в canLoadModelNowR493/R248. Окно сюда не входит: его
	// проверяет coldLoadWindowFitR659.
	sizeBytes := p.getModelSizeBytes(model)
	if sizeBytes <= 0 {
		// Размер неизвестен — не выдумываем вердикт: пусть решает предикат
		// canLoadModelNowR493, который тоже не сможет проверить VRAM.
		return true, "size_unknown"
	}
	needMB := float64(sizeBytes) / (1024 * 1024) * vramFitSlack
	freeMB, known := p.backendVramFreeMB(backendID)
	if !known {
		return true, "vram_unknown"
	}
	if float64(freeMB) < needMB {
		return false, "duplicate_would_degrade"
	}
	return true, ""
}

// logDuplicateDecisionR817 — одно сообщение на ПЕРЕХОД решения по (модель, узел).
//
// Без перехода это был бы шум на каждый запрос — ровно тот дефект, который убирал
// R813 (в прод-архиве «выбран узел под загрузку» повторялось ×215).
func logDuplicateDecisionR817(backendID, model string, allowed bool, reason string) {
	if logger.Get() == nil {
		return
	}
	key := "duplicate_copy:" + model + ":" + backendID
	fingerprint := "deny:" + reason
	if allowed {
		fingerprint = "allow:" + reason
	}
	if !changedR813(key, fingerprint) {
		return
	}
	if allowed {
		logger.Get().Infow("R817: вторая копия разрешена",
			"backend", backendID, "model", model, "reason", reason)
		return
	}
	logger.Get().Infow("R817: вторая копия не поднимается — заявка ждёт слот существующей",
		"backend", backendID, "model", model, "reason", reason,
		"policy", duplicateCopyPolicyR817(),
		"meaning", "копия встала бы частично в RAM: параллелизма не даст, а ответ будет медленным")
}
