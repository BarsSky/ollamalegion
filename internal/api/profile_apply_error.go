// profile_apply_error.go — R1218: structured per-backend errors for manual
// model-profile apply.
//
// The worker already returns a machine-readable `code` for preflight failures
// such as operator gate checks (`operator_gate_disabled`). The apply response
// used to expose only a long human message, so WebUI and API clients could not
// distinguish a disabled MoE/MTP gate from a transport or reload failure
// without parsing that message. Keep the historical message intact and carry
// the code separately in `backends[].errorCode`.

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// cppWorkerHTTPError is a non-2xx reply from a reload/load request. It carries
// the worker's stable `code` when the body provides one.
type cppWorkerHTTPError struct {
	Operation  string
	Message    string
	Code       string
	StatusCode int
}

func (e *cppWorkerHTTPError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("cppworker %s returned %d: %s", e.Operation, e.StatusCode, e.Message)
}

func newCppWorkerHTTPError(operation string, status int, body []byte) *cppWorkerHTTPError {
	msg := string(body)
	if len(msg) > 2048 {
		msg = msg[:2048]
	}
	code := ""
	var parsed struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		code = strings.TrimSpace(parsed.Code)
		// A few worker endpoints put the stable identifier directly into
		// `error` instead of a separate `code` field. Accept that only for
		// known machine codes; ordinary prose must not become an errorCode.
		if code == "" {
			switch strings.TrimSpace(parsed.Error) {
			case "operator_gate_disabled", "operator_load_invalid":
				code = strings.TrimSpace(parsed.Error)
			}
		}
	}
	return &cppWorkerHTTPError{
		Operation:  operation,
		StatusCode: status,
		Message:    msg,
		Code:       code,
	}
}

// cppWorkerErrorCode returns the worker-provided error code when err is a
// structured reload/load failure; otherwise "".
func cppWorkerErrorCode(err error) string {
	var ce *cppWorkerHTTPError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return ""
}

// profileApplyErrorCode classifies an apply failure for API/UI. Worker codes
// win; transport failures and other unknown failures get stable local codes.
func profileApplyErrorCode(err error) string {
	if err == nil {
		return ""
	}
	if code := cppWorkerErrorCode(err); code != "" {
		return code
	}
	msg := err.Error()
	if strings.Contains(msg, "request failed") {
		return "cppworker_unreachable"
	}
	if strings.Contains(msg, "build reload request") ||
		strings.Contains(msg, "build load request") ||
		strings.Contains(msg, "invalid profile") {
		return "invalid_request"
	}
	return "cppworker_reload_failed"
}

// backendNotFoundErrorCode is the stable code for a result referring to a
// backend that disappeared between snapshots. Kept next to the other apply
// error codes so async and sync paths cannot drift.
func backendNotFoundErrorCode() string {
	return "backend_not_found"
}
