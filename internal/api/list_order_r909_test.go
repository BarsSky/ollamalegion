package api

import (
	"encoding/json"
	"net/http"
	"sort"
	"testing"
)

// R909: /api/v1/cluster и /api/v1/agents/stats раньше обходили map, поэтому
// порядок строк менялся между опросами WebUI. Списки должны отдаваться в
// стабильном ID-порядке — это контракт keyed-рендера.
func TestR909ClusterBackendsSortedByID(t *testing.T) {
	server, _, _ := createTestServer(t)
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/v1/cluster")
	if err != nil {
		t.Fatalf("GET /api/v1/cluster: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body struct {
		Backends []struct {
			ID string `json:"id"`
		} `json:"backends"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode cluster: %v", err)
	}
	ids := make([]string, 0, len(body.Backends))
	for _, b := range body.Backends {
		ids = append(ids, b.ID)
	}
	if len(ids) < 2 {
		t.Fatalf("cluster backends = %v, want at least backend1 and backend2", ids)
	}
	if !sort.StringsAreSorted(ids) {
		t.Fatalf("cluster backend order = %v, want sorted by ID", ids)
	}
}

func TestR909AgentStatsSortedByID(t *testing.T) {
	server, _, _ := createTestServer(t)
	defer server.Close()

	resp, err := http.Get(server.URL + "/api/v1/agents/stats")
	if err != nil {
		t.Fatalf("GET /api/v1/agents/stats: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body struct {
		Agents []struct {
			ID string `json:"id"`
		} `json:"agents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode agents: %v", err)
	}
	ids := make([]string, 0, len(body.Agents))
	for _, a := range body.Agents {
		ids = append(ids, a.ID)
	}
	if len(ids) < 2 {
		t.Fatalf("agents = %v, want at least two", ids)
	}
	if !sort.StringsAreSorted(ids) {
		t.Fatalf("agent order = %v, want sorted by ID", ids)
	}
}
