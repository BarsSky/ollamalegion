// chat_template_override_r840.go — R840 (2026-12-03): источник подменного
// chat-шаблона для A/B (CPPWORKER_CHAT_TEMPLATE_OVERRIDE_FILE).
//
// ЗАЧЕМ. Гипотеза (R836): если убрать разрыв «пустой <think> только у
// генерируемого сообщения», гибридная модель (qwen35) сможет переиспользовать
// префикс-KV — промпт следующего хода станет ТОЧНЫМ продолжением предыдущего.
// Проверить это можно только живым A/B: тот же сценарий с подменным шаблоном и
// без него. Путь к файлу задаёт оператор, поэтому рубильник — переменная
// окружения, а не правка кода.
//
// ЧТО ИМЕННО МЕНЯЕТСЯ. Только ветка assistant для ИСТОРИЧЕСКИХ сообщений: при
// `enable_thinking=false` им тоже рисуется пустой блок <think></think> — ровно
// те токены, которые модель видела при генерации своего ответа. Формат вызова
// инструментов и секция tools не меняются.
//
// БЕЗОПАСНОСТЬ. Нет переменной / файл не читается → возвращается "" (шаблон из
// GGUF, прежнее поведение). Файл перечитывается при изменении mtime, поэтому
// A/B не требует пересборки образа — только рестарта контейнера с новой env.
package main

import (
	"os"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

var (
	chatTemplateOverrideMu    sync.Mutex
	chatTemplateOverrideCache string
	chatTemplateOverrideMtime time.Time
	chatTemplateOverridePath  string
	chatTemplateOverrideEmpty bool
)

// chatTemplateOverrideR840 — содержимое подменного шаблона ("" = шаблон из GGUF).
func chatTemplateOverrideR840() string {
	path := strings.TrimSpace(os.Getenv("CPPWORKER_CHAT_TEMPLATE_OVERRIDE_FILE"))
	if path == "" {
		return ""
	}

	chatTemplateOverrideMu.Lock()
	defer chatTemplateOverrideMu.Unlock()

	// Путь сменился — сбрасываем кэш (A/B между арм-ами без рестарта процесса).
	if path != chatTemplateOverridePath {
		chatTemplateOverrideCache, chatTemplateOverrideMtime, chatTemplateOverridePath, chatTemplateOverrideEmpty = "", time.Time{}, path, false
	}

	st, err := os.Stat(path)
	if err != nil {
		if !chatTemplateOverrideEmpty {
			logger.Get().Warnw("R840: файл подменного chat-шаблона не читается — используется шаблон из GGUF",
				"path", path, "error", err)
			chatTemplateOverrideEmpty = true
		}
		return ""
	}
	if chatTemplateOverrideCache != "" && st.ModTime().Equal(chatTemplateOverrideMtime) {
		return chatTemplateOverrideCache
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		logger.Get().Warnw("R840: не удалось прочитать подменный chat-шаблон", "path", path, "error", err)
		return ""
	}
	src := string(raw)
	if strings.TrimSpace(src) == "" {
		logger.Get().Warnw("R840: подменный chat-шаблон пуст — используется шаблон из GGUF", "path", path)
		return ""
	}
	chatTemplateOverrideCache = src
	chatTemplateOverrideMtime = st.ModTime()
	chatTemplateOverrideEmpty = false
	logger.Get().Infow("R840: используется ПОДМЕННЫЙ chat-шаблон",
		"path", path, "bytes", len(src),
		"why", "A/B: выравнивание пустого блока <think> в истории (R836)")
	return src
}
