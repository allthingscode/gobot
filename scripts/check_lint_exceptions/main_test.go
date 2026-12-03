package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanAndCompare(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	files := map[string]string{
		"sample_windows.go": "//go:build windows\n\npackage sample\n\n// documentation\n//nolint:gocognit,errcheck // reason\nfunc (x *T) Work() { println(\"//nolint:cyclop\") }\nfunc inline() { println(1) //nolint:cyclop // reason\n}\ntype T struct{}\n",
		"sample_test.go":    "package sample\n//nolint:funlen // ignored\nfunc test() {}\n",
	}
	paths := make([]string, 0, len(files))
	for p, s := range files {
		if err := os.WriteFile(filepath.Join(root, p), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	found, err := scan(root, paths)
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[key]bool{{"sample_windows.go", "(*T).Work", "gocognit"}: true, {"sample_windows.go", "inline", "cyclop"}: true}
	if err := compare(found, allowed); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		allowed map[key]bool
		want    string
	}{
		{"unauthorized", map[key]bool{}, "unlisted"},
		{"changed linter", map[key]bool{{"sample_windows.go", "inline", "funlen"}: true}, "stale"},
		{"stale", map[key]bool{{"missing.go", "gone", "cyclop"}: true}, "stale"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := compare(found, tc.allowed); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
		})
	}
}
func TestAllowlistValidation(t *testing.T) {
	t.Parallel()
	item := `{"path":"x.go","function":"f","linter":"cyclop","reason":"A sufficiently specific reason for this exception.","decided":"2026-12-02"}`
	cases := []struct {
		name, body string
		valid      bool
	}{
		{"valid", "[" + item + "]", true}, {"duplicate", "[" + item + "," + item + "]", false},
		{"unknown field", `[{"unknown":1}]`, false}, {"bad date", strings.Replace("["+item+"]", "2026-12-02", "yesterday", 1), false},
		{"short reason", strings.Replace("["+item+"]", "A sufficiently specific reason for this exception.", "no", 1), false}, {"trailing", "[" + item + "] {}", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := readAllowlist(strings.NewReader(tc.body))
			if (err == nil) != tc.valid {
				t.Fatalf("got %v", err)
			}
		})
	}
}
func TestRunRejectsPlantedDirective(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git", "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".git", "refs"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "planted.go"), []byte("package p\n//nolint:cyclop // fixture\nfunc planted() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "list.json"), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if status := report(root, "list.json", &stdout, &stderr); status != 1 || !strings.Contains(stderr.String(), "unlisted") {
		t.Fatalf("expected failure diagnostic, got status %d: %s", status, stderr.String())
	}
}

func TestGitEnvironment(t *testing.T) {
	t.Parallel()
	got := gitEnvironment([]string{"GIT_DIR=wrong", "git_index_file=wrong", "GIT_WORK_TREE=wrong", "GIT_COMMON_DIR=wrong", "GIT_PREFIX=wrong", "PATH=kept"})
	if len(got) != 1 || got[0] != "PATH=kept" {
		t.Fatalf("unexpected environment: %v", got)
	}
}
