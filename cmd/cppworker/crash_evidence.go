package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/c/bridge"
	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/version"
)

const (
	crashEvidenceEnv        = "CPPWORKER_CRASH_EVIDENCE_FILE"
	crashEvidenceInterval   = 2 * time.Second
	crashEvidenceLlamaLines = 500
	crashEvidenceRPCLines   = 1000
	crashEvidenceGoLogLines = 300
)

// crashEvidenceSnapshot — последнее состояние воркера до возможного падения.
//
// Snapshot периодически пишется в постоянный том. После перезапуска контейнера
// текущий файл предыдущего запуска становится ".previous": оператор (и debug
// bundle) видит причину/хвост логов, которые иначе жили только в памяти
// cppworker или в docker logs, теряемых при пересоздании образа контейнера.
type crashEvidenceSnapshot struct {
	SavedAt      time.Time                     `json:"savedAt"`
	Version      string                        `json:"version,omitempty"`
	LlamaTail    []string                      `json:"llamaTail,omitempty"`
	RPCServer    *cppbackend.RPCServerStatus   `json:"rpcServer,omitempty"`
	RPCLogLines  []cppbackend.RPCServerLogLine `json:"rpcLogLines,omitempty"`
	LoadFailures map[string]loadFailureEntry   `json:"loadFailures,omitempty"`
	GoLogTail    []logger.LogEntry             `json:"goLogTail,omitempty"`
}

// crashEvidencePaths — файлы текущего запуска и предыдущего (последнего
// падения/перезапуска). Явный env полезен для тестов и нестандартных томов;
// в контейнере по умолчанию используется смонтированный /app/config (он
// writable для appuser, в отличие от root-owned /app/.cache).
func crashEvidencePaths() (current, previous string) {
	path := strings.TrimSpace(os.Getenv(crashEvidenceEnv))
	if path == "" {
		if st, err := os.Stat("/app/config"); err == nil && st.IsDir() {
			path = filepath.Join("/app/config", "cppworker-crash-evidence.json")
		}
	}
	if path == "" {
		return "", ""
	}
	return path, path + ".previous"
}

// buildCrashEvidenceSnapshot собирает срезы из трёх независимых источников:
// лог llama.cpp (мост), состояние rpc-server и последние ошибки загрузки.
func buildCrashEvidenceSnapshot(now time.Time) crashEvidenceSnapshot {
	s := crashEvidenceSnapshot{SavedAt: now.UTC(), Version: version.Get().Version}
	if lines := bridge.RecentLogLines(crashEvidenceLlamaLines); len(lines) > 0 {
		s.LlamaTail = append([]string(nil), lines...)
	}
	if rpcServerChild != nil {
		st := rpcServerChild.Status()
		s.RPCServer = &st
		if tail := rpcServerChild.LogTail(crashEvidenceRPCLines); len(tail) > 0 {
			s.RPCLogLines = append([]cppbackend.RPCServerLogLine(nil), tail...)
		}
	}
	if failures := loadFailures.list(); len(failures) > 0 {
		s.LoadFailures = failures
	}
	if broker := logger.GetBroker(); broker != nil {
		entries := broker.Snapshot()
		if len(entries) > crashEvidenceGoLogLines {
			entries = entries[len(entries)-crashEvidenceGoLogLines:]
		}
		if len(entries) > 0 {
			s.GoLogTail = append([]logger.LogEntry(nil), entries...)
		}
	}
	return s
}

func writeCrashEvidence(path string, snap crashEvidenceSnapshot) error {
	if path == "" {
		return nil
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

// crashEvidenceFingerprint — стабильный отпечаток содержимого без SavedAt:
// пока логи/статус не меняются, файл не переписывается каждые 2 секунды.
func crashEvidenceFingerprint(snap crashEvidenceSnapshot) string {
	snap.SavedAt = time.Time{}
	raw, err := json.Marshal(snap)
	if err != nil {
		return ""
	}
	return string(raw)
}

// rotateCrashEvidence — сохранить последний файл предыдущего запуска.
func rotateCrashEvidence(current, previous string) {
	if current == "" || previous == "" {
		return
	}
	if _, err := os.Stat(current); err != nil {
		return
	}
	_ = os.Remove(previous)
	_ = os.Rename(current, previous)
}

// startCrashEvidenceRecorder запускает фоновую запись снимков. Возвращает
// stop-функцию (для тестов/аккуратного завершения); ошибки записи логируются
// один раз, чтобы сбой диска не превращался в поток WARN каждую секунду.
func startCrashEvidenceRecorder() func() {
	current, previous := crashEvidencePaths()
	if current == "" {
		return func() {}
	}
	rotateCrashEvidence(current, previous)
	stop := make(chan struct{})
	var stopOnce sync.Once
	var writeWarnOnce sync.Once
	lastFingerprint := ""
	writeOnce := func() {
		snap := buildCrashEvidenceSnapshot(time.Now())
		fingerprint := crashEvidenceFingerprint(snap)
		if fingerprint != "" && fingerprint == lastFingerprint {
			return
		}
		if err := writeCrashEvidence(current, snap); err != nil {
			writeWarnOnce.Do(func() {
				if logger.Get() != nil {
					logger.Get().Warnw("crash evidence: write failed (will keep trying)",
						"path", current, "error", err)
				}
			})
			return
		}
		lastFingerprint = fingerprint
	}
	writeOnce()
	go func() {
		ticker := time.NewTicker(crashEvidenceInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				writeOnce()
			case <-stop:
				return
			}
		}
	}()
	return func() {
		stopOnce.Do(func() { close(stop) })
	}
}

func readCrashEvidenceJSON(path string) interface{} {
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return map[string]string{"error": err.Error()}
	}
	var value interface{}
	if err := json.Unmarshal(raw, &value); err != nil {
		return map[string]string{"error": "invalid JSON: " + err.Error()}
	}
	return value
}

// handleCrashEvidence — GET /api/v1/cppworker/crash-evidence.
// Отдаёт текущий снимок и снимок предыдущего запуска; после перезапуска
// previous — это последнее состояние упавшего процесса.
func handleCrashEvidence(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "use GET")
		return
	}
	currentPath, previousPath := crashEvidencePaths()
	if currentPath == "" {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"enabled": false,
			"note": "crash evidence file is not configured; set " + crashEvidenceEnv +
				" or mount a writable /app/config",
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"enabled":      true,
		"currentPath":  currentPath,
		"previousPath": previousPath,
		"current":      readCrashEvidenceJSON(currentPath),
		"previous":     readCrashEvidenceJSON(previousPath),
	})
}
