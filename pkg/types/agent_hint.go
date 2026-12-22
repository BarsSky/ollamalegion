package types

// AdapterHintHeader carries explicit, adapter-specific assistant policy hints
// from the balancer to the worker. The core R1049 policy stays capability-based
// and generic; client-specific wording (for example Cline/PowerShell details)
// is supplied only when the registered agent adapter identified that client.
import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	AdapterHintHeader  = "X-OllamaLegion-Adapter-Hint"
	AdapterHintVersion = 1
	AdapterAgentCline  = "cline"
)

// AdapterHint is the base64url-encoded internal payload. It is never a raw
// client request field; the balancer clears any incoming copy before setting it
// from an adapter.
type AdapterHint struct {
	Version         int    `json:"version,omitempty"`
	Agent           string `json:"agent,omitempty"`
	StrictAssistant string `json:"strictAssistant,omitempty"`
}

// EncodeAdapterHintHeader encodes an adapter hint for the internal balancer→
// worker header. base64url avoids HTTP header quoting/non-ASCII issues.
func EncodeAdapterHintHeader(h AdapterHint) string {
	if h.Version == 0 {
		h.Version = AdapterHintVersion
	}
	if strings.TrimSpace(h.Agent) == "" || strings.TrimSpace(h.StrictAssistant) == "" {
		return ""
	}
	b, err := json.Marshal(h)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodeAdapterHintHeader parses and bounds the internal header.
func DecodeAdapterHintHeader(raw string) (*AdapterHint, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if len(raw) > 8*1024 {
		return nil, fmt.Errorf("adapter hint header too large")
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("decode adapter hint: %w", err)
	}
	var h AdapterHint
	if err := json.Unmarshal(data, &h); err != nil {
		return nil, fmt.Errorf("parse adapter hint: %w", err)
	}
	if h.Version != 0 && h.Version != AdapterHintVersion {
		return nil, fmt.Errorf("unsupported adapter hint version %d", h.Version)
	}
	return &h, nil
}
