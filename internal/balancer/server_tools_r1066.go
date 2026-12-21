package balancer

// server_tools_r1066.go — T1: one composition builder for server-owned tools.
//
// The handler paths (/v1/chat/completions, /api/chat) and the generic
// /api/chat path used to repeat the same image + UniMate decision, injection,
// target, header and log code. That duplication produced the 6/7/9 drift.
// This builder owns the composition; surface-specific injectors still own
// the wire shape (OpenAI vs Ollama tools[]).

import (
	"context"
	"strings"

	"ollama-loadbalancer/pkg/logger"
)

type serverToolsResultR1066 struct {
	Body        []byte
	ClientTools int

	ImageTarget     *imageToolTarget
	ImageNames      []string
	ImageSkipCode   string
	ImageSkipReason string
	ImageErr        error

	UnimateTarget   *unimateToolTarget
	UnimateNames    []string
	UnimateSkipCode string
	UnimateErr      error
}

// injectServerToolsR1066 composes eligible server-owned tools into body.
// include flags let the legacy image-only decision helper share the builder
// without silently injecting UniMate.
func (p *Proxy) injectServerToolsR1066(ctx context.Context, surface, model string, body []byte, includeImage, includeUnimate bool) serverToolsResultR1066 {
	res := serverToolsResultR1066{Body: body}
	if p == nil {
		return res
	}
	res.ClientTools = countClientTools(body)
	ollamaSurface := isOllamaChatSurfaceR493(surface)

	if includeImage {
		tgt, skip := p.imageToolDecision(ctx)
		switch {
		case tgt == nil:
			res.ImageSkipCode = skip
			res.ImageSkipReason = imageToolSkipReason(skip)
		case !imageToolShouldInject(p.imageToolSettings(), res.ClientTools):
			res.ImageSkipCode = imageToolNoInjectReason(p.imageToolSettings())
			res.ImageSkipReason = imageToolSkipReason(res.ImageSkipCode)
		case ollamaSurface:
			injected, added := injectImageToolOllama(res.Body, tgt)
			if len(added) > 0 {
				res.Body = injected
				res.ImageTarget = tgt
				res.ImageNames = added
			} else {
				res.ImageSkipCode = imageToolSkipClientOwns
				res.ImageSkipReason = imageToolSkipReason(res.ImageSkipCode)
			}
		default:
			tools := imageToolOpenAITools(tgt)
			injected, ok, err := injectImageTool(res.Body, tools)
			switch {
			case err != nil:
				res.ImageErr = err
			case ok:
				res.Body = injected
				res.ImageTarget = tgt
				res.ImageNames = imageToolNames(tools)
			default:
				res.ImageSkipCode = imageToolSkipClientOwns
				res.ImageSkipReason = imageToolSkipReason(res.ImageSkipCode)
			}
		}
	}

	if includeUnimate {
		var (
			injected []byte
			tgt      *unimateToolTarget
			names    []string
			reason   string
			err      error
		)
		if ollamaSurface {
			injected, tgt, names, reason, err = p.injectUnimateToolsOllama(ctx, res.Body, res.ClientTools)
		} else {
			injected, tgt, names, reason, err = p.injectUnimateToolsOpenAI(ctx, res.Body, res.ClientTools)
		}
		switch {
		case err != nil:
			res.UnimateErr = err
		case tgt != nil:
			res.Body = injected
			res.UnimateTarget = tgt
			res.UnimateNames = names
		default:
			res.UnimateSkipCode = reason
		}
	}
	return res
}

// logServerToolsR1066 reproduces the existing INFO/DEBUG decisions for every
// production caller. logDisabledImage is false on the generic path, which
// historically did not log a disabled image feature.
func logServerToolsR1066(surface, model string, res serverToolsResultR1066, logDisabledImage bool) {
	switch {
	case res.ImageErr != nil:
		logger.Get().Warnw("image tool inject failed", "error", res.ImageErr)
	case res.ImageTarget != nil:
		logImageToolDecision(surface, model, res.ClientTools, true, res.ImageNames, "")
	case res.ImageSkipCode != "" && (logDisabledImage || res.ImageSkipCode != imageToolSkipDisabled):
		logImageToolDecision(surface, model, res.ClientTools, false, nil, res.ImageSkipReason)
	}

	switch {
	case res.UnimateErr != nil:
		logger.Get().Warnw("unimate tool inject failed", "error", res.UnimateErr)
	case res.UnimateTarget != nil:
		logUnimateToolDecision(surface, model, res.ClientTools, true, res.UnimateNames, "")
	case strings.TrimSpace(res.UnimateSkipCode) != "":
		logUnimateToolDecision(surface, model, res.ClientTools, false, nil, res.UnimateSkipCode)
	}
}
