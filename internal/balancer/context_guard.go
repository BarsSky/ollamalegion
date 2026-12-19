// context_guard.go — R765: строгая проверка соответствия контекста клиента и модели.
//
// ЗАЧЕМ. Владелец проекта: «про разрывы проблему с повтором надо подробнее
// разобрать … необходимо корректно актуализировать контекст как у клиента так и у
// модели … ввести аккуратную проверку соответствия и актуальности» + решение
// «включаем самый строгий подход с фиксированием причины … оставив только форс
// мажорные ситуации».
//
// КАКОЙ ДЕФЕКТ ЭТО ЛОВИТ. Клиент (Cline/DSH) не дождался ответа и повторил ход —
// иногда тем же телом (тогда повторная генерация даёт тот же смысл, R758), а иногда
// с ИЗМЕНЁННОЙ историей: он дописал свой вариант ответа ассистента, потерял
// результат инструмента или обрезал историю под окно. Модель в этот момент видит
// ДРУГУЮ историю, чем та, из которой получился её прошлый ответ, и «тихо»
// продолжает чужой контекст. Внешне это выглядит как «модель отвечает не то» —
// и по логам не видно, что дело в расхождении, а не в модели.
//
// ЧТО ПРОВЕРЯЕТСЯ. Журнал ходов: для каждой (сессия, модель) помним ПОСЛЕДНИЙ
// выданный ответ — отпечатки и длины content/tool_calls, отпечаток последнего
// пользовательского сообщения и идентификатор хода. На новом запросе сравниваем
// то, что клиент прислал в истории, с тем, что мы реально отдали.
//
// ПРИЧИНЫ (машинные коды, они же в журнале и в ответе):
//
//	same_turn_replay    — тот же ход, тот же ответ: идемпотентный повтор (R758), не отказ;
//	assistant_modified  — клиент прислал ДРУГОЙ ответ ассистента за тот же ход;
//	assistant_missing   — ход был, ответа в истории клиента нет (история обрезана);
//	foreign_assistant   — в истории есть ответ ассистента, которого мы не выдавали;
//	tool_result_mismatch — результат инструмента без нашего вызова инструмента;
//	no_prior_turn       — первый ход сессии: сверять не с чем (не отказ);
//	state_unknown       — балансер перезапускался/запись не сделана: сверять не с чем.
//
// ПОЛИТИКА (LB_CONTEXT_GUARD):
//
//	strict   — ПО УМОЛЧАНИЮ: расхождение с ДОКАЗАННОЙ причиной → 409 с числами;
//	warn     — то же, но только запись в журнал и лог, запрос обслуживается;
//	off      — проверка выключена (пишется только счётчик обращений).
//
// ЧЕГО ЗДЕСЬ НЕТ И БЫТЬ НЕ МОЖЕТ: текста клиента. Только отпечатки, длины, роли и
// коды (R761). Журнал попадает в /api/v1/diag/summary и в архив диагностики.
package balancer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

// Политики проверки.
const (
	ContextGuardStrict = "strict"
	ContextGuardWarn   = "warn"
	ContextGuardOff    = "off"
)

// Коды причин расхождения (машинные).
const (
	ctxReasonSameTurnReplay     = "same_turn_replay"
	ctxReasonAssistantModified  = "assistant_modified"
	ctxReasonAssistantMissing   = "assistant_missing"
	ctxReasonForeignAssistant   = "foreign_assistant"
	ctxReasonToolResultMismatch = "tool_result_mismatch"
	ctxReasonNoPriorTurn        = "no_prior_turn"
	ctxReasonStateUnknown       = "state_unknown"
	ctxReasonTruncated          = "context_truncated"
	// R785: результат инструмента есть, а вызова в журнале НЕТ, хотя он есть в
	// истории самого клиента (мы не записали tool_calls стримингового хода). Это
	// НЕ расхождение контекста и НЕ повод для 409 — только факт для диагностики.
	ctxReasonToolCallsUnrecorded = "tool_calls_unrecorded"
)

// contextGuardAcceptHeader — форс-мажорный обход.
//
// Требует ЯВНОГО идентификатора хода: «принять что угодно» одной галочкой
// означало бы, что обход включат навсегда и забудут. Значение — turn_id из ответа
// 409; принятие записывается в журнал с этим идентификатором (аудит).
const contextGuardAcceptHeader = "X-Context-Divergence-Accept"

// contextGuardTTL — сколько живёт запись хода. 30 минут: дольше живого
// агентского хода, короче любого разумного «вернулся к диалогу через час» (там
// сверять уже нечего — состояние всё равно state_unknown).
const contextGuardTTL = 30 * time.Minute

// contextGuardMaxEntries — предел записей (сессия × модель).
const contextGuardMaxEntries = 512

// contextGuardPolicy — действующая политика из окружения.
func contextGuardPolicy() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("LB_CONTEXT_GUARD"))) {
	case ContextGuardOff:
		return ContextGuardOff
	case ContextGuardWarn:
		return ContextGuardWarn
	case "", ContextGuardStrict:
		return ContextGuardStrict
	default:
		// Неизвестное значение — строгий режим: политика не должна «размываться»
		// опечаткой в .env (см. решение владельца проекта).
		return ContextGuardStrict
	}
}

// contextTurn — что мы помним о последнем выданном ответе.
type contextTurn struct {
	At            time.Time
	TurnID        string
	SessionKey    string
	Model         string
	UserHash      string
	AssistantHash string
	AssistantLen  int
	ToolCallHash  string
	ToolNames     string
	HadTools      bool
	Done          bool
}

var (
	contextGuardMu   sync.Mutex
	contextGuardBook = map[string]contextTurn{}
)

// contextGuardKey — ключ записи: сессия + модель. Смену модели не сверяем: у другой
// модели своя история.
func contextGuardKey(sessionKey, model string) string {
	return sessionKey + "\x00" + strings.ToLower(strings.TrimSpace(model))
}

func contextHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// rawHasToolCallsR785 — есть ли у сообщения ассистента непустой список tool_calls.
//
// Обе поверхности кладут вызовы в одно поле `tool_calls`: OpenAI — массив
// {id,type,function}, Ollama — массив {function:{name,arguments}}. Формат внутри
// не важен: нужен сам факт «клиент считает, что вызов был».
func rawHasToolCallsR785(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return false
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err == nil {
		return len(arr) > 0
	}
	// Объект/строка: считаем, что вызов есть — форма нестандартная, но поле не пустое.
	return trimmed != "{}" && trimmed != `""`
}

// contextGuardTurnID — идентификатор хода: отпечаток (сессия + модель + путь +
// тело запроса). Тот же приём, что в R758: повтор тела даёт тот же ход.
func contextGuardTurnID(sessionKey, model, path string, body []byte) string {
	h := sha256.New()
	for _, part := range []string{sessionKey, model, path} {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	_, _ = h.Write(body)
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// ctxMessageR765 — минимальное представление сообщения истории.
type ctxMessageR765 struct {
	Role    string
	Content string
	// ToolCallID — id вызова, на который отвечает роль tool (OpenAI: tool_call_id).
	ToolCallID string
	// HadToolCalls — у сообщения ассистента есть tool_calls (OpenAI и Ollama
	// кладут их в одноимённое поле). Нужен, чтобы отличить «клиент прислал
	// результат вызова, которого не было» от «мы не записали вызов в журнал»:
	// во втором случае история клиента САМА СЕБЯ связывает, и отказ 409 был бы
	// ложным (живой дефект R785: 73 таких отказа за 3.5 часа, каждый — повтор
	// хода клиентом и «зацикливание» снаружи).
	HadToolCalls bool
}

// ctxHistoryR765 — то, что нужно от истории клиента.
type ctxHistoryR765 struct {
	LastUserHash  string
	LastAssistant *ctxMessageR765
	LastTool      *ctxMessageR765
	AssistantSeen bool
	Messages      int
	// R794: последнее сообщение — результат инструмента? Только тогда вопрос
	// «результат без вызова» имеет смысл. Раньше проверялось «в истории ЕСТЬ
	// tool-сообщение», и нормальный агентский ход, который уже завершился ответом
	// модели после инструмента, получал 409 (живой прогон: ход 1 = инструмент →
	// результат → пустой/обычный ответ; ход 2 = новый вопрос → 409, и агент
	// повторял ход). Отказ обязан срабатывать на ПОСЛЕДНЕМ сообщении истории, а не
	// на любом tool-сообщении в ней.
	LastMessageIsTool bool
}

// parseContextHistoryR765 — разобрать messages[] из тела запроса.
//
// Поддержаны обе поверхности: OpenAI (/v1/chat/completions, role/content/tool_calls)
// и Ollama (/api/chat, message.content). Разбор НЕ падает на неожиданной форме:
// не разобрали — значит state_unknown, а не отказ.
func parseContextHistoryR765(body []byte) (ctxHistoryR765, bool) {
	var doc struct {
		Messages []struct {
			Role       string          `json:"role"`
			Content    json.RawMessage `json:"content"`
			ToolCallID string          `json:"tool_call_id"`
			ToolCalls  json.RawMessage `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.Messages) == 0 {
		return ctxHistoryR765{}, false
	}
	out := ctxHistoryR765{Messages: len(doc.Messages)}
	for _, m := range doc.Messages {
		text := rawContentTextR765(m.Content)
		role := strings.ToLower(strings.TrimSpace(m.Role))
		// R794: роль последнего сообщения важнее содержимого — пустой результат
		// инструмента (нет stdout) тоже результат.
		out.LastMessageIsTool = role == "tool" || role == "function"
		switch role {
		case "user":
			if text != "" {
				out.LastUserHash = contextHash(text)
			}
		case "assistant":
			out.AssistantSeen = true
			out.LastAssistant = &ctxMessageR765{
				Role:         "assistant",
				Content:      text,
				HadToolCalls: rawHasToolCallsR785(m.ToolCalls),
			}
		case "tool", "function":
			out.LastTool = &ctxMessageR765{Role: "tool", Content: text, ToolCallID: m.ToolCallID}
		}
	}
	return out, true
}

// rawContentTextR765 — текст сообщения: строка или массив частей (OpenAI multimodal).
func rawContentTextR765(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var sb strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				sb.WriteString(p.Text)
			}
		}
		return sb.String()
	}
	return ""
}

// contextGuardVerdictR765 — результат проверки.
type contextGuardVerdictR765 struct {
	// Refuse — запрос надо отклонить (только в strict и только с доказанной причиной).
	Refuse bool
	// Reason — машинный код причины.
	Reason string
	// TurnID — идентификатор хода (нужен для форс-мажорного обхода).
	TurnID string
	// Detail — короткая машинная подробность (для лога и ответа).
	Detail string
	// AcceptedBy — чем принят обход (пусто — не применялся).
	AcceptedBy string
	// Checked — сверка вообще выполнялась (false — нет данных).
	Checked bool
}

// checkContextGuardR765 — единственная функция решения.
//
// Чистая относительно сети: ничего не пишет клиенту и не ходит наружу, поэтому её
// поведение проверяется golden-тестами без прокси.
func checkContextGuardR765(sessionKey, model, path string, body []byte, acceptTurnID string) contextGuardVerdictR765 {
	hist, ok := parseContextHistoryR765(body)
	if !ok || sessionKey == "" {
		return contextGuardVerdictR765{Reason: ctxReasonNoPriorTurn}
	}
	turnID := contextGuardTurnID(sessionKey, model, path, body)
	verdict := contextGuardVerdictR765{TurnID: turnID}

	contextGuardMu.Lock()
	entry, had := contextGuardBook[contextGuardKey(sessionKey, model)]
	contextGuardMu.Unlock()

	if !had || entry.TurnID == "" {
		// Сверять не с чем: первая встреча этой сессии (или балансер перезапускался).
		verdict.Reason = ctxReasonStateUnknown
		if !hist.AssistantSeen {
			verdict.Reason = ctxReasonNoPriorTurn
		}
		verdict.AcceptedBy = acceptTurnID
		return verdict
	}

	// Тот же ход повторно: тело совпало — это идемпотентный повтор (R758), не
	// расхождение. Ответ может быть другим (генерация не детерминирована), но
	// контекст у модели тот же.
	if entry.TurnID == turnID {
		verdict.Checked = true
		verdict.Reason = ctxReasonSameTurnReplay
		return verdict
	}

	verdict.Checked = true

	// Клиент продолжает ход результатом инструмента, а вызова инструмента мы не
	// выдавали: результат относится к «чужому» контексту.
	//
	// R794: решаем ТОЛЬКО по последнему сообщению истории. «В истории есть
	// tool-сообщение» — не то же самое: у агента нормальный ход выглядит как
	// user → assistant(tool_calls) → tool → assistant(ответ), и следующий вопрос
	// клиента после такого хода историю не портит. До правки на этом месте
	// стояла проверка «LastTool != nil», и она отказывала уже завершённому ходу:
	// живой прогон длинной сессии (2026-11-27) дал 409 `tool_result_without_call`
	// на 2-м ходе — клиент повторял ход, снаружи это «зацикливание».
	if hist.LastTool != nil && hist.LastMessageIsTool && !entry.HadTools {
		// R785: если история САМОГО клиента связывает результат с вызовом
		// (у последнего сообщения ассистента есть tool_calls), то расхождения нет:
		// это наш журнал не записал вызовы стримингового хода. Отказ 409 здесь
		// заставлял клиента повторять ход — снаружи это и выглядело зацикливанием
		// (живой архив: 73 отказа tool_result_mismatch + R758 «клиент повторяет
		// тот же запрос» repeated=36 подряд).
		if hist.LastAssistant != nil && hist.LastAssistant.HadToolCalls {
			verdict.Reason = ctxReasonToolCallsUnrecorded
			verdict.Detail = ctxDetailR765("tool_calls_unrecorded_in_journal", entry, hist)
			logger.Get().Infow("R785: результат инструмента без записи вызова в журнале — отказ не нужен",
				"model", model, "path", path, "detail", verdict.Detail)
			return verdict
		}
		verdict.Reason = ctxReasonToolResultMismatch
		verdict.Detail = ctxDetailR765("tool_result_without_call", entry, hist)
		return refuseIfStrictR765(verdict, acceptTurnID, entry)
	}

	// Тот же последний вопрос клиента, но иной ответ ассистента: он правил ответ
	// модели перед повтором.
	if entry.UserHash != "" && hist.LastUserHash == entry.UserHash && hist.LastAssistant != nil {
		if got := contextHash(hist.LastAssistant.Content); got != entry.AssistantHash {
			verdict.Reason = ctxReasonAssistantModified
			verdict.Detail = ctxDetailR765("assistant_hash_mismatch", entry, hist)
			// R864 (2026-12-08): агентский ход не отклоняем.
			//
			// Живой архив A10: ровно этот отказ (409, expected=…/0 got=…/130)
			// заставлял агента пересобирать историю и повторять ход — снаружи
			// это выглядело как «логический повтор». Причина расхождения —
			// клиент дописал/переписал СВОЙ ответ ассистента (tool-call-эхо), а
			// не подменил контекст модели: tool-результаты и ходы ниже сверяются
			// отдельно (tool_result_mismatch / tool_calls_unrecorded).
			// Поэтому для ходов с инструментами расхождение assistant-hash —
			// warn-событие, а не отказ; строгий отказ остаётся для прозы.
			if entry.HadTools || hist.LastAssistant.HadToolCalls {
				logger.Get().Warnw("R864: assistant-сообщение изменено на агентском ходу — обслуживаем без 409 (тело истории проверяется отдельно)",
					"model", model, "path", path, "detail", verdict.Detail)
				verdict.Refuse = false
				verdict.AcceptedBy = "agent_tools_r864"
				return verdict
			}
			// R909: предыдущий ответ модели был пустым (Qwen4/Cline вернул
			// length без content). Клиент добавил свой assistant-текст при
			// повторе/nudge — сверять и защищать здесь нечего. Без этой ветки
			// каждый nudge получал 409 assistant_modified и до воркера не доходил.
			if entry.AssistantLen == 0 && strings.TrimSpace(hist.LastAssistant.Content) != "" {
				logger.Get().Warnw("R909: предыдущий ответ модели пуст — клиент дописал assistant при повторе, обслуживаем без 409",
					"model", model, "path", path, "detail", verdict.Detail)
				verdict.Refuse = false
				verdict.AcceptedBy = "empty_assistant_r909"
				return verdict
			}
			return refuseIfStrictR765(verdict, acceptTurnID, entry)
		}
	}

	// Ход был с инструментами, а в истории клиента ответа/результата нет — история
	// обрезана (частая причина: клиент «влезал» в окно, выкидывая середину).
	if entry.HadTools && hist.LastTool == nil && entry.ToolCallHash != "" {
		verdict.Reason = ctxReasonAssistantMissing
		verdict.Detail = ctxDetailR765("tool_call_missing_from_history", entry, hist)
		return refuseIfStrictR765(verdict, acceptTurnID, entry)
	}

	// Всё сходится: сверка выполнена, расхождения нет.
	verdict.Reason = ""
	return verdict
}

// refuseIfStrictR765 — применить политику: отказ только в strict и только с
// доказанной причиной; принятие по заголовку фиксируется как форс-мажор.
func refuseIfStrictR765(v contextGuardVerdictR765, acceptTurnID string, entry contextTurn) contextGuardVerdictR765 {
	if acceptTurnID != "" && (acceptTurnID == entry.TurnID || acceptTurnID == v.TurnID) {
		// Форс-мажор: оператор/клиент ЯВНО принял расхождение, назвав ход.
		v.AcceptedBy = acceptTurnID
		v.Refuse = false
		return v
	}
	if acceptTurnID != "" {
		// Заголовок есть, но ход другой: принятие не подтверждено.
		v.Detail = "accept_header_for_other_turn"
	}
	v.Refuse = contextGuardPolicy() == ContextGuardStrict
	return v
}

// ctxDetailR765 — короткая машинная подробность: ожидаемое против полученного.
func ctxDetailR765(kind string, entry contextTurn, hist ctxHistoryR765) string {
	var sb strings.Builder
	sb.WriteString(kind)
	sb.WriteString(" expected_assistant=")
	sb.WriteString(entry.AssistantHash)
	sb.WriteString("/")
	sb.WriteString(strconv.Itoa(entry.AssistantLen))
	if hist.LastAssistant != nil {
		sb.WriteString(" got_assistant=")
		sb.WriteString(contextHash(hist.LastAssistant.Content))
		sb.WriteString("/")
		sb.WriteString(strconv.Itoa(len(hist.LastAssistant.Content)))
	} else {
		sb.WriteString(" got_assistant=missing")
	}
	sb.WriteString(" expected_message=")
	sb.WriteString(entry.UserHash)
	sb.WriteString(" got_message=")
	sb.WriteString(hist.LastUserHash)
	return sb.String()
}

// recordContextTurnR765 — запомнить выданный ответ.
//
// Вызывается ПОСЛЕ успешного ответа (или в начале генерации для same_turn_replay).
// Пустой отпечаток ответа допустим: запись всё равно нужна, чтобы отличать
// «сверять не с чем» от «сверяли и сошлось».
func recordContextTurnR765(sessionKey, model, path string, body []byte,
	assistantContent, toolCallsJSON string, done bool) {
	if sessionKey == "" {
		return
	}
	hist, _ := parseContextHistoryR765(body)
	names := toolNamesFromJSONR765(toolCallsJSON)
	entry := contextTurn{
		At:            time.Now(),
		TurnID:        contextGuardTurnID(sessionKey, model, path, body),
		SessionKey:    sessionKey,
		Model:         strings.ToLower(strings.TrimSpace(model)),
		UserHash:      hist.LastUserHash,
		AssistantHash: contextHash(assistantContent),
		AssistantLen:  len(assistantContent),
		HadTools:      strings.TrimSpace(toolCallsJSON) != "",
		Done:          done,
	}
	if entry.HadTools {
		entry.ToolCallHash = contextHash(toolCallsJSON)
		entry.ToolNames = names
	}
	key := contextGuardKey(sessionKey, model)
	contextGuardMu.Lock()
	contextGuardBook[key] = entry
	if len(contextGuardBook) > contextGuardMaxEntries {
		pruneContextBookLockedR765(time.Now())
	}
	contextGuardMu.Unlock()
}

// toolNamesFromJSONR765 — имена вызовов из JSON tool_calls (без текста аргументов).
func toolNamesFromJSONR765(toolCallsJSON string) string {
	if strings.TrimSpace(toolCallsJSON) == "" {
		return ""
	}
	var calls []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(toolCallsJSON), &calls); err != nil {
		return ""
	}
	names := make([]string, 0, len(calls))
	for _, c := range calls {
		if c.Function.Name != "" {
			names = append(names, c.Function.Name)
		} else if c.Name != "" {
			names = append(names, c.Name)
		}
	}
	return strings.Join(names, ",")
}

// pruneContextBookLockedR765 — убрать просроченные и, если их нет, самые старые.
func pruneContextBookLockedR765(now time.Time) {
	for k, e := range contextGuardBook {
		if now.Sub(e.At) > contextGuardTTL {
			delete(contextGuardBook, k)
		}
	}
	if len(contextGuardBook) <= contextGuardMaxEntries {
		return
	}
	// Всё ещё много — удаляем самые старые (журнал диагностики, не хранилище).
	type kv struct {
		key string
		at  time.Time
	}
	all := make([]kv, 0, len(contextGuardBook))
	for k, e := range contextGuardBook {
		all = append(all, kv{k, e.At})
	}
	for i := 0; i < len(all); i++ {
		for j := i + 1; j < len(all); j++ {
			if all[j].at.Before(all[i].at) {
				all[i], all[j] = all[j], all[i]
			}
		}
	}
	for i := 0; i < len(all)-contextGuardMaxEntries; i++ {
		delete(contextGuardBook, all[i].key)
	}
}

// ResetContextGuardR765 — очистить журнал ходов (тесты и ручная диагностика).
func ResetContextGuardR765() {
	contextGuardMu.Lock()
	contextGuardBook = map[string]contextTurn{}
	contextGuardMu.Unlock()
}

// contextGuardStatsR765 — счётчики по кодам (то, что видно в диагностике).
type contextGuardStatsR765 struct {
	Policy   string         `json:"policy"`
	Entries  int            `json:"entries"`
	Checked  int            `json:"checked"`
	Refused  int            `json:"refused"`
	Accepted int            `json:"accepted"`
	ByReason map[string]int `json:"by_reason"`
}

var (
	contextGuardStatsMu      sync.Mutex
	contextGuardCountersR765 = contextGuardStatsR765{ByReason: map[string]int{}}
)

// noteContextGuardR765 — учесть результат проверки (по одному разу на запрос).
func noteContextGuardR765(v contextGuardVerdictR765) {
	contextGuardStatsMu.Lock()
	if v.Checked {
		contextGuardCountersR765.Checked++
	}
	if v.Refuse {
		contextGuardCountersR765.Refused++
	}
	if v.AcceptedBy != "" {
		contextGuardCountersR765.Accepted++
	}
	if v.Reason != "" {
		contextGuardCountersR765.ByReason[v.Reason]++
	}
	contextGuardStatsMu.Unlock()
}

// ContextGuardFieldsR765 — блок для /api/v1/diag/summary и архива.
func ContextGuardFieldsR765() map[string]interface{} {
	contextGuardStatsMu.Lock()
	counters := contextGuardStatsR765{
		Policy:   contextGuardPolicy(),
		Checked:  contextGuardCountersR765.Checked,
		Refused:  contextGuardCountersR765.Refused,
		Accepted: contextGuardCountersR765.Accepted,
		ByReason: map[string]int{},
	}
	for k, v := range contextGuardCountersR765.ByReason {
		counters.ByReason[k] = v
	}
	contextGuardStatsMu.Unlock()

	contextGuardMu.Lock()
	counters.Entries = len(contextGuardBook)
	contextGuardMu.Unlock()

	return map[string]interface{}{
		"policy":    counters.Policy,
		"entries":   counters.Entries,
		"checked":   counters.Checked,
		"refused":   counters.Refused,
		"accepted":  counters.Accepted,
		"by_reason": counters.ByReason,
		"reason_codes": []string{
			ctxReasonSameTurnReplay, ctxReasonAssistantModified, ctxReasonAssistantMissing,
			ctxReasonForeignAssistant, ctxReasonToolResultMismatch, ctxReasonToolCallsUnrecorded, ctxReasonNoPriorTurn,
			ctxReasonStateUnknown, ctxReasonTruncated,
		},
		"override_header": contextGuardAcceptHeader,
		"note": "строгая сверка контекста клиента и модели (R765): отказ только при ДОКАЗАННОМ " +
			"расхождении и только в strict; форс-мажор — заголовок с turn_id из ответа 409. " +
			"Текста клиента в журнале нет (R761)",
	}
}

// contextGuardRefusalBodyR765 — тело 409: числа, причина и способ осознанно принять.
func contextGuardRefusalBodyR765(model string, v contextGuardVerdictR765) map[string]interface{} {
	return map[string]interface{}{
		"error": map[string]interface{}{
			"type":    "context_divergence",
			"message": "контекст клиента расходится с контекстом модели; запрос не отправлен",
			"code":    v.Reason,
			"model":   model,
			"turn_id": v.TurnID,
			"detail":  v.Detail,
			"accept_header": map[string]interface{}{
				"name":  contextGuardAcceptHeader,
				"value": v.TurnID,
				"note":  "форс-мажор: принять расхождение для ЭТОГО хода (записывается в журнал)",
			},
			"hint": "повторите запрос с историей, которую выдала модель (или примите расхождение заголовком)",
		},
	}
}

// logContextGuardR765 — одна строка в лог (без текста клиента).
func logContextGuardR765(v contextGuardVerdictR765, sessionKey, model, backendID, path string) {
	l := logger.Get()
	if l == nil || v.Reason == "" || v.Reason == ctxReasonSameTurnReplay || v.Reason == ctxReasonNoPriorTurn {
		return
	}
	fields := []interface{}{
		"session", sessionKey, "model", model, "backend", backendID, "path", path,
		"reason", v.Reason, "turn_id", v.TurnID, "detail", v.Detail,
		"policy", contextGuardPolicy(), "refused", v.Refuse,
	}
	if v.AcceptedBy != "" {
		fields = append(fields, "accepted_by", v.AcceptedBy)
		l.Warnw("R765: расхождение контекста ПРИНЯТО (форс-мажор)", fields...)
		return
	}
	if v.Refuse {
		l.Warnw("R765: контекст расходится — запрос отклонён (409)", fields...)
		return
	}
	l.Warnw("R765: контекст расходится — запрос обслужен (политика warn)", fields...)
}

// guardContextBeforeForwardR765 — точка вызова из транспорта.
//
// true — можно продолжать; false — ответ клиенту уже отправлен (409).
func (p *Proxy) guardContextBeforeForwardR765(w http.ResponseWriter, r *http.Request,
	backendID, model string, body []byte) bool {
	if contextGuardPolicy() == ContextGuardOff {
		return true
	}
	// R914: если контекст-оптимизатор уже сократил исходящее тело, сверка и
	// журнал всё равно идут по ИСХОДНОЙ истории клиента. Иначе сессия с
	// conv-hash/session key могла бы сменить ключ, а последний ход — выглядеть
	// изменённым (ложный 409/потеря state_unknown).
	body = contextOptOriginalBodyR914(r, body)
	sessionKey := RequestSessionKey(r, body)
	accept := strings.TrimSpace(r.Header.Get(contextGuardAcceptHeader))
	v := checkContextGuardR765(sessionKey, model, r.URL.Path, body, accept)
	noteContextGuardR765(v)
	logContextGuardR765(v, sessionKey, model, backendID, r.URL.Path)

	// Запись хода в журнал сразу: даже если генерация оборвётся, сверка следующего
	// запроса должна знать, что этот ход был (иначе «state_unknown» навсегда).
	recordContextTurnR765(sessionKey, model, r.URL.Path, body, "", "", false)

	if !v.Refuse {
		return true
	}
	bodyJSON, err := json.Marshal(contextGuardRefusalBodyR765(model, v))
	if err != nil {
		return true // отказ не должен превращаться в 500 из-за сериализации
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Context-Divergence", v.Reason)
	if v.TurnID != "" {
		w.Header().Set("X-Context-Turn-Id", v.TurnID)
	}
	w.WriteHeader(http.StatusConflict)
	_, _ = w.Write(bodyJSON)
	return false
}

// noteContextResponseR765 — запомнить выданный ответ (non-stream путь: тело целиком).
func (p *Proxy) noteContextResponseR765(r *http.Request, model string, body []byte, respBody []byte) {
	if contextGuardPolicy() == ContextGuardOff || len(respBody) == 0 {
		return
	}
	body = contextOptOriginalBodyR914(r, body)
	content, calls := parseAssistantFromResponseR765(respBody)
	recordContextTurnR765(RequestSessionKey(r, body), model, r.URL.Path, body, content, calls, true)
}

// parseAssistantFromResponseR765 — content и tool_calls из ответа (OpenAI или Ollama).
func parseAssistantFromResponseR765(respBody []byte) (content, toolCalls string) {
	var doc struct {
		Choices []struct {
			Message struct {
				Content   json.RawMessage `json:"content"`
				ToolCalls json.RawMessage `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Message struct {
			Content   string          `json:"content"`
			ToolCalls json.RawMessage `json:"tool_calls"`
		} `json:"message"`
	}
	if err := json.Unmarshal(respBody, &doc); err != nil {
		return "", ""
	}
	if len(doc.Choices) > 0 {
		return rawContentTextR765(doc.Choices[0].Message.Content), string(doc.Choices[0].Message.ToolCalls)
	}
	return doc.Message.Content, string(doc.Message.ToolCalls)
}

// noteContextResponseFromStreamR765 — запомнить ВИДИМЫЙ ответ, отданный стримом.
//
// Берём accumulatedPlainContent — то, что балансер реально переслал клиенту как
// контент (R279: включая придержанный хвост). Для /v1/chat/completions этот
// аккумулятор заполняется переводчиком кадров, поэтому одна функция покрывает обе
// поверхности. Вызовы инструментов из стрима отдельно не разбираем: запись получит
// HadTools=false, и следующий запрос с результатом инструмента даст
// tool_result_mismatch — это КОРРЕКТНО: если клиент присылает результат вызова,
// которого балансер не видел, сверять его не с чем, и случай обязан быть виден в
// журнале, а не считаться нормой.
func (st *llamaCppStreamState) noteContextResponseFromStreamR765() {
	if st == nil || contextGuardPolicy() == ContextGuardOff || st.r == nil {
		return
	}
	// R785: ход с инструментами может не иметь ВИДИМОГО текста вовсе (модель
	// ответила только вызовом). Раньше запись в таком случае не делалась, журнал
	// оставался от предыдущего хода — и следующий запрос с результатом инструмента
	// отклонялся стражем. Теперь записываем и его: вызовы — тоже ответ.
	if st.accumulatedPlainContent == "" && st.nativeToolCallsJSON == "" {
		return
	}
	guardBody := contextOptOriginalBodyR914(st.r, st.bodyBuf)
	sessionKey := RequestSessionKey(st.r, guardBody)
	model := modelFromCtxOrEmpty(st)
	recordContextTurnR765(sessionKey, model, st.originalPath, guardBody,
		st.accumulatedPlainContent, st.nativeToolCallsJSON, true)
}

// noteContextAccumulatedR765 — запись хода по СОБРАННОМУ ответу OpenAI-поверхности.
//
// Берём content и tool_calls в том виде, в каком они ушли клиенту (после ремонта
// аргументов R249): сверка следующего запроса идёт по ним, иначе «клиент правил
// ответ» не отличить от «мы сами его переписали».
//
// toolCalls — собранные вызовы; в отпечаток попадает только их JSON без текста
// рассуждений. Текста клиента в журнале нет по построению (R761).
func (p *Proxy) noteContextAccumulatedR765(r *http.Request, model string, body []byte,
	content string, toolCalls []map[string]interface{}) {
	if contextGuardPolicy() == ContextGuardOff || r == nil {
		return
	}
	body = contextOptOriginalBodyR914(r, body)
	callsJSON := ""
	if len(toolCalls) > 0 {
		if raw, err := json.Marshal(toolCalls); err == nil {
			callsJSON = string(raw)
		}
	}
	recordContextTurnR765(RequestSessionKey(r, body), model, r.URL.Path, body, content, callsJSON, true)
}
