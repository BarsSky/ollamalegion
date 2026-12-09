//go:build !llama_stub

// chat_parse.go - R867 (2026-12-09): Go-обёртка структурного разбора ответа.
//
// См. c/bridge/csrc/chat_parse.cpp: chat-шаблон модели через auto-parser
// llama.cpp строит PEG-парсер, common_chat_session отдаёт content,
// reasoning_content и tool_calls. Воркер использует эти поля напрямую и больше
// не угадывает границы каналов текстовыми маркерами.
package bridge

/*
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import (
	"encoding/json"
	"fmt"
	"unsafe"
)

// ChatParseToolCall - один вызов инструмента из структурного парсера.
type ChatParseToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ChatParseChunk - результат одного feed/finish.
//
// Content и ReasoningContent накопленные: вызывающий не склеивает их сам.
// ContentDelta и ReasoningContentDelta - прирост с предыдущего вызова.
type ChatParseChunk struct {
	Content          string              `json:"content"`
	ReasoningContent string              `json:"reasoning_content"`
	ContentDelta     string              `json:"content_delta"`
	ReasoningDelta   string              `json:"reasoning_content_delta"`
	ToolCalls        []ChatParseToolCall `json:"tool_calls"`
	ToolCallDelta    *ChatParseToolCall  `json:"tool_call_delta"`
	Done             bool                `json:"done"`
}

// ChatParseSession - сессия разбора на один запрос.
type ChatParseSession struct {
	handle unsafe.Pointer
	closed bool
}

// NewChatParseSession - открыть сессию разбора для набора сообщений и tools.
//
// format - common_chat_format llama.cpp (0 = CONTENT_ONLY): по нему видно,
// распознал ли auto-parser reasoning/tool-format этой модели.
func (m *ModelHandle) NewChatParseSession(
	chatTemplateOverride string,
	toolsJSON string,
	messages []ChatMessage,
	enableThinking bool,
	addGenerationPrompt bool,
) (*ChatParseSession, int, error) {
	if m == nil || m.ptr == nil {
		return nil, 0, fmt.Errorf("model handle is nil")
	}
	if len(messages) == 0 {
		return nil, 0, fmt.Errorf("no messages")
	}

	cMsgs := make([]C.struct_CBridgeChatMessage, len(messages))
	var toFree []unsafe.Pointer
	freeAll := func() {
		for _, p := range toFree {
			C.free(p)
		}
	}
	defer freeAll()

	for i, msg := range messages {
		role := C.CString(msg.Role)
		content := C.CString(msg.Content)
		toFree = append(toFree, unsafe.Pointer(role), unsafe.Pointer(content))
		cMsgs[i].role = role
		cMsgs[i].content = content
		if msg.ToolCallID != "" {
			id := C.CString(msg.ToolCallID)
			toFree = append(toFree, unsafe.Pointer(id))
			cMsgs[i].tool_call_id = id
		}
		if len(msg.ToolCalls) > 0 {
			if encoded, err := json.Marshal(toolCallsJSONShape(msg.ToolCalls)); err == nil {
				tc := C.CString(string(encoded))
				toFree = append(toFree, unsafe.Pointer(tc))
				cMsgs[i].tool_calls_json = tc
			}
		}
	}

	var cOverride *C.char
	if chatTemplateOverride != "" {
		cOverride = C.CString(chatTemplateOverride)
		toFree = append(toFree, unsafe.Pointer(cOverride))
	}
	var cTools *C.char
	if toolsJSON != "" {
		cTools = C.CString(toolsJSON)
		toFree = append(toFree, unsafe.Pointer(cTools))
	}

	var format C.int32_t
	handle := C.bridge_chat_parse_session_create(
		unsafe.Pointer(m.ptr),
		cOverride,
		cTools,
		&cMsgs[0],
		C.int32_t(len(cMsgs)),
		C.bool(enableThinking),
		C.bool(addGenerationPrompt),
		&format,
	)
	if handle == nil {
		return nil, 0, fmt.Errorf("chat parse session: no template or invalid input")
	}
	return &ChatParseSession{handle: handle}, int(format), nil
}

// Feed - передать очередной кусок текста (delta) или закрыть ход.
func (s *ChatParseSession) Feed(chunk string, isFinal bool) (ChatParseChunk, error) {
	var out ChatParseChunk
	if s == nil || s.handle == nil || s.closed {
		return out, fmt.Errorf("chat parse session is closed")
	}
	cChunk := C.CString(chunk)
	defer C.free(unsafe.Pointer(cChunk))

	const maxBufSize = 8 * 1024 * 1024
	bufSize := 256 * 1024
	buf := (*C.char)(C.malloc(C.size_t(bufSize)))
	if buf == nil {
		return out, fmt.Errorf("malloc %d failed", bufSize)
	}
	defer func() {
		if buf != nil {
			C.free(unsafe.Pointer(buf))
		}
	}()

	for {
		ret := C.bridge_chat_parse_session_feed(
			s.handle, cChunk, C.int32_t(len(chunk)), C.bool(isFinal), buf, C.int32_t(bufSize))
		if ret >= 0 {
			if err := json.Unmarshal([]byte(C.GoStringN(buf, ret)), &out); err != nil {
				return out, fmt.Errorf("parse feed json: %w", err)
			}
			if isFinal {
				s.closed = true
			}
			return out, nil
		}
		switch int(ret) {
		case -4:
			if bufSize >= maxBufSize {
				return out, fmt.Errorf("feed output overflow (>%d bytes)", maxBufSize)
			}
			bufSize *= 2
			nb := (*C.char)(C.realloc(unsafe.Pointer(buf), C.size_t(bufSize)))
			if nb == nil {
				return out, fmt.Errorf("realloc %d failed", bufSize)
			}
			buf = nb
		case -5:
			s.closed = true
			return out, fmt.Errorf("chat parse session already finished")
		default:
			return out, fmt.Errorf("bridge_chat_parse_session_feed failed: %d", ret)
		}
	}
}

// Info - метаданные сессии: generation prompt, GBNF грамматика вызовов,
// маркер открытия размышлений, закрывающие маркеры, наличие шаблона, а также
// возможности шаблона (supportsToolCalls, reasoningModeled).
//
// supportsToolCalls == false означает: шаблон не описывает структурные вызовы,
// PEG-парсер их не увидит, и воркер обязан остаться на прежнем текстовом разборе
// (иначе эвристика вызов не найдёт и ход потеряет инструмент). reasoningModeled
// == false при включённых размышлениях означает то же самое для reasoning_content.
func (s *ChatParseSession) Info() (generationPrompt string, grammar string, thinkingStart string, thinkingEnds []string, hasTemplate, supportsToolCalls, reasoningModeled bool, err error) {
	if s == nil || s.handle == nil || s.closed {
		return "", "", "", nil, false, false, false, fmt.Errorf("chat parse session is closed")
	}
	const strBuf = 64 * 1024
	gpBuf := (*C.char)(C.malloc(strBuf))
	gBuf := (*C.char)(C.malloc(strBuf))
	tsBuf := (*C.char)(C.malloc(strBuf))
	teBuf := (*C.char)(C.malloc(8 * 1024))
	if gpBuf == nil || gBuf == nil || tsBuf == nil || teBuf == nil {
		if gpBuf != nil {
			C.free(unsafe.Pointer(gpBuf))
		}
		if gBuf != nil {
			C.free(unsafe.Pointer(gBuf))
		}
		if tsBuf != nil {
			C.free(unsafe.Pointer(tsBuf))
		}
		if teBuf != nil {
			C.free(unsafe.Pointer(teBuf))
		}
		return "", "", "", nil, false, false, false, fmt.Errorf("malloc failed")
	}
	defer C.free(unsafe.Pointer(gpBuf))
	defer C.free(unsafe.Pointer(gBuf))
	defer C.free(unsafe.Pointer(tsBuf))
	defer C.free(unsafe.Pointer(teBuf))

	var cHas C.bool
	var cTools C.bool
	var cReasoning C.bool
	ret := C.bridge_chat_parse_session_info(
		s.handle,
		gpBuf, strBuf,
		gBuf, strBuf,
		tsBuf, strBuf,
		teBuf, 8*1024,
		&cHas,
		&cTools,
		&cReasoning,
	)
	if ret < 0 {
		return "", "", "", nil, false, false, false, fmt.Errorf("bridge_chat_parse_session_info failed: %d", ret)
	}
	generationPrompt = C.GoString(gpBuf)
	grammar = C.GoString(gBuf)
	thinkingStart = C.GoString(tsBuf)
	if endsJSON := C.GoString(teBuf); endsJSON != "" {
		_ = json.Unmarshal([]byte(endsJSON), &thinkingEnds)
	}
	return generationPrompt, grammar, thinkingStart, thinkingEnds, bool(cHas), bool(cTools), bool(cReasoning), nil
}

// Close - освободить сессию разбора.
func (s *ChatParseSession) Close() {
	if s == nil || s.handle == nil {
		return
	}
	C.bridge_chat_parse_session_free(s.handle)
	s.handle = nil
	s.closed = true
}
