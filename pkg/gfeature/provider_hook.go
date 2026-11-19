package gfeature

import (
	"context"

	"github.com/open-feature/go-sdk/openfeature"
)

// providerHook exposes provider-owned observability through the standard
// OpenFeature hook lifecycle.
type providerHook struct {
	openfeature.UnimplementedHook
	telemetry *telemetryRuntime
}

func (h *providerHook) Before(ctx context.Context, hookContext openfeature.HookContext, _ openfeature.HookHints) (*openfeature.EvaluationContext, error) {
	h.telemetry.recordHook(ctx, "before", hookContext.FlagKey())
	return nil, nil
}

func (h *providerHook) After(ctx context.Context, hookContext openfeature.HookContext, _ openfeature.InterfaceEvaluationDetails, _ openfeature.HookHints) error {
	h.telemetry.recordHook(ctx, "after", hookContext.FlagKey())
	return nil
}

func (h *providerHook) Error(ctx context.Context, hookContext openfeature.HookContext, err error, _ openfeature.HookHints) {
	h.telemetry.recordHook(ctx, "error", hookContext.FlagKey())
	h.telemetry.recordHookError(ctx, err)
}

func (h *providerHook) Finally(ctx context.Context, hookContext openfeature.HookContext, _ openfeature.InterfaceEvaluationDetails, _ openfeature.HookHints) {
	h.telemetry.recordHook(ctx, "finally", hookContext.FlagKey())
}
