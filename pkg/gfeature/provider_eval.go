package gfeature

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/GuanceCloud/gfeature-go/internal/strictjson"
	"github.com/GuanceCloud/gfeature-go/pkg/evaluator"
	"github.com/open-feature/go-sdk/openfeature"
)

func (p *Provider) BooleanEvaluation(ctx context.Context, flag string, defaultValue bool, flatCtx openfeature.FlattenedContext) openfeature.BoolResolutionDetail {
	value, detail := resolveTyped(p, ctx, flag, defaultValue, flatCtx, asValue[bool], "boolean")
	return openfeature.BoolResolutionDetail{Value: value, ProviderResolutionDetail: detail}
}

func (p *Provider) StringEvaluation(ctx context.Context, flag string, defaultValue string, flatCtx openfeature.FlattenedContext) openfeature.StringResolutionDetail {
	value, detail := resolveTyped(p, ctx, flag, defaultValue, flatCtx, asValue[string], "string")
	return openfeature.StringResolutionDetail{Value: value, ProviderResolutionDetail: detail}
}

func (p *Provider) FloatEvaluation(ctx context.Context, flag string, defaultValue float64, flatCtx openfeature.FlattenedContext) openfeature.FloatResolutionDetail {
	value, detail := resolveTyped(p, ctx, flag, defaultValue, flatCtx, numberAsFloat, "a number")
	return openfeature.FloatResolutionDetail{Value: value, ProviderResolutionDetail: detail}
}

func (p *Provider) IntEvaluation(ctx context.Context, flag string, defaultValue int64, flatCtx openfeature.FlattenedContext) openfeature.IntResolutionDetail {
	value, detail := resolveTyped(p, ctx, flag, defaultValue, flatCtx, numberAsInt, "an integer")
	return openfeature.IntResolutionDetail{Value: value, ProviderResolutionDetail: detail}
}

func (p *Provider) ObjectEvaluation(ctx context.Context, flag string, defaultValue any, flatCtx openfeature.FlattenedContext) openfeature.InterfaceResolutionDetail {
	value, detail := resolveTyped(p, ctx, flag, defaultValue, flatCtx, asObject, "an object")
	return openfeature.InterfaceResolutionDetail{Value: value, ProviderResolutionDetail: detail}
}

func asValue[T any](value any) (T, bool) {
	converted, ok := value.(T)
	return converted, ok
}

func asObject(value any) (any, bool) {
	return value, TypeObject.Matches(value)
}

func resolveTyped[T any](p *Provider, ctx context.Context, flag string, defaultValue T, flatCtx openfeature.FlattenedContext, convert func(any) (T, bool), expected string) (T, openfeature.ProviderResolutionDetail) {
	if ctx == nil {
		ctx = context.Background()
	}
	var observed Resolution
	decision := decisionScope(ctx, flag)
	if decision != nil && !decision.resolving.Load() {
		decision = nil
	}
	if p.telemetry != nil && decision == nil {
		var finish func(Resolution)
		ctx, finish = p.telemetry.startEvaluation(ctx, flag)
		observed = evaluator.NewErrorResolution(defaultValue, ErrorGeneral, "evaluation failed")
		defer func() { finish(observed) }()
	}
	resolution, used := p.resolveRaw(ctx, flag, defaultValue, flatCtx)
	value := defaultValue
	if resolution.ErrorCode == "" {
		var ok bool
		value, ok = convert(resolution.Value)
		if !ok {
			version, _ := resolution.Metadata["gfeature.flag_version"].(string)
			resolution = evaluator.NewErrorResolution(defaultValue, ErrorTypeMismatch, "resolved value is not "+expected)
			if version != "" {
				resolution.Metadata = map[string]any{"gfeature.flag_version": version}
			}
			value = defaultValue
		}
	}
	if used != nil && resolution.ErrorCode != "" {
		used.AnnotateFallback(flag, &resolution)
	}
	detail := p.detail(resolution)
	if decision != nil {
		decision.observe(p.telemetry, detail.FlagMetadata, resolution)
	}
	observed = resolution
	return value, detail
}

type evaluationSnapshot struct {
	snapshot *Snapshot
	loadedAt time.Time
	stale    bool
}

func (p *Provider) resolveRaw(ctx context.Context, flag string, defaultValue any, flatCtx openfeature.FlattenedContext) (Resolution, *Snapshot) {
	if !p.readyForEvaluation() {
		return evaluator.NewErrorResolution(defaultValue, ErrorProviderNotReady, "provider is not initialized"), nil
	}
	normalizedContext, err := normalizeEvaluationContext(flatCtx)
	if p.config.Mode == ModeRemoteOFREP {
		if err != nil {
			return evaluator.NewErrorResolution(defaultValue, ErrorInvalidContext, err.Error()), nil
		}
		return p.remoteResolve(ctx, flag, defaultValue, normalizedContext), nil
	}
	view, failure := p.snapshotForEvaluation(defaultValue)
	if err != nil {
		return evaluator.NewErrorResolution(defaultValue, ErrorInvalidContext, err.Error()), view.snapshot
	}
	if view.snapshot == nil {
		return failure, nil
	}
	resolution := view.snapshot.Evaluate(flag, defaultValue, normalizedContext)
	if view.stale && resolution.ErrorCode == "" {
		resolution.Reason = ReasonStale
	}
	if resolution.Metadata == nil {
		resolution.Metadata = map[string]any{}
	}
	age := time.Since(view.loadedAt)
	if age < 0 {
		age = 0
	}
	resolution.Metadata["gfeature.snapshot_age_ms"] = age.Milliseconds()
	return resolution, view.snapshot
}

func (p *Provider) snapshotForEvaluation(defaultValue any) (evaluationSnapshot, Resolution) {
	p.mu.RLock()
	snapshot, loadedAt, lastRefresh := p.snapshot, p.loadedAt, p.lastRefresh
	stale, empty, blocked := p.stale, p.empty, p.blocked
	cacheState := p.cacheState
	p.mu.RUnlock()
	if blocked {
		return evaluationSnapshot{}, evaluator.NewErrorResolution(defaultValue, ErrorProviderNotReady, "provider must confirm a usable snapshot")
	}
	if p.config.CacheDir != "" {
		persisted, err := readSnapshotCacheState(p.cacheStateDir())
		if err != nil || persisted.epoch != cacheState.epoch || persisted.emptyRevision < cacheState.emptyRevision ||
			(snapshot != nil && snapshot.Revision <= persisted.emptyRevision) ||
			(empty && persisted.emptyRevision != cacheState.emptyRevision) {
			return evaluationSnapshot{}, evaluator.NewErrorResolution(defaultValue, ErrorProviderNotReady, "provider must confirm a usable snapshot")
		}
	}
	if empty {
		return evaluationSnapshot{}, evaluator.NewErrorResolution(defaultValue, ErrorFlagNotFound, "published snapshot view is empty")
	}
	if snapshot == nil {
		return evaluationSnapshot{}, evaluator.NewErrorResolution(defaultValue, ErrorProviderNotReady, "provider has no usable snapshot")
	}
	if stale {
		if lastRefresh.IsZero() {
			lastRefresh = loadedAt
		}
		age := time.Since(lastRefresh)
		if age < 0 || age > p.config.MaxStale {
			return evaluationSnapshot{}, evaluator.NewErrorResolution(defaultValue, ErrorGeneral, "snapshot exceeded max stale duration")
		}
	}
	return evaluationSnapshot{snapshot, loadedAt, stale}, Resolution{}
}

func (p *Provider) detail(resolution Resolution) openfeature.ProviderResolutionDetail {
	detail := openfeature.ProviderResolutionDetail{
		Reason:       openfeature.Reason(resolution.Reason),
		Variant:      resolution.Variant,
		FlagMetadata: metadata(resolution.Metadata),
	}
	if resolution.ErrorCode == "" {
		return detail
	}
	switch resolution.ErrorCode {
	case ErrorFlagNotFound:
		detail.ResolutionError = openfeature.NewFlagNotFoundResolutionError(resolution.ErrorMessage)
	case ErrorTypeMismatch:
		detail.ResolutionError = openfeature.NewTypeMismatchResolutionError(resolution.ErrorMessage)
	case ErrorParse:
		detail.ResolutionError = openfeature.NewParseErrorResolutionError(resolution.ErrorMessage)
	case ErrorProviderNotReady:
		detail.ResolutionError = openfeature.NewProviderNotReadyResolutionError(resolution.ErrorMessage)
	case ErrorProviderFatal:
		detail.ResolutionError = openfeature.NewProviderFatalResolutionError(resolution.ErrorMessage)
	case ErrorInvalidContext:
		detail.ResolutionError = openfeature.NewInvalidContextResolutionError(resolution.ErrorMessage)
	case "TARGETING_KEY_MISSING":
		detail.ResolutionError = openfeature.NewTargetingKeyMissingResolutionError(resolution.ErrorMessage)
	default:
		detail.ResolutionError = openfeature.NewGeneralResolutionError(resolution.ErrorMessage)
	}
	return detail
}

func metadata(input map[string]any) openfeature.FlagMetadata {
	result := make(openfeature.FlagMetadata, len(input))
	for key, value := range input {
		switch value := value.(type) {
		case bool, string:
			result[key] = value
		case int64:
			if strictjson.IsNumber(value) {
				result[key] = value
			}
		case float64:
			if strictjson.IsNumber(value) {
				result[key] = value
			}
		case int:
			if strictjson.IsNumber(value) {
				result[key] = int64(value)
			}
		case int32:
			if strictjson.IsNumber(value) {
				result[key] = int64(value)
			}
		case float32:
			if strictjson.IsNumber(value) {
				result[key] = float64(value)
			}
		}
	}
	return result
}

type remoteRequest struct {
	Context map[string]any `json:"context"`
}

func normalizeEvaluationContext(input openfeature.FlattenedContext) (map[string]any, error) {
	return evaluator.NormalizeContext(input)
}

type remoteResponse struct {
	Key          string         `json:"key"`
	Value        any            `json:"value"`
	Variant      string         `json:"variant"`
	Reason       string         `json:"reason"`
	ErrorCode    string         `json:"errorCode"`
	ErrorDetails string         `json:"errorDetails"`
	Metadata     map[string]any `json:"metadata"`
	hasValue     bool
}

func (r remoteResponse) failure(flag string, fallback any, code, detail string) Resolution {
	result := evaluator.NewErrorResolution(fallback, code, detail)
	if version, ok := r.Metadata["gfeature.flag_version"].(string); ok && r.Key == flag {
		result.Metadata = map[string]any{"gfeature.flag_version": version}
	}
	return result
}

func (r *remoteResponse) UnmarshalJSON(data []byte) error {
	type responseAlias remoteResponse
	var wire struct {
		responseAlias
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*r = remoteResponse(wire.responseAlias)
	if len(wire.Value) == 0 {
		return nil
	}
	r.hasValue = true
	return json.Unmarshal(wire.Value, &r.Value)
}

func (p *Provider) remoteResolve(parent context.Context, flag string, defaultValue any, evaluationContext map[string]any) Resolution {
	if parent == nil {
		parent = context.Background()
	}
	requestCtx, cancel := context.WithTimeout(parent, p.config.Timeout)
	defer cancel()
	endpoint, err := flagEvaluationURL(p.config.Endpoint, flag)
	if err != nil {
		return evaluator.NewErrorResolution(defaultValue, ErrorGeneral, err.Error())
	}
	body, err := json.Marshal(remoteRequest{Context: evaluationContext})
	if err != nil {
		return evaluator.NewErrorResolution(defaultValue, ErrorInvalidContext, err.Error())
	}
	if int64(len(body)) > p.config.MaxPayloadBytes {
		return evaluator.NewErrorResolution(defaultValue, ErrorInvalidContext, fmt.Sprintf("evaluation request exceeds %d bytes", p.config.MaxPayloadBytes))
	}
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return evaluator.NewErrorResolution(defaultValue, ErrorGeneral, err.Error())
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if err := p.authorize(request); err != nil {
		return evaluator.NewErrorResolution(defaultValue, ErrorGeneral, err.Error())
	}
	injectTraceContext(request)
	response, err := p.client.Do(request)
	if err != nil {
		return evaluator.NewErrorResolution(defaultValue, ErrorGeneral, err.Error())
	}
	defer response.Body.Close()
	var result remoteResponse
	decodeErr := decodeJSONLimit(response.Body, p.config.MaxPayloadBytes, &result)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if decodeErr == nil && result.ErrorCode != "" {
			return result.failure(flag, defaultValue, result.ErrorCode, result.ErrorDetails)
		}
		if response.StatusCode == http.StatusNotFound {
			return evaluator.NewErrorResolution(defaultValue, ErrorFlagNotFound, "flag was not found")
		}
		return evaluator.NewErrorResolution(defaultValue, ErrorGeneral, fmt.Sprintf("remote evaluation returned %s", response.Status))
	}
	if decodeErr != nil {
		return evaluator.NewErrorResolution(defaultValue, ErrorParse, decodeErr.Error())
	}
	if result.ErrorCode != "" {
		return result.failure(flag, defaultValue, result.ErrorCode, result.ErrorDetails)
	}
	if result.Key == "" || result.Key != flag {
		return evaluator.NewErrorResolution(defaultValue, ErrorParse, "remote evaluation returned an invalid flag key")
	}
	if result.Metadata == nil {
		result.Metadata = map[string]any{}
	}
	if result.hasValue && ValidateJSONValue(result.Value) != nil {
		return result.failure(flag, defaultValue, ErrorParse, "remote value is not interoperable JSON")
	}
	if !result.hasValue {
		if result.Variant != "" || (result.Reason != "" && result.Reason != "DEFAULT" && result.Reason != "UNKNOWN") {
			return result.failure(flag, defaultValue, ErrorParse, "remote evaluation selected a result without a value")
		}
		return Resolution{Value: defaultValue, Variant: result.Variant, Reason: result.Reason, Metadata: result.Metadata}
	}
	return Resolution{Value: result.Value, Variant: result.Variant, Reason: result.Reason, Metadata: result.Metadata}
}

func numberAsFloat(value any) (float64, bool) {
	converted := strictjson.Float64(value)
	return converted, numericType(value) && !math.IsNaN(converted) && !math.IsInf(converted, 0)
}

func numberAsInt(value any) (int64, bool) {
	switch number := value.(type) {
	case int:
		return int64(number), true
	case int8:
		return int64(number), true
	case int16:
		return int64(number), true
	case int32:
		return int64(number), true
	case int64:
		return number, true
	case uint:
		if uint64(number) <= math.MaxInt64 {
			return int64(number), true
		}
	case uint8:
		return int64(number), true
	case uint16:
		return int64(number), true
	case uint32:
		return int64(number), true
	case uint64:
		if number <= math.MaxInt64 {
			return int64(number), true
		}
	case float32:
		return floatAsInt(float64(number))
	case float64:
		return floatAsInt(number)
	}
	return 0, false
}

func numericType(value any) bool {
	switch value.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return true
	default:
		return false
	}
}

func floatAsInt(value float64) (int64, bool) {
	if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value || value < math.MinInt64 || value >= -float64(math.MinInt64) {
		return 0, false
	}
	return int64(value), true
}

func flagEvaluationURL(endpoint, flag string) (string, error) {
	if !validPathSegment(flag) {
		return "", fmt.Errorf("invalid flag key")
	}
	base, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	basePath := strings.TrimRight(base.Path, "/") + "/ofrep/v1/evaluate/flags/"
	baseEscapedPath := strings.TrimRight(base.EscapedPath(), "/") + "/ofrep/v1/evaluate/flags/"
	base.Path = basePath + flag
	base.RawPath = baseEscapedPath + url.PathEscape(flag)
	return base.String(), nil
}
