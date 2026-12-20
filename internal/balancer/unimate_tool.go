// unimate_tool.go — R952+ (2026-12-20): model-facing инструменты UniMate
// (вариант B): выбор цели, разбор аргументов и исполнение вызовов.
//
// Инструменты объявляет и исполняет балансер: модель не знает токен воркера и
// не ходит в /api/unimate напрямую. Цель доступна только при здоровом
// unimate-бэкенде, готовом движке/модели и хотя бы одном размеченном риге.
// Схемы инструментов живут в internal/unimatetool (общие с контрактом).
package balancer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/unimate"
	"ollama-loadbalancer/internal/unimatetool"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

const (
	unimateToolInjectEnv       = "LB_UNIMATE_TOOL_INJECT" // always | auto | off
	unimateToolDefaultTimeout  = 5 * time.Second
	unimateToolMaxResponseSize = 8 << 20
)

// unimateToolConfig — режим объявления инструментов в чат.
type unimateToolConfig struct {
	InjectOff  bool
	InjectAuto bool
}

func unimateToolSettings() unimateToolConfig {
	var cfg unimateToolConfig
	switch strings.ToLower(strings.TrimSpace(os.Getenv(unimateToolInjectEnv))) {
	case "off", "false", "no", "0", "none":
		cfg.InjectOff = true
	case "always", "on", "true", "1":
		// явный always
	default:
		// Без явного значения инструменты объявляются только клиентам, которые
		// уже присылают tools[]: так чат без инструментов не меняет промпт.
		cfg.InjectAuto = true
	}
	return cfg
}

func unimateToolShouldInject(cfg unimateToolConfig, clientTools int) bool {
	if cfg.InjectOff {
		return false
	}
	if !cfg.InjectAuto {
		return true
	}
	return clientTools > 0
}

// injectUnimateToolsOpenAI — подготовить тело /v1/chat/completions с
// UniMate-инструментами. Возвращает (тело, цель, имена, причина, ошибка);
// при отказе тело остаётся исходным.
func (p *Proxy) injectUnimateToolsOpenAI(ctx context.Context, body []byte, clientTools int) ([]byte, *unimateToolTarget, []string, string, error) {
	tgt, reason := p.unimateToolDecision(ctx)
	if tgt == nil {
		return body, nil, nil, reason, nil
	}
	cfg := unimateToolSettings()
	if !unimateToolShouldInject(cfg, clientTools) {
		if cfg.InjectOff {
			return body, nil, nil, "inject_mode_off", nil
		}
		return body, nil, nil, "auto_mode_client_sent_no_tools", nil
	}
	tools := unimateToolOpenAITools()
	out, ok, err := injectImageTool(body, tools)
	if err != nil {
		return body, nil, nil, "inject_failed", err
	}
	if !ok {
		return body, nil, nil, "client_owns_tool", nil
	}
	return out, tgt, imageToolNames(tools), "", nil
}

// injectUnimateToolsOllama — то же для /api/chat (инструменты клиента
// сохраняются; при совпадении имени или tool_choice="none" не добавляем).
func (p *Proxy) injectUnimateToolsOllama(ctx context.Context, body []byte, clientTools int) ([]byte, *unimateToolTarget, []string, string, error) {
	tgt, reason := p.unimateToolDecision(ctx)
	if tgt == nil {
		return body, nil, nil, reason, nil
	}
	cfg := unimateToolSettings()
	if !unimateToolShouldInject(cfg, clientTools) {
		if cfg.InjectOff {
			return body, nil, nil, "inject_mode_off", nil
		}
		return body, nil, nil, "auto_mode_client_sent_no_tools", nil
	}
	tools := unimateToolOpenAITools()
	out, ok, added := injectImageToolsOllama(body, tools)
	if !ok || len(added) == 0 {
		return body, nil, nil, "client_owns_tool_or_choice_none", nil
	}
	return out, tgt, added, "", nil
}

func logUnimateToolDecision(path, model string, clientTools int, injected bool, names []string, reason string) {
	if injected {
		logger.Get().Infow("unimate tool injected", "path", path, "model", model,
			"client_tools", clientTools, "tools", strings.Join(names, ","))
		return
	}
	if reason != "" {
		logger.Get().Debugw("unimate tool skipped", "path", path, "model", model,
			"client_tools", clientTools, "reason", reason)
	}
}

type unimateToolRig struct {
	ID       string
	Name     string
	Joints   int
	FacePair string
}

// unimateToolTarget — выбранный воркер и снимок его готовности.
type unimateToolTarget struct {
	BackendID      string
	BaseURL        string
	Token          string
	Rigs           []unimateToolRig
	MaxPromptChars int
	MaxRepetitions int
}

// unimateToolOpenAITools — схемы в форме OpenAI tools[].
func unimateToolOpenAITools() []map[string]interface{} {
	return unimatetool.OpenAITools()
}

// unimateToolDecision — гейт доступности инструментов UniMate.
//
// Возвращает (nil, причина), если объявлять/исполнять нечего. Причина — для
// диагностической строки лога, а не для модели.
func (p *Proxy) unimateToolDecision(ctx context.Context) (*unimateToolTarget, string) {
	if p == nil || p.unimateRouter == nil {
		return nil, "no_unimate_router"
	}
	if unimateToolSettings().InjectOff {
		return nil, "tool_disabled"
	}
	states := p.filterBackendsByType(types.BackendTypeUnimate)
	if len(states) == 0 {
		return nil, "no_unimate_backend"
	}
	lastReason := "worker_unreachable"
	for _, st := range states {
		if st == nil || st.Backend == nil {
			continue
		}
		b := st.Backend
		baseURL := "http://" + b.Host + ":" + strconv.Itoa(b.EffectiveUnimatePort())
		token := p.unimateRouter.unimateWorkerToken(b.ID)

		capsDoc, status, err := unimateToolRequest(ctx, http.MethodGet, baseURL+"/api/unimate/capabilities", token, nil)
		if err != nil || status >= 400 {
			lastReason = "worker_unreachable"
			continue
		}
		maxPrompt, maxReps, ready := unimateToolCapabilities(capsDoc)
		if !ready {
			lastReason = "no_ready_model"
			continue
		}

		assetsDoc, status, err := unimateToolRequest(ctx, http.MethodGet, baseURL+"/api/unimate/assets", token, nil)
		if err != nil || status >= 400 {
			lastReason = "worker_unreachable"
			continue
		}
		rigs := unimateToolPreprocessedRigs(assetsDoc)
		if len(rigs) == 0 {
			lastReason = "no_preprocessed_rig"
			continue
		}

		return &unimateToolTarget{
			BackendID:      b.ID,
			BaseURL:        baseURL,
			Token:          token,
			Rigs:           rigs,
			MaxPromptChars: maxPrompt,
			MaxRepetitions: maxReps,
		}, ""
	}
	return nil, lastReason
}

// unimateToolRequest — один запрос к unimateworker. Токен идёт только в
// заголовок X-API-Token; тело ответа ограничено.
func unimateToolRequest(ctx context.Context, method, endpoint, token string, body []byte) (map[string]interface{}, int, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("X-API-Token", token)
	}
	client := &http.Client{Timeout: unimateToolDefaultTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, unimateToolMaxResponseSize))
	if readErr != nil {
		return nil, resp.StatusCode, readErr
	}
	var doc map[string]interface{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			doc = nil
		}
	}
	if resp.StatusCode >= 400 {
		return doc, resp.StatusCode, fmt.Errorf("unimateworker HTTP %d", resp.StatusCode)
	}
	if doc == nil {
		doc = map[string]interface{}{}
	}
	return doc, resp.StatusCode, nil
}

type unimateToolCapabilitiesDoc struct {
	Limits struct {
		MaxPromptChars int `json:"maxPromptChars"`
		MaxRepetitions int `json:"maxRepetitions"`
	} `json:"limits"`
	Engines []struct {
		Status string `json:"status"`
		Models []struct {
			ID      string `json:"id"`
			Install *struct {
				Ready bool `json:"ready"`
			} `json:"install"`
		} `json:"models"`
	} `json:"engines"`
}

func unimateToolCapabilities(doc map[string]interface{}) (maxPrompt, maxReps int, ready bool) {
	var caps unimateToolCapabilitiesDoc
	if raw, err := json.Marshal(doc); err == nil {
		_ = json.Unmarshal(raw, &caps)
	}
	maxPrompt = caps.Limits.MaxPromptChars
	maxReps = caps.Limits.MaxRepetitions
	if maxPrompt <= 0 {
		maxPrompt = unimate.DefaultMaxPromptChars
	}
	if maxReps <= 0 {
		maxReps = unimate.DefaultMaxRepetitions
	}
	for _, eng := range caps.Engines {
		if eng.Status != "ready" {
			continue
		}
		for _, model := range eng.Models {
			if model.Install == nil || model.Install.Ready {
				ready = true
				return
			}
		}
	}
	return
}

type unimateToolAssetsDoc struct {
	Assets []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Status   string `json:"status"`
		Joints   int    `json:"joints"`
		FacePair string `json:"facePair"`
	} `json:"assets"`
}

func unimateToolPreprocessedRigs(doc map[string]interface{}) []unimateToolRig {
	var assets unimateToolAssetsDoc
	if raw, err := json.Marshal(doc); err == nil {
		_ = json.Unmarshal(raw, &assets)
	}
	rigs := make([]unimateToolRig, 0, len(assets.Assets))
	for _, a := range assets.Assets {
		if a.Status != unimate.AssetPreprocessed {
			continue
		}
		rigs = append(rigs, unimateToolRig{
			ID:       a.ID,
			Name:     a.Name,
			Joints:   a.Joints,
			FacePair: a.FacePair,
		})
	}
	return rigs
}

type unimateToolArgs struct {
	AssetID         string
	Prompt          string
	Model           string
	Format          string
	JobID           string
	NumRepetitions  int
	HasRepetitions  bool
	Seed            *int64
	CfgScale        float64
	HasCfgScaleFlag bool
}

// parseUnimateToolArgs — разбор аргументов трёх инструментов. Числа принимаем
// как JSON-числа и как строки: модели часто присылают "numRepetitions":"2".
func parseUnimateToolArgs(toolName, raw string) (unimateToolArgs, error) {
	var args unimateToolArgs
	if toolName == unimatetool.NameList {
		if _, err := decodeToolArguments(raw); err != nil {
			return args, err
		}
		return args, nil
	}
	doc, err := decodeToolArguments(raw)
	if err != nil {
		return args, err
	}
	switch toolName {
	case unimatetool.NameGenerate:
		args.AssetID = stringField(doc, "assetId")
		args.Prompt = stringField(doc, "prompt")
		args.Model = stringField(doc, "model")
		args.Format = stringField(doc, "format")
		if args.Format == "" {
			args.Format = "glb"
		}
		if args.AssetID == "" {
			return args, errors.New(i18n.T("balancer.unimate_tool.arg_asset_id_required"))
		}
		if args.Prompt == "" {
			return args, errors.New(i18n.T("balancer.unimate_tool.arg_prompt_required"))
		}
		if args.Format != "glb" && args.Format != "glb+fbx" {
			return args, errors.New(i18n.T("balancer.unimate_tool.arg_format_invalid"))
		}
		if n, ok, err := unimateToolIntValue(doc, "numRepetitions"); err != nil {
			return args, err
		} else if ok {
			if n < 1 || n > unimate.DefaultMaxRepetitions {
				return args, fmt.Errorf(i18n.T("balancer.unimate_tool.arg_repetitions_range"), unimate.DefaultMaxRepetitions)
			}
			args.NumRepetitions = n
			args.HasRepetitions = true
		}
		if seed, ok, err := unimateToolInt64Value(doc, "seed"); err != nil {
			return args, err
		} else if ok {
			args.Seed = &seed
		}
		if cfg, ok, err := unimateToolFloatValue(doc, "cfgScale"); err != nil {
			return args, err
		} else if ok {
			if cfg < 1 || cfg > 10 {
				return args, errors.New(i18n.T("balancer.unimate_tool.arg_cfg_range"))
			}
			args.CfgScale = cfg
			args.HasCfgScaleFlag = true
		}
	case unimatetool.NameJob:
		args.JobID = stringField(doc, "jobId")
		if args.JobID == "" {
			return args, errors.New(i18n.T("balancer.unimate_tool.arg_job_id_required"))
		}
	default:
		return args, fmt.Errorf(i18n.T("balancer.unimate_tool.unknown_tool"), toolName)
	}
	return args, nil
}

func unimateToolIntValue(doc map[string]interface{}, key string) (int, bool, error) {
	v, ok := doc[key]
	if !ok || v == nil {
		return 0, false, nil
	}
	switch t := v.(type) {
	case float64:
		if t != float64(int(t)) {
			return 0, true, fmt.Errorf(i18n.T("balancer.unimate_tool.int_required"), key)
		}
		return int(t), true, nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		if err != nil {
			return 0, true, fmt.Errorf(i18n.T("balancer.unimate_tool.int_required"), key)
		}
		return n, true, nil
	default:
		return 0, true, fmt.Errorf(i18n.T("balancer.unimate_tool.int_required"), key)
	}
}

func unimateToolInt64Value(doc map[string]interface{}, key string) (int64, bool, error) {
	v, ok := doc[key]
	if !ok || v == nil {
		return 0, false, nil
	}
	switch t := v.(type) {
	case float64:
		if t != float64(int64(t)) {
			return 0, true, fmt.Errorf(i18n.T("balancer.unimate_tool.int_required"), key)
		}
		return int64(t), true, nil
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		if err != nil {
			return 0, true, fmt.Errorf(i18n.T("balancer.unimate_tool.int_required"), key)
		}
		return n, true, nil
	default:
		return 0, true, fmt.Errorf(i18n.T("balancer.unimate_tool.int_required"), key)
	}
}

func unimateToolFloatValue(doc map[string]interface{}, key string) (float64, bool, error) {
	v, ok := doc[key]
	if !ok || v == nil {
		return 0, false, nil
	}
	switch t := v.(type) {
	case float64:
		return t, true, nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return 0, true, fmt.Errorf(i18n.T("balancer.unimate_tool.number_required"), key)
		}
		return f, true, nil
	default:
		return 0, true, fmt.Errorf(i18n.T("balancer.unimate_tool.number_required"), key)
	}
}

// executeUnimateToolCall — исполнить один вызов инструмента и вернуть
// tool-сообщение модели. Ошибки не роняют чат: они становятся результатом.
func (p *Proxy) executeUnimateToolCall(ctx context.Context, target *unimateToolTarget, call imageToolCall) map[string]interface{} {
	if target == nil {
		return map[string]interface{}{"status": "error", "error": "unimate target unavailable"}
	}
	args, err := parseUnimateToolArgs(call.Name, call.Arguments)
	if err != nil {
		return map[string]interface{}{"status": "error", "error": err.Error()}
	}
	switch call.Name {
	case unimatetool.NameList:
		return p.unimateToolListRigs(ctx, target)
	case unimatetool.NameJob:
		return p.unimateToolJob(ctx, target, args.JobID)
	case unimatetool.NameGenerate:
		return p.unimateToolGenerate(ctx, target, args)
	default:
		return map[string]interface{}{"status": "error", "error": i18n.T("balancer.unimate_tool.execute_unknown_tool", call.Name)}
	}
}

func unimateToolErrorPayload(doc map[string]interface{}, status int) map[string]interface{} {
	out := map[string]interface{}{"status": "error", "http_status": status}
	if doc != nil {
		if errObj, ok := doc["error"].(map[string]interface{}); ok {
			if v, _ := errObj["message"].(string); v != "" {
				out["error"] = v
			}
			for _, k := range []string{"code", "hint", "required_mb", "free_mb", "headroom_mb", "free_source"} {
				if v, ok := errObj[k]; ok {
					out[k] = v
				}
			}
		} else if v, ok := doc["error"].(string); ok && v != "" {
			out["error"] = v
		}
	}
	if _, ok := out["error"]; !ok {
		out["error"] = fmt.Sprintf("unimateworker HTTP %d", status)
	}
	return out
}

func unimateToolListResult(rigs []unimateToolRig) map[string]interface{} {
	items := make([]map[string]interface{}, 0, len(rigs))
	names := make([]string, 0, len(rigs))
	for _, r := range rigs {
		item := map[string]interface{}{"id": r.ID, "name": r.Name, "joints": r.Joints}
		if r.FacePair != "" {
			item["facePair"] = r.FacePair
		}
		items = append(items, item)
		names = append(names, fmt.Sprintf("%s (%s)", r.ID, r.Name))
	}
	summary := "No preprocessed rigs."
	if len(items) > 0 {
		summary = "Preprocessed rigs: " + strings.Join(names, ", ")
	}
	return map[string]interface{}{
		"status":  "ok",
		"rigs":    items,
		"total":   len(items),
		"summary": summary,
	}
}

func (p *Proxy) unimateToolListRigs(ctx context.Context, target *unimateToolTarget) map[string]interface{} {
	doc, status, err := unimateToolRequest(ctx, http.MethodGet, target.BaseURL+"/api/unimate/assets", target.Token, nil)
	if err != nil || status >= 400 {
		return unimateToolErrorPayload(doc, status)
	}
	return unimateToolListResult(unimateToolPreprocessedRigs(doc))
}

func (p *Proxy) unimateToolJob(ctx context.Context, target *unimateToolTarget, jobID string) map[string]interface{} {
	doc, status, err := unimateToolRequest(ctx, http.MethodGet,
		target.BaseURL+"/api/unimate/jobs/"+url.PathEscape(jobID), target.Token, nil)
	if err != nil || status >= 400 {
		return unimateToolErrorPayload(doc, status)
	}
	out := map[string]interface{}{"status": "ok", "jobId": jobID}
	for _, k := range []string{"status", "stage", "progress", "assetId", "assetName", "model", "engine",
		"error", "artifacts", "durationMs", "createdAt", "startedAt", "finishedAt"} {
		if v, ok := doc[k]; ok {
			if k == "status" {
				out["jobStatus"] = v
			} else {
				out[k] = v
			}
		}
	}
	if v, _ := out["jobStatus"].(string); v != "" {
		out["summary"] = "Animation job " + jobID + ": " + v
	}
	return out
}

func (p *Proxy) unimateToolGenerate(ctx context.Context, target *unimateToolTarget, args unimateToolArgs) map[string]interface{} {
	if utf8.RuneCountInString(args.Prompt) > target.MaxPromptChars {
		return map[string]interface{}{
			"status": "error",
			"error":  i18n.T("balancer.unimate_tool.prompt_too_long", target.MaxPromptChars),
		}
	}
	if args.HasRepetitions && args.NumRepetitions > target.MaxRepetitions {
		return map[string]interface{}{
			"status": "error",
			"error":  i18n.T("balancer.unimate_tool.repetitions_too_many", target.MaxRepetitions),
		}
	}
	if p.unimateRouter == nil {
		return map[string]interface{}{"status": "error", "error": "unimate gate unavailable"}
	}
	gate := p.unimateRouter.unimateGateCheck(target.BackendID)
	if !gate.Allowed {
		out := map[string]interface{}{"status": "error", "http_status": gate.Status}
		if gate.Body != nil {
			if errObj, ok := gate.Body["error"].(map[string]interface{}); ok {
				if v, _ := errObj["message"].(string); v != "" {
					out["error"] = v
				}
				for _, k := range []string{"code", "hint", "required_mb", "free_mb", "headroom_mb", "free_source"} {
					if v, ok := errObj[k]; ok {
						out[k] = v
					}
				}
			}
		}
		if _, ok := out["error"]; !ok {
			out["error"] = "unimate gate denied"
		}
		return out
	}

	body := map[string]interface{}{
		"assetId": args.AssetID,
		"prompt":  args.Prompt,
		"format":  args.Format,
	}
	if args.Model != "" {
		body["model"] = args.Model
	}
	if args.HasRepetitions {
		body["numRepetitions"] = args.NumRepetitions
	}
	if args.Seed != nil {
		body["seed"] = *args.Seed
	}
	if args.HasCfgScaleFlag {
		body["cfgScale"] = args.CfgScale
	}
	raw, _ := json.Marshal(body)
	doc, status, err := unimateToolRequest(ctx, http.MethodPost, target.BaseURL+"/api/unimate/jobs", target.Token, raw)
	if err != nil || status >= 400 {
		return unimateToolErrorPayload(doc, status)
	}
	jobID := stringField(doc, "id")
	if jobID == "" {
		return map[string]interface{}{"status": "error", "error": i18n.T("balancer.unimate_tool.missing_job_id")}
	}
	jobStatus := stringField(doc, "status")
	out := map[string]interface{}{
		"status":    "ok",
		"jobId":     jobID,
		"jobStatus": jobStatus,
		"summary":   "Animation job " + jobID + " created (" + jobStatus + "); use " + unimatetool.NameJob + " to poll it.",
	}
	return out
}
