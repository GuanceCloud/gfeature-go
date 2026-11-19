package main

import (
	"reflect"
	"testing"
)

func TestParseAllowedOrigins(t *testing.T) {
	origins, err := parseAllowedOrigins("https://app.example.test/, http://localhost:5173")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"https://app.example.test", "http://localhost:5173"}
	if !reflect.DeepEqual(origins, want) {
		t.Fatalf("origins = %#v, want %#v", origins, want)
	}
	if _, err := parseAllowedOrigins("https://app.example.test/path"); err == nil {
		t.Fatal("path-bearing origin was accepted")
	}
}
