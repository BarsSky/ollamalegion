// stream_reload_wait.go — R795 (2026-11-27): запрос во время перезагрузки окна.
//
// ЖИВОЙ ДЕФЕКТ (длинная сессия разработки на стенде r810, 2026-11-27). Клиент
// работает инструментами и заявляет num_ctx=16384 при загруженном окне 8192.
// Балансер обслуживает текущий ход урезанным окном (R664) и ставит заявку на
// рост; после хода начинается асинхронная перезагрузка. Следующий шаг агента
// приходит ВО ВРЕМЯ неё: воркер отвечает кадром
//
//	code 2: requested n_ctx=16384 exceeds the per-slot window=8192
//
// балансер уходит в auto-reload, стрим закрывается БЕЗ терминатора, и клиент
// видит пустой ответ (в живом прогоне — 68–86 с ожидания и пустая строка).
// Для агента это неотличимо от «модель ничего не ответила»: он повторяет ход —
// снаружи «зацикливание», только причина теперь в перезагрузке окна.
//
// ЧТО ДЕЛАЕМ. Если на этом бэкенде ПРЯМО СЕЙЧАС идёт перезагрузка окна этой
// модели — не отправляем запрос воркеру, который меняет окно: ждём окончания
// (ограниченно), затем приводим num_ctx к ФАКТИЧЕСКОМУ окну слота и только
// тогда идём в воркер. Ожидание ограничено таймаутом запроса и константой
// ниже; по таймауту запрос обслуживается как раньше (воркер сам скажет, чего
// ему не хватает) — но уже с корректным окном в теле.
//
// ЧЕГО НЕ ДЕЛАЕМ. Не перезагружаем модель под запросом (R271/R301) и не
// притворяемся, что окно выросло: числа берём из метрик воркера после ожидания.
package balancer

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// streamReloadWaitR795 — сколько максимум ждём чужую перезагрузку окна.
//
// 120 с: перезагрузка 9B-модели на 16k занимает десятки секунд, таймаут самого
// запроса по умолчанию больше. Ждать дольше нельзя: клиент (агент) отвалится по
// своему таймауту, и мы получим ту же петлю повторов, только с другой причиной.
const streamReloadWaitR795 = 120 * time.Second

// requestModelNameR795 — имя модели из тела запроса (без полного разбора).
//
// Оба формата кладут имя в одно поле `model`; полный разбор здесь не нужен и
// был бы дороже на каждый запрос.
func requestModelNameR795(body []byte) string {
	if len(body) == 0 {
		return ""
	}
	var v struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return ""
	}
	return strings.TrimSpace(v.Model)
}

// waitForPendingReloadR795 — дождаться чужой перезагрузки окна и привести тело
// к фактическому окну слота. Возвращает тело для дальнейшей отправки.
//
// Вызывается ДО подготовки upstream-запроса: тело, собранное prepare, уже не
// пересобрать, поэтому патч обязан случиться здесь.
func (p *Proxy) waitForPendingReloadR795(backendID string, body []byte) []byte {
	if p == nil || p.nctxReload == nil || backendID == "" || len(body) == 0 {
		return body
	}
	model := requestModelNameR795(body)
	if model == "" {
		return body
	}
	start := time.Now()
	if !p.nctxReload.IsReloadPending(backendID, model) {
		return body
	}
	err := p.nctxReload.WaitReloadDone(backendID, model, streamReloadWaitR795)
	loaded := p.loadedPerSeqNCtx(backendID, model)
	if logger.Get() != nil {
		fields := []interface{}{
			"backend", backendID, "model", model,
			"waited_ms", time.Since(start).Milliseconds(),
			"loaded_per_seq_n_ctx", loaded,
			"requested_n_ctx", ExtractNumCtxFromBody(body),
			"meaning", "запрос пришёл во время перезагрузки окна: ждём её окончания, а не отдаём кадр n_ctx-ошибки",
		}
		if err != nil {
			fields = append(fields, "wait_error", err.Error())
			logger.Get().Warnw("R795: перезагрузка окна не завершилась за отведённое время — обслуживаем с фактическим окном", fields...)
		} else {
			logger.Get().Infow("R795: дождались перезагрузки окна перед запросом", fields...)
		}
	}
	return body
}

// clampNumCtxToLoadedR795 — привести тела upstream-запроса к ФАКТИЧЕСКОМУ окну слота.
//
// ЗАЧЕМ. Живой прогон r811: балансер уже считал заявку на 16384 исполненной
// (кэш/координатор опережали воркер), запрос уходил без правки и получал кадр
// n_ctx-ошибки вместо ответа. Перед отправкой сверяемся с метриками воркера:
// num_ctx больше фактического per-slot окна — урезаем до него (политика
// R83/R301: обслужить загруженным окном, рост — в фоне).
//
// ПОЧЕМУ ЗДЕСЬ, А НЕ ДО PREPARE. Решение «клиент просит больше — поставь рост в
// очередь» (R664/R679) принимается в preflight по ИСХОДНОМУ телу. Если урезать
// тело раньше, preflight увидит «окно не нужно» и заявка на рост потеряется
// (это ловит TestR679_GrowthWaitsForCurrentTurn). Поэтому правим оба тела
// (клиентское и переведённое) уже ПОСЛЕ preflight, прямо перед запросом.
func (p *Proxy) clampNumCtxToLoadedR795(c *upstreamCall) {
	if p == nil || c == nil {
		return
	}
	loaded := p.loadedPerSeqNCtx(c.backendID, c.modelFromCtx)
	if loaded <= 0 {
		return
	}
	clamped := false
	for _, body := range []*[]byte{&c.bodyBuf, &c.translatedBody} {
		if body == nil || len(*body) == 0 {
			continue
		}
		requested := ExtractNumCtxFromBody(*body)
		if requested <= 0 || requested <= loaded {
			continue
		}
		if patched := patchNumCtxInBody(*body, loaded); patched != nil {
			*body = patched
			clamped = true
		}
	}
	if clamped && logger.Get() != nil {
		logger.Get().Infow("R795: num_ctx урезан до фактического окна слота перед отправкой",
			"backend", c.backendID, "model", c.modelFromCtx,
			"loaded_per_seq_n_ctx", loaded,
			"meaning", "кэш балансера мог опережать воркер: воркер должен получить окно, которое у него реально загружено")
	}
}

// discardResponseWriterR795 — приёмник для HTTP-ответа, который писать некуда.
//
// ЗАЧЕМ. При n_ctx-ошибке внутри УЖЕ открытого стрима решение о перезагрузке
// считает handleNCtxReload — и пишет статус/тело HTTP-ответа. На открытом
// стриме это склейка кадров и отсутствие терминатора (живой дефект выше).
// Переиспользуем решатель как есть, но его HTTP-запись гасим: клиенту уходит
// нормальный терминальный кадр, а решение/числа остаются в логе и в журнале.
type discardResponseWriterR795 struct{}

func (discardResponseWriterR795) Header() http.Header { return http.Header{} }
func (discardResponseWriterR795) WriteHeader(int)     {}
func (discardResponseWriterR795) Write(b []byte) (int, error) {
	return len(b), nil
}

// emitNCtxErrorFrameR795 — терминальный кадр-ошибка для уже открытого стрима.
//
// Формат — родной для поверхности: Ollama (`/api/chat` — message, `/api/generate`
// — response) с done:true, done_reason:error и текстом причины. Без этого кадра
// клиент получает обрыв без терминатора: агент считает, что модель ответила
// пустотой, и повторяет ход — снаружи это «зацикливание».
func (st *llamaCppStreamState) emitNCtxErrorFrameR795(message string) {
	if st == nil || st.doneEmitted || st.modelFromCtx == nil {
		return
	}
	st.doneEmitted = true
	frame := map[string]interface{}{
		"model":       *st.modelFromCtx,
		"created_at":  time.Now().UTC().Format(time.RFC3339),
		"done":        true,
		"done_reason": "error",
		"error":       message,
	}
	if st.originalPath == "/api/generate" {
		frame["response"] = ""
	} else {
		frame["message"] = map[string]interface{}{"role": "assistant", "content": ""}
	}
	raw, err := json.Marshal(frame)
	if err != nil {
		return
	}
	_, _ = st.writeClientLine(raw)
}
