package balancer

// session_identity_dsh_r1122_test.go — R1122 (2026-12-25): у DSH длинный
// system-промпт (~6 КБ в живом логе сессии), а session-id в локальный
// OpenAI-compatible провайдер не передаётся. Балансер различает разговоры по
// conversationFingerprint — «первый system + первый user».
//
// ДЕФЕКТ. Старый fingerprint склеивал части и обрезал ВСЮ строку до 2048
// символов. У DSH system уже больше 2048, поэтому первая задача (user) в хеш
// не попадала: разные дочерние подагенты и вообще разные чаты с одинаковым
// system получали один и тот же conv-хеш. R1122 обязан различать их по первой
// задаче, не вводя DSH-специфичных текстовых эвристик.

import (
	"encoding/json"
	"strings"
	"testing"
)

func r1122DSHBody(system, firstUser string) []byte {
	body := map[string]interface{}{
		"model": "dsh-qwen",
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": firstUser},
		},
	}
	b, _ := json.Marshal(body)
	return b
}

func TestR1122_LongSystemPromptKeepsFirstUserInSessionHash(t *testing.T) {
	// Такой system уже не влезает в старый общий лимит 2048.
	system := strings.Repeat("You are a DSH coding subagent. Follow the protocol and workspace rules. ", 80)
	if len(system) <= conversationFingerprintPartMaxChars {
		t.Fatalf("фикстура не воспроизводит длинный system: %d", len(system))
	}
	f1 := conversationFingerprint(r1122DSHBody(system,
		"Subagent A: implement parser module in internal/parser and run its tests."))
	f2 := conversationFingerprint(r1122DSHBody(system,
		"Subagent B: write the Windows worker runtime runbook and update docs."))
	if f1 == "" || f2 == "" {
		t.Fatalf("fingerprint пуст: f1=%q f2=%q", f1, f2)
	}
	if f1 == f2 {
		t.Fatalf("два разных подагента с длинным system получили один conv-хеш %s — "+
			"user-задача обрезана общим лимитом", f1)
	}
}

func TestR1122_LongSystemPromptKeepsShortFirstUser(t *testing.T) {
	// Первая задача короткая (но >= порога), system длинный. Она всё равно
	// обязана влиять на хеш: «A» и «B» — разные разговоры.
	system := strings.Repeat("Long system instruction block for subagent. ", 80)
	f1 := conversationFingerprint(r1122DSHBody(system, "Implement parser module A now."))
	f2 := conversationFingerprint(r1122DSHBody(system, "Implement parser module B now."))
	if f1 == f2 {
		t.Fatalf("короткая первая user-задача потерялась за длинным system: %s", f1)
	}
}

// TestR1122_LongGeneratePromptStableWhileTailChanges — у Ollama /api/generate
// весь растущий разговор лежит в одном prompt; хвост меняется каждый ход.
// Сессия обязана оставаться той же, иначе клиент теряет привязку к бэкенду.
func TestR1122_LongGeneratePromptStableWhileTailChanges(t *testing.T) {
	prefix := strings.Repeat("Long conversation prefix kept between turns. ", 80)
	if len(prefix) <= conversationFingerprintPartMaxChars {
		t.Fatalf("фикстура недостаточно длинная: %d", len(prefix))
	}
	mk := func(tail string) []byte {
		b, _ := json.Marshal(map[string]interface{}{
			"model": "dsh-qwen", "prompt": prefix + tail,
		})
		return b
	}
	f1 := conversationFingerprint(mk("first assistant answer"))
	f2 := conversationFingerprint(mk("second assistant answer, history grew"))
	if f1 == "" || f2 == "" {
		t.Fatalf("fingerprint пуст: f1=%q f2=%q", f1, f2)
	}
	if f1 != f2 {
		t.Fatalf("растущий prompt сменил сессию (%s != %s) — хвост не должен влиять", f1, f2)
	}
}
