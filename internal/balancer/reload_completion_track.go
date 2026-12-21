// reload_track_r869.go — R869: фоновая загрузка (202) обязана доводиться до факта.
//
// ЖИВОЙ ДЕФЕКТ (A10-126). `POST /api/models/load` на рост окна воркер принимает
// как ФОНОВУЮ работу: 202 Accepted и через минуты модель поднимается с новым
// окном. Балансер же считал свой reload завершённым в момент ответа 202:
//
//   - заявка на reload (reloadDedup) снималась сразу → второй запрос не видел
//     «идёт перезагрузка» и запускал ВТОРУЮ загрузку той же модели;
//   - ожидание R771 («дождаться перезагрузки и обслужить») не срабатывало —
//     перезагрузки формально не было;
//   - в кэш окна писалось ЦЕЛЕВОЕ окно (ContextLength), а Window-per-slot
//     (ContextPerSeq) оставался от прошлой загрузки → резолвер и гейт роста
//     продолжали видеть старое окно и планировали рост заново;
//   - если воркер поднял окно МЕНЬШЕ запрошенного (гейт памяти: 43/64 слоя на
//     A10), это никак не запоминалось — каждый следующий ход снова просил тот
//     же рост.
//
// ЧТО ЗДЕСЬ. Одна фоновая задача, которую запускает executeAsyncReload после
// 202: опросить воркер до состояния «загружено», записать ФАКТ (окно на слот) в
// кэш/координатор и, если факт меньше запрошенного, запомнить потолок окна
// (R856) — тогда следующий запрос получает отказ с числами, а не новую загрузку.
//
// Границы: не начинаем загрузку и не выгружаем модель, только наблюдаем и
// записываем то, что воркер сообщил сам.
package balancer

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/pkg/logger"
)

const (
	// asyncReloadTrackPollR869 — как часто спрашиваем воркер о готовности.
	asyncReloadTrackPollR869 = 100 * time.Millisecond
	// asyncReloadTrackMissR869 — сколько ждём ПЕРВОГО признака загрузки.
	// Загрузка начинается сразу после 202, поэтому «ни loading, ни loaded нет»
	// в течение этого срока означает, что наблюдать нечего (старый воркер/тест).
	asyncReloadTrackMissR869 = 1500 * time.Millisecond
	// asyncReloadTrackCapR869 — верхняя граница наблюдения. Согласована с TTL
	// заявки reloadDedup (5 мин): наблюдение не должно переживать саму заявку.
	asyncReloadTrackCapR869 = 4 * time.Minute
)

// backendWindowR869 — что воркер сообщает о модели в /api/models.
type backendWindowR869 struct {
	perSeq int
	total  int
	state  string
}

// backendModelEntryR869 — одна запись модели в ответе /api/models.
type backendModelEntryR869 struct {
	Name          string `json:"name"`
	ID            string `json:"id"`
	State         string `json:"state"`
	ContextSize   int    `json:"context_size"`
	ContextLength int    `json:"contextLength"`
	ContextPerSeq int    `json:"context_per_seq"`
	PerSeqCamel   int    `json:"contextPerSeq"`
	Parallel      int    `json:"parallel"`
	MaxSlots      int    `json:"max_slots"`
}

// fetchBackendWindowR869 — один прямой опрос /api/models бэкенда.
//
// Читает и snake_case (`context_size`), и camelCase (`contextLength`) — старые
// сборки воркера отдают второе.
func (p *Proxy) fetchBackendWindowR869(backendID, modelName string) (backendWindowR869, bool) {
	if p == nil || backendID == "" || modelName == "" {
		return backendWindowR869{}, false
	}
	baseURL := p.backendHTTPAddrByID(backendID)
	if baseURL == "" {
		return backendWindowR869{}, false
	}
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(baseURL + "/api/models")
	if err != nil {
		return backendWindowR869{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return backendWindowR869{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return backendWindowR869{}, false
	}
	var doc struct {
		Models       []backendModelEntryR869 `json:"models"`
		LoadedModels []backendModelEntryR869 `json:"loaded_models"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return backendWindowR869{}, false
	}
	all := make([]backendModelEntryR869, 0, len(doc.Models)+len(doc.LoadedModels))
	all = append(all, doc.Models...)
	all = append(all, doc.LoadedModels...)
	for _, m := range all {
		name := m.Name
		if name == "" {
			name = m.ID
		}
		if !modelNameMatches(name, modelName) {
			continue
		}
		total := m.ContextSize
		if total <= 0 {
			total = m.ContextLength
		}
		perSeq := m.ContextPerSeq
		if perSeq <= 0 {
			perSeq = m.PerSeqCamel
		}
		slots := m.MaxSlots
		if slots <= 0 {
			slots = m.Parallel
		}
		if slots <= 0 {
			slots = 1
		}
		if perSeq <= 0 && total > 0 {
			perSeq = total / slots
		}
		state := strings.ToLower(strings.TrimSpace(m.State))
		if state == "" {
			state = "loaded"
		}
		return backendWindowR869{perSeq: perSeq, total: total, state: state}, true
	}
	return backendWindowR869{}, false
}

// awaitAsyncReloadCompletionR869 — дождаться фоновой загрузки и записать ФАКТ.
//
// Вызывается из executeAsyncReload ПОСЛЕ 202 и ДО возврата: заявка reloadDedup
// живёт, пока не вернётся fn, поэтому на всё время загрузки второй запрос видит
// «идёт перезагрузка» (и ждёт её по R771), а не запускает вторую.
func (p *Proxy) awaitAsyncReloadCompletionR869(backendID, modelName string, requestedTotal int) {
	if p == nil || backendID == "" || modelName == "" {
		return
	}
	budget := p.autoLoadWaitTimeoutForModel(modelName)
	if budget <= 0 || budget > asyncReloadTrackCapR869 {
		budget = asyncReloadTrackCapR869
	}
	start := time.Now()
	deadline := start.Add(budget)
	seenLoading := false
	firstMiss := start
	log := logger.Get()
	for {
		win, ok := p.fetchBackendWindowR869(backendID, modelName)
		switch {
		case ok && win.state != "loading":
			if win.perSeq <= 0 {
				log.Warnw("R869: загрузка завершилась, но воркер не сообщил окно — кэш не трогаем",
					"backend", backendID, "model", modelName,
					"waited_ms", time.Since(start).Milliseconds())
				return
			}
			p.cacheLoadedWindowActualR327(backendID, modelName, win.perSeq)
			if p.nctxReload != nil {
				p.nctxReload.SetLastKnownNCtxForModel(backendID, modelName, win.perSeq)
			}
			// Модель загружена — значит она ЕСТЬ: запись «модели нет» устарела
			// (тот же смысл, что в успешной ветке executeAsyncReload).
			p.clearModelMissing(backendID, modelName)
			// Разрушительная операция (unload+load) действительно состоялась:
			// теперь обрыв чужого стрима в окне атрибуции честно называется нашим.
			p.confirmDestructiveOpUnloadedR271(backendID, modelName)
			appliedTotal := win.total
			if appliedTotal <= 0 {
				appliedTotal = win.perSeq
			}
			// R856: окно меньше запрошенного — это потолок воркера. Запоминаем,
			// чтобы следующий запрос не планировал тот же рост (и не грузил
			// модель заново), а получил отказ с числами.
			p.noteReloadActualNCtxR856(backendID, modelName, requestedTotal, appliedTotal)
			log.Infow("R869: фоновая загрузка завершена — фактическое окно записано",
				"backend", backendID, "model", modelName,
				"requested_total_n_ctx", requestedTotal,
				"applied_per_seq_n_ctx", win.perSeq, "applied_total_n_ctx", appliedTotal,
				"waited_ms", time.Since(start).Milliseconds())
			return
		case ok:
			seenLoading = true
			firstMiss = time.Time{}
			if p.nctxReload != nil {
				p.nctxReload.TouchPending(backendID, modelName)
			}
		}
		if !seenLoading && !firstMiss.IsZero() && time.Since(firstMiss) > asyncReloadTrackMissR869 {
			log.Debugw("R869: признаков фоновой загрузки нет — наблюдение прекращено",
				"backend", backendID, "model", modelName,
				"waited_ms", time.Since(start).Milliseconds())
			return
		}
		if time.Now().After(deadline) {
			log.Warnw("R869: фоновая загрузка не завершилась за отведённое время — кэш не обновлён",
				"backend", backendID, "model", modelName,
				"waited_ms", time.Since(start).Milliseconds(),
				"budget_sec", int(budget.Seconds()))
			return
		}
		time.Sleep(asyncReloadTrackPollR869)
	}
}
