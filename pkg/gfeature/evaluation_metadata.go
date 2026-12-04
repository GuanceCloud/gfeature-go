package gfeature

import (
	"math"
	"strings"

	"github.com/GuanceCloud/gfeature-go/internal/strictjson"
	"go.opentelemetry.io/otel/attribute"
)

func metricMetadataKeys(extra []string) map[string]bool {
	keys := map[string]bool{"gfeature.flag_version": true, "gfeature.snapshot_revision": true, "gfeature.rule_id": true, "gfeature.source": true}
	for _, key := range extra {
		keys[key] = true
	}
	return keys
}

func metadataName(key string) string {
	switch key {
	case "gfeature.flag_version", "gfeature.snapshot_revision", "gfeature.rule_id", "gfeature.source",
		"gfeature.override", "gfeature.prerequisite_flag", "gfeature.prerequisite_variant", "gfeature.evaluation_reason", "gfeature.snapshot_age_ms":
		return strings.ReplaceAll(key, ".", "_")
	}
	const hex = "0123456789abcdef"
	var name strings.Builder
	name.WriteString("gfeature_meta_")
	for i := 0; i < len(key); i++ {
		b := key[i]
		if b >= 'a' && b <= 'z' || b >= '0' && b <= '9' {
			name.WriteByte(b)
			continue
		}
		name.WriteByte('_')
		name.WriteByte(hex[b>>4])
		name.WriteByte(hex[b&15])
	}
	return name.String()
}

func metadataAttribute(key string, value any) (attribute.KeyValue, bool) {
	name := metadataName(key)
	switch v := value.(type) {
	case string:
		return attribute.String(name, v), true
	case bool:
		return attribute.Bool(name, v), true
	}
	if !strictjson.IsNumber(value) {
		return attribute.KeyValue{}, false
	}
	n := strictjson.Float64(value)
	if math.Trunc(n) == n {
		return attribute.Int64(name, int64(n)), true
	}
	return attribute.Float64(name, n), true
}
