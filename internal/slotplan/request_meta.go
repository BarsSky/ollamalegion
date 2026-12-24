package slotplan

import "context"

// RequestMeta — R1113: идентичность запроса для отображения «сессия → слот».
// Значения — только из явных заголовков/контекста; текст запроса не разбирается.
type RequestMeta struct {
	RequestID string
	SessionID string
	ChatID    string
	Client    string
}

type requestMetaCtxKey struct{}

// WithRequestMeta — положить идентичность запроса в контекст. Воркер делает это
// в setupCancelTracking; Manager читает при Acquire и показывает в Status.
func WithRequestMeta(ctx context.Context, meta RequestMeta) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, requestMetaCtxKey{}, meta)
}

// RequestMetaFromContext — вернуть идентичность запроса (или пустую).
func RequestMetaFromContext(ctx context.Context) RequestMeta {
	if ctx == nil {
		return RequestMeta{}
	}
	if v, ok := ctx.Value(requestMetaCtxKey{}).(RequestMeta); ok {
		return v
	}
	return RequestMeta{}
}
