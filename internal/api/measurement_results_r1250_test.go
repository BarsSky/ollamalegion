package api

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func measurementServerR1250() *Server {
	s := &Server{}
	_ = s.measurementStore()
	return s
}

func TestR1250_MeasurementResultStoreAndSummary(t *testing.T) {
	s := measurementServerR1250()
	body := `{"kind":"session_isolation","title":"2 Cline + OpenWebUI",` +
		`"status":"ok","pass":true,"durationMs":42,` +
		`"parameters":{"model":"qwen4"},"metrics":{"own_marker":3},` +
		`"checks":[{"name":"own_marker","ok":true,"detail":"3/3"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tests/results", strings.NewReader(body))
	req.Header.Set("X-Authenticated-Token", "test-admin")
	rec := httptest.NewRecorder()
	s.handleMeasurementResultsR1250(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST status = %d body=%s", rec.Code, rec.Body.String())
	}
	var stored map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &stored); err != nil {
		t.Fatalf("decode POST: %v", err)
	}
	res, _ := stored["result"].(map[string]interface{})
	if res["id"] != "m-1" || res["kind"] != "session_isolation" {
		t.Fatalf("stored result = %+v", res)
	}

	get := httptest.NewRequest(http.MethodGet, "/api/v1/tests/results", nil)
	getRec := httptest.NewRecorder()
	s.handleMeasurementResultsR1250(getRec, get)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%s", getRec.Code, getRec.Body.String())
	}
	var listed struct {
		Count   int                      `json:"count"`
		Results []measurementResultR1250 `json:"results"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode GET: %v", err)
	}
	if listed.Count != 1 || len(listed.Results) != 1 || listed.Results[0].Kind != "session_isolation" {
		t.Fatalf("listed = %+v", listed)
	}

	summary := s.diagSummaryPayloadR476()
	ms, ok := summary["measurements_recent"].([]measurementResultR1250)
	if !ok || len(ms) != 1 || ms[0].ID != "m-1" {
		t.Fatalf("summary measurements_recent = %#v", summary["measurements_recent"])
	}
}

func TestR1250_DiagBundleContainsMeasurements(t *testing.T) {
	s := measurementServerR1250()
	s.measurementStore().add(measurementResultR1250{Kind: "rpc_link", Status: "ok"})
	rec := httptest.NewRecorder()
	s.handleDiagBundle(rec, httptest.NewRequest(http.MethodGet, "/api/v1/diag/bundle", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("bundle status = %d", rec.Code)
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatalf("open bundle: %v", err)
	}
	found := false
	for _, f := range zr.File {
		if f.Name != "measurements.json" {
			continue
		}
		found = true
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open measurements.json: %v", err)
		}
		raw, _ := io.ReadAll(rc)
		_ = rc.Close()
		if !strings.Contains(string(raw), "rpc_link") {
			t.Fatalf("measurements.json = %s", raw)
		}
	}
	if !found {
		t.Fatal("measurements.json missing in diagnostic bundle")
	}
}

func TestR1250_MeasurementResultAdminAndValidation(t *testing.T) {
	s := measurementServerR1250()
	s.authenticator = &TokenAuthenticator{enabled: true}
	body := `{"kind":"rpc_link","status":"ok"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/tests/results", strings.NewReader(body))
	rec := httptest.NewRecorder()
	s.handleMeasurementResultsR1250(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin POST status = %d body=%s", rec.Code, rec.Body.String())
	}

	admin := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/tests/results", bytes.NewBufferString(body))
		r.Header.Set("X-Authenticated-Token", "test-admin")
		w := httptest.NewRecorder()
		s.handleMeasurementResultsR1250(w, r)
		return w
	}
	if w := admin(`{"kind":"bad kind","status":"ok"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad kind status = %d", w.Code)
	}
	if w := admin(`{"kind":"rpc_link","status":"running"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad status = %d", w.Code)
	}
}
