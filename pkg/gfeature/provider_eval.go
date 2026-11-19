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
	resolution := p.resolve(ctx, flag, defaultValue, flatCtx)
	value, ok := resolution.Value.(bool)
	if !ok {
		resolution = evaluator.NewErrorResolution(defaultValue, ErrorTypeMismatch, "resolved value is not boolean")
		value = defaultValue
	}
	return openfeature.BoolResolutionDetail{Value: value, ProviderResolutionDetail: p.detail(resolution)}
}

func (p *Provider) StringEvaluation(ctx context.Context, flag string, defaultValue string, flatCtx openfeature.FlattenedContext) openfeature.StringResolutionDetail {
	resolution := p.resolve(ctx, flag, defaultValue, flatCtx)
	value, ok := resolution.Value.(string)
	if !ok {
		resolution = evaluator.NewErrorResolution(defaultValue, ErrorTypeMismatch, "resolved value is not string")
		value = defaultValue
	}
	return openfeature.StringResolutionDetail{Value: value, ProviderResolutionDetail: p.detail(resolution)}
}

func (p *Provider) FloatEvaluation(ctx context.Context, flag string, defaultValue float64, flatCtx openfeature.FlattenedContext) openfeature.FloatResolutionDetail {
	resolution := p.resolve(ctx, flag, defaultValue, flatCtx)
	value, ok := numberAsFloat(resolution.Value)
	if !ok {
		resolution = evaluator.NewErrorResolution(defaultValue, ErrorTypeMismatch, "resolved value is not a number")
		value = defaultValue
	}
	return openfeature.FloatResolutionDetail{Value: value, ProviderResolutionDetail: p.detail(resolution)}
}

func (p *Provider) IntEvaluation(ctx context.Context, flag string, defaultValue int64, flatCtx openfeature.FlattenedContext) openfeature.IntResolutionDetail {
	resolution := p.resolve(ctx, flag, defaultValue, flatCtx)
	value, ok := numberAsInt(resolution.Value)
	if !ok {
		resolution = evaluator.NewErrorResolution(defaultValue, ErrorTypeMismatch, "resolved value is not an integer")
		value = defaultValue
	}
	return openfeature.IntResolutionDetail{Value: value, ProviderResolutionDetail: p.detail(resolution)}
}

func (p *Provider) ObjectEvaluation(ctx context.Context, flag string, defaultValue any, flatCtx openfeature.FlattenedContext) openfeature.InterfaceResolutionDetail {
	resolution := p.resolve(ctx, flag, defaultValue, flatCtx)
	if resolution.ErrorCode == "" && !TypeObject.Matches(resolution.Value) {
		resolution = evaluator.NewErrorResolution(defaultValue, ErrorTypeMismatch, "resolved value is not an object")
	}
	return openfeature.InterfaceResolutionDetail{Value: resolution.Value, ProviderResolutionDetail: p.detail(resolution)}
}

func (p *Provider) resolve(ctx context.Context, flag string, defaultValue any, flatCtx openfeature.FlattenedContext) (resolution Resolution) {
	if ctx == nil {
		ctx = context.Background()
	}
	if p.telemetry != nil {
		var finish func(Resolution)
		ctx, finish = p.telemetry.startEvaluation(ctx, flag)
		defer func() { finish(resolution) }()
	}
	return p.resolveRaw(ctx, flag, defaultValue, flatCtx)
}

func (p *Provider) resolveRaw(ctx context.Context, flag string, defaultValue any, flatCtx openfeature.FlattenedContext) Resolution {
	if !p.readyForEvaluation() {
		return evaluator.NewErrorResolution(defaultValue, ErrorProviderNotReady, "provider is not initialized")
	}
	normalizedContext, err := normalizeEvaluationContext(flatCtx)
	if err != nil {
		return evaluator.NewErrorResolution(defaultValue, ErrorInvalidContext, err.Error())
	}
	if p.config.Mode == ModeRemoteOFREP {
		return p.remoteResolve(ctx, flag, defaultValue, normalizedContext)
	}
	snapshot, loadedAt, stale := p.snapshotState()
	if snapshot == nil {
		return evaluator.NewErrorResolution(defaultValue, ErrorProviderNotReady, "provider has no usable snapshot")
	}
	resolution := snapshot.Evaluate(flag, defaultValue, normalizedContext)
	if stale {
		if lastRefresh := p.lastRefreshAt(); p.config.MaxStale > 0 && !lastRefresh.IsZero() {
			age := time.Since(lastRefresh)
			if age < 0 || age > p.config.MaxStale {
				return evaluator.NewErrorResolution(defaultValue, ErrorGeneral, "snapshot exceeded max stale duration")
			}
		}
		if resolution.ErrorCode == "" {
			resolution.Reason = ReasonStale
		}
	}
	if resolution.Metadata == nil {
		resolution.Metadata = map[string]any{}
	}
	age := time.Since(loadedAt)
	if age < 0 {
		age = 0
	}
	resolution.Metadata["gfeature.snapshot_age_ms"] = age.Milliseconds()
	return resolution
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
			return evaluator.NewErrorResolution(defaultValue, result.ErrorCode, result.ErrorDetails)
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
		return evaluator.NewErrorResolution(defaultValue, result.ErrorCode, result.ErrorDetails)
	}
	if result.Key == "" || result.Key != flag {
		return evaluator.NewErrorResolution(defaultValue, ErrorParse, "remote evaluation returned an invalid flag key")
	}
	if result.Metadata == nil {
		result.Metadata = map[string]any{}
	}
	if result.hasValue && ValidateJSONValue(result.Value) != nil {
		return evaluator.NewErrorResolution(defaultValue, ErrorParse, "remote value is not interoperable JSON")
	}
	if !result.hasValue {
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
