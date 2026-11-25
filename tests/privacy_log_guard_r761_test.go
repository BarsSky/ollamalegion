// privacy_log_guard_r761_test.go — сторож конфиденциальности журналов (R761).
//
// ЗАЧЕМ. Живая жалоба владельца проекта: «периодически в логах бэкенда появляются
// записи с частью текстов клиента, что не хорошо и нарушает конфиденциальность».
// Класс дефекта опасен тем, что НЕ ЛОМАЕТ ничего: система работает, тесты зелёные,
// просто в журнал уезжает содержимое диалога — и остаётся там навсегда, в docker
// logs, в диагностическом ZIP и в тикетах.
//
// ЧТО ЗДЕСЬ ПРОВЕРЯЕТСЯ. Не «регэксп на всё подряд», а ровно те формы, которыми
// текст утекал на живых стендах: тело запроса/ответа, «preview» и «tail» промпта,
// сырой вывод модели. Каждая такая запись обязана проходить через pkg/redact —
// тогда по умолчанию в лог попадает длина и отпечаток, а текст — только при явном
// согласии оператора (LB_ALLOW_SENSITIVE_LOG_TEXT=1).
//
// Правило простое для будущих правок: хочешь положить в лог текст клиента или
// модели — вызови redact.Summary/redact.Preview, иначе этот тест покраснеет.
package tests

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// privacyScanDirsR761 — боевой код, где вообще может оказаться текст диалога.
var privacyScanDirsR761 = []string{
	"../cmd/cppworker",
	"../cmd/sdworker",
	"../internal/balancer",
	"../internal/api",
	"../internal/cppbackend",
}

// privacyLeakKeyReR761 — «ключ лога → значение» с ЗАХВАТОМ выражения, чтобы
// разрешить ровно те значения, которые сами приводят текст к отпечатку.
//
// Go-регэксп (RE2) не умеет lookahead, поэтому проверка «значение не из redact.*»
// сделана по захваченной группе, а не в шаблоне. Значения-литералы и вызовы вроде
// len(...) под шаблон не попадают вовсе — это и нужно: они не содержат текста.
var privacyLeakKeyReR761 = regexp.MustCompile(`"(body|body_preview|prompt|prompt_tail|tail|raw_head|raw_tail|content_head|reasoning_head|preview|args_preview)"\s*,\s*([A-Za-z_][A-Za-z0-9_.]*)`)

// privacyAllowedValueR761 — значения, которые уже безопасны.
//
// truncateForLog/shortForLog — те самые «швы», через которые текст и превращается
// в отпечаток (см. cmd/cppworker/stream_sanitize.go, internal/balancer/
// image_tool_calls.go): их вызовы разрешены, потому что под ними стоит redact.
var privacyAllowedValueR761 = []string{"redact.", "previewForLog", "truncateForLog", "shortForLog"}

// privacyLeakWhyR761 — почему ключ опасен (текст в сообщении об ошибке).
var privacyLeakWhyR761 = map[string]string{
	"body":           "тело запроса/ответа: промпт клиента или готовый ответ модели",
	"body_preview":   "первые байты тела — это начало промпта",
	"prompt":         "текст промпта",
	"prompt_tail":    "хвост промпта (последний вопрос клиента)",
	"tail":           "хвост промпта/вывода",
	"raw_head":       "сырой вывод модели",
	"raw_tail":       "сырой вывод модели",
	"content_head":   "начало ответа модели",
	"reasoning_head": "начало размышлений модели",
	"preview":        "фрагмент текста (аргументы tool-call, тело, вывод)",
	"args_preview":   "аргументы tool-call: пути, команды, фрагменты кода",
}

// privacyLeakPatternsR761 — формы, которые не выражаются ключом лога.
var privacyLeakPatternsR761 = []struct {
	name string
	re   *regexp.Regexp
	why  string
}{
	{
		name: "string_slice_of_body",
		re:   regexp.MustCompile(`string\(([A-Za-z_][A-Za-z0-9_]*)\)\[\s*:\s*`),
		why:  "ручная нарезка тела/вывода для лога (обходит redact)",
	},
}

// privacySkipSliceVarsR761 — переменные, у которых нарезка допустима: это не тело
// запроса, а служебные значения (имя модели, путь, идентификатор).
var privacySkipSliceVarsR761 = map[string]bool{
	"model": true, "name": true, "path": true, "id": true, "s": true,
	"backendID": true, "modelFromCtx": true, "requestID": true,
	"reason": true, "key": true, "detail": true, "url": true,
}

// TestR761_NoClientTextInLogs — боевой код не логирует текст клиента/модели
// напрямую: только через pkg/redact (длина + отпечаток).
//
// Сканируются ВЫЗОВЫ логирования (Infow/Warnw/Errorw/Debugw), а не файл целиком:
// иначе в отчёт попадают литералы структур (`Name: "prompt", Type: "string"`),
// которые к журналу отношения не имеют.
func TestR761_NoClientTextInLogs(t *testing.T) {
	checked, calls := 0, 0
	for _, dir := range privacyScanDirsR761 {
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			name := d.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			src, readErr := os.ReadFile(path)
			if readErr != nil {
				return nil
			}
			text := string(src)
			rel := strings.ReplaceAll(path, "\\", "/")
			checked++

			for _, span := range logCallSpansR761(text) {
				calls++
				args := text[span[0]:span[1]]
				base := span[0]
				for _, m := range privacyLeakKeyReR761.FindAllStringSubmatchIndex(args, -1) {
					key := args[m[2]:m[3]]
					value := args[m[4]:m[5]]
					if privacyValueAllowedR761(value) {
						continue
					}
					t.Errorf("%s:%d — ключ лога %q со значением %q: %s\n"+
						"используйте redact.Summary/redact.Preview (pkg/redact): по умолчанию "+
						"в лог идут длина и отпечаток, текст — только при LB_ALLOW_SENSITIVE_LOG_TEXT=1",
						rel, 1+strings.Count(text[:base+m[0]], "\n"), key, value, privacyLeakWhyR761[key])
				}
				for _, p := range privacyLeakPatternsR761 {
					for _, m := range p.re.FindAllStringSubmatchIndex(args, -1) {
						if m[2] >= 0 && privacySkipSliceVarsR761[args[m[2]:m[3]]] {
							continue
						}
						t.Errorf("%s:%d — %s: %s\nиспользуйте redact.Summary (pkg/redact)",
							rel, 1+strings.Count(text[:base+m[0]], "\n"), p.name, p.why)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("обход %s: %v", dir, err)
		}
	}
	if checked == 0 || calls == 0 {
		t.Fatalf("проверено файлов %d, вызовов логирования %d — тест выродился "+
			"(пути сканирования или имена методов устарели)", checked, calls)
	}
	t.Logf("проверено файлов: %d, вызовов логирования: %d", checked, calls)
}

// logCallSpansR761 — диапазоны [начало, конец) аргументов вызовов логирования.
//
// Ищем по именам методов структурного лога и берём сбалансированные скобки: так в
// проверку попадает только то, что реально уходит в журнал.
func logCallSpansR761(text string) [][2]int {
	var out [][2]int
	for _, marker := range []string{"Infow(", "Warnw(", "Errorw(", "Debugw(", "Info(", "Warn(", "Error(", "Debug("} {
		from := 0
		for {
			idx := strings.Index(text[from:], marker)
			if idx < 0 {
				break
			}
			start := from + idx + len(marker)
			from = start
			depth := 1
			end := -1
			for i := start; i < len(text); i++ {
				switch text[i] {
				case '(':
					depth++
				case ')':
					depth--
					if depth == 0 {
						end = i
					}
				}
				if end >= 0 {
					break
				}
			}
			if end > start {
				out = append(out, [2]int{start, end})
			}
		}
	}
	return out
}

// privacyValueAllowedR761 — значение уже прогнано через redact/previewForLog.
func privacyValueAllowedR761(value string) bool {
	for _, prefix := range privacyAllowedValueR761 {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}

// TestR761_RedactIsTheSingleGate — единственный флаг согласия на тексты.
//
// Два разных флага («prompt», «body») означали бы, что один из них включат на
// боевом стенде и забудут. Здесь проверяется, что согласие читается из одного
// места и по умолчанию ВЫКЛЮЧЕНО.
func TestR761_RedactIsTheSingleGate(t *testing.T) {
	src, err := os.ReadFile("../pkg/redact/redact.go")
	if err != nil {
		t.Fatalf("pkg/redact: %v", err)
	}
	text := string(src)
	if !strings.Contains(text, `AllowTextEnv = "LB_ALLOW_SENSITIVE_LOG_TEXT"`) {
		t.Fatal("имя переменной согласия изменилось — обновите документацию и этот тест")
	}
	// Дефолт обязан быть «нет»: switch по значениям, а не «всё кроме 0».
	if !strings.Contains(text, "return false") {
		t.Error("по умолчанию тексты должны быть ЗАПРЕЩЕНЫ (return false)")
	}
	for _, banned := range []string{"CPPWORKER_DEBUG_TOOL_PROMPT", "CPPWORKER_DEBUG_PROMPT_TEXT"} {
		if strings.Contains(text, banned) {
			t.Errorf("второй флаг согласия (%s) — тексты должны включаться одним", banned)
		}
	}
}
