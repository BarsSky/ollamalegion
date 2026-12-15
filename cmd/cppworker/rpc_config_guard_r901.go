package main

import (
	"sort"
	"strings"

	"ollama-loadbalancer/internal/cppbackend"
)

// backendHasActiveModelR901 — на узле есть loading/loaded модель, чей RPC-состав
// сейчас используется (или строится).
func backendHasActiveModelR901() bool {
	if backend == nil {
		return false
	}
	for _, m := range backend.ListModels() {
		if m.State == cppbackend.StateLoaded || m.State == cppbackend.StateLoading {
			return true
		}
	}
	return false
}

// rpcUpdateChangesLiveR901 — меняет ли PUT /config/update живой RPC-состав.
// Невалидные значения не считаем изменением: их отклонит обычный валидатор.
func rpcUpdateChangesLiveR901(updates map[string]interface{}, cfg *cppbackend.Config) bool {
	if cfg == nil {
		return false
	}
	if v, ok := updates["rpcEnabled"]; ok && v != nil {
		if b, isBool := v.(bool); isBool && b != cfg.RPCEnabled {
			return true
		}
	}
	raw, ok := updates["rpcServers"]
	if !ok || raw == nil {
		return false
	}
	arr, ok := raw.([]interface{})
	if !ok {
		return false
	}
	var servers []string
	for _, item := range arr {
		s, ok := item.(string)
		if !ok {
			return false
		}
		servers = append(servers, s)
	}
	parsed, err := parseRPCServersR101(strings.Join(servers, ","))
	if err != nil {
		return false
	}
	return !sameStringsR901(parsed, cfg.RPCServers)
}

func sameStringsR901(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}
