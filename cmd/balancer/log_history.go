// log_history.go — R1097: location of the balancer's durable log tail.
//
// The journal lives next to the balancer state on the persistent data volume
// (balancer_data → /app/data) by default. LB_LOG_HISTORY_DIR is an explicit
// override for hosts that keep state elsewhere.
package main

import (
	"os"
	"path/filepath"
	"strings"
)

func logHistoryDirR1097(statePath string) string {
	if v := strings.TrimSpace(os.Getenv("LB_LOG_HISTORY_DIR")); v != "" {
		return v
	}
	if v := strings.TrimSpace(statePath); v != "" {
		return filepath.Join(filepath.Dir(v), "logs")
	}
	return "/app/data/logs"
}
