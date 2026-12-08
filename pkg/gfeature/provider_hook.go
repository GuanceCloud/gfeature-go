package gfeature

import (
	"context"

	"github.com/GuanceCloud/gfeature-go/pkg/evaluator"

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
	if s := decisionScope(ctx, hookContext.FlagKey()); s != nil {
		s.observe(h.telemetry, nil, Resolution{})
		return
	}
	// go-sdk returns these sentinel errors directly only when it skips the resolver.
	var code string
	switch err {
	case openfeature.ProviderNotReadyError:
		code = ErrorProviderNotReady
	case openfeature.ProviderFatalError:
		code = ErrorProviderFatal
	default:
		return
	}
	_, finish := h.telemetry.startEvaluation(ctx, hookContext.FlagKey())
	finish(evaluator.NewErrorResolution(hookContext.DefaultValue(), code, err.Error()))
}

func (h *providerHook) Finally(ctx context.Context, hookContext openfeature.HookContext, _ openfeature.InterfaceEvaluationDetails, _ openfeature.HookHints) {
	h.telemetry.recordHook(ctx, "finally", hookContext.FlagKey())
}
