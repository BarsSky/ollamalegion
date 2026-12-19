// handlers_unimate_contract.go — R929: machine-readable contract for external
// agents that need to drive UniMate without reading the source.
//
// The document lives on the authenticated management surface:
//
//	GET /api/v1/unimate/contract
//
// It describes the three UniMate surfaces (client / native worker / admin),
// the exact limits and JSON-Schema tools, plus curl examples for the full
// list rigs → preprocess → create job → poll → download cycle. It intentionally
// contains no secrets: tokens are referenced only by environment-variable names.
package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"ollama-loadbalancer/internal/unimate"
	"ollama-loadbalancer/pkg/types"
)

const (
	unimateContractDefaultProxyPort = 18080
	unimateContractDefaultAPIPort   = 18081
)

type unimateContractSurface struct {
	BaseURL  string `json:"baseUrl"`
	Path     string `json:"path"`
	Audience string `json:"audience"`
}

type unimateContractSurfaces struct {
	Client unimateContractSurface `json:"client"`
	Worker unimateContractSurface `json:"worker"`
	Admin  unimateContractSurface `json:"admin"`
}

type unimateContractAuth struct {
	Enabled    bool   `json:"enabled"`
	Header     string `json:"header"`
	ClientNote string `json:"clientNote"`
	AdminNote  string `json:"adminNote"`
	WorkerNote string `json:"workerNote"`
}

type unimateContractLimits struct {
	PromptMaxChars  int      `json:"promptMaxChars"`
	MaxRepetitions  int      `json:"maxRepetitions"`
	SeedDefault     int64    `json:"seedDefault"`
	CfgScaleMin     float64  `json:"cfgScaleMin"`
	CfgScaleMax     float64  `json:"cfgScaleMax"`
	CfgScaleDefault float64  `json:"cfgScaleDefault"`
	Formats         []string `json:"formats"`
	MaxAssetMB      int      `json:"maxAssetMb"`
	MaxJointCount   int      `json:"maxJointCount"`
	MaxActiveJobs   int      `json:"maxActiveJobs"`
	OneRig          bool     `json:"oneRig"`
}

type unimateContractTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Endpoint    string         `json:"endpoint"`
	InputSchema map[string]any `json:"inputSchema"`
}

type unimateContractEndpoint struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Surface string `json:"surface"`
	Auth    string `json:"auth"`
	Purpose string `json:"purpose"`
}

type unimateContractExample struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Surface  string `json:"surface"`
	Method   string `json:"method"`
	URL      string `json:"url"`
	Curl     string `json:"curl"`
	Expected string `json:"expected"`
}

type unimateContractArtifacts struct {
	ClientPath       string `json:"clientPath"`
	AdminPath        string `json:"adminPath"`
	PublicSignedURLs bool   `json:"publicSignedUrls"`
	Note             string `json:"note"`
}

type unimateContractResponse struct {
	GeneratedAt time.Time                 `json:"generatedAt"`
	Version     string                    `json:"version"`
	Surfaces    unimateContractSurfaces   `json:"surfaces"`
	Auth        unimateContractAuth       `json:"auth"`
	Limits      unimateContractLimits     `json:"limits"`
	Tools       []unimateContractTool     `json:"tools"`
	ToolUsage   []string                  `json:"toolInstructions"`
	Endpoints   []unimateContractEndpoint `json:"endpoints"`
	Examples    []unimateContractExample  `json:"examples"`
	Errors      []string                  `json:"errors"`
	Artifacts   unimateContractArtifacts  `json:"artifacts"`
}

func (s *Server) unimateContractHost() string {
	if s.config == nil {
		return "localhost"
	}
	h := strings.TrimSpace(s.config.LoadBalancer.Host)
	switch h {
	case "", "0.0.0.0", "::", "[::]":
		return "localhost"
	}
	return h
}

func (s *Server) unimateContractPorts() (proxyPort, apiPort int) {
	proxyPort = unimateContractDefaultProxyPort
	apiPort = unimateContractDefaultAPIPort
	if s.config == nil {
		return proxyPort, apiPort
	}
	if p := s.config.LoadBalancer.Port; p != 0 {
		proxyPort = p
	}
	if p := s.config.LoadBalancer.APIPort; p != 0 {
		apiPort = p
	}
	return proxyPort, apiPort
}

func (s *Server) unimateContractAuth() unimateContractAuth {
	enabled := false
	header := types.HeaderXAPIToken
	if s.config != nil {
		enabled = s.config.Auth.Enabled
		if strings.TrimSpace(s.config.Auth.HeaderName) != "" {
			header = s.config.Auth.HeaderName
		}
	}
	return unimateContractAuth{
		Enabled: enabled,
		Header:  header,
		ClientNote: "Client surface (/v1/unimate/*). When auth is enabled, " +
			"send the balancer API token in X-API-Token. The worker token is " +
			"injected by the balancer and must never be put into a model prompt.",
		AdminNote: "Management surface (/api/v1/unimate/*) and this contract " +
			"require the balancer admin token/session.",
		WorkerNote: "Native worker surface (/api/unimate/*) requires the worker " +
			"X-API-Token; external agents normally use /v1/unimate instead.",
	}
}

func buildUnimateContractHostSurfaces(host string, proxyPort, apiPort int) unimateContractSurfaces {
	base := func(port int) string { return fmt.Sprintf("http://%s:%d", host, port) }
	return unimateContractSurfaces{
		Client: unimateContractSurface{BaseURL: base(proxyPort), Path: "/v1/unimate", Audience: "external agents / clients"},
		Worker: unimateContractSurface{BaseURL: base(proxyPort), Path: "/api/unimate", Audience: "native worker contract via balancer"},
		Admin:  unimateContractSurface{BaseURL: base(apiPort), Path: "/api/v1/unimate", Audience: "WebUI / operator management"},
	}
}

func unimateContractToolSchemas() []unimateContractTool {
	return []unimateContractTool{
		{
			Name:        "list_animation_rigs",
			Description: "List uploaded animation rigs. Use only assets with status=preprocessed as assetId for generate_animation. Does not touch the GPU.",
			Endpoint:    "/v1/unimate/assets",
			InputSchema: map[string]any{
				"type":                 "object",
				"properties":           map[string]any{},
				"additionalProperties": false,
			},
		},
		{
			Name:        "generate_animation",
			Description: "Create an asynchronous animation job for one preprocessed rig. Returns a jobId immediately; poll get_animation_job for status, progress and artifact names.",
			Endpoint:    "/v1/unimate/jobs",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"assetId": map[string]any{"type": "string", "description": "Preprocessed rig id from list_animation_rigs."},
					"prompt": map[string]any{
						"type": "string", "minLength": 1, "maxLength": 300,
						"description": "Text prompt describing the desired motion.",
					},
					"model": map[string]any{"type": "string", "description": "Optional model id from capabilities."},
					"format": map[string]any{
						"type": "string", "enum": []string{"glb", "glb+fbx"},
						"description": "glb returns GLB and PNG preview; glb+fbx adds FBX.",
					},
					"numRepetitions": map[string]any{
						"type": "integer", "minimum": 1, "maximum": unimate.DefaultMaxRepetitions, "default": 1,
					},
					"seed":     map[string]any{"type": "integer", "default": 0},
					"cfgScale": map[string]any{"type": "number", "minimum": 1, "maximum": 10, "default": 3.0},
				},
				"required":             []string{"assetId", "prompt"},
				"additionalProperties": false,
			},
		},
		{
			Name:        "get_animation_job",
			Description: "Read a queued, running, done, failed or cancelled animation job. Artifacts are listed with name, format and bytes.",
			Endpoint:    "/v1/unimate/jobs/{jobId}",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"jobId": map[string]any{"type": "string"},
				},
				"required":             []string{"jobId"},
				"additionalProperties": false,
			},
		},
	}
}

func unimateContractEndpoints() []unimateContractEndpoint {
	return []unimateContractEndpoint{
		{http.MethodGet, "/v1/unimate/capabilities", "client", "api-token", "Engines/models/formats and live limits."},
		{http.MethodGet, "/v1/unimate/assets", "client", "api-token", "List uploaded rigs; use status=preprocessed."},
		{http.MethodPost, "/v1/unimate/assets", "client", "api-token", "Upload a rig (multipart file=<rig>)."},
		{http.MethodPost, "/v1/unimate/assets/{id}/preprocess", "client", "api-token", "Annotate a rig for animation."},
		{http.MethodPost, "/v1/unimate/jobs", "client", "api-token", "Create an animation job."},
		{http.MethodGet, "/v1/unimate/jobs/{id}", "client", "api-token", "Poll job status and artifacts."},
		{http.MethodDelete, "/v1/unimate/jobs/{id}", "client", "api-token", "Cancel a queued/running job."},
		{http.MethodGet, "/v1/unimate/artifacts/{job}/{name}", "client", "api-token", "Download GLB/FBX/PNG artifact (Range supported)."},
		{http.MethodGet, "/api/v1/unimate/backends", "admin", "admin", "Available UniMate workers and selection."},
		{http.MethodGet, "/api/v1/unimate/capabilities", "admin", "admin", "Capabilities via the admin proxy."},
		{http.MethodGet, "/api/v1/unimate/contract", "admin", "admin", "This machine-readable contract."},
	}
}

func buildUnimateContractExamples(host string, proxyPort, apiPort int) []unimateContractExample {
	client := fmt.Sprintf("http://%s:%d/v1/unimate", host, proxyPort)
	admin := fmt.Sprintf("http://%s:%d/api/v1/unimate", host, apiPort)
	auth := "  -H \"X-API-Token: $LB_API_TOKEN\""
	return []unimateContractExample{
		{
			ID: "list-rigs", Title: "List rigs and pick a preprocessed assetId", Surface: "client",
			Method: http.MethodGet, URL: client + "/assets",
			Curl:     "curl -sS " + client + "/assets \\\n" + auth,
			Expected: `{"assets":[{"id":"<assetId>","status":"preprocessed",...}]} (list shape owned by unimateworker)`,
		},
		{
			ID: "preprocess", Title: "Annotate an uploaded rig", Surface: "client",
			Method: http.MethodPost, URL: client + "/assets/<assetId>/preprocess",
			Curl: "curl -sS -X POST " + client + "/assets/<assetId>/preprocess \\\n" +
				"  -H 'Content-Type: application/json' " + auth + "\n  -d '{}'",
			Expected: `{"id":"<assetId>","status":"preprocessed",...}`,
		},
		{
			ID: "create-job", Title: "Create an asynchronous animation job", Surface: "client",
			Method: http.MethodPost, URL: client + "/jobs",
			Curl: "curl -sS -X POST " + client + "/jobs \\\n" +
				"  -H 'Content-Type: application/json' " + auth + "\n" +
				"  -d '{\"assetId\":\"<assetId>\",\"prompt\":\"An object walks forward.\",\"format\":\"glb\",\"numRepetitions\":1,\"seed\":0,\"cfgScale\":3.0}'",
			Expected: `{"id":"<jobId>","status":"queued",...}`,
		},
		{
			ID: "poll-job", Title: "Poll a job until done/failed/cancelled", Surface: "client",
			Method: http.MethodGet, URL: client + "/jobs/<jobId>",
			Curl:     "curl -sS " + client + "/jobs/<jobId> \\\n" + auth,
			Expected: `{"id":"<jobId>","status":"done","artifacts":[{"name":"<name>.glb","format":"glb","bytes":...}]}`,
		},
		{
			ID: "download-artifact", Title: "Download a produced artifact", Surface: "client",
			Method: http.MethodGet, URL: client + "/artifacts/<jobId>/<name>",
			Curl:     "curl -sS -o <name> " + client + "/artifacts/<jobId>/<name> \\\n" + auth,
			Expected: "GLB/FBX/PNG bytes (Range supported)",
		},
		{
			ID: "discovery", Title: "Read capabilities and the machine-readable contract", Surface: "admin",
			Method: http.MethodGet, URL: admin + "/contract",
			Curl: "curl -sS " + admin + "/contract \\\n" + auth +
				"\n# capabilities on the client surface (worker token injected by the balancer):\n" +
				"curl -sS " + client + "/capabilities \\\n" + auth,
			Expected: "this document and the live capabilities/model catalog",
		},
	}
}

func (s *Server) buildUnimateContract() unimateContractResponse {
	host := s.unimateContractHost()
	proxyPort, apiPort := s.unimateContractPorts()
	surfaces := buildUnimateContractHostSurfaces(host, proxyPort, apiPort)
	return unimateContractResponse{
		GeneratedAt: time.Now().UTC(),
		Version:     "1.0",
		Surfaces:    surfaces,
		Auth:        s.unimateContractAuth(),
		Limits: unimateContractLimits{
			PromptMaxChars:  unimate.DefaultMaxPromptChars,
			MaxRepetitions:  unimate.DefaultMaxRepetitions,
			SeedDefault:     0,
			CfgScaleMin:     1,
			CfgScaleMax:     10,
			CfgScaleDefault: 3.0,
			Formats:         []string{"glb", "glb+fbx"},
			MaxAssetMB:      unimate.DefaultMaxAssetMB,
			MaxJointCount:   unimate.DefaultMaxJointCount,
			MaxActiveJobs:   unimate.DefaultMaxActiveJobs,
			OneRig:          true,
		},
		Tools: unimateContractToolSchemas(),
		ToolUsage: []string{
			"Publish the name, description and inputSchema of each tools[] entry as function tools to the host.",
			"Execute tool calls with HTTP against the client surface and the host-injected X-API-Token; never embed admin or worker tokens in a model prompt.",
			"generate_animation returns a jobId immediately; poll get_animation_job until status is done, failed or cancelled.",
			"Return artifact names from the job card; download them from the client artifacts path with the same token.",
		},
		Endpoints: unimateContractEndpoints(),
		Examples:  buildUnimateContractExamples(host, proxyPort, apiPort),
		Errors: []string{
			"invalid_json", "prompt_required", "prompt_too_long", "asset_required",
			"asset_not_preprocessed", "bad_num_repetitions", "bad_seed", "bad_cfg_scale",
			"bad_format", "unsupported_format", "no_engine_for_format", "model_not_installed",
			"unimate_gpu_busy", "unimate_backend_unavailable", "unimate_worker_unavailable",
			"job_not_found", "artifact_not_found",
		},
		Artifacts: unimateContractArtifacts{
			ClientPath:       "/v1/unimate/artifacts/{job}/{name}",
			AdminPath:        "/api/v1/unimate/artifacts/{job}/{name}",
			PublicSignedURLs: false,
			Note: "Artifacts currently require the same authentication as their surface. " +
				"Signed public artifact URLs are not implemented; an external host should " +
				"download the artifact server-side and expose its own result link.",
		},
	}
}

func (s *Server) handleUnimateContract(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		s.writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "GET only"})
		return
	}
	s.writeJSON(w, http.StatusOK, s.buildUnimateContract())
}
