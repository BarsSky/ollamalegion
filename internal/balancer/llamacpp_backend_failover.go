package balancer

import (
	"errors"
	"strings"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

func autoloadWaitFailureR451(waitErr error, loadDone <-chan error) (error, bool) {
	if waitErr == nil {
		return nil, false
	}
	// Отложено из-за живых стримов — не «идёт загрузка» и не «провал».
	if IsDestructiveDeferredR292(waitErr) {
		return waitErr, true
	}
	// Реальная ошибка загрузки — текст actionable (файла нет / n_ctx не влезает).
	if strings.Contains(waitErr.Error(), "model load failed") {
		return waitErr, true
	}
	// R82: ожидание истекло, а загрузка могла уже провалиться (например, DNS
	// «no such host» у выпавшего бэкенда) — отдаём причину вместо «подожди».
	if loadErr := drainLoadFailure(loadDone); loadErr != nil {
		return loadErr, true
	}
	return nil, false
}

// maxBackendFailoverAttempts — сколько альтернативных копий пробуем, прежде чем
// вернуть ошибку клиенту.
const maxBackendFailoverAttempts = 3

// ensureModelLoadedWithFailover — R82: загрузить модель на выбранном бэкенде, а
// если он выпал (недоступен/ошибка транспортного уровня) — переехать на другую
// копию модели вместо 503.
//
// Возвращает (backendID, err); backendID может отличаться от исходного —
// вызывающий обязан обновить заголовок X-Backend-ID.
func (lr *LlamaCppRouter) ensureModelLoadedWithFailover(
	backendID, modelName string, opts warmupOptions,
) (string, error) {
	_, err := lr.ensureModelLoadedOnBackend(backendID, modelName, opts)
	if err == nil {
		return backendID, nil
	}

	// R292: операция отложена из-за живых стримов — НЕ переезжаем на другой узел
	// и НЕ считаем это провалом загрузки.
	//
	// Почему без failover: причина — не «этот бэкенд плохой», а «сейчас он занят
	// чужим стримом». Переезд на другую копию означал бы загрузку модели на
	// другом узле (минуты) ради запроса, который через пару секунд обслужится
	// здесь же, и заодно занял бы VRAM на втором узле. Клиенту честнее сказать
	// «занято, повтори».
	if IsDestructiveDeferredR292(err) {
		ridLog(lr_recentCtx()).Infow("ensureModelLoadedWithFailover: destructive op deferred, not failing over",
			"backend", backendID, "model", modelName, "error", err)
		return backendID, err
	}

	exclude := map[string]bool{backendID: true}

	// (0) R1121 (2026-12-25): worker ответил «модели нет на этом узле», но файл
	// модели подтверждён на другом узле — едем туда и грузим там. Живой дефект:
	// после выбора HOST-RTX-1 без файла клиент получал терминальный 404, хотя
	// файл лежал на cppworker-gpu/WIN-I9. R757 до загрузки срабатывает только
	// при уже опрошенном каталоге выбранного узла; здесь — по факту ответа
	// worker'а, поэтому срабатывает и при устаревшем каталоге.
	if isModelMissingLoadError(err) {
		if alt := lr.loadOnFileNodeWithFailover(backendID, modelName, opts, exclude); alt != "" {
			logger.Get().Warnw("R1121: модель не найдена на выбранном узле — переезд на узел с файлом",
				"model", modelName, "from", backendID, "to", alt, "error", err)
			return alt, nil
		}
	}

	// (1) Бэкенд выпал: статус не healthy, узел не отвечает или ошибка
	// транспортного уровня — переезжаем на любую другую подходящую копию/узел
	// (с загрузкой при необходимости).
	if lr.backendUnavailable(backendID) || IsConnectionLevelError(err) || errors.Is(err, errBackendUnreachableR82) {
		if alt := lr.loadOnAlternativeWithFailover(backendID, modelName, opts, exclude); alt != "" {
			return alt, nil
		}
		return backendID, err
	}

	// (2) Загрузка не удалась/не уложилась в окно ожидания, но рядом есть ГОТОВАЯ
	// копия модели — обслуживаем с неё, а не заставляем клиента ждать и ретраить.
	if alt := lr.selectReadyModelCopyExcluding(modelName, exclude); alt != "" {
		logger.Get().Warnw(i18n.T("balancer.llamacpp_backend_helpers.r82_ready_copy_after_load_failure_warn"),
			"model", modelName, "from", backendID, "to", alt, "error", err)
		return alt, nil
	}
	return backendID, err
}

// loadOnFileNodeWithFailover — R1121: выбрать узел, где КАТАЛОГ подтверждает
// файл модели, и загрузить/обслужить её там. Для ошибки «model not found»
// общего failover'а мало: любой healthy узел без файла снова вернёт 404.
//
// Возвращает ID бэкенда, на котором модель готова, либо "".
func (lr *LlamaCppRouter) loadOnFileNodeWithFailover(
	backendID, modelName string, opts warmupOptions, exclude map[string]bool,
) string {
	if lr == nil || lr.proxy == nil || modelName == "" || exclude == nil {
		return ""
	}
	for attempt := 0; attempt < maxBackendFailoverAttempts; attempt++ {
		// findLeastLoadedOnDisk проверяет: healthy, не донор/воркер группы,
		// файл модели подтверждён каталогом, ресурсные лимиты. Узлы без файла
		// сюда не попадают — именно это отличает R1121 от общего failover.
		alt := lr.proxy.findLeastLoadedBackendWithModelOnDiskExcluding(modelName, exclude)
		if alt == "" {
			return ""
		}
		if lr.backendReadyWithModelByMetrics(alt, modelName) {
			logger.Get().Warnw("R1121: модель уже загружена на узле с файлом — обслуживаем оттуда",
				"model", modelName, "from", backendID, "to", alt)
			return alt
		}
		if _, altErr := lr.ensureModelLoadedOnBackend(alt, modelName, opts); altErr == nil {
			logger.Get().Warnw("R1121: модель загружена на узле с файлом после 404 исходного узла",
				"model", modelName, "from", backendID, "to", alt)
			return alt
		} else {
			logger.Get().Warnw("R1121: загрузка на узле с файлом не удалась — пробуем следующий",
				"model", modelName, "from", backendID, "to", alt, "error", altErr)
		}
		exclude[alt] = true
	}
	return ""
}

// loadOnAlternativeWithFailover — попытка загрузить модель на альтернативных
// бэкендах (до maxBackendFailoverAttempts). Возвращает ID бэкенда, на котором
// модель готова, либо "".
func (lr *LlamaCppRouter) loadOnAlternativeWithFailover(
	backendID, modelName string, opts warmupOptions, exclude map[string]bool,
) string {
	for attempt := 0; attempt < maxBackendFailoverAttempts; attempt++ {
		alt := lr.selectLlamaCppBackendExcluding(modelName, exclude)
		if alt == "" {
			return ""
		}
		// R82: копия уже готова (узел отвечает, метрики говорят «модель
		// загружена») — обслуживаем без загрузки и ожидания.
		if lr.backendReadyWithModelByMetrics(alt, modelName) {
			logger.Get().Warnw(i18n.T("balancer.llamacpp_backend_helpers.r82_ready_copy_after_backend_failure_warn"),
				"model", modelName, "from", backendID, "to", alt)
			return alt
		}
		if _, altErr := lr.ensureModelLoadedOnBackend(alt, modelName, opts); altErr == nil {
			logger.Get().Warnw(i18n.T("balancer.llamacpp_backend_helpers.r82_live_copy_after_backend_failure_warn"),
				"model", modelName, "from", backendID, "to", alt)
			return alt
		}
		exclude[alt] = true
	}
	return ""
}

// selectReadyModelCopyExcluding — R82: бэкенд, на котором модель УЖЕ загружена
// (переезд без ожидания загрузки).
func (lr *LlamaCppRouter) selectReadyModelCopyExcluding(model string, exclude map[string]bool) string {
	if lr == nil || lr.proxy == nil || model == "" {
		return ""
	}
	if lr.proxy.replicationSelector != nil {
		for _, id := range lr.proxy.replicationSelector.GetGroupCandidates(model) {
			if !exclude[id] && !lr.backendUnavailable(id) {
				return id
			}
		}
	}
	return lr.proxy.findBackendWithModelExcluding(model, exclude, lr.proxy.getAllowedTypesList(types.BackendTypeLlamaCpp))
}

// errBackendUnreachableR82 — cppworker не отвечает (порт закрыт/DNS/таймаут).
// Отдельная ошибка нужна, чтобы failover отличил «узел мёртв» от «модель не
// загрузилась».
var errBackendUnreachableR82 = errors.New("backend unreachable")
