// assistant_policy.go — R1049: capability-aware strict assistant policy.
//
// The policy is compiled per request from the actual tools[] list. It never
// names a tool that the client did not declare: "editor" is a Cline name, not a
// universal capability. Other agents may expose apply_patch/write_file/bash...
package main

import (
	"encoding/json"
	"net/http"
	"strings"

	"ollama-loadbalancer/pkg/types"
)

type assistantToolCapsR1049 struct {
	fileEdits []string
	commands  []string
}

func strictAssistantRequestedR1049(r *http.Request) bool {
	if r == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get(types.AssistantPolicyHeader)), types.AssistantPolicyStrict)
}

func toolSchemaPropsR1049(t openAITool) map[string]interface{} {
	var schema struct {
		Properties map[string]interface{} `json:"properties"`
	}
	if len(t.Function.Parameters) == 0 || json.Unmarshal(t.Function.Parameters, &schema) != nil {
		return nil
	}
	return schema.Properties
}

func classifyAssistantToolR1049(t openAITool) (fileEdit, command bool) {
	name := strings.ToLower(strings.TrimSpace(t.Function.Name))
	editNames := []string{
		"editor", "apply_patch", "write_file", "edit_file", "create_file",
		"replace_in_file", "str_replace_editor", "str_replace_based_edit_tool",
		"file_write", "patch_file", "modify_file",
	}
	for _, n := range editNames {
		if name == n || strings.Contains(name, "edit") && (strings.Contains(name, "file") || strings.Contains(name, "text")) {
			fileEdit = true
			break
		}
	}
	if strings.Contains(name, "patch") {
		fileEdit = true
	}
	props := toolSchemaPropsR1049(t)
	if props != nil {
		hasPath := false
		hasBody := false
		for k, v := range props {
			kl := strings.ToLower(k)
			if kl == "path" || kl == "file_path" || kl == "filename" {
				hasPath = true
			}
			if kl == "new_text" || kl == "old_text" || kl == "content" || kl == "text" || kl == "patch" {
				hasBody = true
			}
			if m, ok := v.(map[string]interface{}); ok {
				if typ, _ := m["type"].(string); typ == "array" {
					if kl == "commands" {
						command = true
					}
				}
			}
		}
		if hasPath && hasBody {
			fileEdit = true
		}
	}
	if isCommandToolNameR859(name) {
		command = true
	}
	return fileEdit, command
}

func assistantCapabilitiesR1049(tools []openAITool) assistantToolCapsR1049 {
	var caps assistantToolCapsR1049
	seenEdit := map[string]bool{}
	seenCmd := map[string]bool{}
	for _, t := range tools {
		edit, cmd := classifyAssistantToolR1049(t)
		name := strings.TrimSpace(t.Function.Name)
		if name == "" {
			continue
		}
		if edit && !seenEdit[name] {
			seenEdit[name] = true
			caps.fileEdits = append(caps.fileEdits, name)
		}
		if cmd && !seenCmd[name] {
			seenCmd[name] = true
			caps.commands = append(caps.commands, name)
		}
	}
	return caps
}

// assistantStrictPolicyR1049 returns a policy block or "" when no tools are
// declared. It never mentions tools absent from the request.
func assistantStrictPolicyR1049(tools []openAITool) string {
	if len(tools) == 0 {
		return ""
	}
	caps := assistantCapabilitiesR1049(tools)
	var b strings.Builder
	b.WriteString("СТРОГИЙ РЕЖИМ ПОМОЩНИКА (R1049). ")
	switch {
	case len(caps.fileEdits) > 0:
		b.WriteString("Файлы создавай и изменяй только через объявленные файловые инструменты: ")
		b.WriteString(strings.Join(caps.fileEdits, ", "))
		b.WriteString(". Не используй ")
		if len(caps.commands) > 0 {
			b.WriteString(strings.Join(caps.commands, ", "))
		} else {
			b.WriteString("командные инструменты")
		}
		b.WriteString(" для записи содержимого файлов; они предназначены только для запуска команд и проверок. ")
		b.WriteString("Большие файлы создавай/правь частями через файловый инструмент; не используй here-string @'...'@ и python -c для создания файлов. ")
		b.WriteString("Если команда принимает массив, его элементы могут выполняться независимо от корня workspace: не выноси cd отдельным элементом, используй абсолютные пути или одну команду с ';'. ")
	case len(caps.commands) > 0:
		b.WriteString("В запросе нет объявленного файлового инструмента. ")
		b.WriteString("Запись файлов возможна только через shell; делай команды короткими (до ~2000 символов), ")
		b.WriteString("не используй большие here-string/python -c, разбивай запись на части и проверяй результат. ")
		b.WriteString("Если команда принимает массив, его элементы могут выполняться независимо от корня workspace: не выноси cd отдельным элементом, используй абсолютные пути или одну команду с ';'. ")
	default:
		b.WriteString("В запросе нет инструмента изменения файлов; не обещай создать или изменить файл, ")
		b.WriteString("используй только объявленные инструменты. ")
	}
	return strings.TrimSpace(b.String())
}

// injectStrictAssistantPolicyR1049 — положить политику в system до рендера
// tools[] шаблоном. Если инструментов нет или политика пустая — no-op.
func injectStrictAssistantPolicyR1049(system string, tools []openAITool, enabled bool) (string, string) {
	if !enabled || len(tools) == 0 {
		return system, ""
	}
	policy := assistantStrictPolicyR1049(tools)
	if policy == "" {
		return system, ""
	}
	return strings.TrimSpace(system + "\n\n" + policy), policy
}
