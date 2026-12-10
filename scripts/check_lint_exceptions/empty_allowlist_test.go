package main

import (
	"strings"
	"testing"
)

func TestEmptyAllowlist(t *testing.T) {
	t.Parallel()
	allowed, err := readAllowlist(strings.NewReader("[]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(allowed) != 0 {
		t.Fatalf("expected empty allowlist, got %v", allowed)
	}
	if err := compare(map[key]bool{}, allowed); err != nil {
		t.Fatal(err)
	}
}
