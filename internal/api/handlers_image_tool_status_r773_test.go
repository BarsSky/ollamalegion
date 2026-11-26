//go:build llama_stub

// handlers_image_tool_status_r773_test.go — R773 (2026-11-26): один GET отвечает
// «объявлен ли бы инструмент картинок этому запросу».
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestR773_ImageToolStatusAnswersWithNumbers(t *testing.T) {
	s, _ := newKeptRecordServer(t, "")
	rec := httptest.NewRecorder()
	s.handleImageToolStatusR773(rec, httptest.NewRequest(http.MethodGet, "/api/v1/image/tool/status?hasTools=3", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP %d (%s)", rec.Code, rec.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("ответ не JSON: %v", err)
	}
	// Клиент прислал tools[], а image-бэкендов в этом тесте нет: инструмент не
	// объявляется, и причина обязана быть машинным кодом, а не пустотой.
	if out["wouldInject"] != false {
		t.Fatalf("без image-бэкенда инструмент не объявляется: %v", out)
	}
	gate, _ := out["gate"].(map[string]interface{})
	if gate == nil || gate["reason"] == nil || gate["reason"] == "" {
		t.Fatalf("нет причины отказа гейта: %v", out)
	}
	if out["clientTools"].(float64) != 3 {
		t.Fatalf("число tools клиента не отражено: %v", out["clientTools"])
	}
	if out["mode"] == nil {
		t.Fatal("нет блока mode с именами переменных — оператор не узнает, что менять")
	}
}

func TestR773_ImageToolStatusMethodContract(t *testing.T) {
	s, _ := newKeptRecordServer(t, "")
	rec := httptest.NewRecorder()
	s.handleImageToolStatusR773(rec, httptest.NewRequest(http.MethodPost, "/api/v1/image/tool/status", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST обязан давать 405, получен %d", rec.Code)
	}
}
