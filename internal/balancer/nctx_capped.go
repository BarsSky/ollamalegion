// nctx_capped.go — R856 (2026-12-04): запомненный ПОТОЛОК окна, который
// применил воркер.
//
// ЖИВОЙ ДЕФЕКТ (стенд 8 ГиБ, Cline, Qwen3.8-9B). Клиент каждый ход заявляет
// `options.num_ctx=65356`, а оператор ограничил загрузку
// `CPPWORKER_MAX_N_CTX=32768`. Балансер планировал рост окна до 65356, воркер
// применял 32768 и отвечал `already_loaded`; на следующем ходу балансер снова
// планировал рост — и так каждый ход. Само по себе это дешёвый no-op, но при
// расхождении любого другого параметра (flashAttn) он превращался в полную
// выгрузку/загрузку 5.38 ГиБ модели. Кроме того, каждый такой «рост» писал
// WARN «запускаем перезагрузку» при фактически неизменном окне.
//
// ПРАВИЛО. Если воркер сообщил окно МЕНЬШЕ запрошенного, это его потолок
// (операторский cap или гейт памяти). Запоминаем его на (бэкенд, модель) и
// больше не просим выше; цель роста урезается до потолка, а если она не больше
// уже загруженного окна — перезагрузка не запускается вовсе.
//
// TTL, а не «навсегда»: оператор может поднять CPPWORKER_MAX_N_CTX и
// пересоздать воркер; окно могло вырасти после освобождения VRAM. Запись
// снимается и явно — когда воркер реально поднял окно не меньше запрошенного.
package balancer

import (
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// nctxCappedTTL — сколько помним применённый воркером потолок окна.
// 30 минут: дольше живёт обычная сессия Cline, но устаревший потолок не должен
// блокировать окно после реконфигурации воркера на весь день.
const nctxCappedTTL = 30 * time.Minute

// nctxCapped — применённый воркером потолок окна.
type nctxCapped struct {
	// MaxNCtx — суммарное окно, которое воркер реально поднял (и выше которого
	// не пойдёт, пока запись жива).
	MaxNCtx int
	// Requested — таргет, который просил балансер.
	Requested int
	// At — когда потолок обнаружен (для TTL).
	At time.Time
}

func nctxCappedKey(backendID, modelName string) string {
	return backendID + "|" + strings.ToLower(strings.TrimSpace(modelName))
}

// recordNCtxCapped — запомнить, что воркер применил окно меньше запрошенного.
func (p *Proxy) recordNCtxCapped(backendID, modelName string, requestedTotal, appliedTotal int) {
	if p == nil || backendID == "" || modelName == "" {
		return
	}
	if appliedTotal <= 0 || requestedTotal <= appliedTotal {
		return
	}
	p.mu.Lock()
	if p.nctxCapped == nil {
		p.nctxCapped = map[string]nctxCapped{}
	}
	p.nctxCapped[nctxCappedKey(backendID, modelName)] = nctxCapped{
		MaxNCtx:   appliedTotal,
		Requested: requestedTotal,
		At:        time.Now(),
	}
	p.mu.Unlock()

	logger.Get().Warnw("R856: воркер применил окно меньше запрошенного — потолок запомнен",
		"backend", backendID, "model", modelName,
		"requested_total_n_ctx", requestedTotal, "applied_total_n_ctx", appliedTotal,
		"effect", "рост выше потолка больше не планируется; ходы обслуживаются как есть")
}

// nctxCappedFor — действующий потолок окна для (бэкенд, модель).
func (p *Proxy) nctxCappedFor(backendID, modelName string) (ceiling int, ok bool) {
	if p == nil || backendID == "" || modelName == "" {
		return 0, false
	}
	key := nctxCappedKey(backendID, modelName)
	p.mu.RLock()
	rec, exists := p.nctxCapped[key]
	p.mu.RUnlock()
	if !exists {
		return 0, false
	}
	if time.Since(rec.At) > nctxCappedTTL {
		p.clearNCtxCapped(backendID, modelName)
		return 0, false
	}
	return rec.MaxNCtx, rec.MaxNCtx > 0
}

// clearNCtxCapped — снять запись (воркер реально поднял окно не меньше
// запрошенного, либо запись устарела).
func (p *Proxy) clearNCtxCapped(backendID, modelName string) {
	if p == nil || backendID == "" || modelName == "" {
		return
	}
	key := nctxCappedKey(backendID, modelName)
	p.mu.Lock()
	if p.nctxCapped != nil {
		delete(p.nctxCapped, key)
	}
	p.mu.Unlock()
}

// noteReloadActualNCtxR856 — учесть фактическое окно из ответа воркера:
// потолок, если окно меньше запрошенного, или снятие потолка, если выросло.
//
// Отдельная функция, потому что правило одно для обоих путей (async load и
// reload) и его надо проверять юнит-тестом без HTTP.
func (p *Proxy) noteReloadActualNCtxR856(backendID, modelName string, requestedTotal, actualTotal int) {
	if p == nil || actualTotal <= 0 {
		return
	}
	if actualTotal < requestedTotal {
		p.recordNCtxCapped(backendID, modelName, requestedTotal, actualTotal)
		return
	}
	p.clearNCtxCapped(backendID, modelName)
}
