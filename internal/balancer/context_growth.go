// context_growth.go — R288 (2026-10-29): запрос, которому нужно БОЛЬШЕЕ
// окно, не должен молча стоять в admission-очереди 900 секунд.
//
// ЖИВОЙ ДЕФЕКТ (стенд r282). Модель загружена с окном 8192. Клиент попросил
// `num_ctx=32768` во время чужого стрима: preflight не смог вырастить окно
// (модель занята), и запрос ушёл в admission-очередь с `wait_max_sec=900`.
// Для клиента это ровно «балансер ничего не отвечает»: он ждёт пустоту, хотя
// решение уже известно — окно сейчас не вырастет, ждать бессмысленно.
//
// ЧТО ЗДЕСЬ. Одна проверка ПЕРЕД ожиданием слота: если промпт запроса вместе с
// бюджетом вывода не влезает в окно ОДНОГО СЛОТА, то ожидание слота не поможет
// (cppworker всё равно урежет n_predict или ответит 413). Такому клиенту честно
// говорим «нужно больше контекста, повторите» — 503 + Retry-After, а не тишина.
//
// Чего проверка НЕ делает: не решает, можно ли вырасти (это preflight/reload),
// не трогает слоты и не перезагружает модель. Её единственная задача — не
// ставить в очередь запрос, который в этой очереди заведомо не обслужат.
package balancer

import (
	"net/http"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// defaultOutputBudgetForGrowth — сколько токенов вывода считать «нужными»,
// когда клиент не задал n_predict. Значение совпадает с дефолтом бюджета
// агентского роста окна (LB_AGENT_OUTPUT_RESERVE_TOKENS=4096), чтобы проверка
// и рост окна считали одно и то же: иначе балансер мог бы отказать запросу,
// который сам же и собирался обслужить.
const defaultOutputBudgetForGrowth = 4096

// promptNeedsMoreContext — влезает ли промпт в окно слота.
//
// Чистая функция, чтобы правило было одно и проверялось таблицей:
//
//	loadedPerSeq <= 0                  → false (окно неизвестно: не отказываем)
//	estimated <= 0                    → false (оценки нет: не отказываем)
//	estimated + outputBudget <= window → false (влезает, пусть стоит в очереди)
//	иначе                             → true  (ждать слот бессмысленно)
//
// R447 (2026-11-17): ПРОДАКШН-КОД ЕЁ БОЛЬШЕ НЕ ВЫЗЫВАЕТ — решение об отказе
// принимает windowServeAsIsR447 (тот же вопрос, но без бюджета вывода внутри:
// бюджет — верхняя граница запроса, а не требование модели). Функция оставлена
// как эталон исторического правила для таблицы TestR288_PromptNeedsMoreContext:
// по ней видно, чем прежний порядок проверок отличался от нынешнего.
func promptNeedsMoreContext(estimatedPromptTokens, outputBudget, loadedPerSeq int) bool {
	if loadedPerSeq <= 0 || estimatedPromptTokens <= 0 {
		return false
	}
	if outputBudget < 0 {
		outputBudget = 0
	}
	return estimatedPromptTokens+outputBudget > loadedPerSeq
}

// writeContextGrowthDeferred — понятный отказ вместо 900-секундного молчания.
//
// Код 503 (а не 400/413): запрос КОРРЕКТНЫЙ, просто сейчас окно меньше нужного
// — оператор или следующий запрос после reload'а его обслужит. Retry-After
// говорит, через сколько повторять, поля actual/limit — сколько именно не
// хватает (иначе «увеличьте окно» — совет без числа).
//
// R291 (2026-10-29): формат приведён к ОДНОМУ виду «отложено» (status/deferred/
// deferredReason), общему с ручным reload и n_ctx-preflight. Живой факт: те же
// сценарии отвечали тремя разными телами, и клиент не мог их обработать одним
// правилом.
//
// R299 (2026-10-29): в тело добавлены activeStreams и reloadPending. Живой факт:
// отказ сообщал «active streams=0», хотя перезагрузка шла и запрос ждал именно
// из-за неё. Число стримов и факт перезагрузки — РАЗНЫЕ факты: учёт стримов
// пуст и тогда, когда мешает сама перезагрузка (запрос, ждущий в preflight,
// стримом ещё не зарегистрирован — beginClientStreamR271 вызывается после
// admission). Ноль стримов при reloadPending=true — честная картина.
func writeContextGrowthDeferred(w http.ResponseWriter, model string, needed, loadedPerSeq, activeStreams int, reloadPending bool) {
	writeDeferredJSON(w, deferredBodyR291{
		DeferredReason: "context_growth_pending",
		Model:          model,
		Extra: map[string]interface{}{
			"error":              "context window is smaller than the request needs",
			"requiredTokens":     needed,
			"loadedWindowTokens": loadedPerSeq,
			"activeStreams":      activeStreams,
			"reloadPending":      reloadPending,
			"blocking": []blockingParamR910{
				windowBlockingParamR910(needed, loadedPerSeq, loadedPerSeq),
			},
			"hint": "raise the model context window (WebUI → model card) or shorten the history",
		},
	})
}

// contextGrowthBlocker — решает, надо ли отказать ДО ожидания слота.
//
// Возвращает (true, needed, loaded) если:
//   - у запроса есть оценка промпта,
//   - загруженное окно НЕ обслуживает запрос как есть (windowServeAsIsR447:
//     промпт не влезает или клиент попросил окно больше загруженного),
//   - и рост окна сейчас не может быть выполнен (есть активные стримы на
//     бэкенде — reload отложен guard'ом R271, ждать слот бессмысленно).
//
// R447 (2026-11-17, вторая половина правила): вторым условием было
// `needed > loaded` с бюджетом вывода внутри — то же сравнение, что давало 503
// запросу с оценкой 180200 при окне 180224 (живой дефект, см.
// window_serve_as_is.go). Отказ оправдан только тогда, когда окно не
// обслуживает запрос: такой запрос стоял бы в очереди 900 с, чтобы получить
// отказ воркера.
//
// Если активных стримов нет — не вмешиваемся: preflight/reload может успеть
// вырастить окно, и обычный путь (в т.ч. очередь) должен работать как раньше.
func (p *Proxy) contextGrowthBlocker(backendID, model string, meta *RequestMeta) (bool, int, int) {
	if p == nil || meta == nil || backendID == "" {
		return false, 0, 0
	}
	loaded := p.loadedPerSeqNCtx(backendID, model)
	if loaded <= 0 {
		return false, 0, 0
	}
	budget := agentOutputBudget(meta)
	estimated := meta.EstimatedPromptTokens
	// R330 (2026-10-30): ТА ЖЕ формула, что у вердикта R299/R301 и у текста
	// отказа — neededWindowTokensR330 (max(оценка+бюджет, явно запрошенное окно)).
	//
	// Раньше здесь стояла отдельная запись правила (через promptNeedsMoreContext)
	// с другим порядком проверок: результат совпадал, но правка одного места
	// разводила вердикт с числами в теле отказа — класс дефекта R267.
	// R294 (2026-10-29) по-прежнему в силе: явно запрошенное окно — причина
	// «нужно больше», даже если промпт короткий.
	needed := neededWindowTokensR330(meta)
	if needed == 0 {
		return false, 0, 0
	}
	// R447 (2026-11-17): отказ оправдан только тогда, когда загруженное окно НЕ
	// обслуживает запрос как есть. `needed` при этом остаётся числом для тела
	// отказа: это по-прежнему «сколько токенов нужно, чтобы обслужить целиком»,
	// и оператор видит его рядом с загруженным окном.
	if served, _ := windowServeAsIsR447(estimated, loaded, meta.RequestedNCtxOverride); served {
		return false, needed, loaded
	}
	// Рост возможен только без активных стримов (guard R271): если стримы есть,
	// перезагрузку отложат, а запрос в очереди простоял бы впустую.
	//
	// R297 (2026-10-29): ТАКЖЕ блокируем, если перезагрузка уже идёт. Живой факт:
	// при активном стриме второй запрос ждал 40.9 с и получал 503 с
	// `active streams=0` — счётчик стримов на момент проверки уже обнулился
	// (стрим завершился/не был учтён под этим ключом), а reload был в процессе,
	// поэтому окно вырасти не могло. «Активных стримов нет» ≠ «рост возможен»:
	// возможен он только когда нет ни стримов, ни идущей перезагрузки.
	//
	// R299: сами факты считает growthBlockersR288 — один источник и для этого
	// решения, и для чисел в теле отказа (иначе решение и текст расходились).
	active, reloadPending := growthBlockersR288(p, backendID, model)
	if active == 0 && !reloadPending {
		return false, needed, loaded
	}
	logger.Get().Infow("context growth deferred instead of admission queue (R288)",
		"backend", backendID, "model", model,
		"estimated_prompt_tokens", estimated,
		"requested_by_client", meta.RequestedNCtxOverride,
		"output_budget", budget,
		"needed_tokens", needed, "loaded_window_tokens", loaded,
		"active_streams", active,
		"reload_pending", reloadPending,
		"retry_after_sec", 60)
	return true, needed, loaded
}

// growthBlockedOrServedR869 — реакция хендлеров на заблокированный рост окна.
//
// ЖИВОЙ ДЕФЕКТ (A10-126, остаток). `contextGrowthBlocker` говорит «отказать» и
// при активных стримах, и при УЖЕ ИДУЩЕЙ перезагрузке. Второй случай — не повод
// отказывать: перезагрузка через доли секунды закончится, и этот же запрос можно
// обслужить. Раньше 503 писали сразу, поэтому запрос, пришедший во время роста
// окна (ровно то, что делают второй и третий клиенты агента), отправлял клиента
// повторять — а на повторе он снова попадал в окно роста.
//
// ПОЧЕМУ ЗДЕСЬ, А НЕ В КАЖДОМ ХЕНДЛЕРЕ. Таких мест три
// (llamacpp_handlers_inference.go: /v1/chat/completions, /api/chat, /api/generate),
// и правка «в одном из трёх» в этой серии уже приводила к расхождению поведения
// поверхностей. Одна функция — одно правило.
//
// Возвращает handled=true, если ответ клиенту уже записан (отказ).
func (lr *LlamaCppRouter) growthBlockedOrServedR869(
	w http.ResponseWriter, r *http.Request, backendID, model string, meta *RequestMeta,
) bool {
	if lr == nil || lr.proxy == nil || meta == nil || r == nil {
		return false
	}
	blocked, needed, loaded := lr.proxy.contextGrowthBlocker(backendID, model, meta)
	if !blocked {
		return false
	}
	active, pending := growthBlockersR288(lr.proxy, backendID, model)
	// Мешает ТОЛЬКО идущая перезагрузка — ждём её и обслуживаем тот же запрос
	// (R771). Числа в теле отказа нужны, когда ждать бесполезно (чужие стримы).
	if active == 0 && pending {
		if lr.proxy.waitReloadThenServeR771(r.Context(), backendID, model, needed) {
			logger.Get().Infow("R869: запрос пришёл во время перезагрузки окна — дождались и обслуживаем",
				"backend", backendID, "model", model,
				"needed_tokens", needed, "loaded_before", loaded)
			return false
		}
	}
	// R299: в теле отказа — живые activeStreams и reloadPending (см.
	// growth_guard.go): «active streams=0» без reloadPending читалось оператором
	// как «никто не мешает».
	writeContextGrowthDeferred(w, model, needed, loaded, active, pending)
	return true
}

var _ = time.Second
