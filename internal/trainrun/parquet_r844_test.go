// parquet_r844_test.go — R844: parquet-датасет становится читаемым jsonl без
// ручной работы оператора.
//
// ЧТО СТЕРЕЖЁТ. Открытые наборы всё чаще лежат ТОЛЬКО в parquet. Обещать
// «скачается» мало: файл обязан оказаться в каталоге датасетов как jsonl, который
// тренер реально читает (datasets.go), а сам parquet — исчезнуть (иначе каталог
// показывал бы его как «формат не распознан» и оператор качал бы повторно).
//
// Конвертер запускается python-скриптом образа, поэтому тест подменяет
// runParquetConverter: набор, который молча пропускается на машине без pyarrow,
// от регрессии не защищает. Сам скрипт проверяется живым прогоном на настоящем
// parquet (см. CHANGELOG R844), здесь — порядок шагов, пути и ошибки.
package trainrun

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// parquetHubR844 отдаёт байты parquet вместо настоящего файла: содержимое
// проверяет конвертер, а не загрузчик.
func parquetHubR844(t *testing.T, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/datasets/owner/parquet-set"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"siblings":[{"rfilename":"data/train.parquet"},{"rfilename":"README.md"}]}`))
		case strings.Contains(r.URL.Path, "/resolve/"):
			_, _ = w.Write([]byte(body))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// withConverterScript — путь к существующему файлу скрипта: на машине
// разработчика /app/train/… нет, а проверка «конвертера нет» должна остаться
// честной (в образе этот файл есть, и путь берётся из ENV).
func withConverterScript(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "parquet_to_jsonl.py")
	if err := os.WriteFile(path, []byte("# stub\n"), 0o644); err != nil {
		t.Fatalf("подготовка скрипта: %v", err)
	}
	t.Setenv(parquetConverterEnvScript, path)
}

// stubConverter подменяет запуск python: пишет заданный jsonl и запоминает
// аргументы.
func stubConverter(t *testing.T, lines []string, wantErr error) *[]string {
	t.Helper()
	var calls []string
	prev := runParquetConverter
	runParquetConverter = func(_ context.Context, python, script, src, dst string) error {
		calls = append(calls, python+"|"+script+"|"+src+"|"+dst)
		if wantErr != nil {
			return wantErr
		}
		body := strings.Join(lines, "\n")
		if body != "" {
			body += "\n"
		}
		return os.WriteFile(dst, []byte(body), 0o644)
	}
	t.Cleanup(func() { runParquetConverter = prev })
	return &calls
}

func TestR844_ListMarksParquetLoadable(t *testing.T) {
	srv := parquetHubR844(t, "PARQUET")
	files, err := ListHFFiles(context.Background(), HFConfig{Base: srv.URL}, "owner/parquet-set", srv.Client())
	if err != nil {
		t.Fatalf("ListHFFiles: %v", err)
	}
	var parquetNote string
	for _, f := range files {
		if f.Path == "data/train.parquet" {
			if !f.Loadable {
				t.Fatalf("parquet не загружаем: %+v", f)
			}
			parquetNote = f.Note
		}
	}
	if parquetNote == "" || !strings.Contains(parquetNote, "конверт") {
		t.Errorf("оператор не предупреждён о конвертации: %q", parquetNote)
	}
}

func TestR844_PullParquetConvertsAndRemovesSource(t *testing.T) {
	withConverterScript(t)
	srv := parquetHubR844(t, "PARQUET-BYTES")
	dir := t.TempDir()
	lines := []string{
		`{"messages":[{"role":"user","content":"привет"},{"role":"assistant","content":"здравствуйте"}]}`,
		`{"prompt":"вопрос","response":"ответ"}`,
	}
	calls := stubConverter(t, lines, nil)

	name, written, err := PullHFDatasetFile(context.Background(), HFConfig{Base: srv.URL},
		"owner/parquet-set", "data/train.parquet", dir, srv.Client())
	if err != nil {
		t.Fatalf("PullHFDatasetFile: %v", err)
	}
	if name != "owner-parquet-set__train" {
		t.Fatalf("имя датасета %q", name)
	}
	if written == 0 {
		t.Error("конвертированный jsonl пуст")
	}

	// Каталог датасетов видит jsonl, который тренер понимает.
	items, err := InspectDatasets(dir)
	if err != nil {
		t.Fatalf("InspectDatasets: %v", err)
	}
	if len(items) != 1 || items[0].Valid != 2 {
		t.Fatalf("jsonl не разобран как датасет: %+v", items)
	}
	// В наборе две строки разных форматов (messages и prompt+response) — каталог
	// честно пишет «messages+prompt»: тренер читает оба, и оператору это важно
	// видеть, а не угадывать.
	if items[0].Format != DatasetFormatMessages+"+"+DatasetFormatPrompt {
		t.Errorf("формат %q, ожидался messages+prompt", items[0].Format)
	}

	// Исходный parquet удалён: второй «датасет» из одного файла не появился.
	if _, err := os.Stat(filepath.Join(dir, name+".parquet")); !os.IsNotExist(err) {
		t.Errorf("parquet остался в каталоге датасетов: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, name+".jsonl")); err != nil {
		t.Errorf("jsonl не на месте: %v", err)
	}

	// Конвертер получил путь к parquet и путь jsonl (а не наоборот).
	if len(*calls) != 1 {
		t.Fatalf("конвертер вызван %d раз: %v", len(*calls), *calls)
	}
	parts := strings.Split((*calls)[0], "|")
	if len(parts) != 4 {
		t.Fatalf("аргументы конвертера: %v", *calls)
	}
	if !strings.HasSuffix(parts[2], ".parquet") || !strings.HasSuffix(parts[3], ".jsonl") {
		t.Errorf("конвертеру переданы не те файлы: src=%q dst=%q", parts[2], parts[3])
	}
	if parts[0] == "" || parts[1] == "" {
		t.Errorf("python/скрипт не переданы: %v", parts)
	}
}

func TestR844_PullParquetConverterFailureCleansUp(t *testing.T) {
	withConverterScript(t)
	srv := parquetHubR844(t, "PARQUET-BYTES")
	dir := t.TempDir()
	stubConverter(t, nil, context.DeadlineExceeded)

	_, _, err := PullHFDatasetFile(context.Background(), HFConfig{Base: srv.URL},
		"owner/parquet-set", "data/train.parquet", dir, srv.Client())
	if err == nil {
		t.Fatal("сбой конвертера принят за успех")
	}
	if !strings.Contains(err.Error(), "конвертация parquet") {
		t.Errorf("ошибка не называет шаг: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "owner-parquet-set__train.parquet")); !os.IsNotExist(statErr) {
		t.Errorf("недоконвертированный parquet остался: %v", statErr)
	}
	// Пустой/битый файл не должен появиться в списке датасетов.
	items, _ := InspectDatasets(dir)
	if len(items) != 0 {
		t.Errorf("каталог показывает недоконвертированный датасет: %+v", items)
	}
}

func TestR844_PullParquetEmptyJSONLIsError(t *testing.T) {
	withConverterScript(t)
	srv := parquetHubR844(t, "PARQUET-BYTES")
	dir := t.TempDir()
	stubConverter(t, nil, nil) // создаёт пустой файл

	_, _, err := PullHFDatasetFile(context.Background(), HFConfig{Base: srv.URL},
		"owner/parquet-set", "data/train.parquet", dir, srv.Client())
	if err == nil || !strings.Contains(err.Error(), "пустой jsonl") {
		t.Fatalf("пустой результат конвертации принят: %v", err)
	}
}

func TestR844_MissingConverterNamesEnv(t *testing.T) {
	srv := parquetHubR844(t, "PARQUET-BYTES")
	dir := t.TempDir()
	// Скрипта нет — ошибка обязана назвать переменную, которой путь задаётся:
	// «exit status 2» от python не говорит оператору, что образ не тот.
	t.Setenv(parquetConverterEnvScript, filepath.Join(t.TempDir(), "нет-такого.py"))
	prev := runParquetConverter
	called := false
	runParquetConverter = func(context.Context, string, string, string, string) error {
		called = true
		return nil
	}
	t.Cleanup(func() { runParquetConverter = prev })

	_, _, err := PullHFDatasetFile(context.Background(), HFConfig{Base: srv.URL},
		"owner/parquet-set", "data/train.parquet", dir, srv.Client())
	if err == nil {
		t.Fatal("ошибка «конвертера нет» потерялась")
	}
	if !strings.Contains(err.Error(), parquetConverterEnvScript) {
		t.Errorf("ошибка не называет переменную %s: %v", parquetConverterEnvScript, err)
	}
	if called {
		t.Error("python запущен без конвертера")
	}
}

func TestR844_ConverterSettingsDefaults(t *testing.T) {
	t.Setenv(parquetConverterEnvPython, "")
	t.Setenv(parquetConverterEnvScript, "")
	python, script := parquetConverterSettings()
	if python != defaultTrainerPython || script != defaultParquetScript {
		t.Errorf("дефолты конвертера: %q %q", python, script)
	}
	t.Setenv(parquetConverterEnvPython, "/opt/py/bin/python3")
	t.Setenv(parquetConverterEnvScript, "/opt/py/conv.py")
	python, script = parquetConverterSettings()
	if python != "/opt/py/bin/python3" || script != "/opt/py/conv.py" {
		t.Errorf("переменные не подхвачены: %q %q", python, script)
	}

}
