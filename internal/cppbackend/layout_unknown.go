package cppbackend

// filterRPCServersForUnknownPlanR909 — R909: если memfit не смог построить
// вердикт (неизвестна геометрия/бюджет), не отдаём RPC-узлы в мост для этой
// загрузки. Исторический CalculateTensorSplitWithRPC распределяет слои по
// свободной памяти ВСЕХ устройств, включая RPC CPU/RAM, и без геометрии может
// снова увести туда слои модели. Явный legacy-режим сохраняет прежний fallback.
func filterRPCServersForUnknownPlanR909(servers []string, planUnknown bool, mode string) (kept, dropped []string) {
	if len(servers) == 0 || !planUnknown || mode == "legacy" {
		return servers, nil
	}
	return nil, append([]string(nil), servers...)
}
