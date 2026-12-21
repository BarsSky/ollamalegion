//go:build llama_stub

package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

func profileSamplingRequestR1092(t *testing.T, server string, model, body string) types.LlamaCppModelProfile {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, server+"/api/v1/cppworker/model-profiles/"+model, bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatalf("build PUT: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT profile: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT status=%d body=%s", resp.StatusCode, string(raw))
	}
	var out struct {
		Profile types.LlamaCppModelProfile `json:"profile"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode PUT: %v (%s)", err, string(raw))
	}
	return out.Profile
}

func getProfileR1092(t *testing.T, server, model string) types.LlamaCppModelProfile {
	t.Helper()
	resp, err := http.Get(server + "/api/v1/cppworker/model-profiles/" + model)
	if err != nil {
		t.Fatalf("GET profile: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET status=%d body=%s", resp.StatusCode, string(raw))
	}
	var out struct {
		Profile types.LlamaCppModelProfile `json:"profile"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode GET: %v (%s)", err, string(raw))
	}
	return out.Profile
}

func TestR1092_ProfileSamplingRecommendationRoundTrip(t *testing.T) {
	mock := newMockCppWorker()
	defer mock.close()
	server, _ := createProxyTestServer(t, mock.URL())
	defer server.Close()

	const model = "Sampling-Model-R1092"
	profile := profileSamplingRequestR1092(t, server.URL, model,
		`{"contextLength":8192,"recommendedSampling":{"temperature":0.6,"topP":0.95,"topK":20}}`)
	if profile.RecommendedSampling == nil ||
		profile.RecommendedSampling.Temperature == nil || *profile.RecommendedSampling.Temperature != 0.6 ||
		profile.RecommendedSampling.TopP == nil || *profile.RecommendedSampling.TopP != 0.95 ||
		profile.RecommendedSampling.TopK == nil || *profile.RecommendedSampling.TopK != 20 {
		t.Fatalf("PUT не сохранил рекомендации: %+v", profile.RecommendedSampling)
	}
	got := getProfileR1092(t, server.URL, model)
	if got.RecommendedSampling == nil ||
		got.RecommendedSampling.Temperature == nil || *got.RecommendedSampling.Temperature != 0.6 ||
		got.RecommendedSampling.TopP == nil || *got.RecommendedSampling.TopP != 0.95 ||
		got.RecommendedSampling.TopK == nil || *got.RecommendedSampling.TopK != 20 {
		t.Fatalf("GET не вернул рекомендации: %+v", got.RecommendedSampling)
	}
}

func TestR1092_ProfileListIncludesRecommendations(t *testing.T) {
	mock := newMockCppWorker()
	defer mock.close()
	server, _ := createProxyTestServer(t, mock.URL())
	defer server.Close()

	profileSamplingRequestR1092(t, server.URL, "List-Sampling-R1092",
		`{"contextLength":8192,"recommendedSampling":{"temperature":0.6,"topP":0.95,"topK":20}}`)
	resp, err := http.Get(server.URL + "/api/v1/cppworker/model-profiles")
	if err != nil {
		t.Fatalf("GET list: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET list status=%d body=%s", resp.StatusCode, string(raw))
	}
	var out struct {
		Models map[string]types.LlamaCppModelProfile `json:"models"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	got := out.Models["List-Sampling-R1092"]
	if got.RecommendedSampling == nil || got.RecommendedSampling.Temperature == nil || *got.RecommendedSampling.Temperature != 0.6 {
		t.Fatalf("list profile lost recommendations: %+v", got.RecommendedSampling)
	}
}

func TestR1092_ProfileSamplingRecommendationExplicitZeroAndClear(t *testing.T) {
	mock := newMockCppWorker()
	defer mock.close()
	server, _ := createProxyTestServer(t, mock.URL())
	defer server.Close()

	const model = "Sampling-Zero-R1092"
	profile := profileSamplingRequestR1092(t, server.URL, model,
		`{"contextLength":8192,"recommendedSampling":{"temperature":0,"topP":0,"topK":0}}`)
	if profile.RecommendedSampling == nil ||
		profile.RecommendedSampling.Temperature == nil || *profile.RecommendedSampling.Temperature != 0 ||
		profile.RecommendedSampling.TopP == nil || *profile.RecommendedSampling.TopP != 0 ||
		profile.RecommendedSampling.TopK == nil || *profile.RecommendedSampling.TopK != 0 {
		t.Fatalf("явный 0 рекомендаций не сохранён: %+v", profile.RecommendedSampling)
	}
	// A PUT without recommendedSampling must preserve existing recommendations.
	profile = profileSamplingRequestR1092(t, server.URL, model, `{"contextLength":8192}`)
	if profile.RecommendedSampling == nil || profile.RecommendedSampling.TopP == nil || *profile.RecommendedSampling.TopP != 0 {
		t.Fatalf("PUT без поля потерял рекомендации: %+v", profile.RecommendedSampling)
	}
	// Explicit null clears the object.
	profile = profileSamplingRequestR1092(t, server.URL, model, `{"recommendedSampling":null}`)
	if profile.RecommendedSampling != nil {
		t.Fatalf("null не очистил рекомендации: %+v", profile.RecommendedSampling)
	}
}

func TestR1092_ProfileSamplingRecommendationValidation(t *testing.T) {
	mock := newMockCppWorker()
	defer mock.close()
	server, _ := createProxyTestServer(t, mock.URL())
	defer server.Close()

	for _, body := range []string{
		`{"contextLength":8192,"recommendedSampling":{"temperature":2.1}}`,
		`{"contextLength":8192,"recommendedSampling":{"topP":1.1}}`,
		`{"contextLength":8192,"recommendedSampling":{"topK":201}}`,
	} {
		req, _ := http.NewRequest(http.MethodPut, server.URL+"/api/v1/cppworker/model-profiles/Bad-Sampling", bytes.NewReader([]byte(body)))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("PUT invalid: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("body %s: status=%d, want 400", body, resp.StatusCode)
		}
	}
}
