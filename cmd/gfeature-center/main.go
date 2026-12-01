package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/GuanceCloud/gfeature-go/internal/center"
	"github.com/GuanceCloud/gfeature-go/pkg/evaluator"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8080", "HTTP listen address")
	seedPath := flag.String("seed", "", "JSON snapshot seed file")
	clientToken := flag.String("client-token", "", "DataWay mock workspace client token")
	apiKey := flag.String("api-key", "", "optional runtime API key")
	adminAPIKey := flag.String("admin-api-key", "", "optional admin API key; defaults to the runtime API key")
	signingKeyFile := flag.String("signing-key-file", "", "legacy fixture generation only: base64 Ed25519 seed or private key (SDKs reject signed snapshots)")
	signingKeyID := flag.String("signing-key-id", "", "key identifier for legacy signed fixtures")
	corsAllowedOrigins := flag.String("cors-allowed-origins", "", "comma-separated browser origins allowed for health, runtime, and OFREP endpoints")
	flag.Parse()
	snapshot, err := loadSnapshot(*seedPath)
	if err != nil {
		log.Fatal(err)
	}
	options := make([]center.StoreOption, 0, 2)
	if *adminAPIKey != "" {
		options = append(options, center.WithAdminAPIKey(*adminAPIKey))
	}
	if *signingKeyFile == "" && *signingKeyID != "" {
		log.Fatal("-signing-key-file is required with -signing-key-id")
	}
	if *signingKeyFile != "" {
		privateKey, keyErr := loadSigningKey(*signingKeyFile)
		if keyErr != nil {
			log.Fatal(keyErr)
		}
		if *signingKeyID == "" {
			log.Fatal("-signing-key-id is required with -signing-key-file")
		}
		options = append(options, center.WithSigningKey(*signingKeyID, privateKey))
	}
	store, err := center.NewStore(snapshot, *apiKey, options...)
	if err != nil {
		log.Fatal(err)
	}
	origins, err := parseAllowedOrigins(*corsAllowedOrigins)
	if err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("gfeature center listening on %s for %s/%s", listener.Addr(), snapshot.Project, snapshot.Environment)
	server := &http.Server{
		Addr:              *listen,
		Handler:           center.NewServer(store, center.WithAllowedOrigins(origins...), center.WithDataWay(*clientToken)).Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	if err := server.Serve(listener); err != nil {
		log.Fatal(err)
	}
}

func parseAllowedOrigins(value string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	parts := strings.Split(value, ",")
	origins := make([]string, 0, len(parts))
	for _, part := range parts {
		origin := strings.TrimSpace(strings.TrimSuffix(part, "/"))
		if origin == "*" {
			origins = append(origins, origin)
			continue
		}
		parsed, err := url.Parse(origin)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, fmt.Errorf("invalid CORS origin %q", origin)
		}
		origins = append(origins, origin)
	}
	return origins, nil
}

func loadSigningKey(path string) (ed25519.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
	if err != nil {
		return nil, fmt.Errorf("decode signing key: %w", err)
	}
	switch len(decoded) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(decoded), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(decoded), nil
	default:
		return nil, fmt.Errorf("signing key must contain a %d-byte seed or %d-byte private key", ed25519.SeedSize, ed25519.PrivateKeySize)
	}
}

func loadSnapshot(path string) (evaluator.Snapshot, error) {
	if path == "" {
		return evaluator.Snapshot{
			SchemaVersion:    1,
			EvaluatorVersion: 1,
			Project:          "demo",
			Environment:      "development",
			Revision:         1,
			ETag:             "snapshot-1",
			Flags: map[string]evaluator.Flag{
				"demo.enabled": {
					Key:        "demo.enabled",
					Type:       evaluator.TypeBoolean,
					Enabled:    true,
					OffVariant: "off",
					Variants:   map[string]any{"on": true, "off": false},
				},
			},
		}, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return evaluator.Snapshot{}, err
	}
	var snapshot evaluator.Snapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return evaluator.Snapshot{}, err
	}
	return snapshot, nil
}
