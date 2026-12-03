// history_hygiene_r830_test.go — R830 (2026-12-03): гигиена истории ассистента.
//
// ФИКСТУРЫ — ДОСЛОВНО из живого дампа Cline-сессии 2026-12-03
// (worker-request-last2.json, сообщения 6/8/14/16). Это не «придуманные» строки:
// именно они переигрывались в промпте и учили модель писать тело файла в content.
package main

import (
	"strings"
	"testing"
)

func msgsWithCallsR830(content string, args ...string) []chatMessage {
	calls := make([]ollamaToolCall, 0, len(args))
	for i, a := range args {
		calls = append(calls, ollamaToolCall{
			ID:       "call_" + string(rune('a'+i)),
			Type:     "function",
			Function: ollamaToolCallFunction{Name: "editor", Arguments: []byte(a)},
		})
	}
	return []chatMessage{{Role: "assistant", Content: content, ToolCalls: calls}}
}

// msg 6 живого дампа: content — только хвост "</function>".
func TestR830_PureMarkupFragmentDropped(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "")
	got := historyHygieneR830(msgsWithCallsR830("ion>", `{"commands":["mkdir docker-hub"]}`), "m")
	if got[0].Content != "" {
		t.Fatalf("content = %q, ожидалось пусто (обрывок разметки не является ответом)", got[0].Content)
	}
	if len(got[0].ToolCalls) != 1 {
		t.Fatal("tool_calls потеряны — чистится только content")
	}
}

// msg 8 живого дампа: проза + утёкшее тело YAML + закрывающие теги.
func TestR830_FileBodyTailAfterProseDropped(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "")
	arg := `{"path":"d:/hub/hub-config.yaml","new_text":"# Настройки локального Docker Registry\nregistry:\n  host: registry.docker-hub.local\n\n# Кэширование зависимостей\ncache:\n  enabled: true\n  path: ./cache/dependencies\n  packages_dir: ./packages/offline"}`
	content := "Отлично, структура создана. Теперь создаю конфигурационные файлы.\n\n.io\n  \n# Кэширование зависимостей\ncache:\n  enabled: true\n  path: ./cache/dependencies\n  packages_dir: ./packages/offline\n\n</parameter>\n</function>"
	got := historyHygieneR830(msgsWithCallsR830(content, arg), "m")
	want := "Отлично, структура создана. Теперь создаю конфигурационные файлы."
	if got[0].Content != want {
		t.Fatalf("content = %q, ожидалось %q", got[0].Content, want)
	}
}

// msg 14 живого дампа: проза + хвост значений параметров + <parameter=path>.
func TestR830_ParameterTailCutKeepsProse(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "")
	arg := `{"path":"d:/hub/web-panel/requirements.txt","new_text":"# Веб-панель\nflask>=3.0.0\nrequests>=2.31.0\npython-dotenv>=1.0.0\naiohttp>=3.9.0\njinja2>=3.1.0\nwerkzeug>=3.0.0"}`
	content := "Теперь создаю requirements.txt для веб-панели:\n\n.1.0\nwerkzeug>=3.0.0\n</parameter>\n<parameter=path>\nd:/hub/web-panel/requirements.txt\n</parameter>\n</function>"
	got := historyHygieneR830(msgsWithCallsR830(content, arg), "m")
	if got[0].Content != "Теперь создаю requirements.txt для веб-панели:" {
		t.Fatalf("content = %q, ожидалось только прозу", got[0].Content)
	}
}

// Нормальный ход с вызовом не меняется: ни тегов, ни дублей аргументов.
func TestR830_NormalCallContentUnchanged(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "")
	msgs := msgsWithCallsR830("Теперь создаю Dockerfile для веб-панели:", `{"path":"d:/x/Dockerfile","new_text":"FROM python:3.11-slim\nWORKDIR /app"}`)
	got := historyHygieneR830(msgs, "m")
	if got[0].Content != msgs[0].Content {
		t.Fatalf("нормальный content изменён: %q", got[0].Content)
	}
}

// Ответ БЕЗ вызова инструмента — это настоящий ответ: пример разметки в нём
// законен и не чистится (иначе сломаем документацию/объяснения).
func TestR830_PlainAssistantAnswerWithMarkupKept(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "")
	msgs := []chatMessage{{Role: "assistant", Content: "Формат вызова:\n\n<tool_call>\n<function=editor>\n</function>\n</tool_call>\n\nТак модель просит инструмент."}}
	got := historyHygieneR830(msgs, "m")
	if got[0].Content != msgs[0].Content {
		t.Fatalf("ответ без вызова изменён: %q", got[0].Content)
	}
}

// user/tool/system не трогаем даже при наличии тегов.
func TestR830_NonAssistantUntouched(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "")
	msgs := []chatMessage{
		{Role: "system", Content: "Ты агент. Формат: <tool_call></tool_call>"},
		{Role: "user", Content: "покажи </parameter>"},
		{Role: "tool", Content: "result </function>"},
	}
	got := historyHygieneR830(msgs, "m")
	for i := range msgs {
		if got[i].Content != msgs[i].Content {
			t.Fatalf("сообщение %d изменено: %q", i, got[i].Content)
		}
	}
}

// Входной срез не мутируется: по тем же сообщениям собирается второй промпт
// (handlers_chat.go:511 — повтор без размышлений).
func TestR830_InputNotMutated(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "")
	content := "Теперь создаю файл:\n\n</parameter>\n</function>"
	msgs := msgsWithCallsR830(content, `{"new_text":"abc"}`)
	_ = historyHygieneR830(msgs, "m")
	if msgs[0].Content != content {
		t.Fatalf("входной срез мутирован: %q", msgs[0].Content)
	}
}

// Рубильник: чистка выключается, поведение = как до R830.
func TestR830_SwitchOff(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "off")
	msgs := msgsWithCallsR830("ion>", `{"commands":["mkdir a"]}`)
	got := historyHygieneR830(msgs, "m")
	if got[0].Content != "ion>" {
		t.Fatalf("при CPPWORKER_HISTORY_HYGIENE=off content изменён: %q", got[0].Content)
	}
}

// Аргументы в OpenAI-форме (строка с JSON внутри) тоже распознаются.
func TestR830_OpenAIStringArguments(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "")
	raw := `"{\"path\":\"d:/x/a.txt\",\"new_text\":\"line one\\nline two\\nline three is long enough\"}"`
	content := "Пишу файл:\n\nline two\nline three is long enough\n</parameter>"
	got := historyHygieneR830(msgsWithCallsR830(content, raw), "m")
	if strings.Contains(got[0].Content, "</parameter>") || strings.Contains(got[0].Content, "line three") {
		t.Fatalf("утечка из OpenAI-формы аргументов не убрана: %q", got[0].Content)
	}
	if strings.TrimSpace(got[0].Content) != "Пишу файл:" {
		t.Fatalf("проза потеряна: %q", got[0].Content)
	}
}

// msg 10 живого дампа: тело docker-compose утекло в content ПЕРЕД полным
// дампом вызова (в дампе та же разметка, что отдаём мы). Чистится только проза,
// дамп остаётся дословно — иначе вызов в промпте будет испорчен.
func TestR830_BodyBeforeCompleteCallDumpDropped(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "")
	callDump := "<tool_call>\n<function=editor>\n<parameter=new_text>\nservices:\n  registry:\n    ports:\n</parameter>\n<parameter=path>\nd:/hub/docker-compose/docker-compose.yml\n</parameter>\n</function>\n</tool_call>"
	arg := `{"path":"d:/hub/docker-compose/docker-compose.yml","new_text":"services:\n  registry:\n    image: registry:2\n    ports:\n      - \"5000:5000\"\n      - ./cache/dependencies:rw"}`

	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name:    "тело после прозы",
			content: "Теперь создаю Docker Compose файл для развёртывания всего решения:\n\ncal\n    image: registry:2\n    ports:\n      - \"5000:5000\"\n\n" + callDump,
			want:    "Теперь создаю Docker Compose файл для развёртывания всего решения:\n\n" + callDump,
		},
		{
			name:    "только тело без прозы",
			content: "services:\n  registry:\n    image: registry:2\n\n" + callDump,
			want:    callDump,
		},
	}
	for _, tc := range cases {
		got := historyHygieneR830(msgsWithCallsR830(tc.content, arg), "m")[0].Content
		if got != tc.want {
			t.Fatalf("%s: content = %q, ожидалось %q", tc.name, got, tc.want)
		}
	}
}

// Если в content нет ПОЛНОГО дампа, поведение прежнее (резка хвоста).
func TestR830_IncompleteDumpStillTailCut(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "")
	content := "Пишу файл:\n\nservices:\n  registry:\n    image: registry:2\n</parameter>\n"
	arg := `{"new_text":"services:\n  registry:\n    image: registry:2\n    ports:\n      - \"5000:5000\""}`
	got := historyHygieneR830(msgsWithCallsR830(content, arg), "m")[0].Content
	if strings.Contains(got, "registry:2") || got != "Пишу файл:" {
		t.Fatalf("неполный дамп: content = %q, ожидалось «Пишу файл:»", got)
	}
}

// ЖИВЫЕ msg 10/12 дампа (Cline): content = проза + тело файла, БЕЗ дампа
// вызова (дамп дописываем мы при рендере). Чистится по строкам: первая строка
// длиной >= 12, входящая в аргументы этого же вызова, — начало утечки.
func TestR830_LiveIncomingBodyWithoutDump(t *testing.T) {
	t.Setenv("CPPWORKER_HISTORY_HYGIENE", "")
	composeArg := `{"path":"d:/hub/docker-compose/docker-compose.yml","new_text":"services:\n  registry:\n    image: registry:2\n    hostname: ${REGISTRY_HOST:-registry.docker-hub.local}\n    ports:\n    networks:\n      - docker-hub-net"}`

	t.Run("msg 10: тело docker-compose", func(t *testing.T) {
		content := "Теперь создаю Docker Compose файл для развёртывания всего решения:\n\ncal\n    hostname: ${REGISTRY_HOST:-registry.docker-hub.local}\n    ports:\n      - \"$ndencies:rw\n    networks:\n      - docker-hub-net\n\nservices:\n  registry:\n    image: registry:2\n\n</parameter>\n<parameter=path>\nd:/hub/docker-compose/docker-compose.yml\n</parameter>\n</function>\n"
		got := historyHygieneR830(msgsWithCallsR830(content, composeArg), "m")[0].Content
		if strings.Contains(got, "docker-compose") || strings.Contains(got, "registry:2") || strings.Contains(got, "</parameter>") {
			t.Fatalf("тело файла осталось в content: %q", got)
		}
		if !strings.HasPrefix(got, "Теперь создаю Docker Compose файл для развёртывания всего решения:") {
			t.Fatalf("проза потеряна: %q", got)
		}
	})

	t.Run("msg 12: тело Dockerfile без маркеров", func(t *testing.T) {
		content := "Теперь создаю Dockerfile для веб-панели управления:\n\nхаб или http/https панель)\n#   - Кэширование зависимостей для переноса на другие машины\n\nFROM python:3.12-slim-bookworm\n\nWORKDIR /app\n\nCMD "
		arg := `{"path":"d:/hub/web-panel/Dockerfile","new_text":"#   Dockerfile для веб-панели (registry или хаб или http/https панель)\n#   - Кэширование зависимостей для переноса на другие машины\n\nFROM python:3.12-slim-bookworm\n\nWORKDIR /app\n\nCOPY app/ ./app/\n\nCMD python app.py"}`
		got := historyHygieneR830(msgsWithCallsR830(content, arg), "m")[0].Content
		if strings.Contains(got, "FROM python") || strings.Contains(got, "WORKDIR") || strings.Contains(got, "CMD") {
			t.Fatalf("тело Dockerfile осталось в content: %q", got)
		}
		if got != "Теперь создаю Dockerfile для веб-панели управления:" {
			t.Fatalf("проза потеряна: %q", got)
		}
	})
}