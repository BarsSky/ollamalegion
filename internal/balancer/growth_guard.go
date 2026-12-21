// growth_guard.go — R299 (2026-10-29): «нужно больше окна, а вырасти
// сейчас нельзя» решается ДО preflight, а отказ говорит правду числами.
//
// ЖИВОЙ ДЕФЕКТ (стенд 793db393). Запрос с num_ctx больше загруженного окна при
// чужом активном стриме:
//
//   - простоял 88.2 с ВНУТРИ preflight (RunPreflight пытался вырастить окно,
//     которого вырастить нельзя, пока идёт стрим),
//   - и только потом получил 503 телом старого формата:
//     {"error":"...","decision":"async_reload","retry_after_seconds":30},
//   - в тексте стояло `active streams=0`.
//
// Два урока, и оба стали кодом ниже.
//
//  1. Решение известно ДО сетевого preflight. Окно меньше нужного + стрим идёт
//     (или перезагрузка уже в процессе) = ждать нечего: guard R271 всё равно
//     отложит перезагрузку. Поэтому проверка стоит на ВХОДЕ обоих preflight-путей
//     (раунтер → runInferencePreflight, транспорт → preflightNCtxReloadIfNeeded),
//     а не после того, как первый уже потратил полторы минуты.
//
//  2. Числа в отказе должны быть правдой. `active streams=0` рядом с «reload in
//     progress» — не «стримов нет», а «на момент замера учёт был пуст»: запрос,
//     который сам ждёт в preflight, стримом ещё не зарегистрирован
//     (beginClientStreamR271 вызывается ПОСЛЕ admission). Поэтому в теле отказа
//     теперь два независимых поля: activeStreams (живой счётчик, максимум из
//     учёта по бэкенду и по модели) и reloadPending (идёт ли перезагрузка).
//     Ноль стримов при reloadPending=true — честная картина, а не «никто не
//     мешает».
package balancer

import (
	"context"
	"net/http"
)

// growthBlockersR288 — кто мешает росту окна прямо сейчас.
//
// active — максимум из учёта по бэкенду и по модели. Почему максимум, а не
// сумма и не одно число: учёт по модели ведётся по ключу (бэкенд+имя модели),
// и при расхождении имени (алиас против загруженного имени) он может не увидеть
// стрим, который видит учёт по бэкенду. Отказ с заниженным числом оператор
// читает как ошибку балансера, поэтому берём наибольшее из двух наблюдений.
func growthBlockersR288(p *Proxy, backendID, model string) (active int, reloadPending bool) {
	if p == nil || backendID == "" {
		return 0, false
	}
	// R1072: growth of model M is blocked by M's own active streams, not by a
	// sibling model N on the same backend. With no model name (legacy callers)
	// keep the conservative backend-wide count.
	if model != "" {
		active = p.activeStreamsOnModel(backendID, model)
	} else {
		active = p.activeStreamsOnBackend(backendID)
	}
	if p.nctxReload != nil {
		reloadPending = p.nctxReload.IsReloadPending(backendID, model)
	}
	return active, reloadPending
}

// growthDeferR299 — вердикт «отвечаем сразу, preflight не запускаем».
//
// Возвращает true только когда оба условия выполнены:
//   - загруженное окно НЕ обслуживает запрос как есть (windowServeAsIsR447:
//     промпт не влезает или клиент попросил окно больше загруженного);
//   - росту сейчас что-то мешает (идут стримы или перезагрузка уже в процессе).
//
// Второе условие обязательно: если не мешает ничего, preflight ОБЯЗАН попробовать
// вырастить окно — иначе мы отказывали бы запросу, который сами же могли
// обслужить.
//
// R447 (2026-11-17, вторая половина правила). Первым условием было
// `needed > loaded`, где needed = оценка промпта + БЮДЖЕТ ВЫВОДА. Это ровно то
// сравнение, из которого вырос R447, и оно давало живой отказ
// «needs 184296 tokens … the loaded window is 180224 and cannot grow right now»
// запросу, промпт которого (180200 по оценке, 93962 по факту) влезал в окно.
// Теперь условие одно на все пути — windowServeAsIsR447.
func (p *Proxy) growthDeferR299(backendID, model string, body []byte, path string) (
	shouldDefer bool, estimated, loaded, needed, active int, reloadPending bool,
) {
	if p == nil || backendID == "" || len(body) == 0 {
		return false, 0, 0, 0, 0, false
	}
	// R493-12n (этап 3): при едином решении «ждать или нет» отвечает та же
	// функция, что и на остальных путях. Иначе этот вход preflight жил бы по
	// своим правилам — ровно тот дефект, из которого выросли «два мозга».
	if windowUnifiedDecisionR493() {
		if d, ok := p.windowDecisionForR493(backendID, model, body, path, false); ok {
			logWindowDecisionR493("growth-defer", backendID, model, path, d)
			return d.Kind == windowDeferR493, d.Estimated, d.Loaded, d.Needed, d.Active, d.ReloadPending
		}
	}
	meta := p.extractRequestMeta(body, path)
	if meta == nil {
		return false, 0, 0, 0, 0, false
	}
	// Числа считаются ТЕМ ЖЕ правилом, что и в остальных отказах
	// (needed = max(оценка промпта + бюджет, явно запрошенное окно)).
	estimated, loaded, needed = p.contextGrowthNumbers(backendID, model, body, path)
	if needed <= 0 || loaded <= 0 {
		return false, estimated, loaded, 0, 0, false
	}
	// R447 (2026-11-17): «нужен рост» ≠ «можно отказать».
	//
	// ЖИВОЙ ДЕФЕКТ → ПРАВИЛО → СЛЕДСТВИЕ. Здесь стояло `needed <= loaded` →
	// «не вмешиваемся», а выше — отказ при занятости: запрос с загруженным окном
	// 180224 и оценкой промпта 180200 (needed = 184296) получал 503 «cannot grow
	// right now (active streams=1)», хотя промпт влезал и воркер обслужил бы его
	// укороченным ответом. Правило одно на все пути — windowServeAsIsR447:
	// отказываем (ждём), только если загруженное окно НЕ обслуживает запрос как
	// есть. Следствие: такой запрос идёт дальше и обслуживается, а решение
	// «расти» остаётся за growthNeedR447 (оно про другое — про запас под ответ).
	if served, _ := windowServeAsIsR447(estimated, loaded, meta.RequestedNCtxOverride); served {
		return false, estimated, loaded, needed, 0, false
	}
	// R664 (2026-11-20) ШАГ B: «данные не влезают, окна клиент не заявил» —
	// решение НЕ зависит от занятости. Окно без заявки не вырастет ни сейчас, ни
	// через минуту (основание роста — только заявка, R83/R68), поэтому откладывать
	// нечего: пусть preflight ответит 413 с числами. Прежнее поведение отдавало
	// такому запросу 503 «подождите» на занятом узле и 413 на свободном — один и
	// тот же вход получал разные ответы в зависимости от чужого трафика.
	if action, _ := growthActionForR664(estimated, loaded, meta.RequestedNCtxOverride); action == growthRefuseR664 {
		return false, estimated, loaded, needed, 0, false
	}
	active, reloadPending = growthBlockersR288(p, backendID, model)
	if active == 0 && !reloadPending {
		// Рост возможен — пусть preflight попробует.
		return false, estimated, loaded, needed, 0, false
	}
	return true, estimated, loaded, needed, active, reloadPending
}

// writePreflightDeferredR299 — единое тело отказа preflight-путей.
//
// Заменяет два «самописных» тела старого формата
// (`{"decision":"async_reload","retry_after_seconds":30}`) в потоковом и
// нестриминговом транспорте. Причина одна на все пути:
// deferredReason=context_growth_pending (R291 формат), а поля — те самые числа,
// которых не хватало оператору: requiredTokens / loadedWindowTokens /
// activeStreams / reloadPending.
//
// msg (текст прежнего отказа) остаётся в теле как `error` — клиенты, которые
// показывали его пользователю, не теряют текст.
func writePreflightDeferredR299(w http.ResponseWriter, p *Proxy, backendID, model string,
	body []byte, path, msg string, retryAfter int) {
	writePreflightDeferredR299Ctx(w, p, nil, backendID, model, body, path, msg, retryAfter)
}

// writePreflightDeferredR299Ctx — то же тело, но с числами СНИМКА из контекста
// запроса (R447, см. growth_numbers_ctx.go).
//
// Зачем отдельная точка входа: тело и текст отказа обязаны описывать одно
// состояние мира. Когда числа пересчитываются здесь, между вердиктом и ответом
// успевает пройти перезагрузка модели — и в теле появляется загруженное окно,
// которого ещё нет, а в тексте остаётся прежнее.
//
// ctx == nil (или снимка нет) — прежнее поведение: считаем сами.
func writePreflightDeferredR299Ctx(w http.ResponseWriter, p *Proxy, ctx context.Context,
	backendID, model string, body []byte, path, msg string, retryAfter int) {
	snap, hasSnap := growthNumbersFromCtxR447(ctx)
	estimated, loaded, needed := 0, 0, 0
	active, reloadPending := 0, false
	if hasSnap {
		estimated, loaded, needed = snap.Estimated, snap.Loaded, snap.Needed
		active, reloadPending = snap.Active, snap.ReloadPending
		if snap.RetryAfterSec > 0 {
			retryAfter = snap.RetryAfterSec
		}
	} else {
		estimated, loaded, needed = p.contextGrowthNumbers(backendID, model, body, path)
		active, reloadPending = growthBlockersR288(p, backendID, model)
	}
	extra := map[string]interface{}{
		"reloadPending": reloadPending,
		"activeStreams": active,
		"hint":          "raise the model context window (WebUI → model card) or shorten the history",
	}
	if msg != "" {
		extra["error"] = msg
	}
	if needed > 0 {
		extra["requiredTokens"] = needed
	}
	if loaded > 0 {
		extra["loadedWindowTokens"] = loaded
	}
	if estimated > 0 {
		extra["estimatedPromptTokens"] = estimated
	}
	writeDeferredJSON(w, deferredBodyR291{
		DeferredReason: "context_growth_pending",
		Model:          model,
		RetryAfterSec:  retryAfter,
		Extra:          extra,
	})
}
