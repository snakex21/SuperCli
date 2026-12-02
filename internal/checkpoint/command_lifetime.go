package checkpoint

import (
	"context"
	"encoding/json"

	"supercli/internal/tools/ctxexec"
)

func checkpointCommandLifetime(ctx context.Context, name string, args json.RawMessage) (context.Context, context.CancelFunc, error) {
	if name != "ctx_execute" {
		return ctx, func() {}, nil
	}
	var request struct {
		TimeoutMS int `json:"timeout_ms"`
	}
	if err := json.Unmarshal(args, &request); err != nil {
		return nil, nil, err
	}
	if override, ok := ctxexec.TimeoutOverride(ctx); ok {
		// The background-command monitor owns the lifetime: timeout_ms is
		// only the foreground wait (agent/background_command.go).
		request.TimeoutMS = override
	}
	return ctxexec.RequestLifetime(ctx, request.TimeoutMS)
}
