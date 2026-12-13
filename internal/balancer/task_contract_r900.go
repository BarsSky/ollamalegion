// task_contract_r900.go — R900 (2026-12-14): сохранить контракт задачи, когда
// Cline/basic compaction заменил историю журналом действий.
//
// ЖИВОЙ ДЕФЕКТ. Cline 4.1.28 при 413 (prompt 33 101 + output не влезает в
// клиентские 32 768) уходит в basic compaction и присылает:
//
//	[TASK RESUMPTION] ... Earlier context was compacted.
//	Summary of your actions after the request above:
//	Files read: ...
//
// Оригинального запроса и уточнений пользователя в payload уже нет. Любой
// loop-guard видит только следствие, а модель теряет цель.
//
// ЧТО ДЕЛАЕМ. Держим НЕБОЛЬШОЙ task ledger по (client IP + User-Agent + model):
// оригинальный запрос и последние реальные уточнения. При basic compaction
// добавляем в system-сообщение TASK CONTRACT. Это не меняет plan/действия, но
// возвращает модели исходную цель и уточнения.
//
// ГРАНИЦЫ. Память, TTL 2 часа, без записи на диск и без текста в лог. Cline не
// передаёт session id, поэтому ключ — fingerprint клиента; для нескольких
// одновременных задач одного клиента это эвристика. Явный /newtask сбрасывает
// контракт. Модуль выключается LB_TASK_CONTRACT=off/shadow/on.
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

	"ollama-loadbalancer/pkg/logger"
)

const (
	taskContractTTLR900        = 2 * time.Hour
	taskContractMaxGoalR900    = 4000
	taskContractMaxClarifyR900 = 6000
	taskContractMaxClarifyN    = 8
	taskContractMinGoalR900    = 8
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

// taskContractEnvelopeR900 хранит raw messages, чтобы не потерять tool_calls,
// tool_call_id, images и прочие поля при пересборке JSON.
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

func isBasicCompactionTextR900(s string) bool {
	low := strings.ToLower(s)
	return strings.Contains(low, "earlier context was compacted") ||
		strings.Contains(low, "summary of your actions after the request above")
}

func isResumptionTextR900(s string) bool {
	t := strings.TrimSpace(s)
	return strings.HasPrefix(t, "[TASK RESUMPTION]") ||
		strings.HasPrefix(t, "<hook_context") ||
		strings.EqualFold(t, "продолжи") ||
		strings.EqualFold(t, "continue")
}

func isRealUserR900(s string) bool {
	t := strings.TrimSpace(s)
	if len(t) < taskContractMinGoalR900 || isResumptionTextR900(t) || isBasicCompactionTextR900(t) {
		return false
	}
	if strings.HasPrefix(t, "<SYSTEM_NOTICE>") || strings.Contains(t, "</SYSTEM_NOTICE>") {
		return false
	}
	return true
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

// observeTaskContractR900 — обновляет ledger, не меняя body.
func observeTaskContractR900(r *http.Request, env *taskContractEnvelopeR900) *taskContractEntryR900 {
	if env == nil {
		return nil
	}
	key := taskClientKeyR900(r, env.Model)
	if key == "" {
		return nil
	}
	now := time.Now().UTC()
	var realUsers []string
	hasNewTask := false
	for _, raw := range env.Messages {
		if !strings.EqualFold(taskMessageRoleR900(raw), "user") {
			continue
		}
		text := taskMessageTextR900(raw)
		if strings.Contains(strings.ToLower(text), "/newtask") || strings.Contains(strings.ToLower(text), "<new_task>") {
			hasNewTask = true
		}
		if isRealUserR900(text) {
			realUsers = append(realUsers, text)
		}
	}
	taskContractStoreR900.mu.Lock()
	defer taskContractStoreR900.mu.Unlock()
	for k, e := range taskContractStoreR900.m {
		if now.Sub(e.LastSeen) > taskContractTTLR900 {
			delete(taskContractStoreR900.m, k)
		}
	}
	e := taskContractStoreR900.m[key]
	// Новый task Cline приходит как system + один реальный user (без истории).
	// Уточнение приходит внутри уже накопленной истории, поэтому не путается.
	newTaskShape := len(realUsers) > 0 && len(env.Messages) <= 2
	if e == nil || hasNewTask || newTaskShape {
		e = &taskContractEntryR900{Key: key, Created: now}
		taskContractStoreR900.m[key] = e
	}
	e.LastSeen = now
	if e.Goal == "" && len(realUsers) > 0 {
		e.Goal = trimTaskTextR900(realUsers[0], taskContractMaxGoalR900)
		realUsers = realUsers[1:]
	}
	for _, u := range realUsers {
		last := trimTaskTextR900(u, taskContractMaxClarifyR900)
		if last == "" || last == e.Goal {
			continue
		}
		if len(e.Clarifications) > 0 && e.Clarifications[len(e.Clarifications)-1] == last {
			continue
		}
		e.Clarifications = append(e.Clarifications, last)
		if len(e.Clarifications) > taskContractMaxClarifyN {
			e.Clarifications = e.Clarifications[len(e.Clarifications)-taskContractMaxClarifyN:]
		}
	}
	return e
}

// applyTaskContractR900 — возвращает (возможно изменённый) body. При basic
// compaction и наличии ledger добавляет контракт в system-сообщение.
func applyTaskContractR900(r *http.Request, body []byte) ([]byte, bool) {
	mode := taskContractModeR900()
	if mode == "off" || len(body) == 0 {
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
	e := observeTaskContractR900(r, &env)
	if e == nil || e.Goal == "" {
		return body, false
	}
	hasCompaction := false
	for _, raw := range env.Messages {
		if strings.EqualFold(taskMessageRoleR900(raw), "user") && isBasicCompactionTextR900(taskMessageTextR900(raw)) {
			hasCompaction = true
			break
		}
	}
	if !hasCompaction {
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
		logger.Get().Infow("R900: task contract would be injected",
			"client", taskClientKeyR900(r, env.Model), "goal_chars", len(e.Goal),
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
	logger.Get().Infow("R900: task contract injected",
		"client", taskClientKeyR900(r, env.Model), "goal_chars", len(e.Goal),
		"clarifications", len(e.Clarifications), "body_bytes_before", len(body), "body_bytes_after", len(out))
	return out, true
}
