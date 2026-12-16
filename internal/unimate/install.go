package unimate

// install.go — гейт «веса на диске» для unimateworker (R903).
// Повторяет mediahf.InstallStateOf: состояние читается с диска без сети по
// манифесту hfpull; модель без source считается готовой (веса в образе/мок).

import (
	"fmt"

	"ollama-loadbalancer/internal/hfpull"
)

// InstallStateOf — состояние установки весов модели.
func InstallStateOf(store *hfpull.Store, engineID string, m ModelSpec) InstallState {
	if m.Source == nil {
		return InstallState{Ready: true}
	}
	if store == nil {
		return InstallState{Ready: false, Reason: "каталог загрузок не настроен"}
	}
	label := engineID + "/" + m.ID
	st, err := store.State(m.Source.HFSource(label))
	if err != nil {
		return InstallState{Ready: false, Reason: err.Error()}
	}
	out := InstallState{
		Ready:          st.Ready,
		Reason:         st.Reason,
		Missing:        st.Missing,
		Uncovered:      st.Uncovered,
		Dir:            st.Dir,
		TotalBytes:     st.TotalBytes,
		InstalledBytes: st.InstalledBytes,
	}
	for _, p := range st.Partials {
		out.Partials = append(out.Partials, fmt.Sprintf("%s: %d Б", p.Path, p.Bytes))
	}
	return out
}
