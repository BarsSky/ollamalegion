package main

// model_name_canonical_r869_test.go — R869b: внутренние вызовы ядра воркера
// обязаны получать РАЗРЕШЁННОЕ имя модели, а не клиентское.
//
// ЖИВОЙ ДЕФЕКТ (стенд, 2026-12-10). Клиент просит модель по имени файла —
// `Qwen3-4B-Instruct-2507-Q4_K_M.gguf`, потому что именно это имя отдают
// `/api/models/files` и карточка WebUI. `loadModelMeasuredR493` регистрирует
// модель под КАНОНИЧЕСКИМ именем без `.gguf` (`/api/models/load` срезает
// расширение), а генерация/токенизация/клампы продолжали идти по КЛИЕНТСКОМУ
// имени. Замерено на воркере r261210-r868:
//
//	POST /api/chat  {"model":"…Q4_K_M.gguf","stream":false}  → 500
//	  "chat generate failed: model …Q4_K_M.gguf not found"
//	POST /api/chat  {"stream":true}                          → 200 (путь уже
//	  использовал actualModel)
//	POST /api/generate {"stream":false}                      → 500 то же
//	POST /api/generate {"stream":true}                       → 200 + КАДР-ОШИБКА
//	POST /v1/chat/completions (OpenAI)                       → 200 (свой путь)
//
// Балансер на такой 500 срабатывал штатным guard'ом «устаревший снимок»: обновлял
// метрики, запускал загрузку (модель уже загружена → already_loaded) и отдавал
// клиенту 503 «retry». На повторе — снова 500: бесконечный цикл, в котором модель
// загружена и работает, а клиент не получает ответа.
//
// ПОЧЕМУ ТЕСТ СТРУКТУРНЫЙ. Сценарий требует реального C-моста (llama.cpp), в
// юнит-тесте не воспроизводим; но правило чисто структурное: «внутри ядра —
// разрешённое имя». Guard читает исходник функции и падает на `req.Model` в
// вызовах ядра, не давая дефекту вернуться при следующей правке.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// funcSourceR869 — исходный текст одной функции из файла пакета.
func funcSourceR869(t *testing.T, file, funcName string) string {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name == nil || fn.Name.Name != funcName {
			continue
		}
		start := fset.Position(fn.Pos()).Offset
		end := fset.Position(fn.End()).Offset
		if start < 0 || end > len(src) || start >= end {
			t.Fatalf("некорректные границы функции %s в %s", funcName, file)
		}
		return string(src[start:end])
	}
	t.Fatalf("функция %s не найдена в %s", funcName, file)
	return ""
}

// TestR869b_ChatCoreUsesResolvedModelName — нестриминговые ветки /api/chat
// (включая буферизованную vision) и все внутренние lookup'ы идут по
// разрешённому имени.
func TestR869b_ChatCoreUsesResolvedModelName(t *testing.T) {
	src := funcSourceR869(t, "handlers_chat.go", "handleChat")

	forbidden := []string{
		"generateBufferedOrImages(r.Context(), req.Model",
		"ComputeContextWarning(req.Model",
		"countTokensSafe(req.Model",
		"defaultAntipromptsForModel(req.Model",
		"recordLastPromptFromError(req.Model",
		"logOutgoingToolCalls(req.Model",
	}
	for _, f := range forbidden {
		if strings.Contains(src, f) {
			t.Errorf("handleChat: внутренний вызов по клиентскому имени: %q — "+
				"модель зарегистрирована под каноническим, ответ будет «model not found»", f)
		}
	}

	// Положительная сторона: ядро обязано вызываться с разрешённым именем.
	for _, want := range []string{
		"generateBufferedOrImages(r.Context(), actualModel",
		"countTokensSafe(actualModel",
		"ComputeContextWarning(actualModel",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("handleChat: ожидалось обращение к ядру по разрешённому имени (%q); "+
				"если правка переименовала переменную — обнови этот guard", want)
		}
	}
}

// TestR869b_GenerateCoreUsesResolvedModelName — /api/generate: ядро отдаёт
// разрешённое имя, а оба обработчика переключаются на него до генерации.
func TestR869b_GenerateCoreUsesResolvedModelName(t *testing.T) {
	core := funcSourceR869(t, "handlers_generate.go", "runGenerateCore")
	if !strings.Contains(core, "return params, prompt, promptModel, true") {
		t.Errorf("runGenerateCore обязан возвращать РАЗРЕШЁННОЕ имя (promptModel), " +
			"иначе handleGenerate продолжит генерацию по клиентскому `.gguf`")
	}

	for _, fn := range []string{"handleGenerate", "handleOllamaGenerate"} {
		src := funcSourceR869(t, "handlers_generate.go", fn)
		if !strings.Contains(src, "modelName = resolvedModel") {
			t.Errorf("%s: нет переключения на разрешённое имя (modelName = resolvedModel) — "+
				"генерация пойдёт по имени файла и воркер ответит «model not found»", fn)
		}
	}
}
