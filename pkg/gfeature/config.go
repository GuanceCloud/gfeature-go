package gfeature

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// LoadConfigFromEnv provides a small, explicit bootstrap path for services.
func LoadConfigFromEnv() (Config, error) {
	config := Config{
		Endpoint:    os.Getenv("GFEATURE_ENDPOINT"),
		Project:     os.Getenv("GFEATURE_PROJECT"),
		Environment: os.Getenv("GFEATURE_ENVIRONMENT"),
		ClientToken: os.Getenv("GFEATURE_CLIENT_TOKEN"),
		APIKey:      os.Getenv("GFEATURE_API_KEY"),
		Mode:        Mode(os.Getenv("GFEATURE_MODE")),
		CacheDir:    os.Getenv("GFEATURE_CACHE_DIR"),
	}
	if value := os.Getenv("GFEATURE_REFRESH_INTERVAL"); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return Config{}, fmt.Errorf("GFEATURE_REFRESH_INTERVAL: %w", err)
		}
		config.RefreshInterval = parsed
	}
	if value := os.Getenv("GFEATURE_TIMEOUT"); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return Config{}, fmt.Errorf("GFEATURE_TIMEOUT: %w", err)
		}
		config.Timeout = parsed
	}
	if value := os.Getenv("GFEATURE_MAX_STALE"); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return Config{}, fmt.Errorf("GFEATURE_MAX_STALE: %w", err)
		}
		config.MaxStale = parsed
	}
	if value := os.Getenv("GFEATURE_RETRY_INITIAL"); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return Config{}, fmt.Errorf("GFEATURE_RETRY_INITIAL: %w", err)
		}
		config.RetryInitial = parsed
	}
	if value := os.Getenv("GFEATURE_RETRY_MAX"); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil {
			return Config{}, fmt.Errorf("GFEATURE_RETRY_MAX: %w", err)
		}
		config.RetryMax = parsed
	}
	if value := os.Getenv("GFEATURE_JITTER_RATIO"); value != "" {
		parsed, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return Config{}, fmt.Errorf("GFEATURE_JITTER_RATIO: %w", err)
		}
		config.JitterRatio = parsed
		config.DisableJitter = parsed == 0
	}
	if value := os.Getenv("GFEATURE_MAX_PAYLOAD_BYTES"); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return Config{}, fmt.Errorf("GFEATURE_MAX_PAYLOAD_BYTES: %w", err)
		}
		config.MaxPayloadBytes = parsed
	}
	if value := os.Getenv("GFEATURE_MAX_SSE_EVENT_BYTES"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return Config{}, fmt.Errorf("GFEATURE_MAX_SSE_EVENT_BYTES: %w", err)
		}
		config.MaxSSEEventBytes = parsed
	}
	booleanSettings := []struct {
		name   string
		target *bool
	}{
		{name: "GFEATURE_DISABLE_SSE", target: &config.DisableSSE},
		{name: "GFEATURE_DISABLE_REMOTE_HEALTH_CHECK", target: &config.DisableRemoteHealthCheck},
		{name: "GFEATURE_REQUIRE_SIGNED_SNAPSHOTS", target: &config.RequireSignedSnapshots},
		{name: "GFEATURE_DISABLE_TELEMETRY", target: &config.Telemetry.Disabled},
	}
	for _, setting := range booleanSettings {
		value := os.Getenv(setting.name)
		if value == "" {
			continue
		}
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", setting.name, err)
		}
		*setting.target = parsed
	}
	if config.Mode == "" {
		config.Mode = ModeLocalSnapshot
	}
	return config, nil
}
