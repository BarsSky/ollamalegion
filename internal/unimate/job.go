package unimate

// job.go — фабрика заданий unimateworker и представление карточки (R903).
//
// Воркер принимает текстовый промпт + размеченный риг, проверяет модель,
// актив, формат и лимиты, ставит задание в genjob и выполняет его выбранным
// движком. Промпт НЕ логируется (R761): он уходит только движку и в карточку
// задания, которую получает тот же клиент.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"ollama-loadbalancer/internal/genapi"
	"ollama-loadbalancer/internal/genjob"
	"ollama-loadbalancer/internal/i18n"
)

const (
	defaultSeed        int64   = 0
	defaultCfgScale    float64 = 3.0
	defaultRepetitions int     = 1
)

// StatusName — отображаемый статус карточки unimate. Внутренние состояния
// genjob (completed/canceled) не меняются, чтобы не ломать media/trainer.
func StatusName(st genjob.State) string {
	switch st {
	case genjob.StateQueued:
		return "queued"
	case genjob.StateRunning:
		return "running"
	case genjob.StateCompleted:
		return "done"
	case genjob.StateFailed:
		return "failed"
	case genjob.StateCanceled:
		return "cancelled"
	default:
		return string(st)
	}
}

// JobFilter — фильтр GET /api/unimate/jobs?status=... по отображаемому статусу.
func JobFilter(job genjob.Job, q url.Values) bool {
	want := strings.ToLower(strings.TrimSpace(q.Get("status")))
	if want == "" {
		return true
	}
	return StatusName(job.State) == want
}

// JobView — карточка задания по контракту unimate. Пустые/неизвестные поля
// отдаются явным null, чтобы форма была стабильной для WebUI.
func JobView(job genjob.Job) map[string]any {
	p := job.Params
	if p == nil {
		p = map[string]any{}
	}
	status := StatusName(job.State)
	stage := job.Stage
	if job.State == genjob.StateCompleted {
		// genjob ставит терминальную стадию completed; в контракте unimate
		// стадии только preprocess|sampling|animating.
		stage = "animating"
	}
	params := map[string]any{}
	if m, ok := p["params"].(map[string]any); ok {
		for k, v := range m {
			params[k] = v
		}
	} else {
		for _, k := range []string{"numRepetitions", "seed", "cfgScale", "format"} {
			if v, ok := p[k]; ok {
				params[k] = v
			}
		}
	}
	arts := make([]map[string]any, 0, len(job.Artifacts))
	for _, a := range job.Artifacts {
		arts = append(arts, map[string]any{
			"name":   a.Name,
			"format": a.Format,
			"bytes":  a.Size,
		})
	}
	var startedAt, finishedAt any
	if job.StartedAt != nil {
		startedAt = *job.StartedAt
	}
	if job.FinishedAt != nil {
		finishedAt = *job.FinishedAt
	}
	var durationMs any
	if job.StartedAt != nil && job.FinishedAt != nil && !job.FinishedAt.Before(*job.StartedAt) {
		durationMs = job.FinishedAt.Sub(*job.StartedAt).Milliseconds()
	}
	var errObj any
	if job.State == genjob.StateFailed && job.Error != "" {
		code := job.ErrorCode
		if code == "" {
			code = "job_failed"
		}
		errObj = map[string]any{"code": code, "message": job.Error}
	}
	return map[string]any{
		"id":         job.ID,
		"status":     status,
		"stage":      stage,
		"progress":   job.Progress,
		"assetId":    stringFromAny(p["assetId"]),
		"assetName":  stringFromAny(p["assetName"]),
		"model":      job.Model,
		"engine":     stringFromAny(p["engine"]),
		"prompt":     stringFromAny(p["prompt"]),
		"params":     params,
		"createdAt":  job.CreatedAt,
		"startedAt":  startedAt,
		"finishedAt": finishedAt,
		"durationMs": durationMs,
		"error":      errObj,
		"artifacts":  arts,
	}
}

// Factory — разбор тела POST /api/unimate/jobs в задание.
func (r *Registry) Factory(assets *AssetStore, promptMax int) genapi.Factory {
	if promptMax <= 0 {
		promptMax = DefaultMaxPromptChars
	}
	return func(body map[string]any) (genapi.Spec, error) {
		if assets == nil {
			return genapi.Spec{}, &genapi.RefuseError{Refusal: genapi.Refusal{
				Status: http.StatusServiceUnavailable, Code: "assets_unavailable",
				Message: i18n.T("unimate.job.assets_unavailable"),
			}}
		}
		// --- prompt: обязателен, не логируется ---------------------------
		prompt, _ := body["prompt"].(string)
		prompt = strings.TrimSpace(prompt)
		if prompt == "" {
			return genapi.Spec{}, refusal(400, "prompt_required", i18n.T("unimate.job.prompt_required"))
		}
		if utf8.RuneCountInString(prompt) > promptMax {
			return genapi.Spec{}, refusal(400, "prompt_too_long",
				i18n.T("unimate.job.prompt_too_long", promptMax))
		}

		nested := map[string]any{}
		if m, ok := body["params"].(map[string]any); ok {
			for k, v := range m {
				nested[k] = v
			}
		}
		// Значения из params — фолбэк, если нет верхнеуровневых полей.
		reps, err := intOption(body, nested, "numRepetitions", defaultRepetitions)
		if err != nil {
			return genapi.Spec{}, refusal(400, "bad_num_repetitions", err.Error())
		}
		if reps < 1 || reps > DefaultMaxRepetitions {
			return genapi.Spec{}, refusal(400, "bad_num_repetitions",
				i18n.T("unimate.job.repetitions_range", DefaultMaxRepetitions))
		}
		seed, err := int64Option(body, nested, "seed", defaultSeed)
		if err != nil {
			return genapi.Spec{}, refusal(400, "bad_seed", err.Error())
		}
		cfgScale, err := floatOption(body, nested, "cfgScale", defaultCfgScale)
		if err != nil {
			return genapi.Spec{}, refusal(400, "bad_cfg_scale", err.Error())
		}
		if cfgScale < 1 || cfgScale > 10 {
			return genapi.Spec{}, refusal(400, "bad_cfg_scale", i18n.T("unimate.job.cfg_scale_range"))
		}
		formatName, needed, ok := NormalizeRequestFormat(stringField(body, "format"))
		if !ok {
			return genapi.Spec{}, refusal(400, "bad_format",
				i18n.T("unimate.job.bad_format", stringField(body, "format")))
		}

		// --- выбор движка и модели ---------------------------------------
		engine, model, err := r.Resolve(formatName, stringField(body, "model"))
		if err != nil {
			var re *ResolveError
			if asResolve(err, &re) {
				ref := genapi.Refusal{Status: re.Status, Code: re.Code, Message: re.Message, Hint: re.Hint}
				if ref.Status == 0 {
					ref.Status = 400
				}
				return genapi.Spec{}, &genapi.RefuseError{Refusal: ref}
			}
			return genapi.Spec{}, refusal(400, "bad_request", err.Error())
		}
		// Гейт «веса не установлены» — после выбора модели, до очереди.
		if model.Source != nil && r.opts.ModelStatus != nil {
			st := r.opts.ModelStatus(engine.ID(), model)
			if !st.Ready {
				reason := st.Reason
				if reason == "" {
					reason = i18n.T("unimate.job.weights_missing_files")
				}
				return genapi.Spec{}, &genapi.RefuseError{Refusal: genapi.Refusal{
					Status:  http.StatusServiceUnavailable,
					Code:    "model_not_installed",
					Message: i18n.T("unimate.job.weights_not_installed", model.ID, reason),
					Hint:    i18n.T("unimate.job.weights_hint", st.Dir),
					Fields: map[string]any{
						"engine": engine.ID(), "model": model.ID, "dir": st.Dir,
						"missing": st.Missing, "installedBytes": st.InstalledBytes, "totalBytes": st.TotalBytes,
					},
				}}
			}
		}

		// --- актив --------------------------------------------------------
		assetID := strings.TrimSpace(stringField(body, "assetId"))
		if assetID == "" {
			return genapi.Spec{}, refusal(400, "asset_required", i18n.T("unimate.job.asset_required"))
		}
		asset, ok := assets.Get(assetID)
		if !ok {
			avail := make([]string, 0)
			for _, a := range assets.List() {
				avail = append(avail, a.ID)
			}
			return genapi.Spec{}, &genapi.RefuseError{Refusal: genapi.Refusal{
				Status: http.StatusBadRequest, Code: "asset_not_found",
				Message: i18n.T("unimate.job.asset_not_found", assetID),
				Fields:  map[string]any{"available": avail},
			}}
		}
		autoPre, _ := body["autoPreprocess"].(bool)
		if asset.Status != AssetPreprocessed {
			if !autoPre || (asset.Status != AssetUploaded && asset.Status != AssetFailed) {
				code := "asset_not_preprocessed"
				msg := i18n.T("unimate.job.asset_not_preprocessed", assetID, asset.Status, assetID)
				if asset.Status == AssetPreprocessing {
					code = "asset_busy"
					msg = i18n.T("unimate.job.asset_preprocessing", assetID)
				}
				return genapi.Spec{}, &genapi.RefuseError{Refusal: genapi.Refusal{
					Status: http.StatusConflict, Code: code, Message: msg,
					Hint:   i18n.T("unimate.job.preprocess_hint"),
					Fields: map[string]any{"assetId": assetID, "assetStatus": asset.Status},
				}}
			}
		}

		// --- каноническое тело задания -----------------------------------
		// Неизвестные верхнеуровневые поля сохраняем в params: движок вправе
		// понять их сам (контракт §4.2).
		known := map[string]bool{
			"assetId": true, "assetName": true, "assetRigName": true, "autoPreprocess": true,
			"model": true, "engine": true, "prompt": true, "seed": true, "cfgScale": true,
			"numRepetitions": true, "format": true, "params": true,
		}
		for k, v := range body {
			if known[k] {
				continue
			}
			if _, exists := nested[k]; !exists {
				nested[k] = v
			}
		}
		nested["numRepetitions"] = reps
		nested["seed"] = seed
		nested["cfgScale"] = cfgScale
		nested["format"] = formatName

		body["assetId"] = assetID
		body["assetName"] = asset.Name
		body["assetRigName"] = asset.RigName
		body["engine"] = engine.ID()
		body["model"] = model.ID
		body["prompt"] = prompt
		body["seed"] = seed
		body["cfgScale"] = cfgScale
		body["numRepetitions"] = reps
		body["format"] = formatName
		body["params"] = nested

		return genapi.Spec{
			Kind: "unimate",
			Work: func(job *genjob.Job) genapi.Work {
				return func(ctx context.Context, p *genjob.Progress) ([]genjob.Artifact, error) {
					// Актив мог измениться после постановки в очередь:
					// перечитываем его перед запуском.
					cur, ok := assets.Get(assetID)
					if !ok {
						return nil, newError("asset_not_found", i18n.T("unimate.job.asset_deleted", assetID))
					}
					if cur.Status != AssetPreprocessed {
						if autoPre {
							p.Set(1, "preprocess")
							if _, err := assets.Preprocess(ctx, assetID, engine, PreprocessOptions{
								NoReview: true, JobID: job.ID,
							}); err != nil {
								if ctx.Err() != nil {
									return nil, ctx.Err()
								}
								cur2, _ := assets.Get(assetID)
								code := "preprocess_failed"
								if cur2.Error != nil && cur2.Error.Code != "" {
									code = cur2.Error.Code
								}
								return nil, newError(code, i18n.T("unimate.job.auto_preprocess_failed", err.Error()))
							}
							cur, _ = assets.Get(assetID)
							if cur.Status != AssetPreprocessed {
								return nil, newError("preprocess_failed", i18n.T("unimate.job.asset_still_not_preprocessed"))
							}
							p.Set(15, "sampling")
						} else {
							return nil, newError("asset_changed", i18n.T(
								"unimate.job.asset_changed", assetID, cur.Status))
						}
					} else {
						p.Set(5, "sampling")
					}
					outDir := filepath.Join(r.opts.ArtifactsDir, job.ID)
					if err := os.MkdirAll(outDir, 0o755); err != nil {
						return nil, newError("export_failed", i18n.T("unimate.job.artifacts_dir_failed", err.Error()))
					}
					req := Request{
						JobID:          job.ID,
						Model:          model.ID,
						AssetID:        cur.ID,
						AssetDir:       assets.Dir(cur.ID),
						AssetName:      cur.RigName,
						Prompt:         prompt,
						Format:         formatName,
						Seed:           seed,
						CFGScale:       cfgScale,
						NumRepetitions: reps,
						OutputDir:      outDir,
						Params:         nested,
					}
					started := time.Now()
					arts, err := engine.Generate(ctx, req, p.Set)
					r.recordRun(engine.ID(), time.Since(started), err)
					if err != nil {
						return nil, err
					}
					arts, err = validateArtifacts(outDir, needed, arts)
					if err != nil {
						return nil, err
					}
					return arts, nil
				}
			},
		}, nil
	}
}

// validateArtifacts — размеры с диска, обязательные форматы, контракт GLB.
func validateArtifacts(outDir string, needed []string, arts []genjob.Artifact) ([]genjob.Artifact, error) {
	counts := map[string]int{}
	out := make([]genjob.Artifact, 0, len(arts))
	for _, a := range arts {
		if a.Name == "" || strings.ContainsAny(a.Name, `/\`) || strings.Contains(a.Name, "..") {
			return nil, newError("artifact_contract_violation", i18n.T("unimate.job.bad_artifact_name"))
		}
		path := a.Path
		if path == "" {
			path = filepath.Join(outDir, a.Name)
		}
		// Файл обязан лежать в каталоге задания (без обхода через ..).
		cleanOut := filepath.Clean(outDir) + string(filepath.Separator)
		if !strings.HasPrefix(filepath.Clean(path)+string(filepath.Separator), cleanOut) {
			return nil, newError("artifact_contract_violation", i18n.T("unimate.job.artifact_outside_job_dir"))
		}
		st, err := os.Stat(path)
		if err != nil || st.IsDir() {
			return nil, newError("artifact_contract_violation", i18n.T("unimate.job.artifact_missing", a.Name))
		}
		a.Path = path
		a.Size = st.Size()
		format := strings.ToLower(a.Format)
		if format == "" {
			format = strings.TrimPrefix(filepath.Ext(a.Name), ".")
		}
		a.Format = format
		counts[format]++
		out = append(out, a)
	}
	for _, f := range needed {
		if counts[f] == 0 {
			return nil, newError("artifact_contract_violation", i18n.T("unimate.job.required_artifact_missing", f))
		}
	}
	if counts["png"] == 0 {
		return nil, newError("artifact_contract_violation", i18n.T("unimate.job.png_preview_missing"))
	}
	for _, a := range out {
		if a.Format != "glb" {
			continue
		}
		if err := ValidateGLB(a.Path); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func refusal(status int, code, msg string) *genapi.RefuseError {
	return &genapi.RefuseError{Refusal: genapi.Refusal{Status: status, Code: code, Message: msg}}
}

func asResolve(err error, target **ResolveError) bool {
	for err != nil {
		if re, ok := err.(*ResolveError); ok {
			*target = re
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func optionValue(body, nested map[string]any, key string) (any, bool) {
	if v, ok := body[key]; ok {
		return v, true
	}
	if v, ok := nested[key]; ok {
		return v, true
	}
	return nil, false
}

func intOption(body, nested map[string]any, key string, def int) (int, error) {
	raw, ok := optionValue(body, nested, key)
	if !ok {
		return def, nil
	}
	switch v := raw.(type) {
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("%s", i18n.T("unimate.job.int_required", key))
		}
		return int(n), nil
	case float64:
		if v != float64(int64(v)) {
			return 0, fmt.Errorf("%s", i18n.T("unimate.job.int_required", key))
		}
		return int(v), nil
	case int:
		return v, nil
	case int64:
		return int(v), nil
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &n); err != nil {
			return 0, fmt.Errorf("%s", i18n.T("unimate.job.int_required", key))
		}
		return n, nil
	}
	return 0, fmt.Errorf("%s", i18n.T("unimate.job.int_required", key))
}

func int64Option(body, nested map[string]any, key string, def int64) (int64, error) {
	raw, ok := optionValue(body, nested, key)
	if !ok {
		return def, nil
	}
	switch v := raw.(type) {
	case json.Number:
		n, err := v.Int64()
		if err != nil {
			return 0, fmt.Errorf("%s", i18n.T("unimate.job.int_required", key))
		}
		return n, nil
	case float64:
		if v != float64(int64(v)) {
			return 0, fmt.Errorf("%s", i18n.T("unimate.job.int_required", key))
		}
		return int64(v), nil
	case int:
		return int64(v), nil
	case int64:
		return v, nil
	case string:
		var n int64
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%d", &n); err != nil {
			return 0, fmt.Errorf("%s", i18n.T("unimate.job.int_required", key))
		}
		return n, nil
	}
	return 0, fmt.Errorf("%s", i18n.T("unimate.job.int_required", key))
}

func floatOption(body, nested map[string]any, key string, def float64) (float64, error) {
	raw, ok := optionValue(body, nested, key)
	if !ok {
		return def, nil
	}
	switch v := raw.(type) {
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, fmt.Errorf("%s", i18n.T("unimate.job.number_required", key))
		}
		return f, nil
	case float64:
		return v, nil
	case int:
		return float64(v), nil
	case int64:
		return float64(v), nil
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(v), "%f", &f); err != nil {
			return 0, fmt.Errorf("%s", i18n.T("unimate.job.number_required", key))
		}
		return f, nil
	}
	return 0, fmt.Errorf("%s", i18n.T("unimate.job.number_required", key))
}
