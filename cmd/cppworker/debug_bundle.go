// debug_bundle.go — R476 (2026-11-07): диагностический архив воркера.
//
// ЗАЧЕМ. Разбор дефекта агентского цикла упирался в доступ: у оператора нет
// SSH к стенду, `docker logs` недоступен, а нужные артефакты лежат в разных
// местах (`last-prompt`, `last-stream`, файлы /app/diag, кольцевой буфер логов,
// /api/info). Вопрос «пришлите логи» означал переписку.
//
// ЧТО ЗДЕСЬ. GET /api/v1/cppworker/debug/bundle отдаёт zip одним файлом:
//
//	info.json              — /api/info на момент снятия (сборка, GPU, модели)
//	logs.txt               — кольцевой буфер логов процесса (R476 включил его
//	                         для воркера: CPPWORKER_LOG_BUFFER_ENTRIES, дефолт 2000)
//	last-prompt.json       — метаданные последнего inference-запроса
//	last-stream.json       — последний обрыв стрима (если был)
//	prompt-last.txt        — собранный промпт (если CPPWORKER_DEBUG_PROMPT_FILE задан)
//	request-last.json      — тело последнего запроса (если CPPWORKER_DEBUG_REQUEST_FILE задан)
//	unparsed-tool-calls.jsonl — хвост файла срывов разбора вызовов
//	unparsed-ring.json     — последние срывы из памяти
//	env.json               — только флаги диагностики/логов/окна (без секретов)
//	rpc-server-log.json    — RPC-лог (до 2000 строк), счётчики logLines/logDropped,
//	                         lastExit/restart и текущий listening-статус
//	crash-evidence-*.json  — последний снимок llama.cpp/RPC/load-failure
//	                         (current и previous = состояние до перезапуска)
//	README.txt             — что это за архив и как его читать
//
// Секреты (токены, ключи) в архив НЕ попадают: env.json собирается по
// белому списку, а /api/info их не содержит.
package main

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/redact"
	"ollama-loadbalancer/pkg/version"
)

// bundleMaxFileBytesR476 — предел на один файл в архиве. Промпт на 100k
// токенов и RAW-вывод бывают большими; архив должен остаться передаваемым
// (его скачивают через WebUI), поэтому лишнее усекается с явной пометкой.
const bundleMaxFileBytesR476 = 4 << 20

// bundleEnvWhitelistR476 — переменные, которые реально влияют на поведение и
// которые нужны для разбора. Белый список, а не «всё окружение»: в env есть
// ключи API, их нельзя отдавать в архив.
var bundleEnvWhitelistR476 = []string{
	"CPPWORKER_LOG_LEVEL",
	// R493 (2026-11-16): кэш префилла в мосте (читается в c/bridge/prefix_cache.c).
	// Без этой строки флаг не попадал бы в архив: он живёт только в C-коде,
	// а проверка доков (scripts/check_docs_claims.py) ищет env-имена в Go/скриптах.
	"CPPWORKER_PREFIX_CACHE",
	// R860: полный снимок состояния для гибридной памяти (Qwen4/Qwen3.8).
	"CPPWORKER_PREFIX_STATE",
	"CPPWORKER_PREFIX_STATE_MAX_MB",
	"CPPWORKER_LOG_BUFFER_ENTRIES",
	"CPPWORKER_MAX_N_PREDICT",
	"CPPWORKER_DEFAULT_N_PREDICT",
	"CPPWORKER_DEFAULT_N_PREDICT_REASONING",
	"CPPWORKER_TOOLS_THINKING",
	// R485: сторож удержания и аварийный тумблер — без них в архиве не видно,
	// почему ход был не потоковым и какие пределы действовали.
	"CPPWORKER_TOOLS_HOLD_MAX_SEC",
	"CPPWORKER_TOOLS_HOLD_MAX_BYTES",
	"CPPWORKER_TOOLS_HOLD_RELEASE_REASONING",
	"CPPWORKER_TOOLS_STREAM_CONTENT",
	"CPPWORKER_STREAM_TRACE",
	"CPPWORKER_DEBUG_PROMPT_FILE",
	"CPPWORKER_DEBUG_REQUEST_FILE",
	"CPPWORKER_DEBUG_TOOL_ARGS",
	"CPPWORKER_UNPARSED_CAPTURE_FILE",
	"CPPWORKER_LLAMA_BUILD_DATE",
	"CUDA_ARCH",
	"APP_VERSION",
	"GIT_COMMIT",
	"BUILD_DATE",
}

// initLogBufferR476 — включить кольцевой буфер логов процесса.
//
// До R476 у воркера брокера не было вовсе: логи уходили только в stdout, а его
// хвост виден лишь тому, у кого есть docker на стенде. Размер настраивается
// CPPWORKER_LOG_BUFFER_ENTRIES (дефолт 2000, 0 или мусор → дефолт, отрицательное
// значение выключает).
func initLogBufferR476() {
	entries := 2000
	if raw := strings.TrimSpace(os.Getenv("CPPWORKER_LOG_BUFFER_ENTRIES")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			entries = n
		}
	}
	// R476: псевдоним CPPWORKER_DIAG_RING — только если основная не задана.
	if strings.TrimSpace(os.Getenv("CPPWORKER_LOG_BUFFER_ENTRIES")) == "" {
		if raw := strings.TrimSpace(os.Getenv("CPPWORKER_DIAG_RING")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil {
				entries = n
			}
		}
	}
	if entries <= 0 {
		logger.Get().Infow("log buffer disabled", "entries", entries)
		return
	}
	if entries > 50000 {
		entries = 50000
	}
	logger.SetBrokerSource("cppworker")
	logger.SetBroker(logger.NewLogBroker(entries))
}

// handleDebugBundle — GET /api/v1/cppworker/debug/bundle.
func handleDebugBundle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed, use GET")
		return
	}

	stamp := time.Now().UTC().Format("20060102-150405")
	host, _ := os.Hostname()
	if strings.TrimSpace(host) == "" {
		host = "worker"
	}
	name := fmt.Sprintf("cppworker-diag-%s-%s.zip", host, stamp)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)

	// R476: `?since=30m` (или RFC3339) — отдать только записи после этого момента.
	// Нужно, чтобы архив по живому дефекту не тащил сутки логов.
	cutoff := bundleSinceCutoffR476(r.URL.Query().Get("since"))

	zw := zip.NewWriter(w)
	write := func() {
		_ = zw.Close()
	}

	if err := bundleAddJSONR476(zw, "info.json", collectInfoStatus()); err != nil {
		logger.Get().Warnw("debug/bundle: info.json failed", "error", err)
	}
	if err := bundleAddJSONR476(zw, "last-prompt.json", lastPromptSnapshotCopyR476()); err != nil {
		logger.Get().Warnw("debug/bundle: last-prompt.json failed", "error", err)
	}
	if err := bundleAddJSONR476(zw, "last-stream.json", getLastStreamInfo()); err != nil {
		logger.Get().Warnw("debug/bundle: last-stream.json failed", "error", err)
	}
	// R477: сбои воркера (5xx) — первым делом при разборе «ответ не дошёл».
	if err := bundleAddJSONR476(zw, "failures.json", RecentWorkerFailuresR477()); err != nil {
		logger.Get().Warnw("debug/bundle: failures.json failed", "error", err)
	}
	if err := bundleAddJSONR476(zw, "unparsed-ring.json", unparsedRingCopyR476()); err != nil {
		logger.Get().Warnw("debug/bundle: unparsed-ring.json failed", "error", err)
	}
	if err := bundleAddJSONR476(zw, "env.json", bundleEnvSnapshotR476()); err != nil {
		logger.Get().Warnw("debug/bundle: env.json failed", "error", err)
	}
	// R786: полный снимок флагов бэкенда. env.json — исторический белый список
	// (обратная совместимость), flags.json — ВСЁ окружение бэкенда (с вырезанными
	// секретами) + действующий конфиг + параметры загруженных моделей. Именно по
	// нему видно, «не перебивает ли один флаг другой» и с какими значениями
	// воркер реально грузил модель.
	if err := bundleAddJSONR476(zw, "flags.json", flagsSnapshotR786()); err != nil {
		logger.Get().Warnw("debug/bundle: flags.json failed", "error", err)
	}
	// R486: запечённая идентичность образа — отдельным файлом. env.json теперь
	// вторичен: он показывает, что ПЕРЕДАЛИ в контейнер, а identity.json — что
	// реально СОБРАНО. Разбирать «какой образ крутится» надо по второму.
	if id := version.BakedIdentityR486(); id != nil {
		if err := bundleAddJSONR476(zw, "identity.json", id); err != nil {
			logger.Get().Warnw("debug/bundle: identity.json failed", "error", err)
		}
	}
	bundleAddTextR476(zw, "logs.txt", bundleLogsTextSinceR476(cutoff))
	// R1124: RPC-лог — отдельным полным снимком, а не только 100-строчным
	// хвостом crash-evidence. В диагностическом архиве это позволяет увидеть
	// серию подключений/разрывов и счётчик вытесненных строк.
	if err := bundleAddJSONR476(zw, "rpc-server-log.json", rpcServerLogSnapshot(rpcServerLogMaxRequestLines)); err != nil {
		logger.Get().Warnw("debug/bundle: rpc-server-log.json failed", "error", err)
	}
	if current, previous := crashEvidencePaths(); current != "" {
		bundleAddFileR476(zw, "crash-evidence-current.json", current)
		bundleAddFileR476(zw, "crash-evidence-previous.json", previous)
	}
	// R761: текст клиента и текст ответа модели в архив НЕ попадают по умолчанию.
	//
	// Живая жалоба владельца проекта: «писать чувствительные данные нельзя». ZIP
	// диагностики — это то, что пересылают в тикет, и до этой правки в него
	// безусловно клались собранный промпт, тело последнего запроса и сырой вывод
	// модели. Теперь они попадают в архив только при явном согласии оператора
	// (LB_ALLOW_SENSITIVE_LOG_TEXT=1); без согласия вместо них кладётся
	// пояснительная записка, чтобы ОТСУТСТВИЕ данных не приняли за их отсутствие.
	if redact.TextAllowed() {
		bundleAddFileR476(zw, "prompt-last.txt", strings.TrimSpace(os.Getenv("CPPWORKER_DEBUG_PROMPT_FILE")))
		bundleAddFileR476(zw, "request-last.json", strings.TrimSpace(os.Getenv("CPPWORKER_DEBUG_REQUEST_FILE")))
		bundleAddFileR476(zw, "unparsed-tool-calls.jsonl", unparsedCapturePath())
	} else {
		bundleAddTextR476(zw, "TEXT-REDACTED.txt", bundleRedactionNoteR761)
	}
	bundleAddTextR476(zw, "README.txt", bundleReadmeR476)

	write()
	logger.Get().Infow("debug/bundle: архив отдан",
		"request_id", getRequestID(r), "file", name, "remote", r.RemoteAddr)
}

// lastPromptSnapshotCopyR476 — копия снимка последнего промпта под мьютексом.
func lastPromptSnapshotCopyR476() *LastPromptInfo {
	lastPromptMu.RLock()
	defer lastPromptMu.RUnlock()
	if lastPromptSnapshot == nil {
		return nil
	}
	cp := *lastPromptSnapshot
	return &cp
}

// unparsedRingCopyR476 — копия кольца срывов разбора.
func unparsedRingCopyR476() []unparsedCapture {
	unparsedMu.Lock()
	defer unparsedMu.Unlock()
	if len(unparsedRing) == 0 {
		return nil
	}
	cp := make([]unparsedCapture, len(unparsedRing))
	copy(cp, unparsedRing)
	return cp
}

// bundleEnvSnapshotR476 — значения флагов по белому списку (пустые не пишем).
func bundleEnvSnapshotR476() map[string]string {
	out := make(map[string]string, len(bundleEnvWhitelistR476))
	for _, key := range bundleEnvWhitelistR476 {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			out[key] = v
		}
	}
	return out
}

// bundleLogsTextR476 — снимок кольцевого буфера логов процесса.
func bundleLogsTextR476() string {
	return bundleLogsTextSinceR476(time.Time{})
}

// bundleLogsTextSinceR476 — то же, но только записи позже cutoff (нулевое время
// = без фильтра).
func bundleLogsTextSinceR476(cutoff time.Time) string {
	broker := logger.GetBroker()
	if broker == nil {
		return "# кольцевой буфер логов не включён (CPPWORKER_LOG_BUFFER_ENTRIES=0)\n"
	}
	entries := broker.Snapshot()
	var b strings.Builder
	for _, e := range entries {
		if !cutoff.IsZero() && e.Time.Before(cutoff) {
			continue
		}
		src := e.Source
		if src == "" {
			src = "worker"
		}
		b.WriteString(fmt.Sprintf("%s %-5s %-9s %s",
			e.Time.Format("2006-01-02T15:04:05.000Z07:00"),
			strings.ToUpper(e.Level), src, e.Message))
		// R493-12a-dump (2026-11-12, по архиву стенда): здесь печаталось ТОЛЬКО
		// сообщение, а LogEntry.Fields терялись — и архив воркера не позволял
		// разобрать ничего: «R482: удержание вывода снято» без held_ms/held_bytes,
		// «R83 гейт n_ctx» без значения, «stream response summary» без счётчиков
		// токенов. Формат — общий с балансером (logger.FieldsText), иначе два
		// дампа расходятся в порядке ключей и кавычках.
		b.WriteString(logger.FieldsText(e.Fields))
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		return "# буфер пуст: с момента старта не было записей уровня логирования\n"
	}
	return b.String()
}

// bundleAddJSONR476 — сериализованная запись архива.
func bundleAddJSONR476(zw *zip.Writer, name string, value interface{}) error {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return bundleAddTextErrR476(zw, name, string(raw)+"\n")
}

// bundleAddTextR476 — текстовая запись архива (ошибку только логируем).
func bundleAddTextR476(zw *zip.Writer, name, text string) {
	_ = bundleAddTextErrR476(zw, name, text)
}

func bundleAddTextErrR476(zw *zip.Writer, name, text string) error {
	f, err := zw.Create(name)
	if err != nil {
		return err
	}
	body := text
	if len(body) > bundleMaxFileBytesR476 {
		body = body[:bundleMaxFileBytesR476] +
			"\n\n# ОБРЕЗАНО: файл больше " + fmt.Sprint(bundleMaxFileBytesR476) +
			" байт, показано начало\n"
	}
	_, err = f.Write([]byte(body))
	return err
}

// bundleAddFileR476 — файл с диска, если он есть; отсутствие не ошибка.
func bundleAddFileR476(zw *zip.Writer, name, path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Get().Debugw("debug/bundle: файл недоступен", "file", path, "error", err)
		}
		bundleAddTextR476(zw, name+".missing.txt",
			"# файла нет: "+path+"\n# включите соответствующий CPPWORKER_DEBUG_* флаг\n")
		return
	}
	body := string(data)
	if len(body) > bundleMaxFileBytesR476 {
		body = body[:bundleMaxFileBytesR476] +
			"\n\n# ОБРЕЗАНО: файл больше " + fmt.Sprint(bundleMaxFileBytesR476) + " байт, показано начало\n"
	}
	bundleAddTextR476(zw, name, body)
}

// bundleSinceCutoffR476 — разобрать `since`: длительность ("30m", "2h", "90s")
// или абсолютное время RFC3339. Пустое/мусор = без фильтра (нулевое время),
// потому что «не понял параметр» не должно молча отдавать пустой архив.
func bundleSinceCutoffR476(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return time.Now().Add(-d)
	}
	if ts, err := time.Parse(time.RFC3339, raw); err == nil {
		return ts
	}
	logger.Get().Warnw("debug/bundle: since не разобран, фильтр не применён", "since", raw)
	return time.Time{}
}

// bundleReadmeR476 — краткая инструкция к архиву.
const bundleReadmeR476 = `Диагностический архив cppworker (R476).

Что внутри:
  info.json       — сборка (build/commit/llama_build), GPU, загруженные модели
  logs.txt        — кольцевой буфер логов процесса (CPPWORKER_LOG_BUFFER_ENTRIES)
  last-prompt.json — метаданные последнего inference-запроса
  last-stream.json — последний обрыв стрима (если был)
  unparsed-ring.json — срывы разбора вызовов инструментов (последние)
  env.json        — только флаги диагностики/логов/окна (белый список)
  rpc-server-log.json — RPC-лог до 2000 строк, logLines/logDropped,
                         lastExit/restart/listening, summary.state
                         (busy/idle/unavailable/down/restarting/disabled/unknown)
                         и счётчики accepted/closed/openConnections.
                         listening=false у односессионного rpc-server может означать
                         «занят текущей моделью», а не потерю узла; смотрите
                         device_layers/rpcServersActive на мастере и этот журнал.
  crash-evidence-current.json  — текущий снимок llama.cpp/RPC/load-failure
  crash-evidence-previous.json — снимок предыдущего запуска (после перезапуска)

ТЕКСТ КЛИЕНТА И ОТВЕТА МОДЕЛИ (R761):
  prompt-last.txt / request-last.json / unparsed-tool-calls.jsonl попадают в архив
  ТОЛЬКО при LB_ALLOW_SENSITIVE_LOG_TEXT=1. Без согласия вместо них лежит
  TEXT-REDACTED.txt, а в last-prompt.json и unparsed-ring.json вместо текста
  стоят длина и отпечаток ("128 B sha256=1a2b3c4d5e6f") и флаг text_redacted.

Чего НЕТ: токенов и ключей (env.json собирается по белому списку).

Как читать сводку хода: строка "/api/chat stream response summary" в logs.txt.
В ней request_id (тот же, что в логе балансера в строке "request trace"),
streamed_content_bytes/emitted_len/final_content_len (что реально отдано),
tool_calls, done_reason, generated_tokens, budget_exhausted,
dumped_args_instead_of_call.
`

// bundleRedactionNoteR761 — записка вместо текстов клиента в архиве.
//
// Нужна, чтобы ОТСУТСТВИЕ файлов не приняли за «данных не было»: в архиве,
// собранном без согласия оператора, текст скрыт НАМЕРЕННО, и это сказано прямо
// вместе со способом получить его осознанно.
const bundleRedactionNoteR761 = `Тексты в этом архиве СКРЫТЫ (R761).

Не включены: собранный промпт (prompt-last.txt), тело последнего запроса
(request-last.json), файл срывов разбора вызовов (unparsed-tool-calls.jsonl).

Причина: в них содержится текст клиента и текст ответа модели. Владелец проекта
запретил писать чувствительные данные в журналы и диагностику: архив пересылают,
и содержимое диалога утекает вместе с ним.

Что осталось и обычно этого достаточно:
  - logs.txt: длины, отпечатки (sha256), статусы, причины, идентификаторы
    запросов, число токенов, имена инструментов;
  - last-prompt.json: prompt_chars, prompt_tokens, n_ctx, has_tools, status,
    prompt_lines_hint, а в prompt_head — "N B sha256=..." и text_redacted=true;
  - unparsed-ring.json: причина срыва, длины raw/parsed/emitted, имена
    объявленных и отклонённых инструментов.

Если текст действительно нужен для разбора: поднимите воркер с
LB_ALLOW_SENSITIVE_LOG_TEXT=1, снимите архив, затем верните переменную.
`
