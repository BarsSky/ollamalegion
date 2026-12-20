// agentprotocol/envelope.go — R1056: canonical request envelope and surface
// adapters (OpenAI Chat, Ollama native, Anthropic Messages).
//
// The canonical envelope preserves client-owned tool definitions and tool
// calls. Adapters only map surface shapes; they do not reinterpret tool
// semantics. This package is intentionally independent of balancer/cppworker
// so it can be used by client adapters and conformance tests.
package agentprotocol

import (
	"encoding/json"
	"errors"
	"strings"
)

type Protocol string

const (
	ProtocolOpenAIChat        Protocol = "openai-chat"
	ProtocolOpenAIResponses   Protocol = "openai-responses"
	ProtocolOllamaNative      Protocol = "ollama-native"
	ProtocolAnthropicMessages Protocol = "anthropic-messages"
)

var ErrUnsupportedProtocol = errors.New("agentprotocol: unsupported protocol")

type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	Raw         json.RawMessage `json:"raw,omitempty"`
}

type ToolCall struct {
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

type Message struct {
	Role       string          `json:"role"`
	Content    string          `json:"content,omitempty"`
	ToolCalls  []ToolCall      `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
	Raw        json.RawMessage `json:"raw,omitempty"`
}

type Request struct {
	Protocol Protocol        `json:"protocol"`
	Model    string          `json:"model"`
	Messages []Message       `json:"messages"`
	Tools    []Tool          `json:"tools,omitempty"`
	Metadata map[string]any  `json:"metadata,omitempty"`
	Raw      json.RawMessage `json:"raw,omitempty"`
}

// ParseRequestBody dispatches to the adapter for the chosen surface.
func ParseRequestBody(protocol Protocol, body []byte) (*Request, error) {
	switch protocol {
	case ProtocolOpenAIChat, ProtocolOllamaNative:
		return parseChatLike(protocol, body)
	case ProtocolOpenAIResponses:
		return parseOpenAIResponses(body)
	case ProtocolAnthropicMessages:
		return parseAnthropicMessages(body)
	default:
		return nil, ErrUnsupportedProtocol
	}
}

type chatWireMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []chatWireCall  `json:"tool_calls"`
	ToolCallID string          `json:"tool_call_id"`
	Name       string          `json:"name"`
}

type chatWireCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type chatWireTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type chatWireRequest struct {
	Model    string            `json:"model"`
	Messages []chatWireMessage `json:"messages"`
	Tools    []chatWireTool    `json:"tools"`
}

func parseChatLike(protocol Protocol, body []byte) (*Request, error) {
	var wire chatWireRequest
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, err
	}
	req := &Request{Protocol: protocol, Model: wire.Model, Raw: append(json.RawMessage(nil), body...)}
	for _, m := range wire.Messages {
		cm := Message{
			Role:       strings.TrimSpace(m.Role),
			Content:    contentText(m.Content),
			ToolCallID: m.ToolCallID,
			Name:       m.Name,
			Raw:        append(json.RawMessage(nil), m.Content...),
		}
		for _, tc := range m.ToolCalls {
			cm.ToolCalls = append(cm.ToolCalls, ToolCall{
				ID:        tc.ID,
				Name:      tc.Function.Name,
				Arguments: append(json.RawMessage(nil), tc.Function.Arguments...),
			})
		}
		req.Messages = append(req.Messages, cm)
	}
	for _, t := range wire.Tools {
		req.Tools = append(req.Tools, Tool{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			InputSchema: append(json.RawMessage(nil), t.Function.Parameters...),
			Raw:         nil,
		})
	}
	return req, nil
}

func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			if (p.Type != "text" && p.Type != "input_text" && p.Type != "output_text") || strings.TrimSpace(p.Text) == "" {
				continue
			}
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString(strings.TrimSpace(p.Text))
		}
		return strings.TrimSpace(b.String())
	}
	return ""
}

// --- OpenAI Responses surface ---

type responsesWireTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
	Function    *struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Parameters  json.RawMessage `json:"parameters"`
	} `json:"function"`
}

type responsesWireInputItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	CallID    string          `json:"call_id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Output    json.RawMessage `json:"output"`
}

type responsesWireRequest struct {
	Model        string              `json:"model"`
	Instructions json.RawMessage     `json:"instructions"`
	Input        json.RawMessage     `json:"input"`
	Tools        []responsesWireTool `json:"tools"`
}

func parseOpenAIResponses(body []byte) (*Request, error) {
	var wire responsesWireRequest
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, err
	}
	req := &Request{Protocol: ProtocolOpenAIResponses, Model: wire.Model, Raw: append(json.RawMessage(nil), body...)}
	if instructions := contentText(wire.Instructions); instructions != "" {
		req.Messages = append(req.Messages, Message{Role: "system", Content: instructions})
	}
	var inputStr string
	if json.Unmarshal(wire.Input, &inputStr) == nil {
		if inputStr != "" {
			req.Messages = append(req.Messages, Message{Role: "user", Content: inputStr})
		}
	} else {
		var items []responsesWireInputItem
		if err := json.Unmarshal(wire.Input, &items); err != nil {
			return nil, err
		}
		for _, item := range items {
			switch item.Type {
			case "function_call":
				req.Messages = append(req.Messages, Message{
					Role: "assistant",
					ToolCalls: []ToolCall{{
						ID:        item.CallID,
						Name:      item.Name,
						Arguments: append(json.RawMessage(nil), item.Arguments...),
					}},
				})
			case "function_call_output":
				req.Messages = append(req.Messages, Message{
					Role:       "tool",
					ToolCallID: item.CallID,
					Content:    contentText(item.Output),
				})
			default:
				role := item.Role
				if role == "" {
					role = "user"
				}
				req.Messages = append(req.Messages, Message{Role: role, Content: contentText(item.Content)})
			}
		}
	}
	for _, t := range wire.Tools {
		if t.Type != "" && t.Type != "function" {
			continue
		}
		tool := Tool{Name: t.Name, Description: t.Description, InputSchema: append(json.RawMessage(nil), t.Parameters...)}
		if t.Function != nil {
			tool.Name = t.Function.Name
			tool.Description = t.Function.Description
			tool.InputSchema = append(json.RawMessage(nil), t.Function.Parameters...)
		}
		if tool.Name != "" {
			req.Tools = append(req.Tools, tool)
		}
	}
	return req, nil
}

// --- Anthropic Messages surface ---

type anthropicWireTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

type anthropicWireMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type anthropicWireRequest struct {
	Model    string                 `json:"model"`
	System   json.RawMessage        `json:"system"`
	Messages []anthropicWireMessage `json:"messages"`
	Tools    []anthropicWireTool    `json:"tools"`
}

func parseAnthropicMessages(body []byte) (*Request, error) {
	var wire anthropicWireRequest
	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, err
	}
	req := &Request{Protocol: ProtocolAnthropicMessages, Model: wire.Model, Raw: append(json.RawMessage(nil), body...)}
	if sys := contentText(wire.System); sys != "" {
		req.Messages = append(req.Messages, Message{Role: "system", Content: sys})
	}
	for _, m := range wire.Messages {
		cm := Message{Role: m.Role}
		var blocks []struct {
			Type      string          `json:"type"`
			Text      string          `json:"text"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Input     json.RawMessage `json:"input"`
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(m.Content, &blocks) == nil {
			var textParts []string
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if strings.TrimSpace(b.Text) != "" {
						textParts = append(textParts, strings.TrimSpace(b.Text))
					}
				case "tool_use":
					cm.ToolCalls = append(cm.ToolCalls, ToolCall{ID: b.ID, Name: b.Name, Arguments: append(json.RawMessage(nil), b.Input...)})
				case "tool_result":
					cm.ToolCallID = b.ToolUseID
					cm.Content = contentText(b.Content)
				}
			}
			if len(textParts) > 0 {
				cm.Content = strings.Join(textParts, "\n")
			}
		} else {
			cm.Content = contentText(m.Content)
		}
		req.Messages = append(req.Messages, cm)
	}
	for _, t := range wire.Tools {
		req.Tools = append(req.Tools, Tool{
			Name:        t.Name,
			Description: t.Description,
			InputSchema: append(json.RawMessage(nil), t.InputSchema...),
		})
	}
	return req, nil
}
