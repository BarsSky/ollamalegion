// client_window_r858.go — R858 (2026-12-04): окно отдельного клиента.
//
// МОДЕЛЬ, ФИЗИЧЕСКИ ЗАГРУЖЕННАЯ МОДЕЛЬ И КЛИЕНТ — ТРИ РАЗНЫХ ЧИСЛА.
//
//   - model_max_context  — максимум модели (например 262144), неизменен;
//   - loaded_per_seq     — физически загруженное окно слота (например 131072);
//   - client_window      — окно, которое клиент заявил под СЕБЯ (например 65356).
//
// Первые два — capacity инстанса. Третье — предел КОНКРЕТНОГО запроса: если
// клиент прислал num_ctx=65356, балансер не имеет права молча обслуживать его
// в 131072 и не имеет права отказывать только на 131072. Он обязан применить
// 65356 как предел запроса и отдать клиенту именно это число.
package balancer

import (
	"net/http"
	"strconv"
)

// setClientWindowHeaderR858 — сообщить клиенту действующее окно ЕГО запроса,
// отдельно от максимума модели и физически загруженного окна.
func setClientWindowHeaderR858(w http.ResponseWriter, meta *RequestMeta) {
	if w == nil || meta == nil || meta.ClientWindowNCtx <= 0 {
		return
	}
	w.Header().Set("X-Client-Context-Window", strconv.Itoa(meta.ClientWindowNCtx))
}
