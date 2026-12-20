// tool_command_args_r1051.go — R1051: repair command arrays that misuse
// Cline's run_commands semantics.
//
// Cline's run_commands tool accepts commands[]; its executor runs each array
// item independently with a fixed workspace-root cwd (Promise.all in
// @cline/core). A model that sends ["cd D:\\project", "python ..."] expects
// cd to persist, but it does not: the Python command runs in the workspace
// root. On 2026-12-20 a live Cline session looped on exactly this shape while
// files were created in D:\docker_view_reg instead of D:\docker_view_reg\hub-server.
//
// We preserve the model's intent by merging the commands into one sequential
// PowerShell/shell command when a pure cd-like entry is present. Independent
// command arrays (no cd-like entry) are left untouched.
package main

import (
	"encoding/json"
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

func isDirChangeCommandR1051(s string) bool {
	t := strings.TrimSpace(s)
	if t == "" {
		return false
	}
	// A command that already contains a separator is not a pure cd entry.
	if strings.ContainsAny(t, ";|&") {
		return false
	}
	fields := strings.Fields(t)
	if len(fields) == 0 {
		return false
	}
	switch strings.ToLower(fields[0]) {
	case "cd", "chdir", "set-location", "sl", "push-location":
		return true
	default:
		return false
	}
}

// repairCommandToolArgsR1051 returns repaired JSON arguments for a command
// tool; if no repair is needed it returns the original slice unchanged.
func repairCommandToolArgsR1051(toolName string, raw json.RawMessage) json.RawMessage {
	if !isCommandToolNameR859(toolName) || len(raw) == 0 {
		return raw
	}
	var obj map[string]interface{}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw
	}
	commands, ok := obj["commands"].([]interface{})
	if !ok || len(commands) < 2 {
		return raw
	}
	parts := make([]string, 0, len(commands))
	hasCD := false
	for _, c := range commands {
		s, ok := c.(string)
		if !ok {
			return raw
		}
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if isDirChangeCommandR1051(s) {
			hasCD = true
		}
		parts = append(parts, s)
	}
	if !hasCD || len(parts) < 2 {
		return raw
	}
	// join with ';' — Windows PowerShell 5.1 and POSIX shells both support it.
	merged := strings.Join(parts, "; ")
	obj["commands"] = []string{merged}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	if l := logger.Get(); l != nil {
		l.Infow("R1051: command array merged because it contains a separate cd/cwd entry",
			"tool", toolName, "commands", len(parts), "merged_len", len(merged))
	}
	return out
}
