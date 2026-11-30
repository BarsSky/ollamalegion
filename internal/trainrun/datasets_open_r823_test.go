// datasets_open_r823_test.go — R823 (2026-11-30): открытые форматы датасетов
// распознаются, а не выглядят как «unknown, 0 примеров».
//
// ЖИВОЙ ФАКТ. Оператор нажал «Найти открытый датасет», выбрал
// `Den4ikAI/russian_instructions` и скачал `dataset_rus.jsonl` (117 МБ, 52 930
// строк). Страница показала «формат unknown, 0 годных примеров»: строки были
// `{"dialogue":["вопрос","ответ",…]}`. Набор читается тренером (sft_qlora.py
// приводит его к каноническому), значит и страница обязана это показывать.
package trainrun

import (
	"path/filepath"
	"testing"
)

// TestR823_OpenFormatsRecognized — три распространённых открытых формата.
func TestR823_OpenFormatsRecognized(t *testing.T) {
	dir := t.TempDir()
	writeDatasetR820(t, dir, "alpaca.jsonl",
		`{"instruction":"переведи","input":"hello","output":"привет"}`+"\n")
	writeDatasetR820(t, dir, "sharegpt.jsonl",
		`{"conversations":[{"from":"human","value":"привет"},{"from":"gpt","value":"здравствуйте"}]}`+"\n")
	writeDatasetR820(t, dir, "dialogue.jsonl",
		`{"dialogue":["как дела","хорошо"]}`+"\n")

	items, err := InspectDatasets(dir)
	if err != nil {
		t.Fatalf("InspectDatasets: %v", err)
	}
	got := map[string]DatasetInfo{}
	for _, it := range items {
		got[it.Name] = it
	}
	cases := map[string]string{
		"alpaca":   DatasetFormatAlpaca,
		"sharegpt": DatasetFormatShareGPT,
		"dialogue": DatasetFormatDialogue,
	}
	for name, want := range cases {
		info, ok := got[name]
		if !ok {
			t.Fatalf("датасет %q не найден", name)
		}
		if info.Format != want {
			t.Errorf("%s: формат = %q, ожидался %q (это и было «unknown» в живом случае)", name, info.Format, want)
		}
		if info.Valid != 1 || info.BadLines != 0 {
			t.Errorf("%s: valid=%d bad=%d, ожидалось 1/0", name, info.Valid, info.BadLines)
		}
		if len(info.Preview) != 1 || info.Preview[0].Text == "" {
			t.Errorf("%s: превью пустое — оператор не увидит, что внутри", name)
		}
	}
}

// TestR823_BadOpenFormatCountsAsBadLine — неполная запись открытого формата —
// это битая строка, а не молчаливый пропуск.
func TestR823_BadOpenFormatCountsAsBadLine(t *testing.T) {
	dir := t.TempDir()
	// ShareGPT без реплик ассистента: учиться не на чем.
	writeDatasetR820(t, dir, "broken.jsonl",
		`{"conversations":[{"from":"human","value":"привет"}]}`+"\n")
	items, _ := InspectDatasets(dir)
	if items[0].Valid != 0 || items[0].BadLines != 1 {
		t.Fatalf("valid=%d bad=%d, ожидалось 0/1", items[0].Valid, items[0].BadLines)
	}
}

// TestR823_PulledDatasetFromHubIsReadable — файл, скачанный из хаба (имя
// owner__файл.jsonl), разбирается той же проверкой.
func TestR823_PulledDatasetFromHubIsReadable(t *testing.T) {
	dir := t.TempDir()
	name := "Den4ikAI-russian_instructions__dataset_rus"
	writeDatasetR820(t, dir, name+".jsonl",
		`{"dialogue":["Как улучшить связь между телом и разумом?","Начните с разработки телесной осознанности."]}`+"\n"+
			`{"dialogue":["Что такое осознанность?","Это внимание к настоящему моменту."]}`+"\n")
	items, err := InspectDatasets(dir)
	if err != nil {
		t.Fatalf("InspectDatasets: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("датасетов = %d", len(items))
	}
	info := items[0]
	if filepath.Base(info.File) != name+".jsonl" {
		t.Fatalf("имя файла = %q", info.File)
	}
	if info.Format != DatasetFormatDialogue || info.Valid != 2 {
		t.Fatalf("формат=%q valid=%d, ожидалось dialogue/2", info.Format, info.Valid)
	}
}
