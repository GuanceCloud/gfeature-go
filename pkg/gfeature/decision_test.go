package gfeature

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/open-feature/go-sdk/openfeature"
)

type rejectDecision struct{ openfeature.UnimplementedHook }

func (rejectDecision) After(context.Context, openfeature.HookContext, openfeature.InterfaceEvaluationDetails, openfeature.HookHints) error {
	return errors.New("application rejected result")
}

func TestDecisionLocalAndRemote(t *testing.T) {
	for _, mode := range []Mode{ModeLocalSnapshot, ModeRemoteOFREP} {
		t.Run(string(mode), func(t *testing.T) {
			snapshot := testSnapshot()
			cfg := Config{Mode: mode, Project: "checkout", Environment: "test", InitialSnapshot: &snapshot}
			key := "checkout.v2"
			if mode == ModeRemoteOFREP {
				endpoint := os.Getenv("GFEATURE_TEST_OFREP_ENDPOINT")
				if endpoint == "" {
					t.Skip("OFREP endpoint not configured")
				}
				cfg.Project, cfg.Endpoint, cfg.InitialSnapshot = "rollout", endpoint, nil
				key = "version-targeting"
			}
			provider, err := newTestProvider(cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := openfeature.SetProviderAndWait(provider); err != nil {
				t.Fatal(err)
			}
			defer openfeature.Shutdown()
			client := openfeature.NewDefaultClient()
			ctx := context.Background()
			user := openfeature.NewEvaluationContext("user-3", map[string]any{"plan": "pro"})
			if mode == ModeLocalSnapshot {
				ok, err := BooleanDecision(ctx, client, key, DecisionDefault[bool]{Branch: "safe"}, user)
				if err != nil || ok.BranchKey != "on" || ok.BranchSource != "evaluation" {
					t.Fatalf("success: %+v %v", ok, err)
				}
				rejected, err := BooleanDecision(ctx, client, key, DecisionDefault[bool]{Branch: "safe"}, user, openfeature.WithHooks(rejectDecision{}))
				if err == nil || rejected.Value || rejected.ErrorCode != openfeature.GeneralCode || rejected.Variant != "" || rejected.BranchKey != "safe" || rejected.BranchSource != "caller" {
					t.Fatalf("after hook: %+v %v", rejected, err)
				}
				invalid := openfeature.NewEvaluationContext("user-3", map[string]any{"bad": maxSafeInteger + 1})
				inferred, err := BooleanDecision(ctx, client, key, DecisionDefault[bool]{}, invalid)
				if err == nil || inferred.ErrorCode != openfeature.InvalidContextCode || inferred.BranchKey != "off" || inferred.BranchSource != "snapshot" || inferred.Variant != "" {
					t.Fatalf("snapshot: %+v %v", inferred, err)
				}
			} else {
				ok, err := StringDecision(ctx, client, key, DecisionDefault[string]{Value: "fallback", Branch: "safe"}, user)
				if err != nil || ok.BranchKey != "control" || ok.BranchSource != "evaluation" {
					t.Fatalf("success: %+v %v", ok, err)
				}
			}
			for _, branch := range []string{"safe", ""} {
				d, err := BooleanDecision(ctx, client, "missing", DecisionDefault[bool]{Branch: branch}, user)
				if err == nil || d.ErrorCode != openfeature.FlagNotFoundCode || d.Value || d.Reason != "ERROR" || d.Variant != "" || d.BranchKey != branch {
					t.Fatalf("failure: %+v %v", d, err)
				}
			}
		})
	}
}
