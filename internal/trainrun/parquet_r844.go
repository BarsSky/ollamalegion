// parquet_r844.go — R844: parquet → jsonl на загрузке датасета.
//
// ЗАЧЕМ. Открытые наборы на хабе всё чаще лежат ТОЛЬКО в parquet (у датасетов
// это норма: jsonl-версия бывает в отдельной конфигурации или её нет вовсе).
// Тренер читает jsonl/json, поэтому раньше оператор получал честный отказ
// «parquet не читается» и должен был конвертировать файл руками где-то на
// стороне. pyarrow в образе trainer:torch уже есть, значит конвертация — это
// шаг воркера, а не работа оператора.
//
// ГРАНИЦА. Конвертер — python-скрипт образа (docker/trainer/parquet_to_jsonl.py),
// а не Go-код: читать parquet на Go значило бы тащить в бинарник библиотеку
// колоночного формата (и обновлять её отдельно от pyarrow). Go отвечает за
// порядок шагов, пути и внятные ошибки; формат строки — за скриптом.
package trainrun

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Значения по умолчанию совпадают с ENV в docker/trainer/Dockerfile: если их
// поменять, docker run без compose перестанет конвертировать.
const (
	defaultTrainerPython      = "/usr/bin/python3"
	defaultParquetScript      = "/app/train/parquet_to_jsonl.py"
	parquetConvertTimeout     = 30 * time.Minute
	parquetConverterEnvPython = "TRAINER_PYTHON"
	parquetConverterEnvScript = "TRAINER_PARQUET_SCRIPT"
)

// convertParquetToJSONL конвертирует файл и проверяет результат.
//
// Проверки ДО запуска (файла нет / скрипта нет) важны: без них оператор увидел
// бы «exit status 2» от python вместо «в образе нет конвертера».
func convertParquetToJSONL(ctx context.Context, src, dst string) error {
	if st, err := os.Stat(src); err != nil || st.IsDir() {
		return fmt.Errorf("parquet-файл не найден: %v", err)
	}
	python, script := parquetConverterSettings()
	if st, err := os.Stat(script); err != nil || st.IsDir() {
		return fmt.Errorf("конвертер parquet не найден (%s): в образе trainer:torch он лежит по этому пути; "+
			"смените путь переменной %s", script, parquetConverterEnvScript)
	}
	convertCtx, cancel := context.WithTimeout(ctx, parquetConvertTimeout)
	defer cancel()
	if err := runParquetConverter(convertCtx, python, script, src, dst); err != nil {
		return fmt.Errorf("конвертация parquet в jsonl: %v", err)
	}
	st, err := os.Stat(dst)
	if err != nil {
		return fmt.Errorf("конвертер завершился успешно, но jsonl не появился: %v", err)
	}
	if st.Size() == 0 {
		return fmt.Errorf("конвертер создал пустой jsonl: в файле нет ни одной пригодной строки")
	}
	return nil
}

// parquetConverterSettings — откуда взять python и скрипт.
func parquetConverterSettings() (python, script string) {
	python = strings.TrimSpace(os.Getenv(parquetConverterEnvPython))
	if python == "" {
		python = defaultTrainerPython
	}
	script = strings.TrimSpace(os.Getenv(parquetConverterEnvScript))
	if script == "" {
		script = defaultParquetScript
	}
	return python, script
}

// runParquetConverter — запуск конвертера. Переменная, а не функция, чтобы тест
// мог проверить порядок шагов БЕЗ python и pyarrow: тест, который молча
// пропускается на машине без pyarrow, ничего не стережёт.
var runParquetConverter = func(ctx context.Context, python, script, src, dst string) error {
	cmd := exec.CommandContext(ctx, python, script, src, dst)
	out, err := cmd.CombinedOutput()
	if err != nil {
		text := strings.TrimSpace(string(out))
		if len(text) > 500 {
			text = text[:500] + "…"
		}
		if text == "" {
			return err
		}
		return fmt.Errorf("%v: %s", err, text)
	}
	return nil
}
