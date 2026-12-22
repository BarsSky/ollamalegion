// load_failure_reason.go — R83 (2026-09-25): машиночитаемая ПРИЧИНА провала загрузки.
//
// ЗАЧЕМ. До этой правки провал загрузки жил в реестре как свободный текст
// (load_failures.go: loadFailureEntry{At, Err string}) и отдавался как
// {"state":"failed","error":"..."}. Из строки нельзя было ни выбрать реакцию,
// ни построить понятное уведомление оператору: UI мог только показать сырой
// текст llama.cpp вроде "failed to open GGUF file models/qwen3.8:latest.gguf".
//
// Здесь — единый словарь причин. Он же уходит в /api/models (поле load_failure)
// и дальше по связке cppworker → agent → webui, где превращается в уведомление
// с числами и подсказкой.
//
// ВАЖНО: это ПОЛЕ ОТВЕТА, а не запроса. Строгий JSON-декодер cppworker
// (types.DecodeJSONRequest, DisallowUnknownFields) и guard-тесты на
// `reason`/`adaptiveStage` в телах ЗАПРОСОВ здесь ни при чём — протокол запросов
// не меняется.
package main

import (
	"errors"
	"strings"

	"ollama-loadbalancer/internal/cppbackend"
	"ollama-loadbalancer/pkg/logger"
)

// Коды причин провала загрузки. Строки стабильны — на них опираются agent,
// балансер и WebUI, поэтому меняются только вместе с ними.
const (
	// LoadFailureModelNotFound — файла модели нет (имя не разрезолвилось).
	LoadFailureModelNotFound = "model_not_found"
	// LoadFailureConfigOutOfBounds — запрошенный n_ctx вне физических границ.
	LoadFailureConfigOutOfBounds = "config_out_of_bounds"
	// LoadFailureInsufficientResources — не хватило памяти, ресурс не определён
	// (старые/общие тексты). Новые коды ниже уточняют VRAM и RAM (R973).
	LoadFailureInsufficientResources = "insufficient_resources"
	// LoadFailureInsufficientVRAM — не хватило видеопамяти (CUDA/VRAM-маркеры).
	LoadFailureInsufficientVRAM = "insufficient_vram"
	// LoadFailureInsufficientRAM — не хватило системной памяти (RAM-маркеры).
	LoadFailureInsufficientRAM = "insufficient_ram"
	// LoadFailureIncompleteSplit — не хватает частей split-GGUF (R974).
	LoadFailureIncompleteSplit = "incomplete_split"
	// LoadFailureRPCNotReady — RPC-донор не готов/недоступен при загрузке.
	LoadFailureRPCNotReady = "rpc_not_ready"
	// LoadFailureBusy — загрузка/модель занята (R974).
	LoadFailureBusy = "busy"
	// LoadFailureGGUFIncompatible — файл есть, но llama.cpp его не принял.
	LoadFailureGGUFIncompatible = "gguf_incompatible"
	// LoadFailureModelUnsupported — llama.cpp не знает АРХИТЕКТУРУ модели
	// (R697, 2026-11-24).
	//
	// Отдельный код, потому что это не «битый файл»: заголовок GGUF читается,
	// general.architecture называет архитектуру, которой нет в таблице сборки
	// (c/llama.cpp: src/llama-arch.cpp, LLM_ARCH_NAMES). Оператору бесполезно
	// «проверить файл» — нужно обновить сабмодуль и образ воркера, поэтому
	// ответ несёт причину, имя архитектуры и сборку llama.cpp (см.
	// model_unsupported.go).
	LoadFailureModelUnsupported = "model_unsupported"
	// LoadFailureModelSchemaUnsupported — архитектуру сборка ЗНАЕТ, но схема
	// тензоров не та: движок не нашёл ожидаемого тензора (R704, 2026-11-24).
	//
	// Отдельный код, потому что прежняя классификация отправляла такой текст в
	// model_not_found: в строке llama.cpp `check_tensor_dims: tensor
	// 'blk.24.attn_q.weight' not found` есть «not found», и машинный код врал —
	// файл на месте, архитектура распознана (иначе движок не дошёл бы до
	// тензоров). Живой случай — Inkling-2-Mini-UD-Q4_K_M.gguf на пине b12642:
	// файл loop-развёрнут (24 физических блока при block_count=48, ключ
	// num_loops), текущий загрузчик такую схему не читает. Лечится ре-экспортом
	// GGUF, а не поиском файла — поэтому и код отдельный. См.
	// model_schema_unsupported.go.
	LoadFailureModelSchemaUnsupported = "model_schema_unsupported"
	// LoadFailureInsufficientDisk — НА ДИСКЕ узла нет места (R758, 2026-11-25).
	//
	// ЗАЧЕМ ОТДЕЛЬНЫЙ КОД. До R758 «no space left on device» попадало либо в
	// insufficient_resources (и оператору говорили «не хватило ПАМЯТИ» — он шёл
	// уменьшать n_ctx), либо в unknown с сырым текстом. Живой разбор первого
	// стенда: загрузка не стартовала из-за 2.6 ГБ свободного места при пороге
	// 10 ГБ, и это было видно ТОЛЬКО одной строкой в колокольчике WebUI.
	// Диск и память — разные ресурсы с разными действиями: место освобождают
	// (удаляют неиспользуемые GGUF), память — уменьшением окна/слоёв.
	LoadFailureInsufficientDisk = "insufficient_disk"
	// LoadFailureBackendNotReady — бэкенд/менеджер моделей не инициализирован.
	LoadFailureBackendNotReady = "backend_not_ready"
	// LoadFailureTimeout — загрузка не уложилась в отведённое время.
	LoadFailureTimeout = "load_timeout"
	// LoadFailureAliasBroken — алиас есть, файл-источник пропал.
	LoadFailureAliasBroken = "alias_broken"
	// LoadFailureUnknown — не распознали; сырой текст сохраняется отдельно.
	LoadFailureUnknown = "unknown"
	// R1095: structured load-plan/fallback failures. The codes match
	// cppbackend.LoadPlanErrorR1095 and carry numbers in diagnostics.
	LoadFailureLoadPlanUnresolved             = "load_plan_unresolved"
	LoadFailureUnknownGeometryNoLocalFit      = "unknown_geometry_no_local_fit"
	LoadFailureInsufficientLocalMemory        = "insufficient_local_memory"
	LoadFailureInsufficientMemory             = "insufficient_memory"
	LoadFailureRPCLoadFailedLocalInsufficient = "rpc_load_failed_local_insufficient"
)

// LoadFailureReason — код причины (для JSON и для switch на клиентах).
type LoadFailureReason = string

// classifyLoadFailureReason определяет причину по ошибке и/или её тексту.
//
// Сначала пробуем ТИПИЗИРОВАННЫЕ ошибки (надёжнее строк), затем — текстовые
// признаки. Порядок проверок важен: например, "exceeds ... n_ctx" — это границы
// конфига, а не «модель не найдена», хотя llama.cpp в обоих случаях пишет
// "failed to load model".
func classifyLoadFailureReason(err error, errText string) LoadFailureReason {
	text := strings.ToLower(errText)
	if err != nil && text == "" {
		text = strings.ToLower(err.Error())
	}

	// --- типизированные ---
	// R1095: load-plan/fallback failures are typed and carry diagnostics;
	// do not reclassify them as a generic llama.cpp/OOM text.
	var planErr *cppbackend.LoadPlanErrorR1095
	if errors.As(err, &planErr) && planErr != nil && isLoadFailureReason(planErr.Code) {
		return planErr.Code
	}
	var irErr *InsufficientResourcesError
	if errors.As(err, &irErr) {
		return LoadFailureInsufficientResources
	}

	// R758: ДИСК проверяем ПЕРВЫМ среди текстовых признаков.
	//
	// Почему до ветки insufficient_resources: там маркер `strings.Contains(text,
	// "insufficient")`, и системный текст «insufficient disk space» попадал в неё,
	// то есть оператору сообщали про нехватку ПАМЯТИ. Почему до ветки gguf/
	// failed to load model: llama.cpp/ОС в таких случаях пишут оба текста.
	if isInsufficientDiskText(text) {
		return LoadFailureInsufficientDisk
	}

	// R697: ПЕРВОЙ текстовой проверкой — вердикт движка про архитектуру.
	//
	// ЖИВОЙ ФАКТ: llama.cpp на таком файле печатает
	// `llama_model_load: error loading model: unknown model architecture: 'inkling2'`,
	// а мост отдаёт «failed to load model from <путь>» (см.
	// internal/cppbackend/load_error_tail.go — причина теперь приклеивается к
	// ошибке). Проверка обязана стоять ДО общей ветки gguf/unsupported: иначе
	// осмысленный «архитектура не поддерживается сборкой» размазывается в
	// «формат/архитектура», и оператор идёт проверять целостность файла.
	if isModelUnsupportedText(text) {
		return LoadFailureModelUnsupported
	}

	// R704: ВТОРОЙ текстовой проверкой — «архитектура распознана, а схемы такой
	// нет».
	//
	// ЖИВОЙ ФАКТ (стенд, пин b12642, Inkling-2-Mini-UD-Q4_K_M.gguf):
	// `llama_model_load: error loading model: check_tensor_dims: tensor
	// 'blk.24.attn_q.weight' not found`. До этой проверки текст уходил в
	// model_not_found (ветка ниже ловит общее «not found»), и оператор шёл
	// проверять наличие файла, которого не теряли: файл лежит, arch прочитан,
	// движок ищет блоки, которых в файле нет (loop-развёрнутая схема).
	//
	// ПОЧЕМУ ИМЕННО ЗДЕСЬ. Проверка обязана стоять ПОСЛЕ вердикта про
	// архитектуру (иначе «unknown model architecture» размажется в «схема») и
	// ДО веток model_not_found/gguf_incompatible: в тексте есть «not found» и
	// «failed to load model», то есть обе ветки ниже его уже присвоили бы себе.
	// OOM и границы конфига сюда не попадают: в них нет имени тензора.
	if isModelSchemaUnsupportedText(text) {
		return LoadFailureModelSchemaUnsupported
	}

	switch {
	// R974: отдельные причины для неполного split-набора, неготового RPC и
	// занятости. Они проверяются до общих model_not_found/insufficient: те же
	// тексты иначе уходят в «файла нет» или «не хватило памяти».
	case isIncompleteSplitText(text):
		return LoadFailureIncompleteSplit
	case isRPCNotReadyText(text):
		return LoadFailureRPCNotReady
	case isBusyText(text):
		return LoadFailureBusy
	// Границы конфига: явные сообщения наших проверок.
	case strings.Contains(text, "exceeds ram-fallback-max-n-ctx"),
		strings.Contains(text, "exceeds the physically feasible maximum"),
		strings.Contains(text, "exceeds feasible_max_context"),
		strings.Contains(text, "n_ctx_infeasible"):
		return LoadFailureConfigOutOfBounds

	case isInsufficientResourcesText(text):
		// R973: различаем VRAM и RAM по маркерам, а не отправляем всё в общий
		// insufficient_resources. «CUDA error: out of memory» и «unable to
		// allocate CUDA0 buffer» должны говорить оператору про VRAM, а не
		// заставлять проверять файл/формат.
		if isInsufficientVRAMText(text) {
			return LoadFailureInsufficientVRAM
		}
		if isInsufficientRAMText(text) {
			return LoadFailureInsufficientRAM
		}
		return LoadFailureInsufficientResources

	case strings.Contains(text, "alias source"):
		return LoadFailureAliasBroken

	case strings.Contains(text, "no such file"), strings.Contains(text, "not found"),
		strings.Contains(text, "failed to open gguf file"),
		strings.Contains(text, "could not resolve model path"):
		return LoadFailureModelNotFound

	case strings.Contains(text, "timeout"), strings.Contains(text, "timed out"),
		strings.Contains(text, "deadline exceeded"):
		return LoadFailureTimeout

	case strings.Contains(text, "not initialized"), strings.Contains(text, "model manager"):
		return LoadFailureBackendNotReady

	case strings.Contains(text, "failed to load model"), strings.Contains(text, "llama_model_load"),
		strings.Contains(text, "gguf"), strings.Contains(text, "unsupported"),
		strings.Contains(text, "bad magic"), strings.Contains(text, "unknown architecture"):
		return LoadFailureGGUFIncompatible
	}
	return LoadFailureUnknown
}

// isInsufficientResourcesText — общие маркеры нехватки памяти (VRAM/RAM).
func isInsufficientResourcesText(text string) bool {
	for _, m := range []string{
		"insufficient", "out of memory", "cannot allocate", "oom",
		"failed to allocate", "unable to allocate", "failed to allocate cuda",
		"cuda error",
	} {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// isInsufficientVRAMText — нехватка именно видеопамяти по тексту ошибки.
func isInsufficientVRAMText(text string) bool {
	for _, m := range []string{
		"cuda", "vram", "gpu", "cublas", "ggml_cuda", "rocm",
	} {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// isInsufficientRAMText — нехватка системной памяти по явным маркерам.
// Общие «out of memory» без RAM-маркера остаются insufficient_resources:
// по такому тексту нельзя честно выбрать между VRAM и RAM.
func isInsufficientRAMText(text string) bool {
	for _, m := range []string{
		"insufficient ram", "not enough ram", "out of ram", "ram is full",
		"host memory", "system memory", "cpu memory", "cannot allocate memory",
		"failed to allocate memory", "unable to allocate memory", "memory allocation failed",
	} {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// isIncompleteSplitText — неполный набор split-GGUF.
func isIncompleteSplitText(text string) bool {
	if strings.Contains(text, "incomplete split") || strings.Contains(text, "split parts missing") {
		return true
	}
	return strings.Contains(text, "split") &&
		(strings.Contains(text, "missing") || strings.Contains(text, "not complete") ||
			strings.Contains(text, "incomplete"))
}

// isRPCNotReadyText — RPC-узел не готов к загрузке.
func isRPCNotReadyText(text string) bool {
	if !strings.Contains(text, "rpc") {
		return false
	}
	for _, m := range []string{
		"not ready", "not enabled", "not listening", "not started",
		"connection refused", "failed to connect", "unavailable", "no rpc servers",
	} {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// isBusyText — модель/слот занят, повтор может помочь позже.
func isBusyText(text string) bool {
	return strings.Contains(text, "busy") || strings.Contains(text, "active queries")
}

// isInsufficientDiskText — «это отказ из-за нехватки МЕСТА НА ДИСКЕ?».
//
// Маркеры — системные тексты ENOSPC и то, что печатают загрузчики при записи
// файла: Linux `no space left on device`, Windows `There is not enough space on
// the disk`, glibc `ENOSPC`, а также наши собственные формулировки
// («insufficient disk space», «не хватает места на диске»).
//
// Список узкий намеренно: широкий маркер «space» ловил бы «context space» и
// обычные сообщения про окно контекста.
func isInsufficientDiskText(text string) bool {
	if text == "" {
		return false
	}
	for _, m := range []string{
		"no space left on device",
		"no space left",
		"enospc",
		"disk full",
		"disk is full",
		"insufficient disk space",
		"not enough space on the disk",
		"not enough disk space",
		"недостаточно места на диске",
		"нет места на диске",
		"мало места на диске",
	} {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

// logDiskLoadFailureR758 — отдельная строка в логе воркера при нехватке места.
//
// ЖИВАЯ ЖАЛОБА: «проблема была в малом месте на диске, но это удалось поймать
// только в строке уведомлений у колокольчика, никаких больше упоминаний не
// увидел». В логе воркера оставался только сырой текст llama.cpp («failed to
// load model»), по которому ресурс не опознать. Теперь причина, ресурс и текст —
// одной записью Error (не WARN: пока места нет, загрузка не пойдёт, это
// состояние, а не событие).
//
// Отдельная функция, а не код в load_failures.go: тот файл намеренно не тянет
// логгер (там только реестр), и добавление импорта сдвигало бы структуры,
// которые проверяет fieldalignment.
func logDiskLoadFailureR758(model, reason, errText string) {
	if reason != LoadFailureInsufficientDisk || logger.Get() == nil {
		return
	}
	logger.Get().Errorw("R758: загрузка невозможна — на диске узла НЕТ МЕСТА",
		"model", model, "reason", reason, "error", errText,
		"meaning", "это не нехватка памяти и не битый файл: место на диске узла",
		"next_step", "освободите место (удалите неиспользуемые GGUF) или ослабьте resources.disk.minFreeMB, если запас действительно есть")
}

// isLoadFailureReason валиден ли код (для клиентов, которые присылают его назад
// в запросах — например, при подтверждении «показывал уведомление»).
func isLoadFailureReason(reason string) bool {
	switch reason {
	case LoadFailureModelNotFound, LoadFailureConfigOutOfBounds,
		LoadFailureInsufficientResources, LoadFailureInsufficientVRAM,
		LoadFailureInsufficientRAM, LoadFailureGGUFIncompatible,
		LoadFailureBackendNotReady, LoadFailureTimeout,
		LoadFailureAliasBroken, LoadFailureUnknown,
		LoadFailureModelUnsupported, LoadFailureModelSchemaUnsupported,
		LoadFailureInsufficientDisk, LoadFailureIncompleteSplit,
		LoadFailureRPCNotReady, LoadFailureBusy,
		LoadFailureLoadPlanUnresolved, LoadFailureUnknownGeometryNoLocalFit,
		LoadFailureInsufficientLocalMemory, LoadFailureInsufficientMemory,
		LoadFailureRPCLoadFailedLocalInsufficient:
		return true
	}
	return false
}

// loadFailureSeverity — насколько причина требует внимания оператора.
// Используется уведомлениями: config_out_of_bounds и insufficient_resources —
// это про конфиг/железо (оператор может исправить), gguf_incompatible и
// model_not_found — про конкретную модель, timeout — транзиентная.
func loadFailureSeverity(reason LoadFailureReason) string {
	switch reason {
	case LoadFailureConfigOutOfBounds, LoadFailureInsufficientResources,
		LoadFailureInsufficientVRAM, LoadFailureInsufficientRAM,
		LoadFailureIncompleteSplit, LoadFailureLoadPlanUnresolved,
		LoadFailureUnknownGeometryNoLocalFit, LoadFailureInsufficientLocalMemory,
		LoadFailureInsufficientMemory, LoadFailureRPCLoadFailedLocalInsufficient:
		return "error"
	// R758: место на диске — не «память». Оператор действует иначе (освободить
	// место / удалить старые GGUF), поэтому error, а не warning.
	case LoadFailureInsufficientDisk:
		return "error"
	// R697: не «файл сломан», а «сборка не знает эту архитектуру» — оператору
	// действовать (обновить сабмодуль/образ), поэтому error, а не warning.
	//
	// R704: то же для «схема файла не поддержана» — действовать нужно
	// (ре-экспорт GGUF или новый загрузчик), повтор загрузки не поможет.
	case LoadFailureModelNotFound, LoadFailureGGUFIncompatible, LoadFailureAliasBroken,
		LoadFailureModelUnsupported, LoadFailureModelSchemaUnsupported:
		return "error"
	case LoadFailureTimeout, LoadFailureBackendNotReady,
		LoadFailureRPCNotReady, LoadFailureBusy:
		return "warning"
	}
	return "warning"
}
