// diag_summary_r476.go — R476 (2026-11-07): «всё, что нужно для разбора, в
// одном ответе».
//
// ЗАЧЕМ. Оператору, чтобы прислать данные со стенда, приходилось искать
// значения по пяти местам: /api/version, /api/v1/cluster, /api/v1/cppworker/
// model-profiles, .env стенда и логи. Один пропущенный флаг — и разбор снова
// строится на догадке. Здесь всё это сводится в один JSON, который WebUI
// показывает с кнопками копирования, а /api/v1/diag/bundle кладёт в архив.
//
// ЧЕГО ЗДЕСЬ НЕТ: секретов. Флаги идут по белому списку (токены, пароли и
// ключи в него не входят), снимок кластера секретов не содержит.
package api

import (
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/internal/contextopt"
	"ollama-loadbalancer/pkg/version"
)

// diagFlagWhitelistR476 — переменные, которые реально решают, как поведёт себя
// стенд. Белый список, а не всё окружение: в env есть токены и пароли.
var diagFlagWhitelistR476 = []string{
	// окно контекста и рост
	"LB_NCTX_RELOAD_ENABLED",
	"LB_NCTX_RELOAD_MAX_N_CTX",
	"LB_NCTX_RELOAD_ASYNC",
	"LB_NCTX_PREFLIGHT_ENABLED",
	"LB_NCTX_PREFLIGHT_ASYNC_RELOAD",
	"LB_NCTX_GROW_FOR_STREAM",
	"LB_NCTX_GROW_FOR_AGENTS",
	"LB_PREFLIGHT_EXACT_TOKENS",
	"LB_AGENT_WINDOW_BUDGET",
	"LB_AGENT_OUTPUT_RESERVE_TOKENS",
	"LB_PLACE_OVER_RELOAD",
	// R1108: бюджет graceful shutdown (проверяется при разборе рестартов)
	"LB_SHUTDOWN_DRAIN_SEC",
	// очередь и выбор бэкенда
	"LB_ADMISSION_WAIT_SEC",
	"LB_ADMISSION_KEEPALIVE_SEC",
	"LB_QUEUE_MAX_SIZE",
	"LB_MODEL_AFFINITY",
	"LB_SESSION_STICKINESS",
	"LB_AUTO_LOAD_ASYNC",
	"LB_AUTO_LOAD_WAIT_SEC",
	"LB_BACKEND_WAIT_SEC",
	// логи и трассировка
	"LB_LOG_LEVEL",
	"LB_LOG_BUFFER_ENTRIES",
	"LB_REQUEST_TRACE",
	// таймауты, о которых чаще всего спрашивают
	"LB_REQUEST_TIMEOUT",
	"LB_STREAMING_TIMEOUT_SEC",
	"LB_STREAMING_IDLE_TIMEOUT_SEC",
	"LB_FIRST_BYTE_TIMEOUT_DEFAULT_SEC",
	// порты
	"LB_PORT",
	"LB_API_PORT",
	"LB_OPENAI_PORT",
	// режим
	"LB_OPERATING_MODE",
	// R493 (12n): LB_ALGORITHM удалена — упоминание в дампе создавало бы
	// ощущение действующей настройки.
}

// diagFlagsSnapshotR476 — значения заданных флагов + список незаданных.
//
// Разделение важно: «переменная не задана» — это не то же самое, что «задана
// пустой». Оператор должен видеть, что значение придёт из дефолта кода, а не
// из .env, иначе разбор идёт по несуществующей настройке.
func diagFlagsSnapshotR476() map[string]interface{} {
	set := make(map[string]string, len(diagFlagWhitelistR476))
	unset := make([]string, 0, len(diagFlagWhitelistR476))
	for _, key := range diagFlagWhitelistR476 {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			set[key] = v
		} else {
			unset = append(unset, key)
		}
	}
	sort.Strings(unset)
	return map[string]interface{}{
		"set":   set,
		"unset": unset,
		"note":  "unset = переменная не задана в контейнере; действует значение по умолчанию из кода (см. docs/architecture/feature-switches.ru.md)",
	}
}

// handleDiagSummary — GET /api/v1/diag/summary.
func (s *Server) handleDiagSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
		return
	}
	s.writeJSON(w, http.StatusOK, s.diagSummaryPayloadR476())
}

// diagSummaryPayloadR476 — общий сборщик: его отдаёт /api/v1/diag/summary и
// кладёт в архив /api/v1/diag/bundle (одна логика — два потребителя).
func (s *Server) diagSummaryPayloadR476() map[string]interface{} {
	out := map[string]interface{}{
		"generated_at": time.Now().UTC().Format(time.RFC3339),
		"version":      version.Get().Fields(),
		"version_text": version.Get().String(),
		"flags":        diagFlagsSnapshotR476(),
		// R911: действующий порядок кандидатов (unified|leastconn) виден в
		// сводке и архиве диагностики, а не только в логе селектора.
		"selection_order": balancer.SelectionOrderModeR493(),
		// R982: последний план загрузки (R900) с шардами/VRAM/RAM/донорами —
		// та же картина, что в логе, но без чтения ротированного лога.
		"last_load_plan":    balancer.LastLoadPlanDiagnosticsR982(),
		"load_plan_history": balancer.LoadPlanHistoryR997(),
	}
	if s.config != nil {
		// nctxReload — конфигурация окна, всё целиком: так видно preflight,
		// async-режим, потолок и таймауты без выдёргивания по одному полю.
		//
		// R493-12c (дефект 1): это СЫРАЯ секция config.json. Действующие
		// значения могут отличаться, потому что LB_NCTX_* переопределяют её на
		// старте (см. balancer.applyNCtxReloadEnvOverrides). Живой факт из архива
		// второго стенда: в дампе рядом лежали auto_reload_max_n_ctx=131072,
		// preflight_enabled=false, preflight_async_reload=false — а preflight
		// работал асинхронно и поднял окно до 188416. Оператор читал сырое поле и
		// искал причину не там, поэтому ниже — отдельный блок действующих значений.
		out["nctx_reload"] = s.config.Balancing.NCtxReload
		out["nctx_reload_effective"] = diagNCtxReloadEffectiveR493(s.config.Balancing.NCtxReload)
		out["nctx_reload_note"] = "nctx_reload — сырая секция config.json; nctx_reload_effective учитывает " +
			"переопределения LB_NCTX_* (действующие значения); расхождение — норма, а не ошибка"
		out["operating_mode"] = s.config.Balancing.OperatingMode
	}
	if s.proxy != nil {
		out["cluster"] = s.proxy.GetClusterState()
		out["queue_stats"] = s.proxy.GetQueueStats()
		// Потолок окна считается той же формулой, что и в запросах — иначе
		// оператор снова увидит одно число в конфиге и другое в отказе.
		out["nctx_ceiling"] = nctxCeilingFor(s.proxy)
	}
	out["model_profiles"] = diagModelProfilesR476(s)
	// R762: журнал решений AutoTune — вместе с остальной диагностикой, чтобы
	// вопросы «почему окно поднималось и опускалось», «сколько планов отклонили
	// предохранители» и «насколько рекомендация расходится с фактом» разбирались по
	// числам, а не по ротированному логу. Попадает и в ZIP архива (summary.json).
	//
	// Текста клиента здесь нет: только имена моделей, коды причин и числа (R761).
	out["autotune_journal"] = balancer.AutoTuneJournalFieldsR762(32)
	// R765: строгая сверка контекста — политика, счётчики по кодам причин и число
	// записей журнала ходов. Вместе с autotune_journal это ответ на «почему модель
	// отвечает не то / почему клиент повторяет ход». Текста клиента нет (R761).
	out["context_guard"] = balancer.ContextGuardFieldsR765()
	// R790: ответы, обрезанные по length — «не хватило окна/бюджета на полный
	// ответ». Клиенту уходит обычный done-кадр, поэтому частота и причины видны
	// только здесь (и в архиве).
	out["truncations"] = balancer.TruncationFieldsR790()
	// C2: секция оптимизатора контекста без текста переписки/сводок. Числа,
	// режимы, счётчики; текст сводки виден только администратору в будущем
	// dry-run preview и сюда не попадает.
	out["context_optimizer"] = contextOptimizerDiagSummaryR915()
	// R792: повторы ходов — та самая «петля». Счётчики того же трекера, по
	// которому R758 пишет «клиент ПОВТОРЯЕТ тот же запрос»: видно, повторялся ли
	// ход, сколько лишних генераций это дало и какие именно, не вычитывая
	// ротированный лог. Метод nil-safe, поэтому вызов без проверки proxy.
	out["repeats"] = s.proxy.RepeatFieldsR792()
	// R477: последние сбои по стадиям — ответ на «какой компонент дал сбой».
	// Показываются в WebUI и попадают в архив (failures.json).
	out["recent_failures"] = balancer.RecentFailuresR477()
	// R910 (2026-12-18): последние model-запросы с явными load/reasoning-полями
	// и identity-кандидатами. Нужны, чтобы после повторного OpenWebUI/Cline
	// запроса увидеть, что реально пришло от клиента, а не догадываться по
	// итоговому профилю. Тексты сообщений сюда не попадают.
	out["recent_model_requests"] = balancer.ModelRequestDiagnosticsR910(32)
	// R1221: server-side terminal model operations (load/unload/pull/...), so
	// the diagnostic archive shows why a load failed after the HTTP request
	// returned. Active operations remain in /api/v1/models/operations.
	if s.proxy != nil {
		if mm := s.proxy.GetModelManager(); mm != nil {
			out["model_operations_recent"] = mm.GetRecentModelOperationsR1221(20)
		}
	}
	// R1218: явное предупреждение, когда один client fingerprint без
	// X-Client-ID используется несколькими беседами. Изоляция по conversation
	// fingerprint остаётся best-effort; оператор должен видеть это в архиве, а
	// не выяснять постфактум по совпавшим/перепутанным сессиям.
	out["identity_collision_warnings"] = balancer.ModelIdentityCollisionWarningsR1218(32)
	// R1250: measurements launched from the WebUI Tests pool. Stored on the
	// balancer so they travel with diagnostics; bounded, observational only.
	out["measurements_recent"] = s.measurementResultsForDiagR1250(measurementResultsDiagLimitR1250)
	// R910: владельцы загруженных копий (чат, ключ чата, аренда). Нужны, чтобы
	// после повторного запроса было видно, кто именно владеет моделью и не
	// потерялся ли владелец при смене sessionID.
	if s.proxy != nil {
		out["model_ownership"] = s.proxy.ModelOwnershipsR910()
	}
	// R715 (D3, часть 2): версии ВСЕХ сервисов, которые видит балансер.
	// До этого в сводке была только версия балансера, и по архиву нельзя было
	// утверждать, доехали ли правки WebUI (живой случай: balancer r708 при
	// webui r701). Секция ДОБАВЛЕНА: прежние поля не переименованы и не
	// изменены, поэтому старые потребители сводки читают её как раньше.
	out["services"] = s.diagServicesR715()
	// R786: флаги бэкендов — «флаги стенда», но по каждому воркеру: всё окружение
	// (секреты вырезаны), действующий конфиг и фактические параметры загруженных
	// моделей. Нужны, чтобы вопросы «какой флаг главнее» и «почему модель
	// загрузилась не так» разбирались по числам, а не догадками.
	out["backend_flags"] = s.diagBackendFlagsR786()
	return out
}

// contextOptimizerDiagSummaryR915 — безопасная секция диагностики без текста.
func contextOptimizerDiagSummaryR915() map[string]interface{} {
	store := contextopt.Default()
	if store == nil {
		return map[string]interface{}{"mode": "off", "stage": "unavailable"}
	}
	snap := store.Snapshot()
	return map[string]interface{}{
		"mode":               snap.Mode,
		"active":             snap.Active,
		"stage":              snap.Stage,
		"policy":             snap.Config.Policy,
		"summary":            snap.Config.Summary,
		"executor":           snap.Config.Executor,
		"backend":            snap.Config.Backend,
		"model":              snap.Config.Model,
		"window":             snap.Config.Window,
		"keep_relevance_pct": snap.Config.KeepRelevancePct,
		"sessions":           snap.Sessions,
		"warnings":           snap.Warnings,
		"runtime":            snap.Runtime,
	}
}

// diagModelProfilesR476 — профили моделей с действующим окном по каждой.
func diagModelProfilesR476(s *Server) map[string]interface{} {
	models := s.modelProfilesSnapshotR423()
	out := make(map[string]interface{}, len(models))
	for name, profile := range models {
		entry := map[string]interface{}{"profile": profile}
		if s.proxy != nil {
			entry["effective"] = effectiveWindowFor(s.proxy, name)
		}
		out[name] = entry
	}
	return out
}
