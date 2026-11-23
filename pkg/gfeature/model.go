package gfeature

import "github.com/GuanceCloud/gfeature-go/pkg/evaluator"

// The SDK and the standalone evaluator share the same snapshot and result types.
type (
	ValueType         = evaluator.ValueType
	Snapshot          = evaluator.Snapshot
	SnapshotIntegrity = evaluator.SnapshotIntegrity
	Segment           = evaluator.Segment
	Flag              = evaluator.Flag
	Prerequisite      = evaluator.Prerequisite
	Rule              = evaluator.Rule
	TimeWindow        = evaluator.TimeWindow
	Condition         = evaluator.Condition
	Serve             = evaluator.Serve
	Allocation        = evaluator.Allocation
	Resolution        = evaluator.Resolution
)

const (
	TypeBoolean              = evaluator.TypeBoolean
	TypeString               = evaluator.TypeString
	TypeNumber               = evaluator.TypeNumber
	TypeObject               = evaluator.TypeObject
	ReasonDefault            = evaluator.ReasonDefault
	ReasonStatic             = evaluator.ReasonStatic
	ReasonDisabled           = evaluator.ReasonDisabled
	ReasonTargetingMatch     = evaluator.ReasonTargetingMatch
	ReasonSplit              = evaluator.ReasonSplit
	ReasonPrerequisiteFailed = evaluator.ReasonPrerequisiteFailed
	ReasonStale              = evaluator.ReasonStale
	ReasonError              = evaluator.ReasonError
	ErrorFlagNotFound        = evaluator.ErrorFlagNotFound
	ErrorTypeMismatch        = evaluator.ErrorTypeMismatch
	ErrorParse               = evaluator.ErrorParse
	ErrorInvalidContext      = evaluator.ErrorInvalidContext
	ErrorProviderNotReady    = evaluator.ErrorProviderNotReady
	ErrorProviderFatal       = evaluator.ErrorProviderFatal
	ErrorGeneral             = evaluator.ErrorGeneral
)

// ValidateJSONValue checks the cross-SDK JSON value constraints.
func ValidateJSONValue(value any) error {
	return evaluator.ValidateJSONValue(value)
}
