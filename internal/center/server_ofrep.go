package center

import (
	"net/http"
	"sort"

	"github.com/GuanceCloud/gfeature-go/pkg/evaluator"
)

type evaluationRequest struct {
	Context map[string]any `json:"context"`
}

type evaluationResponse struct {
	Key          string         `json:"key"`
	Value        any            `json:"value,omitempty"`
	Variant      string         `json:"variant,omitempty"`
	Reason       string         `json:"reason,omitempty"`
	ErrorCode    string         `json:"errorCode,omitempty"`
	ErrorDetails string         `json:"errorDetails,omitempty"`
	Metadata     map[string]any `json:"metadata,omitempty"`
}

type evaluationFailure struct {
	Key          string `json:"key,omitempty"`
	ErrorCode    string `json:"errorCode"`
	ErrorDetails string `json:"errorDetails,omitempty"`
}

func (s *Server) evaluateSingle(writer http.ResponseWriter, request *http.Request, key string) {
	input, ok := decodeEvaluationRequest(writer, request, key)
	if !ok {
		return
	}
	snapshot := s.store.Snapshot()
	flag, ok := snapshot.Flags[key]
	if !ok {
		writeOFREPFailure(writer, http.StatusNotFound, key, evaluator.ErrorFlagNotFound, "flag was not found")
		return
	}
	resolution := snapshot.Evaluate(key, zeroValue(flag.Type), input.Context)
	writeJSON(writer, http.StatusOK, newEvaluationResponse(key, resolution))
}

func (s *Server) evaluateBulk(writer http.ResponseWriter, request *http.Request) {
	input, ok := decodeEvaluationRequest(writer, request, "")
	if !ok {
		return
	}
	snapshot := s.store.Snapshot()
	writer.Header().Set("ETag", snapshot.ETag)
	flags := make([]evaluationResponse, 0, len(snapshot.Flags))
	keys := make([]string, 0, len(snapshot.Flags))
	for key := range snapshot.Flags {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	defaults := make(map[string]any, len(keys))
	for _, key := range keys {
		defaults[key] = zeroValue(snapshot.Flags[key].Type)
	}
	resolutions := snapshot.EvaluateMany(defaults, input.Context)
	for _, key := range keys {
		flags = append(flags, newEvaluationResponse(key, resolutions[key]))
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"flags": flags,
		"metadata": map[string]any{
			"revision": snapshot.Revision,
			"etag":     snapshot.ETag,
		},
	})
}

func newEvaluationResponse(key string, resolution evaluator.Resolution) evaluationResponse {
	return evaluationResponse{
		Key:          key,
		Value:        resolution.Value,
		Variant:      resolution.Variant,
		Reason:       ofrepReason(resolution.Reason),
		ErrorCode:    resolution.ErrorCode,
		ErrorDetails: resolution.ErrorMessage,
		Metadata:     resolution.Metadata,
	}
}

func decodeEvaluationRequest(writer http.ResponseWriter, request *http.Request, key string) (evaluationRequest, bool) {
	var input evaluationRequest
	if err := decodeRequestJSON(writer, request, &input); err != nil {
		writeOFREPFailure(writer, http.StatusBadRequest, key, evaluator.ErrorParse, err.Error())
		return evaluationRequest{}, false
	}
	if err := evaluator.ValidateJSONValue(input.Context); err != nil {
		writeOFREPFailure(writer, http.StatusBadRequest, key, evaluator.ErrorInvalidContext, err.Error())
		return evaluationRequest{}, false
	}
	targetingKey, ok := input.Context["targetingKey"].(string)
	if !ok || targetingKey == "" {
		writeOFREPFailure(writer, http.StatusBadRequest, key, "TARGETING_KEY_MISSING", "context is missing a non-empty targetingKey")
		return evaluationRequest{}, false
	}
	return input, true
}

func writeOFREPFailure(writer http.ResponseWriter, status int, key, code, details string) {
	writeJSON(writer, status, evaluationFailure{Key: key, ErrorCode: code, ErrorDetails: details})
}

func ofrepReason(reason string) string {
	switch reason {
	case evaluator.ReasonTargetingMatch, evaluator.ReasonSplit, evaluator.ReasonDisabled, evaluator.ReasonStatic:
		return reason
	case evaluator.ReasonDefault:
		return "STATIC"
	case evaluator.ReasonPrerequisiteFailed:
		return evaluator.ReasonTargetingMatch
	default:
		return "UNKNOWN"
	}
}

func zeroValue(flagType evaluator.ValueType) any {
	switch flagType {
	case evaluator.TypeBoolean:
		return false
	case evaluator.TypeString:
		return ""
	case evaluator.TypeNumber:
		return float64(0)
	case evaluator.TypeObject:
		return map[string]any{}
	default:
		return nil
	}
}
