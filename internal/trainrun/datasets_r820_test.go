// datasets_r820_test.go — R820 (2026-11-30): датасет — это данные, а не имя файла.
//
// ЖИВАЯ ПРИЧИНА. Страница «Обучение» показывала только ИМЯ файла из каталога
// датасетов: оператор не видел ни числа примеров, ни формата, ни первого примера,
// то есть не мог ответить «тот ли это датасет» и «правильно ли он собран», не
// заходя в контейнер через docker exec.
package trainrun

import (
	"os"
	"path/filepath"
	"testing"
)

// writeDatasetR820 — положить файл в каталог датасетов.
func writeDatasetR820(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("подготовка %s: %v", name, err)
	}
	return path
}

// TestR820_InspectMessagesDataset — формат messages: строки, годные примеры, превью.
func TestR820_InspectMessagesDataset(t *testing.T) {
	dir := t.TempDir()
	writeDatasetR820(t, dir, "chat.jsonl", `{"messages":[{"role":"user","content":"привет"},{"role":"assistant","content":"здравствуйте"}]}
{"messages":[{"role":"user","content":"как дела"},{"role":"assistant","content":"хорошо"}]}
`)
	items, err := InspectDatasets(dir)
	if err != nil {
		t.Fatalf("InspectDatasets: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("датасетов = %d, ожидался 1", len(items))
	}
	d := items[0]
	if d.Name != "chat" || d.Format != DatasetFormatMessages {
		t.Fatalf("name=%q format=%q", d.Name, d.Format)
	}
	if d.Valid != 2 || d.Lines != 2 || d.BadLines != 0 {
		t.Fatalf("lines=%d valid=%d bad=%d, ожидалось 2/2/0", d.Lines, d.Valid, d.BadLines)
	}
	if len(d.Preview) != 2 {
		t.Fatalf("превью = %d, ожидалось 2", len(d.Preview))
	}
	if d.Preview[0].Text == "" || d.Preview[0].Format != DatasetFormatMessages {
		t.Fatalf("превью пустое: %+v", d.Preview[0])
	}
}

// TestR820_InspectCountsBadLines — запятые после JSON-объектов: самая частая
// ошибка составления. Она обязана быть ВИДНА числом, а не выясняться после прогона.
func TestR820_InspectCountsBadLines(t *testing.T) {
	dir := t.TempDir()
	writeDatasetR820(t, dir, "broken.jsonl", `{"prompt":"a","response":"b"},
{"prompt":"c","response":"d"},
`)
	items, _ := InspectDatasets(dir)
	d := items[0]
	if d.BadLines != 2 {
		t.Fatalf("битых строк = %d, ожидалось 2 (запятые после объектов)", d.BadLines)
	}
	if len(d.BadSample) == 0 {
		t.Fatal("нет образца битой строки: оператор не поймёт, что за ошибка")
	}
	hasIssue := false
	for _, iss := range d.Issues {
		if iss.Code == "bad_lines" {
			hasIssue = true
		}
	}
	if !hasIssue {
		t.Fatalf("нет предупреждения bad_lines: %+v", d.Issues)
	}
}

// TestR820_InspectPromptAndText — остальные два формата распознаются.
func TestR820_InspectPromptAndText(t *testing.T) {
	dir := t.TempDir()
	writeDatasetR820(t, dir, "qa.jsonl", `{"prompt":"вопрос","response":"ответ"}
`)
	writeDatasetR820(t, dir, "cpt.jsonl", `{"text":"длинный текст для продолжения"}
`)
	items, _ := InspectDatasets(dir)
	byName := map[string]DatasetInfo{}
	for _, it := range items {
		byName[it.Name] = it
	}
	if byName["qa"].Format != DatasetFormatPrompt {
		t.Fatalf("qa format = %q", byName["qa"].Format)
	}
	if byName["cpt"].Format != DatasetFormatText {
		t.Fatalf("cpt format = %q", byName["cpt"].Format)
	}
}

// TestR820_EmptyResponseIsBad — пример без ответа не учит ничему и считается битым.
func TestR820_EmptyResponseIsBad(t *testing.T) {
	dir := t.TempDir()
	writeDatasetR820(t, dir, "empty.jsonl", `{"prompt":"вопрос","response":"   "}
`)
	items, _ := InspectDatasets(dir)
	if items[0].Valid != 0 || items[0].BadLines != 1 {
		t.Fatalf("valid=%d bad=%d, ожидалось 0/1", items[0].Valid, items[0].BadLines)
	}
}

// TestR820_MissingDirIsFact — каталога нет: это ошибка чтения, а не пустой список.
func TestR820_MissingDirIsFact(t *testing.T) {
	if _, err := InspectDatasets(filepath.Join(t.TempDir(), "нет-такого")); err == nil {
		t.Fatal("отсутствие каталога выдано за пустой список: страница не сможет объяснить путь")
	}
}

// TestR820_InstallExamples — примеры по целям кладутся в каталог и НЕ перезаписывают
// чужие файлы с тем же именем.
func TestR820_InstallExamples(t *testing.T) {
	dir := t.TempDir()
	// Пользовательский файл с именем одного из примеров: его нельзя потерять.
	writeDatasetR820(t, dir, "style-chat.jsonl", `{"prompt":"мой","response":"файл"}
`)

	installed, err := InstallExamples(dir)
	if err != nil {
		t.Fatalf("InstallExamples: %v", err)
	}
	if len(installed) == 0 {
		t.Fatal("ни один пример не установлен")
	}
	for _, name := range installed {
		if name == "style-chat" {
			t.Fatal("перезаписан пользовательский файл style-chat.jsonl")
		}
	}
	items, _ := InspectDatasets(dir)
	if len(items) < 5 {
		t.Fatalf("датасетов после установки = %d, ожидалось >= 5", len(items))
	}
	for _, it := range items {
		if it.Valid == 0 {
			t.Fatalf("установленный пример %q не разбирается как датасет: %+v", it.Name, it.Issues)
		}
	}
}

// TestR820_ExamplesCoverPurposes — примеры покрывают ЦЕЛИ, а не просто «файлы»:
// каждой цели соответствует формат и объяснение «когда уместен».
func TestR820_ExamplesCoverPurposes(t *testing.T) {
	examples := ExampleDatasets()
	if len(examples) < 5 {
		t.Fatalf("примеров = %d, ожидалось не меньше пяти целей", len(examples))
	}
	formats := map[string]bool{}
	for _, ex := range examples {
		if ex.Name == "" || ex.Purpose == "" || ex.When == "" {
			t.Fatalf("пример без цели/объяснения: %+v", ex)
		}
		if ex.Records == 0 || ex.Content == "" {
			t.Fatalf("пример %q пуст", ex.Name)
		}
		formats[ex.Format] = true
	}
	for _, want := range []string{DatasetFormatMessages, DatasetFormatPrompt, DatasetFormatText} {
		if !formats[want] {
			t.Fatalf("нет примера формата %q: оператор не увидит, как он выглядит", want)
		}
	}
}

// TestR820_MergedFormatVisible — смешанные форматы в одном файле показываются как
// есть: это не ошибка, но оператор обязан видеть смесь.
func TestR820_MergedFormatVisible(t *testing.T) {
	dir := t.TempDir()
	writeDatasetR820(t, dir, "mixed.jsonl", `{"messages":[{"role":"user","content":"a"},{"role":"assistant","content":"b"}]}
{"prompt":"c","response":"d"}
`)
	items, _ := InspectDatasets(dir)
	if items[0].Format != DatasetFormatMessages+"+"+DatasetFormatPrompt {
		t.Fatalf("format = %q, ожидалось смешение форматов", items[0].Format)
	}
}
