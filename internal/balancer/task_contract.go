// task_contract.go — R900/R1053: preserve an explicitly supplied task contract
// during client-side compaction.
//
// R1053 CORRECTION. R900 originally reconstructed the task by scanning Cline
// compaction/summary strings and the first user message. A live Cline run
// showed that a compaction-summary request (tools=0, system+user) was treated
// as a new task, replacing the authoritative goal with
// "Summarize this session for continuation...". Core must not infer task or
// compaction events from message text.
//
// Now only adapter-provided task metadata is accepted (task_context_r1053.go):
// the adapter that understands a concrete protocol decides what is a new task
// and what is a compaction event. Without that metadata this feature is a
// no-op. The model-facing contract is only injected when an explicit
// compaction event arrives.
package balancer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/internal/agentadapter"
	"ollama-loadbalancer/pkg/logger"
)

const (
	taskContractTTLR900        = 2 * time.Hour
	taskContractMaxGoalR900    = 4000
	taskContractMaxClarifyR900 = 6000
	taskContractMaxClarifyN    = 8
)

type taskContractEntryR900 struct {
	Key            string
	Goal           string
	Clarifications []string
	Created        time.Time
	LastSeen       time.Time
}

var taskContractStoreR900 = struct {
	mu sync.Mutex
	m  map[string]*taskContractEntryR900
}{m: make(map[string]*taskContractEntryR900)}

func taskContractModeR900() string {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("LB_TASK_CONTRACT")))
	switch raw {
	case "off", "0", "false", "no":
		return "off"
	case "shadow":
		return "shadow"
	default:
		return "on"
	}
}

// taskContractEnvelopeR900 stores raw messages, so tool_calls, tool_call_id,
// images and other fields survive the JSON rebuild.
type taskContractEnvelopeR900 struct {
	Model    string            `json:"model"`
	Messages []json.RawMessage `json:"messages"`
}

func taskMessageMapR900(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) == nil {
		return m
	}
	return nil
}

func taskMessageRoleR900(raw json.RawMessage) string {
	m := taskMessageMapR900(raw)
	if m == nil {
		return ""
	}
	var s string
	_ = json.Unmarshal(m["role"], &s)
	return strings.TrimSpace(s)
}

func taskMessageTextR900(raw json.RawMessage) string {
	m := taskMessageMapR900(raw)
	if m == nil {
		return ""
	}
	c := m["content"]
	if len(c) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(c, &s) == nil {
		return strings.TrimSpace(s)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(c, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(strings.TrimSpace(p.Text))
			}
		}
		return strings.TrimSpace(b.String())
	}
	return ""
}

func taskMessageWithTextR900(raw json.RawMessage, text string) json.RawMessage {
	m := taskMessageMapR900(raw)
	if m == nil {
		m = make(map[string]json.RawMessage, 2)
		var role, _ = json.Marshal("system")
		m["role"] = role
	}
	content, _ := json.Marshal(text)
	m["content"] = content
	out, _ := json.Marshal(m)
	return out
}

func taskClientKeyR900(r *http.Request, model string) string {
	if r == nil {
		return ""
	}
	ip := strings.TrimSpace(r.Header.Get("X-Real-IP"))
	if ip == "" {
		ip = strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	}
	if ip == "" {
		ip = strings.TrimSpace(r.RemoteAddr)
	}
	if i := strings.LastIndex(ip, ":"); i > 0 && strings.Count(ip, ":") == 1 {
		ip = ip[:i]
	}
	ua := strings.TrimSpace(r.UserAgent())
	if len(ua) > 120 {
		ua = ua[:120]
	}
	sum := sha256.Sum256([]byte(ip + "|" + ua + "|" + strings.TrimSpace(model)))
	return "taskclient:" + hex.EncodeToString(sum[:8])
}

func trimTaskTextR900(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}

// observeTaskContextR1053 stores only explicit adapter metadata. Message text
// is never scanned for task goals, clarifications or compaction markers.
func observeTaskContextR1053(r *http.Request, env *taskContractEnvelopeR900, ctx taskContextR1053) *taskContractEntryR900 {
	if env == nil {
		return nil
	}
	taskID := strings.TrimSpace(ctx.TaskID)
	key := ""
	if taskID != "" {
		key = "task:" + taskID
	} else {
		key = taskClientKeyR900(r, env.Model)
	}
	if key == "" {
		return nil
	}
	now := time.Now().UTC()
	goal := trimTaskTextR900(ctx.Goal, taskContractMaxGoalR900)

	taskContractStoreR900.mu.Lock()
	defer taskContractStoreR900.mu.Unlock()
	for k, e := range taskContractStoreR900.m {
		if now.Sub(e.LastSeen) > taskContractTTLR900 {
			delete(taskContractStoreR900.m, k)
		}
	}
	e := taskContractStoreR900.m[key]
	if e == nil {
		if goal == "" {
			// No explicit goal and no existing entry: nothing to store.
			return nil
		}
		e = &taskContractEntryR900{Key: key, Created: now, Goal: goal}
		taskContractStoreR900.m[key] = e
	} else if ctx.NewTask {
		e.Goal = goal
		e.Clarifications = nil
		if goal == "" {
			delete(taskContractStoreR900.m, key)
			return nil
		}
	} else if goal != "" && e.Goal == "" {
		e.Goal = goal
	}
	e.LastSeen = now

	for _, c := range ctx.Clarifications {
		c = trimTaskTextR900(c, taskContractMaxClarifyR900)
		if c == "" || c == e.Goal {
			continue
		}
		if len(e.Clarifications) > 0 && e.Clarifications[len(e.Clarifications)-1] == c {
			continue
		}
		e.Clarifications = append(e.Clarifications, c)
		if len(e.Clarifications) > taskContractMaxClarifyN {
			e.Clarifications = e.Clarifications[len(e.Clarifications)-taskContractMaxClarifyN:]
		}
	}
	if e.Goal == "" {
		return nil
	}
	return e
}

// applyTaskContractR900 injects the stored contract only when the adapter
// explicitly marks this request as a compaction event. Without explicit
// adapter metadata the request body is returned unchanged.
func applyTaskContractR900(r *http.Request, body []byte) ([]byte, bool) {
	mode := taskContractModeR900()
	if mode == "off" || len(body) == 0 {
		return body, false
	}
	// Adapters translate client-specific task/compaction events into explicit
	// metadata. Core itself never interprets message wording.
	r = agentadapter.AnnotateRequest(r, body)
	ctx, hasMetadata := taskContextFromRequestR1053(r)
	if !hasMetadata {
		return body, false
	}

	// Keep the whole request object as raw fields: marshaling a narrow struct
	// would silently drop tools/options/stream/tool_calls and break the request.
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil || len(top) == 0 {
		return body, false
	}
	var env taskContractEnvelopeR900
	if err := json.Unmarshal(top["messages"], &env.Messages); err != nil || len(env.Messages) == 0 {
		return body, false
	}
	_ = json.Unmarshal(top["model"], &env.Model)

	e := observeTaskContextR1053(r, &env, ctx)
	if e == nil || e.Goal == "" || !ctx.Compaction {
		return body, false
	}

	contract := "<TASK CONTRACT — authoritative>\n" +
		"Original request: " + e.Goal + "\n"
	if len(e.Clarifications) > 0 {
		contract += "User clarifications (newest last):\n"
		for _, c := range e.Clarifications {
			contract += "- " + c + "\n"
		}
	}
	contract += "The action summary below is NOT the task. Do not replace this goal with it. " +
		"If the summary only lists files/commands, continue from this contract and state the next concrete step.\n" +
		"</TASK CONTRACT>"
	if mode == "shadow" {
		logger.Get().Infow("R1053: task contract would be injected (explicit adapter metadata)",
			"task_key", e.Key, "goal_chars", len(e.Goal),
			"clarifications", len(e.Clarifications))
		return body, false
	}

	added := false
	for i := range env.Messages {
		if !strings.EqualFold(taskMessageRoleR900(env.Messages[i]), "system") {
			continue
		}
		old := taskMessageTextR900(env.Messages[i])
		if old == "" {
			env.Messages[i] = taskMessageWithTextR900(env.Messages[i], contract)
		} else {
			env.Messages[i] = taskMessageWithTextR900(env.Messages[i], old+"\n\n"+contract)
		}
		added = true
		break
	}
	if !added {
		env.Messages = append([]json.RawMessage{
			taskMessageWithTextR900(json.RawMessage(`{"role":"system"}`), contract),
		}, env.Messages...)
	}
	top["messages"], _ = json.Marshal(env.Messages)
	out, err := json.Marshal(top)
	if err != nil {
		return body, false
	}
	logger.Get().Infow("R1053: task contract injected from explicit adapter metadata",
		"task_key", e.Key, "goal_chars", len(e.Goal),
		"clarifications", len(e.Clarifications), "body_bytes_before", len(body), "body_bytes_after", len(out))
	return out, true
}
