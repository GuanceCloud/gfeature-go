package gfeature_test

import (
	"context"
	"testing"

	"github.com/GuanceCloud/gfeature-go/pkg/gfeature"
	"github.com/open-feature/go-sdk/openfeature"
)

// Compile as a consumer so renaming an entry point or changing its signature
// fails the exported SDK build even if internal callers were updated.
type decisionRead[T any] func(context.Context, *openfeature.Client, string, gfeature.DecisionDefault[T],
	openfeature.EvaluationContext, ...openfeature.Option) (gfeature.Decision[T], error)

var (
	_ func() (gfeature.Config, error)                   = gfeature.LoadConfigFromEnv
	_ func(gfeature.Config) (*gfeature.Provider, error) = gfeature.NewProvider
	_ decisionRead[bool]                                = gfeature.BooleanDecision
	_ decisionRead[string]                              = gfeature.StringDecision
	_ decisionRead[int64]                               = gfeature.IntDecision
	_ decisionRead[float64]                             = gfeature.FloatDecision
	_ decisionRead[any]                                 = gfeature.ObjectDecision
	_ interface {
		openfeature.FeatureProvider
		Refresh(context.Context) error
		CheckHealth(context.Context) error
		Diagnostics() gfeature.Diagnostics
		ShutdownWithContext(context.Context) error
	} = (*gfeature.Provider)(nil)
)

func TestPublicV1Contracts(t *testing.T) {
	if gfeature.SnapshotSchemaVersion != 1 || gfeature.EvaluatorVersion != 1 || gfeature.OFREPVersion != "0.3.0" {
		t.Fatal("wire or evaluator contract changed")
	}
	if gfeature.ModeLocalSnapshot != "local_snapshot" || gfeature.ModeRemoteOFREP != "remote_ofrep" {
		t.Fatal("evaluation mode changed")
	}
}
