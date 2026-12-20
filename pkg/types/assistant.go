package types

// Assistant policy (R1049): per-backend optional strict assistant mode.
//
// The policy is intentionally separate from BackendPotential (R908): potential
// is hardware only; the recommendation also needs observed tool traffic.
const (
	AssistantPolicyOff    = "off"
	AssistantPolicyStrict = "strict"
	AssistantPolicyHeader = "X-OllamaLegion-Assistant-Policy"
)

// AssistantTelemetry — rolling tool-workload counters for one backend.
type AssistantTelemetry struct {
	WindowHours     int    `json:"windowHours"`
	ToolRequests    int    `json:"toolRequests"`
	ToolCalls       int    `json:"toolCalls"`
	LargeToolCalls  int    `json:"largeToolCalls"`
	MaxToolArgBytes int    `json:"maxToolArgBytes"`
	LastToolAt      string `json:"lastToolAt,omitempty"` // RFC3339 UTC
}

// AssistantRecommendation — operator-facing suggestion, never auto-applied.
type AssistantRecommendation struct {
	Recommended    bool     `json:"recommended"`
	Level          string   `json:"level"` // recommended | optional | insufficient
	PotentialLevel string   `json:"potentialLevel,omitempty"`
	PotentialScore float64  `json:"potentialScore,omitempty"`
	Reasons        []string `json:"reasons,omitempty"` // stable codes
}

// AssistantInfo — policy + computed recommendation + telemetry in one object
// for /api/v1/backends and /api/v1/cluster.
type AssistantInfo struct {
	Policy         string                   `json:"policy"`
	UpdatedAt      string                   `json:"updatedAt,omitempty"`
	UpdatedBy      string                   `json:"updatedBy,omitempty"`
	Recommendation *AssistantRecommendation `json:"recommendation,omitempty"`
	Telemetry      *AssistantTelemetry      `json:"telemetry,omitempty"`
}
