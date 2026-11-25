// openai_tools_stream_hold.go — R764: потоковая отдача на tools-пути
// /v1/chat/completions без утечки разметки вызова в текст ответа.
//
// ЗАЧЕМ. Живая жалоба владельца проекта: «вернулась болезнь по долгой генерации
// без возврата клиенту ответа потоково». На OpenAI-поверхности с tools[]
// (`/v1/chat/completions`) cppworker буферизировал ВЕСЬ ответ и отдавал его одним
// кадром SSE (handlers_openai_chat.go: «Если есть tools — буферизируем полный
// ответ»). На стенде это значит: клиент (Cline, DSH) не получает ни одного байта
// ответа десятки секунд — ровно то же, что R83/v56 починил для /api/chat.
//
// ПОЧЕМУ НЕЛЬЗЯ ПРОСТО СТРИМИТЬ ВСЁ. Модель может ответить разметкой вызова
// (`<|tool_call>…`, ```tool_code, JSON с "function"/"arguments"). Если отдать её
// дельтами как content, клиент покажет вызов текстом, инструмент не сработает, а
// финальный кадр придёт с пустым tool_calls (живые дефекты R106d/R109/R113/R114b).
//
// РЕШЕНИЕ. Тот же приём, что на /api/chat (tools_stream_content.go): держим
// неотправленным окно toolsStreamHoldback байт — самый длинный маркер начала
// вызова физически не успевает уйти клиенту, пока не собран целиком. Как только в
// удерживаемом хвосте видна структура вызова, отдача прекращается: весь остаток
// уходит в разбор tool_calls, а не в content.
//
// Границы (осознанные):
//   - проза ДО вызова уходит клиенту дельтами (это ответ модели, и он полезен);
//   - если ответ НАЧИНАЕТСЯ с JSON/фенса, дельты не отдаются вовсе — такой ответ
//     целиком принадлежит разбору вызова;
//   - рубильник CPPWORKER_TOOLS_STREAM_CONTENT=false возвращает прежнее поведение
//     (один финальный кадр со всем ответом).
package main

// toolsContentHoldR764 — окно удержания видимого контента на tools-пути.
//
// Состояние намеренно минимальное: строка-буфер и признак «структура вызова
// началась». Всё решение принимается по содержимому буфера, без привязки к имени
// модели или архитектуре.
type toolsContentHoldR764 struct {
	// pending — байты, которые ещё не отданы клиенту.
	pending []byte
	// stopped — в выводе началась структура вызова: дельты больше не отдаются.
	stopped bool
	// started — хотя бы один байт уже отдан клиенту. Нужен для правила «ответ
	// начинается с JSON»: оно действует только до первой выдачи.
	started bool
	// droppedCalls — сколько байт удержано из-за разметки вызова. Для сводки хода:
	// именно это число объясняет, почему клиент не увидел «сырой JSON».
	droppedCalls int
}

// admit — добавить дельту контента и получить то, что можно отдать клиенту.
//
// toolsActive=false (у запроса нет tools[]) — отдаём всё: удерживать нечего.
func (h *toolsContentHoldR764) admit(delta string, toolsActive bool) []string {
	if delta == "" {
		return nil
	}
	if h.stopped {
		h.droppedCalls += len(delta)
		return nil
	}
	h.pending = append(h.pending, delta...)
	if !toolsActive {
		out := string(h.pending)
		h.pending = h.pending[:0]
		if out != "" {
			h.started = true
		}
		return []string{out}
	}

	buf := string(h.pending)

	// Ответ НАЧИНАЕТСЯ с JSON или markdown-фенса: это не текст ответа, а вызов.
	// Пока ничего не отдано — прекращаем дельты целиком.
	if !h.started && (toolsStreamStartsWithJSON(buf) || toolsStreamStartsWithFence(buf)) {
		h.stop(len(buf))
		return nil
	}

	// Позиция начала структуры вызова в хвосте: маркер, JSON-структура или
	// JSON-объект с ключами вызова. Каждая проверка смотрит только окно
	// удержания + текущий токен, а не весь буфер (полный проход был бы O(n²)).
	window := len(delta) + toolsStreamHoldback
	if pos, ok := toolsStreamMarkerPos(buf, window); ok {
		return h.cut(pos)
	}
	if pos, ok := toolsStreamJSONStructPos(buf, window); ok {
		return h.cut(pos)
	}
	if pos, ok := toolsStreamJSONCallPos(buf, window); ok {
		return h.cut(pos)
	}

	// Структуры нет — отдаём всё, кроме окна удержания.
	keep := toolsStreamHoldback
	if keep > len(buf) {
		keep = len(buf)
	}
	cut := toolsStreamRuneSafeCut(buf, 0, len(buf)-keep)
	if cut <= 0 {
		return nil
	}
	out := buf[:cut]
	h.pending = append(h.pending[:0], buf[cut:]...)
	h.started = true
	return []string{out}
}

// cut — структура вызова начинается в pos: отдать прозу до неё и прекратить отдачу.
func (h *toolsContentHoldR764) cut(pos int) []string {
	buf := string(h.pending)
	if pos < 0 {
		pos = 0
	}
	if pos > len(buf) {
		pos = len(buf)
	}
	// Границу среза двигаем к началу UTF-8 руны: разрезанная руна в JSON-строке
	// даёт клиенту битый символ.
	pos = toolsStreamRuneSafeCut(buf, 0, pos)
	prose := buf[:pos]
	h.stop(len(buf) - pos)
	if prose == "" {
		return nil
	}
	h.started = true
	return []string{prose}
}

// stop — прекратить отдачу, учтя удержанное.
func (h *toolsContentHoldR764) stop(dropped int) {
	h.stopped = true
	h.droppedCalls += dropped
	h.pending = h.pending[:0]
}

// flush — конец генерации. Отдать остаток можно ТОЛЬКО если структура вызова так
// и не началась: иначе это разметка вызова, и её место — в tool_calls.
func (h *toolsContentHoldR764) flush() []string {
	if h.stopped || len(h.pending) == 0 {
		return nil
	}
	out := string(h.pending)
	h.pending = h.pending[:0]
	h.started = true
	return []string{out}
}

// heldBytes — сколько байт удержано из-за разметки вызова (для сводки хода).
func (h *toolsContentHoldR764) heldBytes() int { return h.droppedCalls }

// suppressed — отдача видимого контента была прекращена из-за разметки вызова.
func (h *toolsContentHoldR764) suppressed() bool { return h.stopped }
