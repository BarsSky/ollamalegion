// proxy_interceptors.go — R628: interceptors, вынесенные из serveHTTP.
//
// RPC-coordinator и virtual-router — отдельные режимы маршрутизации, которые не
// должны раздувать proxy.go (страж R628 держит его ниже 1500 непустых строк).
// Поведение и порядок те же, что были в serveHTTP: оба helper'а возвращают true,
// только если запрос полностью обработан и serveHTTP обязан завершиться.
package balancer

import (
	"net/http"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// tryInterceptRPCCoordinatorR628 — Phase 8 P.1: rpc_coordinator scaffold.
// Если режим rpc_coordinator, dispatcher инициализирован, а путь входит в его
// IsRpcPath — запрос уходит в dispatcher. Иначе false, и serveHTTP идёт дальше.
func (p *Proxy) tryInterceptRPCCoordinatorR628(w http.ResponseWriter, r *http.Request) bool {
	if !IsRpcCoordinatorMode(p.config.Balancing.OperatingMode) ||
		p.rpcDispatcher == nil ||
		!p.rpcDispatcher.IsRpcPath(r.URL.Path) {
		return false
	}
	logger.Get().Debugw("rpc_coordinator: intercepting request",
		"path", r.URL.Path, "method", r.Method)
	p.rpcDispatcher.ServeHTTP(w, r)
	return true
}

// tryInterceptVirtualRouterR628 — Phase 8 P.2: virtual_router/pool interceptor.
// Возвращает true только после реальной передачи запроса virtualRouter; при
// matched-модели без pool-политики только логирует запрет и отдаёт false.
func (p *Proxy) tryInterceptVirtualRouterR628(w http.ResponseWriter, r *http.Request) bool {
	if p.virtualRouter == nil ||
		!p.virtualRouter.IsActive() ||
		!p.virtualRouter.IsVirtualPathRequest(r) {
		return false
	}
	virtualModel, matched := p.virtualRouter.MatchVirtualRequest(r)
	if !matched {
		return false
	}
	poolEnabled := IsVirtualRouterMode(p.config.Balancing.OperatingMode)
	poolSource := "operatingMode"
	if !poolEnabled {
		sizeGB := float64(p.getModelSizeBytes(virtualModel)) / (1024 * 1024 * 1024)
		decision := p.ResolvePlacement(virtualModel, sizeGB, r.Header.Get("X-LB-Placement"))
		p.recordPlacementDecision(decision)
		if decision.Strategy == types.PlacementPool {
			poolEnabled = true
			poolSource = string(decision.Source)
		}
	}
	if !poolEnabled {
		logger.Get().Warnw(i18n.T("balancer.proxy.virtual_alias_pool_not_allowed_warn"),
			"path", r.URL.Path, "model", virtualModel,
			"operating_mode", p.config.Balancing.OperatingMode)
		return false
	}
	w.Header().Set("X-LB-Placement", string(types.PlacementPool))
	w.Header().Set("X-LB-Placement-Source", poolSource)
	logger.Get().Infow("virtual_router: intercepting request (pool)",
		"path", r.URL.Path, "method", r.Method,
		"model", virtualModel, "pool_source", poolSource)
	p.virtualRouter.ServeHTTP(w, r)
	return true
}
