package types

// BackendRuntimePolicy — R1061: explicit per-backend runtime policy.
//
// It controls only named safety/prompt mechanisms; default values stay in the
// worker's env. A missing field means "use worker default", not "off".
// The policy is carried from balancer to cppworker in one internal header.
import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	RuntimePolicyHeader  = "X-OllamaLegion-Runtime-Policy"
	RuntimePolicyVersion = 1

	ToolLoopGuardModeOn     = "on"
	ToolLoopGuardModeShadow = "shadow"
	ToolLoopGuardModeOff    = "off"

	ClientGuidanceModeOn  = "on"
	ClientGuidanceModeOff = "off"
)

// ToolLoopGuardPolicy controls R776. Limit is optional: nil means env default.
// Mode is optional: empty means "on" unless the env limit disables the guard;
// off/shadow are explicit operator choices.
type ToolLoopGuardPolicy struct {
	Mode  string `json:"mode,omitempty"`
	Limit *int   `json:"limit,omitempty"`
}

// RuntimePolicy is the policy payload shared by API, sidecar and worker.
// AssistantPolicy mirrors the existing R1049 field for backward compatibility.
type RuntimePolicy struct {
	Version         int                  `json:"version,omitempty"`
	AssistantPolicy string               `json:"assistantPolicy,omitempty"`
	ToolLoopGuard   *ToolLoopGuardPolicy `json:"toolLoopGuard,omitempty"`
	ClientGuidance  string               `json:"clientGuidance,omitempty"`
}

// EncodeRuntimePolicyHeader encodes a policy for the internal balancer→worker
// header. base64url avoids header quoting/splitting issues.
func EncodeRuntimePolicyHeader(p RuntimePolicy) string {
	if p.Version == 0 {
		p.Version = RuntimePolicyVersion
	}
	b, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeRuntimePolicyHeader parses and bounds the internal policy header.
func DecodeRuntimePolicyHeader(raw string) (*RuntimePolicy, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if len(raw) > 8*1024 {
		return nil, fmt.Errorf("runtime policy header too large")
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("decode runtime policy: %w", err)
	}
	var p RuntimePolicy
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("parse runtime policy: %w", err)
	}
	if p.Version != 0 && p.Version != RuntimePolicyVersion {
		return nil, fmt.Errorf("unsupported runtime policy version %d", p.Version)
	}
	return &p, nil
}

// RuntimePolicyInfo is the UI/API view of an effective per-backend policy.
type RuntimePolicyInfo struct {
	Policy    RuntimePolicy `json:"policy"`
	UpdatedAt string        `json:"updatedAt,omitempty"`
	UpdatedBy string        `json:"updatedBy,omitempty"`
}

// NormalizeToolLoopGuardMode returns a valid mode or "" for invalid input.
func NormalizeToolLoopGuardMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ToolLoopGuardModeOn:
		return ToolLoopGuardModeOn
	case ToolLoopGuardModeShadow:
		return ToolLoopGuardModeShadow
	case ToolLoopGuardModeOff:
		return ToolLoopGuardModeOff
	default:
		return ""
	}
}

// NormalizeClientGuidanceMode returns a valid mode or "" for invalid input.
func NormalizeClientGuidanceMode(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ClientGuidanceModeOn:
		return ClientGuidanceModeOn
	case ClientGuidanceModeOff:
		return ClientGuidanceModeOff
	default:
		return ""
	}
}
