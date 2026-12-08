package gfeature

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/open-feature/go-sdk/openfeature"
)

// DecisionDefault supplies the safe value and an optional application branch.
type DecisionDefault[T any] struct {
	Value  T
	Branch string
}

// Decision keeps the selected variant separate from the branch used by the application.
type Decision[T any] struct {
	openfeature.GenericEvaluationDetails[T]
	BranchKey    string
	BranchSource string
}

type decisionScopeKey struct{}

// The client returns the provider's metadata map. Bind evidence to that exact
// map for the lifetime of this read, including concurrent composite candidates.
type decisionEvidence struct {
	openfeature.UnimplementedHook
	resolving  atomic.Bool
	flag       string
	started    time.Time
	mu         sync.Mutex
	first      *telemetryRuntime
	candidates map[reflect.Value]decisionCandidate
}

type decisionCandidate struct {
	telemetry  *telemetryRuntime
	resolution Resolution
}

func decisionScope(ctx context.Context, flag string) *decisionEvidence {
	s, _ := ctx.Value(decisionScopeKey{}).(*decisionEvidence)
	if s != nil && s.flag == flag {
		return s
	}
	return nil
}

// User hooks may perform another ordinary read of the same flag. Observe
// provider calls only between this invocation's before and after/error hooks.
func (s *decisionEvidence) Before(context.Context, openfeature.HookContext, openfeature.HookHints) (*openfeature.EvaluationContext, error) {
	s.resolving.Store(true)
	return nil, nil
}

func (s *decisionEvidence) After(context.Context, openfeature.HookContext, openfeature.InterfaceEvaluationDetails, openfeature.HookHints) error {
	s.resolving.Store(false)
	return nil
}

func (s *decisionEvidence) Error(context.Context, openfeature.HookContext, error, openfeature.HookHints) {
	s.resolving.Store(false)
}

func (s *decisionEvidence) observe(telemetry *telemetryRuntime, metadata openfeature.FlagMetadata, raw Resolution) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.first == nil {
		s.first = telemetry
	}
	if metadata != nil {
		s.candidates[reflect.ValueOf(metadata)] = decisionCandidate{telemetry, raw}
	}
}

func (s *decisionEvidence) report(ctx context.Context, detail openfeature.ResolutionDetail, value any) string {
	s.mu.Lock()
	candidate, selected := s.candidates[reflect.ValueOf(detail.FlagMetadata)]
	telemetry := candidate.telemetry
	if !selected && detail.ErrorCode != "" {
		telemetry = s.first
	}
	s.mu.Unlock()
	raw := Resolution{Value: value, Variant: detail.Variant, Reason: string(detail.Reason), ErrorCode: string(detail.ErrorCode), ErrorMessage: detail.ErrorMessage}
	if selected && raw.ErrorCode == candidate.resolution.ErrorCode {
		raw.Metadata = candidate.resolution.Metadata
	}
	if telemetry != nil {
		_, finish := telemetry.startEvaluationAt(ctx, s.flag, s.started)
		finish(raw)
	}
	key, _ := raw.Metadata["gfeature.fallback_variant"].(string)
	return key
}

func readDecision[T any](ctx context.Context, read func(context.Context, string, T, openfeature.EvaluationContext, ...openfeature.Option) (openfeature.GenericEvaluationDetails[T], error), flag string, fallback DecisionDefault[T], evaluationContext openfeature.EvaluationContext, options ...openfeature.Option) (Decision[T], error) {
	if ctx == nil {
		ctx = context.Background()
	}
	scope := &decisionEvidence{flag: flag, started: time.Now(), candidates: make(map[reflect.Value]decisionCandidate)}
	observe := func(o *openfeature.EvaluationOptions) {
		hooks := append([]openfeature.Hook(nil), o.Hooks()...)
		openfeature.WithHooks(append(hooks, scope)...)(o)
	}
	opts := append(append([]openfeature.Option(nil), options...), observe)
	details, err := read(context.WithValue(ctx, decisionScopeKey{}, scope), flag, fallback.Value, evaluationContext, opts...)
	result := Decision[T]{GenericEvaluationDetails: details, BranchSource: "none"}
	if err == nil && details.ErrorCode == "" {
		if details.Variant != "" {
			result.BranchKey, result.BranchSource = details.Variant, "evaluation"
		}
		scope.report(ctx, result.ResolutionDetail, result.Value)
		return result, nil
	}
	result.Value, result.Variant, result.Reason = fallback.Value, "", openfeature.ErrorReason
	if result.ErrorCode == "" {
		result.ErrorCode = openfeature.GeneralCode
		var resolutionError openfeature.ResolutionError
		if errors.As(err, &resolutionError) {
			detail := openfeature.ProviderResolutionDetail{ResolutionError: resolutionError}.ResolutionDetail()
			result.ErrorCode, result.ErrorMessage = detail.ErrorCode, detail.ErrorMessage
		}
	}
	if result.ErrorMessage == "" && err != nil {
		result.ErrorMessage = err.Error()
	}
	match := scope.report(ctx, result.ResolutionDetail, result.Value)
	if fallback.Branch != "" {
		result.BranchKey, result.BranchSource = fallback.Branch, "caller"
	} else if match != "" {
		result.BranchKey, result.BranchSource = match, "snapshot"
	}
	return result, err
}

func BooleanDecision(ctx context.Context, client *openfeature.Client, flag string, fallback DecisionDefault[bool], evalCtx openfeature.EvaluationContext, options ...openfeature.Option) (Decision[bool], error) {
	return readDecision(ctx, client.BooleanValueDetails, flag, fallback, evalCtx, options...)
}

func StringDecision(ctx context.Context, client *openfeature.Client, flag string, fallback DecisionDefault[string], evalCtx openfeature.EvaluationContext, options ...openfeature.Option) (Decision[string], error) {
	return readDecision(ctx, client.StringValueDetails, flag, fallback, evalCtx, options...)
}

func IntDecision(ctx context.Context, client *openfeature.Client, flag string, fallback DecisionDefault[int64], evalCtx openfeature.EvaluationContext, options ...openfeature.Option) (Decision[int64], error) {
	return readDecision(ctx, client.IntValueDetails, flag, fallback, evalCtx, options...)
}

func FloatDecision(ctx context.Context, client *openfeature.Client, flag string, fallback DecisionDefault[float64], evalCtx openfeature.EvaluationContext, options ...openfeature.Option) (Decision[float64], error) {
	return readDecision(ctx, client.FloatValueDetails, flag, fallback, evalCtx, options...)
}

func ObjectDecision(ctx context.Context, client *openfeature.Client, flag string, fallback DecisionDefault[any], evalCtx openfeature.EvaluationContext, options ...openfeature.Option) (Decision[any], error) {
	return readDecision(ctx, client.ObjectValueDetails, flag, fallback, evalCtx, options...)
}
