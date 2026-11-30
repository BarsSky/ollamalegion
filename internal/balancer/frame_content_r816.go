// frame_content_r816.go — R816 (2026-11-30): «данные пришли» и «пошёл текст» —
// разные события.
//
// ЖИВОЙ ДЕФЕКТ (ASTRA-I9, 10:59–11:21, ×14 за час). Воркер присылал первый кадр
// сразу и короткий (131 байт: model/created_at, без содержания), дальше шёл
// prefill промпта на 65k токенов при 13/32 слоёв на GPU. Сторож тишины считал
// поток «начатым», применял порог середины стрима (300 с) и рвал ЖИВУЮ
// генерацию: балансер писал `prefill=false, bytes_forwarded=131`, воркер получал
// `context canceled` и печатал `stream broken … tokens_sent=0`, клиент — обрыв
// вместо (пусть медленного) ответа.
//
// Отсюда правило: пока в кадре нет СОДЕРЖАНИЯ, тишина — это prefill, и её
// ограничивает отдельный (по умолчанию выключенный) порог.
package balancer

import "bytes"

// frameContentMarkersR816 — признаки содержательного кадра в NDJSON/SSE payload.
//
// Проверка намеренно грубая и быстрая (стрим — горячий путь): она отвечает
// только на вопрос «ЕСТЬ ли в кадре текст/рассуждение/инструменты», а не
// разбирает контракт. Ложное «содержание» здесь безопаснее обратного: оно
// возвращает прежнее поведение сторожа (порог середины стрима), то есть не
// создаёт новой дыры.
var frameContentMarkersR816 = [][]byte{
	[]byte(`"content":"`),    // Ollama NDJSON и OpenAI delta: текст ответа
	[]byte(`"thinking":"`),   // рассуждение (R757)
	[]byte(`"tool_calls":[`), // инструменты
	[]byte(`"tool_call":{`),  // одиночный вызов инструмента
}

// frameHasContentR816 — есть ли в кадре содержание (а не только метаданные).
//
// Пустые значения (`"content":""`) содержанием НЕ считаются: именно так выглядит
// первый кадр Ollama-NDJSON, из-за которого сторож и ошибался.
func frameHasContentR816(line []byte) bool {
	if len(line) == 0 {
		return false
	}
	for _, marker := range frameContentMarkersR816 {
		searchFrom := 0
		for {
			idx := bytes.Index(line[searchFrom:], marker)
			if idx < 0 {
				break
			}
			at := searchFrom + idx
			if valueFollowsMarkerR816(line[at+len(marker):]) {
				return true
			}
			searchFrom = at + len(marker)
		}
	}
	return false
}

// valueFollowsMarkerR816 — идёт ли после маркера непустое значение.
func valueFollowsMarkerR816(rest []byte) bool {
	for _, b := range rest {
		switch b {
		case '"', '}', ']', ',', ' ', '\t', '\r', '\n':
			return false
		}
		return true
	}
	return false
}
