package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

type entry struct {
	Path           string `json:"path"`
	Function       string `json:"function"`
	Linter         string `json:"linter"`
	Reason         string `json:"reason"`
	Decided        string `json:"decided"`
	PendingRemoval string `json:"pending_removal,omitempty"`
}
type key struct{ Path, Function, Linter string }

var directive = regexp.MustCompile(`^//\s*nolint(?::([^\s/]+))?(?:\s|$)`)

func isComplexity(name string) bool {
	switch name {
	case "funlen", "gocyclo", "gocognit", "cyclop":
		return true
	}
	return false
}

func identity(fset *token.FileSet, fn *ast.FuncDecl) (string, error) {
	if fn.Recv == nil {
		return fn.Name.Name, nil
	}
	if len(fn.Recv.List) != 1 {
		return "", errors.New("ambiguous receiver")
	}
	var b bytes.Buffer
	if err := format.Node(&b, fset, fn.Recv.List[0].Type); err != nil {
		return "", fmt.Errorf("format receiver: %w", err)
	}
	return "(" + b.String() + ")." + fn.Name.Name, nil
}

func scan(root string, paths []string) (map[key]bool, error) {
	found := map[key]bool{}
	for _, p := range paths {
		p = filepath.ToSlash(p)
		if !sourceFile(p) {
			continue
		}
		if err := scanFile(root, p, found); err != nil {
			return nil, err
		}
	}
	return found, nil
}
func sourceFile(p string) bool {
	return strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") && !strings.HasPrefix(p, "vendor/") && !strings.HasPrefix(p, "scripts/check_lint_exceptions/testdata/")
}
func scanFile(root, p string, found map[key]bool) error {
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, filepath.Join(root, filepath.FromSlash(p)), nil, parser.ParseComments)
	if err != nil {
		return fmt.Errorf("parse %s: %w", p, err)
	}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if err := scanComment(p, fs, file, group, comment, found); err != nil {
				return err
			}
		}
	}
	return nil
}
func scanComment(p string, fs *token.FileSet, file *ast.File, group *ast.CommentGroup, comment *ast.Comment, found map[key]bool) error {
	m := directive.FindStringSubmatch(comment.Text)
	if m == nil {
		return nil
	}
	if m[1] == "" {
		return fmt.Errorf("%s:%d: non-specific nolint", p, fs.Position(comment.Pos()).Line)
	}
	seen := map[string]bool{}
	for _, name := range strings.Split(m[1], ",") {
		if name == "" || seen[name] {
			return fmt.Errorf("%s:%d: malformed nolint list", p, fs.Position(comment.Pos()).Line)
		}
		seen[name] = true
		if !isComplexity(name) {
			continue
		}
		if err := addDirective(p, fs, file, group, comment, name, found); err != nil {
			return err
		}
	}
	return nil
}
func addDirective(p string, fs *token.FileSet, file *ast.File, group *ast.CommentGroup, comment *ast.Comment, name string, found map[key]bool) error {
	var matches []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fn.Doc != group && (comment.Pos() < fn.Pos() || comment.End() > fn.End()) {
			continue
		}
		id, err := identity(fs, fn)
		if err != nil {
			return err
		}
		matches = append(matches, id)
	}
	if len(matches) != 1 {
		return fmt.Errorf("%s:%d: complexity directive must belong to one function", p, fs.Position(comment.Pos()).Line)
	}
	k := key{p, matches[0], name}
	if found[k] {
		return fmt.Errorf("%s: duplicate directive for %s %s", p, k.Function, name)
	}
	found[k] = true
	return nil
}

func readAllowlist(r io.Reader) (map[key]bool, error) {
	var entries []entry
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(&entries); err != nil {
		return nil, fmt.Errorf("decode allowlist: %w", err)
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return nil, errors.New("trailing allowlist data")
	}
	if entries == nil {
		return nil, errors.New("allowlist must be an array")
	}
	result := map[key]bool{}
	for _, e := range entries {
		if !validEntry(e) {
			return nil, fmt.Errorf("malformed entry: %+v", e)
		}
		if _, err := time.Parse("2006-01-02", e.Decided); err != nil {
			return nil, fmt.Errorf("invalid decision date for %s: %w", e.Function, err)
		}
		if e.PendingRemoval != "" && !regexp.MustCompile(`^C-\d+$`).MatchString(e.PendingRemoval) {
			return nil, fmt.Errorf("invalid removal pointer for %s", e.Function)
		}
		k := key{e.Path, e.Function, e.Linter}
		if result[k] {
			return nil, fmt.Errorf("duplicate allowlist entry: %+v", k)
		}
		result[k] = true
	}
	return result, nil
}
func validEntry(e entry) bool {
	return validPath(e.Path) && e.Function != "" && strings.TrimSpace(e.Function) == e.Function && isComplexity(e.Linter) && len(strings.TrimSpace(e.Reason)) >= 20 && strings.TrimSpace(e.Reason) == e.Reason
}
func validPath(p string) bool {
	return p != "" && path.Clean(p) == p && !strings.HasPrefix(p, "../") && !path.IsAbs(p) && strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go")
}
func compare(found, allowed map[key]bool) error {
	var issues []string
	for k := range found {
		if !allowed[k] {
			issues = append(issues, fmt.Sprintf("unlisted: %s %s %s", k.Path, k.Function, k.Linter))
		}
	}
	for k := range allowed {
		if !found[k] {
			issues = append(issues, fmt.Sprintf("stale: %s %s %s", k.Path, k.Function, k.Linter))
		}
	}
	sort.Strings(issues)
	if len(issues) > 0 {
		return errors.New(strings.Join(issues, "\n"))
	}
	return nil
}
func run(root, list string) error {
	cmd := exec.CommandContext(context.Background(), "git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.go")
	cmd.Dir = root
	cmd.Env = gitEnvironment(os.Environ())
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("list source files: %w", err)
	}
	var paths []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	found, err := scan(root, paths)
	if err != nil {
		return err
	}
	f, err := os.Open(filepath.Join(root, list))
	if err != nil {
		return fmt.Errorf("open allowlist: %w", err)
	}
	defer func() { _ = f.Close() }()
	allowed, err := readAllowlist(f)
	if err != nil {
		return err
	}
	return compare(found, allowed)
}
func gitEnvironment(env []string) []string {
	clean := make([]string, 0, len(env))
	for _, item := range env {
		name, _, _ := strings.Cut(item, "=")
		switch strings.ToUpper(name) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_PREFIX":
			continue
		}
		clean = append(clean, item)
	}
	return clean
}

func main() {
	root := flag.String("root", ".", "repository root")
	list := flag.String("allowlist", "scripts/lint-exceptions.json", "allowlist relative to root")
	flag.Parse()
	if status := report(*root, *list, os.Stdout, os.Stderr); status != 0 {
		os.Exit(status)
	}
}

func report(root, list string, stdout, stderr io.Writer) int {
	if err := run(root, list); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(stdout, "Complexity exceptions match the allowlist.")
	return 0
}
