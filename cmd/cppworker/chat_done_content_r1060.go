package main

// finalDoneContentAsDeltaR1060 — move a trailing content that would otherwise
// be carried by the final done:true frame into a normal assistant content
// delta when text has already been streamed.
//
// Cline's Ollama provider processes a done chunk as: close text part, then
// process message.content. A non-empty content in done after deltas therefore
// reaches the SDK as text-delta after text-end and fails with
// "text part <id> not found". Emitting the tail as a regular done:false chunk
// before the terminal frame keeps one text stream and is valid Ollama NDJSON.
func finalDoneContentAsDeltaR1060(finalChunk map[string]interface{}, streamedBytes int, emit func(string)) bool {
	if finalChunk == nil || streamedBytes <= 0 || emit == nil {
		return false
	}
	msg, ok := finalChunk["message"].(map[string]interface{})
	if !ok {
		return false
	}
	if tc, ok := msg["tool_calls"]; ok && tc != nil {
		return false
	}
	content, _ := msg["content"].(string)
	if content == "" {
		return false
	}
	for _, part := range splitTerminalContentR482(content, 1024) {
		emit(part)
	}
	msg["content"] = ""
	return true
}
