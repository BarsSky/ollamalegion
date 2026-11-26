// backend_roles_apply.go — R770 (2026-11-26): «роль на бэкенд + Применить» с
// учётом занятости генерацией.
//
// ЗАЧЕМ. Владелец проекта: «надо переделать поле Объединение бэкендов … лучше
// преобразовать к виду где бэкенд его имя ip тип и выбрать можно роль, после чего
// нажать применить и балансер запомнит его статус, если же пользователь захочет
// снять — то будет учёт, участвует ли донор в генерации: если да, то либо
// отменить её, либо дождаться, пока она будет завершена, и только потом менять
// роль (это и к другим относится, чтобы балансер не ломал текущую генерацию и
// работу, явно понимая, что хоть и меняется роль, но бэкенд занят — поэтому ждём
// конца и меняем)».
//
// ЧТО СДЕЛАНО ЗДЕСЬ (серверная половина). Один пакетный вызов вместо N
// одиночных: POST /api/v1/backends/roles с картой {backendID: role}. Для каждого
// бэкенда:
//   - свободен → роль применяется сразу (SetBackendRole + раскладка + персист);
//   - на нём идут стримы → изменение ОТКЛАДЫВАЕТСЯ (в памяти процесса) и
//     применяется, когда счётчик стримов станет нулевым; бюджет ожидания —
//     LB_ROLE_CHANGE_WAIT_SEC (по умолчанию 300 с), после него изменение
//     отбрасывается с причиной, а роль остаётся прежней;
//   - GET /api/v1/backends/roles/status показывает, что ждёт своей очереди.
//
// ПОЧЕМУ НЕ ОТМЕНЯЕМ СТРИМ. Это второй вариант из требования владельца.
// Отмена уже реализована отдельной ручкой (cancelUpstreamGeneration) и опасна
// тем, что обрывает ответ живому пользователю; «дождаться» — безопаснее и не
// требует согласия клиента. Если оператору нужна отмена, он делает это тем же
// действием, что и раньше (страница сессий/очередь), а затем нажимает
// «Применить» повторно.
//
// ПЕРСИСТ: роли хранятся там же, где и раньше (backend-roles.json через
// persistBackendRoles), поэтому переживают рестарт. Ожидающие изменения — в
// памяти: после рестарта их нет, и это честно (оператор нажмёт ещё раз).
package api

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// roleChangeWaitR770 — бюджет ожидания конца генерации (сек).
//
// 300 с — как у очереди ожидания бэкенда (LB_BACKEND_WAIT_SEC по умолчанию 120,
// у долгой агентской генерации — до 300). Меньше 30 с бессмысленно: агентский ход
// на 27B идёт минутами. 0 — не ждать вовсе (роль меняется сразу, риск оборвать
// ответ модели). Мусор/отрицательное = умолчание.
func roleChangeWaitR770() time.Duration {
	raw := strings.TrimSpace(os.Getenv("LB_ROLE_CHANGE_WAIT_SEC"))
	if raw == "" {
		return 300 * time.Second
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 300 * time.Second
	}
	if n == 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

// pendingRoleChangeR770 — отложенное изменение роли.
type pendingRoleChangeR770 struct {
	BackendID   string    `json:"backendId"`
	Role        string    `json:"role"`
	RequestedAt time.Time `json:"requestedAt"`
	Deadline    time.Time `json:"deadline"`
}

// roleApplyStateR770 — состояние пакетного применения ролей.
type roleApplyStateR770 struct {
	mu      sync.Mutex
	pending map[string]*pendingRoleChangeR770
	// busy — как узнать число стримов на бэкенде. Поле-функция (а не прямой
	// вызов s.proxy) делает правило проверяемым юнит-тестом: в api-пакете нельзя
	// поднять живой стрим на прокси, а подменить предикат — можно.
	busy func(backendID string) int
}

// activeStreamsR770 — число идущих стримов на бэкенде (0 = свободен).
func (s *Server) activeStreamsR770(backendID string) int {
	if s.roleApply != nil && s.roleApply.busy != nil {
		return s.roleApply.busy(backendID)
	}
	if s.proxy == nil {
		return 0
	}
	return s.proxy.ActiveStreamsOnBackend(backendID)
}

// ensureRoleApplyStateR770 — ленивая инициализация (сервер создаётся в тестах
// без конструктора, поэтому поле может быть nil).
func (s *Server) ensureRoleApplyStateR770() *roleApplyStateR770 {
	if s.roleApply != nil {
		return s.roleApply
	}
	s.roleApply = &roleApplyStateR770{pending: map[string]*pendingRoleChangeR770{}}
	return s.roleApply
}

// handleBackendRolesApplyR770 — POST /api/v1/backends/roles.
//
// Тело: {"roles":{"<backendId>":"main|donor|standalone"}}.
// Ответ: {"applied":[...],"deferred":[{"backendId","role","reason","activeStreams","waitSec"}],
//         "rejected":[{"backendId","error"}],"donors":[...]}
//
// Ошибка одного бэкенда (неизвестная роль, нет такого узла) НЕ отменяет
// остальные: оператор нажал «Применить» один раз и должен увидеть по каждому
// узлу, что произошло. Это тот же контракт, что у пакетных операций с моделями.
func (s *Server) handleBackendRolesApplyR770(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		Roles map[string]string `json:"roles"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	if len(req.Roles) == 0 {
		s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "roles is empty"})
		return
	}
	state := s.ensureRoleApplyStateR770()
	wait := roleChangeWaitR770()

	applied := make([]string, 0, len(req.Roles))
	deferred := make([]map[string]interface{}, 0)
	rejected := make([]map[string]string, 0)
	donors := make([]string, 0)

	for backendID, rawRole := range req.Roles {
		role := strings.ToLower(strings.TrimSpace(rawRole))
		switch role {
		case "", types.BackendRoleStandalone, types.BackendRoleMain, types.BackendRoleDonor:
		default:
			rejected = append(rejected, map[string]string{
				"backendId": backendID,
				"error":     "unknown role (use standalone|main|donor)",
			})
			continue
		}
		if s.proxy == nil || s.proxy.GetBackend(backendID) == nil {
			rejected = append(rejected, map[string]string{
				"backendId": backendID,
				"error":     "backend not found",
			})
			continue
		}
		if active := s.activeStreamsR770(backendID); active > 0 && wait > 0 {
			// Занят генерацией — запоминаем и применим, когда освободится.
			state.mu.Lock()
			state.pending[backendID] = &pendingRoleChangeR770{
				BackendID:   backendID,
				Role:        role,
				RequestedAt: time.Now(),
				Deadline:    time.Now().Add(wait),
			}
			state.mu.Unlock()
			deferred = append(deferred, map[string]interface{}{
				"backendId":     backendID,
				"role":          role,
				"reason":        "busy",
				"activeStreams": active,
				"waitSec":       int(wait.Seconds()),
			})
			logger.Get().Infow("roles apply: change deferred until the generation finishes (R770)",
				"backend", backendID, "role", role, "active_streams", active,
				"wait_sec", int(wait.Seconds()))
			continue
		}
		if d, a, warn := s.applyRoleNowR770(backendID, role); warn != "" {
			rejected = append(rejected, map[string]string{"backendId": backendID, "error": warn})
			_ = d
			_ = a
			continue
		}
		applied = append(applied, backendID)
	}
	// Раскладку применяем один раз после прохода: applyRoleNowR770 уже зовёт
	// applyBackendRoles, но повторный вызов дешёв и гарантирует согласованность
	// при нескольких изменениях в одном пакете.
	if ds, _, err := s.applyBackendRoles(); err == nil {
		donors = append(donors, ds...)
	}
	if len(applied) > 0 {
		if err := s.persistBackendRoles(); err != nil {
			logger.Get().Warnw("roles apply: persist failed (R770)", "error", err)
		}
	}
	if len(deferred) > 0 {
		s.startRoleApplyLoopR770()
	}
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"status":   "ok",
		"applied":  applied,
		"deferred": deferred,
		"rejected": rejected,
		"donors":   donors,
	})
}

// applyRoleNowR770 — выставить роль и привести раскладку к ней СРАЗУ.
//
// Возвращает (donors, applied, warning). Повторяет шаги одиночного обработчика
// (updateBackendRole) в части, которая принадлежит применению: SetBackendRole,
// applyBackendRoles, persist. Подъём RPC-узла и раскладку на самом воркере
// делает периодический гард (EnsureRPCLayoutForAll в reapplyBackendRoles), он же
// идемпотентен — поэтому здесь не дублируем фоновые горутины.
func (s *Server) applyRoleNowR770(backendID, role string) (donors []string, applied []string, warning string) {
	const op = "roles.apply"
	_ = op
	if !s.proxy.SetBackendRole(backendID, role) {
		return nil, nil, "failed to set role"
	}
	d, a, err := s.applyBackendRoles()
	if err != nil {
		return d, a, err.Error()
	}
	logger.Get().Infow("roles apply: role changed (R770)",
		"backend", backendID, "role", role, "donors", len(d), "applied", a)
	return d, a, ""
}

// startRoleApplyLoopR770 — фоновая петля отложенных изменений.
//
// ПОЧЕМУ ГОРУТИНА, А НЕ ПРОВЕРКА НА КАЖДОМ ЗАПРОСЕ. Роль — редкое операторское
// действие; проверять ожидающие в горячем пути (каждый стрим-запрос) значило бы
// платить за редкость. Петля спит 2 с и завершается сама, когда ожидающих нет.
func (s *Server) startRoleApplyLoopR770() {
	state := s.ensureRoleApplyStateR770()
	state.mu.Lock()
	if s.roleApplyRunning {
		state.mu.Unlock()
		return
	}
	s.roleApplyRunning = true
	state.mu.Unlock()
	go func() {
		defer func() {
			state.mu.Lock()
			s.roleApplyRunning = false
			state.mu.Unlock()
			if rec := recover(); rec != nil {
				logger.Get().Errorw("roles apply loop panic (R770)", "panic", rec)
			}
		}()
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			state.mu.Lock()
			pending := make([]*pendingRoleChangeR770, 0, len(state.pending))
			for _, p := range state.pending {
				pending = append(pending, p)
			}
			state.mu.Unlock()
			if len(pending) == 0 {
				return
			}
			for _, p := range pending {
				if time.Now().After(p.Deadline) {
					state.mu.Lock()
					delete(state.pending, p.BackendID)
					state.mu.Unlock()
					logger.Get().Warnw("roles apply: deferred change expired — role left as is (R770)",
						"backend", p.BackendID, "role", p.Role,
						"waited_sec", int(time.Since(p.RequestedAt).Seconds()))
					continue
				}
				if s.activeStreamsR770(p.BackendID) > 0 {
					continue
				}
				if _, _, warn := s.applyRoleNowR770(p.BackendID, p.Role); warn != "" {
					logger.Get().Warnw("roles apply: deferred change failed (R770)",
						"backend", p.BackendID, "role", p.Role, "warning", warn)
					continue
				}
				_ = s.persistBackendRoles()
				state.mu.Lock()
				delete(state.pending, p.BackendID)
				state.mu.Unlock()
				logger.Get().Infow("roles apply: deferred change applied after the generation finished (R770)",
					"backend", p.BackendID, "role", p.Role,
					"waited_sec", int(time.Since(p.RequestedAt).Seconds()))
			}
		}
	}()
}

// handleBackendRolesStatusR770 — GET /api/v1/backends/roles/status.
//
// Оператору нужно видеть, что «Применить» уже принято, но ещё ждёт конца
// генерации: иначе нажатие выглядит как «не сработало».
func (s *Server) handleBackendRolesStatusR770(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	state := s.ensureRoleApplyStateR770()
	state.mu.Lock()
	out := make([]map[string]interface{}, 0, len(state.pending))
	for _, p := range state.pending {
		out = append(out, map[string]interface{}{
			"backendId":     p.BackendID,
			"role":          p.Role,
			"activeStreams": s.activeStreamsR770(p.BackendID),
			"waitedSec":     int(time.Since(p.RequestedAt).Seconds()),
			"waitLeftSec":   int(time.Until(p.Deadline).Seconds()),
		})
	}
	state.mu.Unlock()
	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"pending": out,
		"waitSec": int(roleChangeWaitR770().Seconds()),
	})
}
