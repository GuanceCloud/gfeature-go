package main

import (
	"context"
	"fmt"
	"log"

	"github.com/GuanceCloud/gfeature-go/pkg/gfeature"
	"github.com/open-feature/go-sdk/openfeature"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	config, err := gfeature.LoadConfigFromEnv()
	if err != nil {
		return err
	}
	provider, err := gfeature.NewProvider(config)
	if err != nil {
		return err
	}
	defer openfeature.Shutdown()
	if err := openfeature.SetProviderAndWait(provider); err != nil {
		return err
	}

	details, err := openfeature.NewDefaultClient().BooleanValueDetails(
		context.Background(), "demo.enabled", false,
		openfeature.NewEvaluationContext("user-42", map[string]any{"plan": "pro"}),
	)
	if err != nil {
		return err
	}
	fmt.Printf("%t / %s / %s\n", details.Value, details.Variant, details.Reason)
	return nil
}
