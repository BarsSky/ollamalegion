// backend_bindings.go — R862 (2026-12-07): API ЯВНОЙ связки «мастер → доноры».
//
// ЗАЧЕМ. Владелец проекта: «на странице бэкенд следует полностью переделать
// таблицу по настройке ролей и таблицу по связыванию мастера с донором …
// непонятно, что и как отрабатывает, есть ли реакция на действия … переработать
// следует сразу по варианту точного выбора принадлежности к мастеру донора. И с
// явной отбивкой с подтверждением и проверкой статуса узла».
//
// Серверная половина здесь отвечает на три вопроса оператора, на которые раньше
// не отвечал никто:
//  1. ЧТО ИМЕННО изменится — dryRun показывает планируемые смены ролей, состав
//     раскладки по каждому мастеру и отказы ДО записи на диск;
//  2. СТАТУС КАЖДОГО УЗЛА — поднят ли rpc-server, слушает ли порт, доступен ли он
//     с балансера, совпадают ли сборки llama.cpp и протокол RPC (иначе раскладка
//     не поедет — R114/R115);
//  3. ЧТО ПОЛУЧИЛОСЬ — after-apply отчёт с фактически применённым составом и
//     причиной деградации, а не «нажал и тишина».
//
// Контракт:
//
//	GET  /api/v1/backends/bindings — сохранённые связки + статусы узлов;
//	POST /api/v1/backends/bindings — {"bindings":{master:[donor…]},
//	                                  "dryRun":true|false}.
//
// dryRun НИЧЕГО не меняет (ни диск, ни роли, ни раскладку) — это подтверждение
// перед применением. Реальное применение: роли main/donor выставляются (занятый
// генерацией узел откладывается по правилам R770), связка персистится в
// backend-bindings.json, гард раскладки применяет состав, rpc-server доноров
// поднимается в фоне.
package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// restoreBackendBindings — поднять сохранённые связки с диска (R862).
//
// Вызывается ДО restoreBackendRoles: тот сразу прогоняет гард раскладки, и без
// связок гард успел бы раздать мастеру «всех доноров по старым правилам».
func (s *Server) restoreBackendBindings() {
	store, ok := s.overridesStore.(BackendBindingsStore)
	if !ok || store == nil {
		return
	}
	bindings, exists, err := store.LoadBackendBindings()
	if err != nil {
		logger.Get().Warnw(i18n.T("api.backend_bindings.load_failed"), "error", err)
		return
	}
	if !exists {
		return
	}
	if s.proxy != nil {
		s.proxy.SetRPCBindings(bindings)
	}
	logger.Get().Infow(i18n.T("api.backend_bindings.restored"), "masters", len(bindings))
}

// persistBackendBindings — записать связки на диск (best-effort, как роли).
func (s *Server) persistBackendBindings(bindings map[string][]string) error {
	store, ok := s.overridesStore.(BackendBindingsStore)
	if !ok || store == nil {
		return nil
	}
	if err := store.SaveBackendBindings(bindings); err != nil {
		logger.Get().Warnw(i18n.T("api.backend_bindings.save_failed"), "error", err)
		return err
	}
	return nil
}

// bindingNodeR862 — статус одного узла для таблицы связок.
//
// Поля намеренно «плоские»: WebUI не должен выводить статус загрузки из
// отсутствия ошибки. Пустое значение checks.known = узел ещё не отчитался.
type bindingNodeR862 struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Host     string `json:"host"`
	Type     string `json:"type"`
	Role     string `json:"role"`
	Status   string `json:"status"`
	Disabled bool   `json:"disabled,omitempty"`
	// RPCNode — собственный узел раскладки: запущен ли процесс, слушает ли порт.
	RPCNode struct {
		Known     bool   `json:"known"`
		Enabled   bool   `json:"enabled"`
		Running   bool   `json:"running"`
		Listening bool   `json:"listening"`
		Reachable bool   `json:"reachable"`
		Port      int    `json:"port,omitempty"`
		CheckedAt string `json:"checkedAt,omitempty"`
	} `json:"rpcNode"`
	// Сборка узла: расхождение делает раскладку нерабочей (R114/R115).
	LlamaBuild    string `json:"llamaBuild,omitempty"`
	WorkerVersion string `json:"workerVersion,omitempty"`
	RPCProto      string `json:"rpcProto,omitempty"`
	// BoundTo — мастер, которому узел привязан явно ("" — никому).
	BoundTo string `json:"boundTo,omitempty"`
	// DonorFor — мастер по роли (для узлов без явной связки), "" — нет.
	DonorFor string `json:"donorFor,omitempty"`
	// ActiveStreams — идёт ли генерация: смена роли будет отложена (R770).
	ActiveStreams int `json:"activeStreams"`
}

// bindingPlanR862 — что произойдёт с одним мастером.
type bindingPlanR862 struct {
	MasterID   string            `json:"masterId"`
	MasterHost string            `json:"masterHost,omitempty"`
	DonorIDs   []string          `json:"donorIds"`
	Donors     []bindingNodeR862 `json:"donors"`
	// Servers — адреса, которые получат мастер (после проверки живости).
	Servers []string `json:"servers"`
	// Excluded — доноры, чей узел не готов (не попадут в раскладку).
	Excluded []string `json:"excluded,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	NodeUp   bool     `json:"nodeUp"`
}

// bindingStateR862 — GET-ответ.
type bindingStateR862 struct {
	Bindings  map[string][]string `json:"bindings"`
	Nodes     []bindingNodeR862   `json:"nodes"`
	Masters   []bindingNodeR862   `json:"masters"`
	Donors    []bindingNodeR862   `json:"donors"`
	Layout    map[string]any      `json:"layout,omitempty"`
	Generated string              `json:"generatedAt"`
}

// handleBackendBindingsR862 — GET/POST /api/v1/backends/bindings.
func (s *Server) handleBackendBindingsR862(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		s.writeJSON(w, http.StatusOK, s.bindingsStateR862())
	case http.MethodPost:
		s.applyBindingsR862(w, r)
	default:
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

// bindingsStateR862 — состояние для панели: узлы + сохранённые связки.
func (s *Server) bindingsStateR862() bindingStateR862 {
	out := bindingStateR862{
		Bindings:  map[string][]string{},
		Nodes:     []bindingNodeR862{},
		Masters:   []bindingNodeR862{},
		Donors:    []bindingNodeR862{},
		Layout:    map[string]any{},
		Generated: time.Now().UTC().Format(time.RFC3339),
	}
	if s.proxy == nil {
		return out
	}
	out.Bindings = s.proxy.RPCBindings()
	all := s.proxy.GetAllBackends()
	for i := range all {
		b := &all[i]
		if b.Type != "" && b.Type != types.BackendTypeLlamaCpp {
			continue
		}
		node := s.bindingNodeR862(b)
		out.Nodes = append(out.Nodes, node)
		switch node.Role {
		case types.BackendRoleMain:
			out.Masters = append(out.Masters, node)
		case types.BackendRoleDonor:
			out.Donors = append(out.Donors, node)
		}
	}
	sort.Slice(out.Nodes, func(i, j int) bool { return out.Nodes[i].ID < out.Nodes[j].ID })
	sort.Slice(out.Masters, func(i, j int) bool { return out.Masters[i].ID < out.Masters[j].ID })
	sort.Slice(out.Donors, func(i, j int) bool { return out.Donors[i].ID < out.Donors[j].ID })
	for _, m := range out.Masters {
		st := s.proxy.LayoutGuardStatus(m.ID)
		out.Layout[m.ID] = st
	}
	return out
}

// bindingNodeR862 — снимок статуса узла (без сети, кроме reachable из отчёта).
func (s *Server) bindingNodeR862(b *types.Backend) bindingNodeR862 {
	if b == nil {
		return bindingNodeR862{}
	}
	n := bindingNodeR862{
		ID:       b.ID,
		Name:     b.Name,
		Host:     b.Host,
		Type:     string(b.Type),
		Role:     strings.TrimSpace(b.Role),
		Status:   string(b.Status),
		Disabled: b.Disabled,
	}
	if s.proxy != nil {
		rep := s.proxy.RPCNodeReport(b.ID)
		n.RPCNode.Known = rep.Known
		n.RPCNode.Enabled = rep.Enabled
		n.RPCNode.Running = rep.Running
		n.RPCNode.Listening = rep.Listening
		n.RPCNode.Reachable = rep.Reachable
		n.RPCNode.Port = rep.Port
		n.RPCNode.CheckedAt = rep.CheckedAt
		n.ActiveStreams = s.activeStreamsR770(b.ID)
	}
	n.LlamaBuild = strings.TrimSpace(b.BuildInfo)
	n.WorkerVersion = strings.TrimSpace(b.WorkerVersion)
	n.RPCProto = strings.TrimSpace(b.WorkerRPCProto)
	return n
}

// applyBindingsR862 — POST: проверка (dryRun) или применение связок.
func (s *Server) applyBindingsR862(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Bindings map[string][]string `json:"bindings"`
		DryRun   bool                `json:"dryRun"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if req.Bindings == nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bindings is required (empty object clears all)"})
		return
	}
	if s.proxy == nil {
		s.writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "proxy is not ready"})
		return
	}
	normalized := normalizeBindingsAPI862(req.Bindings)

	rejected := make([]map[string]string, 0)
	warnings := make([]map[string]string, 0)
	plans := make([]bindingPlanR862, 0)
	roleChanges := make([]map[string]string, 0)
	deferred := make([]map[string]any, 0)
	donorOwner := map[string]string{}

	// Самопривязку проверяем по СЫРОМУ телу: normalize её отбрасывает как мусор,
	// а оператор (или скрипт) должен узнать, что запрос бессмысленный, — иначе
	// «мастер сам себе донор» молча превратился бы в «связки нет».
	for rawMaster, rawDonors := range req.Bindings {
		m := strings.TrimSpace(rawMaster)
		if m == "" {
			continue
		}
		for _, rawDonor := range rawDonors {
			if d := strings.TrimSpace(rawDonor); d != "" && d == m {
				rejected = append(rejected, map[string]string{
					"backendId": m,
					"error":     i18n.T("api.backend_bindings.self_donor_hint"),
				})
			}
		}
	}
	if len(rejected) > 0 {
		s.writeJSON(w, http.StatusOK, map[string]any{
			"status":   "rejected",
			"dryRun":   req.DryRun,
			"bindings": normalized,
			"plans":    plans,
			"rejected": rejected,
			"warnings": warnings,
		})
		return
	}

	masterIDs := make([]string, 0, len(normalized))
	for m := range normalized {
		masterIDs = append(masterIDs, m)
	}
	sort.Strings(masterIDs)

	for _, masterID := range masterIDs {
		master := s.proxy.GetBackend(masterID)
		if master == nil {
			rejected = append(rejected, map[string]string{"backendId": masterID, "error": i18n.T("api.backend_bindings.master_not_found")})
			continue
		}
		if master.Type != "" && master.Type != types.BackendTypeLlamaCpp {
			rejected = append(rejected, map[string]string{"backendId": masterID, "error": i18n.T("api.backend_bindings.master_not_llama")})
			continue
		}
		plan := bindingPlanR862{MasterID: masterID, MasterHost: master.Host, DonorIDs: []string{}}
		masterNode := s.bindingNodeR862(master)
		plan.NodeUp = masterNode.Status == string(types.StatusHealthy)

		for _, donorID := range normalized[masterID] {
			if donorID == masterID {
				rejected = append(rejected, map[string]string{"backendId": donorID, "error": i18n.T("api.backend_bindings.self_donor")})
				continue
			}
			if prev, dup := donorOwner[donorID]; dup {
				rejected = append(rejected, map[string]string{"backendId": donorID,
					"error": i18n.T("api.backend_bindings.donor_already_bound", prev)})
				continue
			}
			donor := s.proxy.GetBackend(donorID)
			if donor == nil {
				rejected = append(rejected, map[string]string{"backendId": donorID, "error": i18n.T("api.backend_bindings.donor_not_found")})
				continue
			}
			if donor.Type != "" && donor.Type != types.BackendTypeLlamaCpp {
				rejected = append(rejected, map[string]string{"backendId": donorID, "error": i18n.T("api.backend_bindings.donor_not_llama")})
				continue
			}
			if strings.TrimSpace(donor.Role) == types.BackendRoleMain {
				rejected = append(rejected, map[string]string{"backendId": donorID,
					"error": i18n.T("api.backend_bindings.donor_is_main")})
				continue
			}
			donorNode := s.bindingNodeR862(donor)
			donorOwner[donorID] = masterID
			plan.DonorIDs = append(plan.DonorIDs, donorID)
			plan.Donors = append(plan.Donors, donorNode)

			// Проверка статуса узла — то, чего не хватало: оператор видит,
			// поднимется ли вообще раскладка на этом доноре.
			if !donorNode.RPCNode.Running {
				plan.Warnings = append(plan.Warnings,
					i18n.T("api.backend_bindings.warn_rpc_not_running", labelOfR862(donorNode)))
			} else if !donorNode.RPCNode.Listening {
				plan.Warnings = append(plan.Warnings,
					i18n.T("api.backend_bindings.warn_rpc_port_not_listening", labelOfR862(donorNode), donorNode.RPCNode.Port))
			} else if !donorNode.RPCNode.Reachable {
				plan.Warnings = append(plan.Warnings,
					i18n.T("api.backend_bindings.warn_rpc_unreachable", labelOfR862(donorNode)))
			}
			if donorNode.Status != "" && donorNode.Status != string(types.StatusHealthy) {
				plan.Warnings = append(plan.Warnings,
					i18n.T("api.backend_bindings.warn_node_status", labelOfR862(donorNode), donorNode.Status))
			}
			// Сборки обязаны совпадать: протокол RPC чувствителен к коммиту
			// llama.cpp (R114/R115), иначе загрузка падает таймаутом.
			if !buildsCompatibleR862(masterNode, donorNode) {
				rejected = append(rejected, map[string]string{"backendId": donorID,
					"error": i18n.T("api.backend_bindings.build_mismatch",
						versionLabelR862(masterNode), versionLabelR862(donorNode))})
				plan.DonorIDs = plan.DonorIDs[:len(plan.DonorIDs)-1]
				plan.Donors = plan.Donors[:len(plan.Donors)-1]
				continue
			} else if versionLabelR862(masterNode) == "" || versionLabelR862(donorNode) == "" {
				plan.Warnings = append(plan.Warnings,
					i18n.T("api.backend_bindings.warn_build_unknown", labelOfR862(donorNode)))
			}
			// Планируемые смены ролей (показываем ДО применения).
			if strings.TrimSpace(donor.Role) != types.BackendRoleDonor {
				roleChanges = append(roleChanges, map[string]string{
					"backendId": donorID, "from": strings.TrimSpace(donor.Role), "to": types.BackendRoleDonor,
				})
			}
			if donorNode.ActiveStreams > 0 && strings.TrimSpace(donor.Role) != types.BackendRoleDonor {
				deferred = append(deferred, map[string]any{
					"backendId": donorID, "role": types.BackendRoleDonor,
					"reason": "busy", "activeStreams": donorNode.ActiveStreams,
				})
			}
		}
		if strings.TrimSpace(master.Role) != types.BackendRoleMain {
			roleChanges = append(roleChanges, map[string]string{
				"backendId": masterID, "from": strings.TrimSpace(master.Role), "to": types.BackendRoleMain,
			})
		}
		if len(plan.DonorIDs) == 0 {
			plan.Servers = []string{}
			plan.Excluded = []string{}
			plans = append(plans, plan)
			continue
		}
		// Предварительный список адресов: тот же список, который потом получит
		// гард. Показываем ДО применения — иначе оператор не знает, что уйдёт
		// мастеру, и не может заметить выпавший узел.
		plan.Servers = s.previewServersR862(masterID, plan.DonorIDs)
		if len(plan.Servers) < len(plan.DonorIDs) {
			for _, id := range plan.DonorIDs {
				if !serversContainR862(plan.Servers, id, s) {
					plan.Excluded = append(plan.Excluded, id)
				}
			}
		}
		plans = append(plans, plan)
	}

	resp := map[string]any{
		"status":      "dry_run",
		"dryRun":      req.DryRun,
		"bindings":    normalized,
		"plans":       plans,
		"roleChanges": roleChanges,
		"rejected":    rejected,
		"warnings":    warnings,
		"deferred":    deferred,
	}
	if len(rejected) > 0 {
		// Ошибка структурная (узел/тип/сборка): не применяем ВООБЩЕ, чтобы
		// оператор увидел причину, а не половину связки.
		resp["status"] = "rejected"
		s.writeJSON(w, http.StatusOK, resp)
		return
	}
	for _, plan := range plans {
		for _, w := range plan.Warnings {
			warnings = append(warnings, map[string]string{"backendId": plan.MasterID, "message": w})
		}
	}
	resp["warnings"] = warnings
	if req.DryRun {
		s.writeJSON(w, http.StatusOK, resp)
		return
	}

	// --- применение -------------------------------------------------------
	s.proxy.SetRPCBindings(normalized)
	if err := s.persistBackendBindings(normalized); err != nil {
		resp["persistWarning"] = err.Error()
	}
	applied := make([]map[string]any, 0, len(plans))
	historyMasters := make([]bindingHistoryMasterR928, 0, len(plans))
	for i := range plans {
		plan := &plans[i]
		// Роли: мастер → main, доноры → donor. Занятый узел откладываем по
		// правилам R770 (не обрываем живую генерацию), связка при этом уже
		// сохранена — роль догонит, когда узел освободится.
		for _, ch := range roleChanges {
			if ch["backendId"] != plan.MasterID {
				continue
			}
			s.applyRoleOrDeferR862(ch["backendId"], ch["to"], &deferred)
		}
		for _, id := range plan.DonorIDs {
			s.applyRoleOrDeferR862(id, types.BackendRoleDonor, &deferred)
			// Подъём собственного rpc-server донора — в фоне: это сетевой
			// вызов, а ответ оператору нужен сразу (R249-урок).
			go s.ensureNodeServingSafeR862(id)
		}
		degraded, reason := s.proxy.EnsureRPCLayout(plan.MasterID)
		out := map[string]any{
			"masterId": plan.MasterID,
			"degraded": degraded,
			"servers":  plan.Servers,
		}
		if reason != "" {
			out["reason"] = reason
		}
		applied = append(applied, out)
		historyMasters = append(historyMasters, bindingHistoryMasterR928{
			MasterID: plan.MasterID,
			DonorIDs: append([]string(nil), plan.DonorIDs...),
			Servers:  append([]string(nil), plan.Servers...),
			Degraded: degraded,
			Reason:   reason,
		})
	}
	if len(deferred) > 0 {
		s.startRoleApplyLoopR770()
	}
	// R862.1: роли, выставленные связкой, ОБЯЗАНЫ попасть в persistent-слой.
	//
	// ЖИВОЙ ДЕФЕКТ (2026-12-07, legion2): связка применилась, гард один раз поднял
	// раскладку, а через 15 с запись бэкенда пересобралась агентом, роль слетела в
	// standalone, и tick самого себя же выключил («раскладка выключена
	// (самодостаточный режим)»). Причина — здесь не вызывался persistBackendRoles,
	// поэтому reapply-цикл не знал, какие роли возвращать. Панель показывала
	// «применено», а через полминуты — пустую раскладку.
	if len(applied) > 0 {
		if err := s.persistBackendRoles(); err != nil {
			resp["persistWarning"] = err.Error()
		}
	}
	// R928: история применений — только после реального apply; dryRun и
	// rejected сюда не доходят. Ошибка журнала не отменяет уже применённую
	// связку, но возвращается оператору отдельным предупреждением.
	if err := s.appendBindingsHistoryR928(r, normalized, historyMasters, deferred); err != nil {
		resp["journalWarning"] = err.Error()
	}
	resp["status"] = "applied"
	resp["applied"] = applied
	resp["deferred"] = deferred
	s.writeJSON(w, http.StatusOK, resp)
}

// applyRoleOrDeferR862 — выставить роль, если узел свободен; иначе отложить.
func (s *Server) applyRoleOrDeferR862(backendID, role string, deferred *[]map[string]any) {
	if s.proxy == nil || s.proxy.GetBackend(backendID) == nil {
		return
	}
	if active := s.activeStreamsR770(backendID); active > 0 {
		state := s.ensureRoleApplyStateR770()
		wait := roleChangeWaitR770()
		if wait > 0 {
			state.mu.Lock()
			state.pending[backendID] = &pendingRoleChangeR770{
				BackendID:   backendID,
				Role:        role,
				RequestedAt: time.Now(),
				Deadline:    time.Now().Add(wait),
			}
			state.mu.Unlock()
			return
		}
	}
	s.proxy.SetBackendRole(backendID, role)
}

// ensureNodeServingSafeR862 — подъём rpc-server донора без паники в горутине.
func (s *Server) ensureNodeServingSafeR862(backendID string) {
	defer func() {
		if rec := recover(); rec != nil {
			logger.Get().Errorw("bindings: EnsureRPCNodeServing panic", "backend", backendID, "panic", fmt.Sprint(rec))
		}
	}()
	if _, reason := s.proxy.EnsureRPCNodeServing(backendID); reason != "" {
		logger.Get().Infow(i18n.T("api.backend_bindings.donor_rpc_not_up"), "backend", backendID, "reason", reason)
	}
}

// previewServersR862 — адреса, которые гард отдаст мастеру с этой связкой.
//
// Это ЧЕСТНЫЙ предварительный расчёт: тот же фильтр, что при применении живёт в
// balancer.donorServersFromBindingsR862 (готовность узла + разрешение адреса).
// Если узел не готов, он попадает в excluded, и оператор видит это ДО
// подтверждения.
func (s *Server) previewServersR862(masterID string, donorIDs []string) []string {
	// Карта в прокси НЕ подменяется даже временно: SetRPCBindings пересобирает
	// индекс доноров R304, который читают горячие пути (запрет донору держать
	// свою копию модели). Preview считает по наложенному плану.
	return s.proxy.PreviewDonorServersR862(masterID, donorIDs)
}

func serversContainR862(servers []string, donorID string, s *Server) bool {
	b := s.proxy.GetBackend(donorID)
	if b == nil {
		return false
	}
	host := strings.TrimSpace(b.Host)
	for _, srv := range servers {
		if host != "" && strings.HasPrefix(srv, host+":") {
			return true
		}
	}
	return false
}

// normalizeBindingsAPI862 — каноническая форма, как у прокси/хранилища.
func normalizeBindingsAPI862(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for master, donors := range in {
		m := strings.TrimSpace(master)
		if m == "" {
			continue
		}
		seen := map[string]bool{}
		list := make([]string, 0, len(donors))
		for _, d := range donors {
			id := strings.TrimSpace(d)
			if id == "" || id == m || seen[id] {
				continue
			}
			seen[id] = true
			list = append(list, id)
		}
		sort.Strings(list)
		out[m] = list
	}
	return out
}

// buildsCompatibleR862 — совместимы ли сборки llama.cpp и протоколы RPC.
//
// Пустое значение = «узел не сообщил»: это НЕ отказ (иначе стенд с одним старым
// образом нельзя было бы связать вовсе), а warning у вызывающего.
func buildsCompatibleR862(a, b bindingNodeR862) bool {
	ka, kb := commitKeyR862(a.LlamaBuild), commitKeyR862(b.LlamaBuild)
	if ka != "" && kb != "" && ka != kb {
		return false
	}
	pa, pb := strings.TrimSpace(a.RPCProto), strings.TrimSpace(b.RPCProto)
	if pa != "" && pb != "" && pa != pb {
		return false
	}
	return true
}

// commitKeyR862 — коммит из строки версии (R305: версия = «коммит [дата]»).
func commitKeyR862(build string) string {
	for _, f := range strings.Fields(strings.ToLower(build)) {
		f = strings.Trim(f, "(),;")
		if len(f) >= 7 && len(f) <= 40 && isHexR862(f) {
			return f
		}
	}
	return strings.ToLower(strings.TrimSpace(build))
}

func isHexR862(s string) bool {
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return s != ""
}

// versionLabelR862 — что показать оператору про сборку узла.
func versionLabelR862(n bindingNodeR862) string {
	if v := strings.TrimSpace(n.LlamaBuild); v != "" {
		return v
	}
	return ""
}

// labelOfR862 — «host (id)» для сообщений: оператор ищет глазами по адресу.
func labelOfR862(n bindingNodeR862) string {
	if host := strings.TrimSpace(n.Host); host != "" {
		return fmt.Sprintf("%s (%s)", host, n.ID)
	}
	return n.ID
}
