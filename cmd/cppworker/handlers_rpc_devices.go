package main

import (
	"net/http"
)

// handleRPCServerDevicesR901 — GET /api/v1/cppworker/rpc-devices.
//
// R901: llama.cpp RPC не различает CPU/GPU на клиентской стороне
// (ggml_backend_rpc_device_get_type всегда возвращает GPU). Мастеру нужен
// явный манифест устройств, который донор реально передал rpc-server в -d:
// по нему удалённый CPU относится к RAM донора, а не к его VRAM.
//
// Ручка read-only и без токена, как /api/models: мастер опрашивает её при
// построении RPC-снимка, а секретов/моделей она не раскрывает.
func handleRPCServerDevicesR901(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "use GET")
		return
	}
	resp := map[string]interface{}{
		"devices": []string{},
	}
	if rpcServerChild != nil {
		st := rpcServerChild.Status()
		if len(st.Devices) > 0 {
			resp["devices"] = st.Devices
		}
		resp["enabled"] = st.Enabled
		resp["running"] = st.Running
		resp["port"] = st.Port
		resp["bind"] = st.Bind
		resp["addr"] = st.Addr
	}
	writeJSON(w, http.StatusOK, resp)
}
