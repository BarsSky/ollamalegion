package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// R908.1: ручка калибровочных замеров отдаёт массив даже при отсутствии
// данных — пустой список, а не null и не 404.
func TestR9081_ThroughputEndpointShape(t *testing.T) {
	s, cleanup := setupTestServerWithBackends(t, nil)
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/throughput", nil)
	rec := httptest.NewRecorder()
	s.handleThroughputSamplesR908(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET throughput: HTTP %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Samples []map[string]interface{} `json:"samples"`
		Count   int                      `json:"count"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, rec.Body.String())
	}
	if body.Samples == nil || len(body.Samples) != 0 || body.Count != 0 {
		t.Fatalf("empty response = samples:%#v count:%d, want []/0", body.Samples, body.Count)
	}

	post := httptest.NewRecorder()
	s.handleThroughputSamplesR908(post, httptest.NewRequest(http.MethodPost, "/api/v1/admin/throughput", nil))
	if post.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST throughput: HTTP %d, want 405", post.Code)
	}
}
