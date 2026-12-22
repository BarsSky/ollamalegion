// backend_rejections.go — R460 (2026-11-06): когда запрос уходит в
// ОЧЕРЕДЬ, в логе и в теле 503 видно, почему не подошёл КАЖДЫЙ бэкенд.
//
// ЖИВАЯ ЖАЛОБА (второй стенд, A10 ×2, 50 ГБ, Qwen3.8-27B): «есть свободный
// бэкенд, а запрос встал в очередь и ждал». По прежним логам ответить было
// нельзя: писалась одна строка «admission: request queued» без причин, а выбор
// бэкенда — молчаливая последовательность фильтров. Оператор видел простой и не
// мог отличить «свободен, но выключен оператором» от «свободен, но модели нет»
// (а это, по R459, осознанное решение: холодную копию не берём) и от «свободен,
// но это донор раскладки».
//
// ПРАВИЛО: причина отсутствия кандидата — такое же наблюдаемое значение, как
// окно или загрузка. Список причин строится ТЕМИ ЖЕ предикатами, что и реальный
// отбор (не копией условий), иначе он однажды начнёт врать.
package balancer

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/types"
)

// backendRejectionR460 — почему конкретный бэкенд не может взять запрос ПРЯМО
// СЕЙЧАС. Reason — машинный код (для фильтра в логах), Detail — числа для
// человека.
type backendRejectionR460 struct {
	// Numbers — R700: те же числа, но структурой. Detail удобен в логе, а
	// уведомлению и странице нужны значения по отдельности: «свободно 9480 МБ,
	// минимум 10240 МБ» собирается из них, а не выдёргивается из текста
	// (формат лога менялся трижды — парсить его нельзя).
	Numbers   *gateNumbersR700 `json:"numbers,omitempty"`
	BackendID string           `json:"backend_id"`
	Reason    string           `json:"reason"`
	Detail    string           `json:"detail,omitempty"`
}

// Коды причин (стабильные, их видно в логе и в теле 503).
const (
	rejectDonorOrWorkerR460 = "donor_or_group_worker"
	rejectDisabledR460      = "disabled_by_operator"
	rejectNotHealthyR460    = "not_healthy"
	rejectTypeR460          = "type_not_allowed"
	rejectNoMetricsR460     = "no_metrics"
	rejectModelAbsentR460   = "model_not_loaded"
	// R1100: target model already loaded/warming on this backend; starting a
	// second copy of the same model is not a load action.
	rejectModelPresentR460  = "model_already_loaded"
	rejectResourceLimitR460 = "resource_limit"
	rejectNoSlotsConfigR460 = "no_slots_configured"
	rejectSlotsBusyR460     = "all_slots_busy"
	// R479: селектор отбрасывает бэкенд при загрузке ≥ превью-порога (80% по
	// умолчанию), но в списке причин этого не было — «свободен (1 слот из 10),
	// а в очереди» оставалось необъяснимым.
	rejectOverLoadThresholdR460 = "over_load_threshold"
	// R480 (P1-8): кандидат не проходит гейт «нужного окна» R459. Раньше такая
	// причина существовала только в отдельной INFO-строке R459, а why_queued
	// показывал model_not_loaded/over_load_threshold — не то, что решило дело.
	rejectWindowTooSmallR460 = "window_too_small"
	// R493 (долг 11a): «свободный узел, но модель не влезает». R493 научился
	// выбирать узел под загрузку по свободной VRAM (запас 5 %) и пропускать те,
	// где модель не помещается, — но в why_queued этот отказ не попадал, и
	// оператор снова видел model_not_loaded вместо «need 21 GiB, free 5 GiB».
	rejectVRAMInsufficientR460 = "vram_insufficient"
	// R493 (долги 11a/11b): «на этом узле файла модели НЕТ на диске» и «каталог
	// узла недоступен». Оба состояния каталог (R91/R93) знал, но в why_queued
	// оператор видел на их месте model_not_loaded — то есть причину, которую
	// загрузкой НЕ устранить. Документация эти коды уже обещала
	// (docs/architecture/availability-first-r493.ru.md §4: `file_absent: <узел>`),
	// код их не выдавал — обещание и поведение разошлись.
	rejectFileAbsentR460         = "file_absent"
	rejectCatalogUnavailableR460 = "catalog_unavailable"
	// R659 (2026-11-20): свободный узел, но НУЖНОЕ ОКНО там не поднимется —
	// либо проверить нечем, либо не влезает. Раньше оба случая выглядели как
	// model_not_loaded («модель не загружена»), хотя загрузкой это НЕ лечится:
	// окно 201216 на 20.5 ГБ свободной VRAM не поднимется ни при какой попытке.
	// Отдельные коды нужны ровно затем, чтобы «почему заявка ждёт» отвечало
	// числами, а не «попробуйте ещё раз».
	rejectWindowFitUnknownR460 = "window_fit_unknown"
	rejectWindowDoesNotFitR460 = "window_does_not_fit"
	rejectModelLoadingR460     = "model_loading"
	// R696: у ЖЁСТКОГО ресурсного отказа появились имена. Раньше «диск полон» и
	// «RAM в критической зоне» попадали в общий `resource_limit` с текстом
	// «не проходит по лимитам ресурсов (VRAM/RAM)» — и оператор не видел, что
	// свободный узел с ТОЙ ЖЕ моделью исключён именно диском (живой архив:
	// `disk_free_mb=9480 min_required_mb=10240` при 1565 WARN без подавления).
	// Порог при этом не меняется: отказ остаётся отказом, но становится названным.
	rejectDiskLowR460     = "disk_low"
	rejectRAMCriticalR460 = "ram_critical"
)

// backendRejectionMoveR480 — контекст переезда сессии для списка причин.
// Передаётся вариативно, чтобы не менять сигнатуру у существующих вызовов.
type backendRejectionMoveR480 struct {
	// Порядок полей — под fieldalignment (линт): строка (указатели) первой,
	// число последним, иначе структура занимает лишние pointer-байты.
	NeedSource string
	Need       int
}

// backendRejectionsR460 — по одной причине на каждый бэкенд, который НЕ может
// обслужить запрос сейчас. Бэкенды, способные его взять, в список не попадают:
// если список непуст, а запрос всё равно в очереди — значит его забрал кто-то
// быстрее (это другая ситуация, и она видна в строке про захват слота).
func (p *Proxy) backendRejectionsR460(model string, bt types.BackendType, move ...*backendRejectionMoveR480) []backendRejectionR460 {
	if p == nil || len(p.backends) == 0 {
		return nil
	}
	var mv *backendRejectionMoveR480
	if len(move) > 0 {
		mv = move[0]
	}
	p.mu.RLock()
	defer p.mu.RUnlock()

	allowed := p.getAllowedTypesList(bt)
	out := make([]backendRejectionR460, 0, len(p.backends))
	for id, state := range p.backends {
		if state == nil || state.Backend == nil {
			continue
		}
		reason, detail := "", ""
		// R700: числа гейта. Заполняются ровно там, где причина названа, — из
		// тех же переменных, что попали в Detail, поэтому текст уведомления и
		// диагностическая строка не могут разойтись.
		var numbers *gateNumbersR700
		switch {
		case p.cannotHostModelR304(id):
			// Донор раскладки или воркер группы: своих копий не держит.
			reason = rejectDonorOrWorkerR460
			detail = "своих копий модели не держит (раскладка/донор)"
		case isDisabledBackendState(state):
			reason = rejectDisabledR460
			detail = "выключен оператором («не использовать»)"
		case state.Backend.Status != types.StatusHealthy:
			reason = rejectNotHealthyR460
			detail = "статус " + string(state.Backend.Status)
		case !isBackendTypeAllowed(normalizeBackendType(state.Backend.Type), allowed):
			reason = rejectTypeR460
			detail = "тип " + string(state.Backend.Type) + " не подходит для этого запроса"
		}

		if reason == "" {
			if p.metricsMgr == nil {
				reason = rejectNoMetricsR460
				detail = "метрик нет — загрузку модели проверить нельзя"
			} else if metrics, ok := p.metricsMgr.SnapshotBackendMetrics(id); !ok {
				reason = rejectNoMetricsR460
				detail = "метрик нет — загрузку модели проверить нельзя"
			} else if !p.backendHasModel(metrics, model) {
				// R659 (2026-11-20): «загрузка уже идёт» и «модели нет» — разные
				// причины. Первая означает «подожди, она поднимется», вторая —
				// «здесь её не будет». Раньше обе печатались как model_not_loaded,
				// и оператор шёл искать разницу в логах воркера.
				state.mu.Lock()
				_, warming := state.WarmingUpModels[model]
				state.mu.Unlock()
				startedAt, coldStarted := p.coldLoadStateR659.startedAtR659(id, model)
				switch {
				case warming:
					reason = rejectModelLoadingR460
					detail = "модель уже загружается на этом узле — заявка ждёт её готовности"
				case coldStarted:
					reason = rejectModelLoadingR460
					detail = fmt.Sprintf("загрузка начата %d с назад (R659: вместо пассивного ожидания) — узел поднимает модель",
						int(time.Since(startedAt).Seconds()))
				default:
					// Это НЕ ошибка: по R459 холодную копию под живую сессию не
					// берём. Но оператор должен видеть, что «свободный» бэкенд
					// свободен ровно потому, что модели на нём нет.
					reason = rejectModelAbsentR460
					detail = "модель не загружена (загрузка = минуты и, возможно, меньшее окно)"
					// R493 (долги 11a/11b): каталог узла отвечает, УСТРАНИМА ли
					// загрузка здесь. Порядок важен: «файла нет» и «каталог
					// недоступен» называются ВМЕСТО model_not_loaded, потому что
					// загрузкой они не лечатся, а VRAM решает только тогда, когда
					// файл на диске действительно есть.
					hasOnDisk, catalogKnown, files, dirErr, ageSec := p.backendCatalogPresenceR493(id, model)
					switch {
					case catalogKnown && dirErr != "":
						// R93: пустой список при dirError≠"" — это «каталог отвалился»,
						// а НЕ «моделей нет». Утверждать «файла нет» здесь нельзя.
						reason = rejectCatalogUnavailableR460
						detail = "каталог моделей узла недоступен, наличие файла проверить нельзя: " + dirErr
					case catalogKnown && !hasOnDisk:
						reason = rejectFileAbsentR460
						// Форма «файлов в каталоге: N» вместо «N файлов» намеренно: при
						// N=1 живой прогон 2026-11-14 показал «в каталоге 1 файлов», а
						// склонение по числу — это второй список правил в диагностике,
						// который однажды разойдётся с первым.
						detail = fmt.Sprintf(
							"файла модели нет на диске узла (файлов в каталоге: %d, снимок %d с назад) — загрузка здесь невозможна без копирования файла",
							files, ageSec)
					default:
						// R493 (долг 11a): если известно, что модель СЮДА не влезет,
						// «модель не загружена» — неполная причина: её нельзя
						// устранить загрузкой. Называем это числами, теми же, что
						// решают выбор узла под загрузку (R248/R493: размер × 1.05
						// против свободной VRAM).
						//
						// R818 (2026-11-30): но «не влезает в VRAM» ≠ «не хватает
						// памяти». ЖИВАЯ ЖАЛОБА ОПЕРАТОРА: «на втором стенде запас
						// RAM 50 ГБ, а зачастую глупые ошибки, что не хватает памяти,
						// хотя её много». В архивe 12:47 так и было: узел A10-126 при
						// 82 777 МБ свободной RAM попал в отказ с текстом «не влезает в
						// свободную VRAM (нужно 5788, свободно 813) — уменьшите
						// n_ctx/квант», хотя mmap-загрузка там была возможна.
						// Теперь отказ по VRAM называется только тогда, когда RAM
						// действительно не выручает: тот же предикат R787, что решает
						// допуск на пути выбора узла (canLoadModelNowR493).
						if needMB, freeMB, vramKnown := p.vramNeedVsFreeR493(id, model); vramKnown && float64(freeMB) < needMB {
							if allowRAM, shortfallMB, ramFreeMB, _, _, _ := p.ramFallbackAllowsLoadR787(
								id, model, needMB, float64(freeMB)); allowRAM {
								// Памяти хватает: это не «нехватка», а «загрузка будет
								// частично из RAM». Причина отказа — «модель не
								// загружена», и текст обязан это объяснять.
								reason = rejectModelAbsentR460
								detail = fmt.Sprintf(
									"модель не загружена; веса не влезают в свободную VRAM (нужно %s, свободно %s), "+
										"но загрузка возможна частично в RAM (недостаёт %s, свободно RAM %s, mmap)",
									formatGiBR493(needMB), formatGiBR493(float64(freeMB)),
									formatGiBR493(float64(shortfallMB)), formatGiBR493(float64(ramFreeMB)))
							} else {
								reason = rejectVRAMInsufficientR460
								detail = fmt.Sprintf("модель не влезает: need %s, free %s",
									formatGiBR493(needMB), formatGiBR493(float64(freeMB)))
								// R700: в МБ — так оператор сверяет с порогами и с
								// `system.diskFree`/vramFree в мониторе (обе величины в МБ).
								numbers = &gateNumbersR700{NeedMB: uint64(needMB + 0.5), FreeMB: uint64(freeMB)}
							}
						} else if mv != nil && mv.Need > 0 {
							// R659: размер весов влезает, но окно — нет. Это тот
							// самый случай, когда «подожди загрузку» не помогает:
							// окно 201216 на 20.5 ГБ свободной VRAM не поднимется,
							// и заявка честно ждёт свою копию.
							fit := p.coldLoadWindowFitR659(id, model, mv.Need)
							switch {
							case !fit.Verified:
								reason = rejectWindowFitUnknownR460
								detail = fmt.Sprintf("окно %d проверить нечем: %s", mv.Need, fit.Reason)
							case !fit.Fits:
								reason = rejectWindowDoesNotFitR460
								detail = fmt.Sprintf(
									"с окном %d не влезает: нужно %s (веса %s + KV %s + резерв %s), свободно %s",
									mv.Need, formatGiBR493(float64(fit.NeedMB)),
									formatGiBR493(float64(fit.WeightsMB)),
									formatGiBR493(float64(fit.KVMB)),
									formatGiBR493(float64(fit.ReserveMB)),
									formatGiBR493(float64(fit.FreeMB)))
								numbers = &gateNumbersR700{
									NeedMB: uint64(fit.NeedMB), FreeMB: uint64(fit.FreeMB), WindowNeed: mv.Need,
								}
							}
						}
					}
				}
			}
		}
		if reason == "" && mv != nil && mv.Need > 0 {
			// R480 (P1-8): «нужное окно» — такая же причина отказа, как слоты.
			if ok, why := p.sessionMoveKeepsWindowNeedR480(id, model, mv.Need, mv.NeedSource); !ok {
				reason = rejectWindowTooSmallR460
				detail = why
				// R700: окно кандидата — вторая половина сравнения. Берём его
				// тем же источником, что и гейт (loadedPerSeqNCtxKnownR480
				// внутри sessionMoveKeepsWindowNeedR480); «неизвестно» (0)
				// оставляем нулём — текст тогда честно опирается на Detail.
				numbers = &gateNumbersR700{WindowNeed: mv.Need}
				if have, known := p.loadedPerSeqNCtxKnownR480(id, model); known && have > 0 {
					numbers.WindowHave = have
				}
			}
		}
		if reason == "" && !p.checkResourceLimitsLocked(id) {
			reason = rejectResourceLimitR460
			detail = "не проходит по лимитам ресурсов (VRAM/RAM)"
			// R696: жёсткий отказ называется своими числами и своим кодом.
			// Порог и проверка — те же, что в checkResourceLimitsLocked
			// (hardResourceBlockByIDR696 → diskLowR696 / ramCriticalR696).
			if code, why, nums := p.hardResourceBlockByIDR696(id); code != "" {
				reason = code
				detail = why
				numbers = nums
			}
		}
		if reason == "" {
			state.mu.Lock()
			active, staticMax := state.ActiveReqs, state.Backend.MaxConcurrentReqs
			state.mu.Unlock()
			// R493: вместимость — ЭФФЕКТИВНАЯ (заявка узла → лимит оператора →
			// статика), как в tryAcquireSlot и в очереди (R71). Со статикой
			// список причин врал: «заняты все слоты (1/4)» на узле, который
			// физически принимает один запрос.
			maxReqs := state.Backend.EffectiveMaxConcurrentRequests()
			if capFromModelSlots := staticMax <= 0 && maxReqs <= 0; capFromModelSlots {
				reason = rejectNoSlotsConfigR460
				detail = "не задано maxConcurrentReqs — брать запросы нельзя"
			} else if active >= maxReqs {
				reason = rejectSlotsBusyR460
				detail = fmt.Sprintf("заняты все слоты (%d/%d)", active, maxReqs)
				numbers = &gateNumbersR700{SlotsActive: active, SlotsMax: maxReqs}
			} else if ratio := float64(active) / float64(maxReqs); ratio >= p.loadThresholdR479() {
				// R479: ровно тот порог, с которым селектор пропускает бэкенд.
				reason = rejectOverLoadThresholdR460
				detail = fmt.Sprintf("загрузка %.0f%% ≥ порога %.0f%% (свободно %d из %d слотов)",
					ratio*100, p.loadThresholdR479()*100, maxReqs-active, maxReqs)
				numbers = &gateNumbersR700{SlotsActive: active, SlotsMax: maxReqs}
			}
		}
		if reason == "" {
			continue // бэкенд способен взять запрос — это не «отказ»
		}
		out = append(out, backendRejectionR460{BackendID: id, Reason: reason, Detail: detail, Numbers: numbers})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].BackendID < out[j].BackendID })
	return out
}

// rejectionsSummaryR460 — одна строка для лога: «b1=all_slots_busy(заняты все
// слоты (1/1)); b2=disabled_by_operator».
func rejectionsSummaryR460(list []backendRejectionR460) string {
	if len(list) == 0 {
		return ""
	}
	parts := make([]string, 0, len(list))
	for _, r := range list {
		if r.Detail == "" {
			parts = append(parts, r.BackendID+"="+r.Reason)
			continue
		}
		parts = append(parts, r.BackendID+"="+r.Reason+"("+r.Detail+")")
	}
	return strings.Join(parts, "; ")
}

// loadThresholdR479 — порог загрузки, при котором селектор не берёт бэкенд.
// Одно место с истиной: раньше число 0.80 жило только в селекторе, а причины
// отказов R460 его не знали.
func (p *Proxy) loadThresholdR479() float64 {
	if p != nil && p.config != nil && p.config.Balancing.Prewarm.TriggerLoadThreshold > 0 {
		return p.config.Balancing.Prewarm.TriggerLoadThreshold
	}
	return 0.80
}
