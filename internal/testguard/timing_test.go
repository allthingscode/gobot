package testguard_test

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type sourceFile struct {
	name string
	file *ast.File
	set  *token.FileSet
}

type constExpr struct {
	expr ast.Expr
	file *sourceFile
}

type finding struct {
	file, call, duration, problem string
	line                          int
}

const unmarkedProblem = "unmarked"

// checkTiming ignores durations it cannot resolve as constants in the same package.
// Known limits (C-414): not flagged are Timer.Reset and Ticker.Reset,
// context.WithTimeoutCause and WithDeadlineCause, conversion calls such as
// time.Duration(50)*time.Millisecond, function-local consts, and consts from
// other packages. Waits of 1s or more are out of scope, except testify
// Eventually and EventuallyWithT, whose waitFor must be 10s or more; the
// Eventuallyf and EventuallyWithTf variants and Never are not checked.
// Testify methods are recognized on direct New calls and on
// identifiers declared with a single New initializer; assignments after
// declaration, parameters, fields, dot imports, and other aliases are not
// resolved. Package and constructor names shadowed locally may be misidentified.
// A marker must sit on the line where the call starts; a local variable
// shadowing a package const resolves to the const.
func checkTiming(root string) ([]finding, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open root: %w", err)
	}
	defer func() { _ = dir.Close() }()
	groups := map[string][]*sourceFile{}
	err = filepath.WalkDir(root, sourceWalker(root, dir, groups))
	if err != nil {
		return nil, fmt.Errorf("walk sources: %w", err)
	}
	var results []finding
	for _, files := range groups {
		constants := collectConstants(files)
		for _, file := range files {
			if strings.HasSuffix(file.name, "_test.go") {
				results = append(results, scanFile(file, constants)...)
			}
		}
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].file != results[j].file {
			return results[i].file < results[j].file
		}
		return results[i].line < results[j].line
	})
	return results, nil
}

func sourceWalker(root string, dir *os.Root, groups map[string][]*sourceFile) fs.WalkDirFunc {
	return func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk %s: %w", path, walkErr)
		}
		if entry.IsDir() {
			if path != root && ignoredDirectory(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return fmt.Errorf("relative path: %w", relErr)
		}
		return addSource(dir, groups, rel)
	}
}

func addSource(dir *os.Root, groups map[string][]*sourceFile, rel string) error {
	data, err := dir.ReadFile(rel)
	if err != nil {
		return fmt.Errorf("read %s: %w", rel, err)
	}
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, rel, data, parser.ParseComments)
	if err != nil {
		return fmt.Errorf("parse %s: %w", rel, err)
	}
	key := filepath.Dir(rel) + "/" + file.Name.Name
	groups[key] = append(groups[key], &sourceFile{rel, file, set})
	return nil
}

func ignoredDirectory(name string) bool {
	return name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

func collectConstants(files []*sourceFile) map[string]constExpr {
	values := map[string]constExpr{}
	for _, file := range files {
		for _, decl := range file.file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			collectDeclaration(gen, file, values)
		}
	}
	return values
}

func collectDeclaration(gen *ast.GenDecl, file *sourceFile, values map[string]constExpr) {
	var expressions []ast.Expr
	for _, spec := range gen.Specs {
		value := spec.(*ast.ValueSpec)
		if len(value.Values) > 0 {
			expressions = value.Values
		}
		for i, name := range value.Names {
			if i < len(expressions) {
				values[name.Name] = constExpr{expressions[i], file}
			}
		}
	}
}

func importName(file *sourceFile, name, path string) bool {
	for _, imp := range file.file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != path {
			continue
		}
		alias := filepath.Base(p)
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		if name == alias {
			return true
		}
	}
	return false
}

func evaluate(expr ast.Expr, file *sourceFile, values map[string]constExpr, seen map[string]bool) constant.Value {
	switch e := expr.(type) {
	case *ast.BasicLit:
		return constant.MakeFromLiteral(e.Value, e.Kind, 0)
	case *ast.ParenExpr:
		return evaluate(e.X, file, values, seen)
	case *ast.Ident:
		return evaluateName(e.Name, values, seen)
	case *ast.SelectorExpr:
		return evaluateUnit(e, file)
	case *ast.UnaryExpr:
		v := evaluate(e.X, file, values, seen)
		if v == nil || v.Kind() == constant.Unknown {
			return nil
		}
		return constant.UnaryOp(e.Op, v, 0)
	case *ast.BinaryExpr:
		return evaluateBinary(e, file, values, seen)
	}
	return nil
}

func evaluateName(name string, values map[string]constExpr, seen map[string]bool) constant.Value {
	v, ok := values[name]
	if !ok || seen[name] {
		return nil
	}
	seen[name] = true
	result := evaluate(v.expr, v.file, values, seen)
	delete(seen, name)
	return result
}

func evaluateUnit(expr *ast.SelectorExpr, file *sourceFile) constant.Value {
	id, ok := expr.X.(*ast.Ident)
	if !ok || !importName(file, id.Name, "time") {
		return nil
	}
	units := map[string]int64{"Nanosecond": 1, "Microsecond": 1000, "Millisecond": 1000000, "Second": 1000000000, "Minute": 60000000000, "Hour": 3600000000000}
	v, ok := units[expr.Sel.Name]
	if !ok {
		return nil
	}
	return constant.MakeInt64(v)
}

func evaluateBinary(e *ast.BinaryExpr, file *sourceFile, values map[string]constExpr, seen map[string]bool) constant.Value {
	left := evaluate(e.X, file, values, seen)
	right := evaluate(e.Y, file, values, seen)
	if left == nil || right == nil || left.Kind() == constant.Unknown || right.Kind() == constant.Unknown {
		return nil
	}
	if e.Op == token.QUO && constant.Sign(right) == 0 {
		return nil
	}
	switch e.Op {
	case token.ADD, token.SUB, token.MUL, token.QUO, token.REM, token.AND, token.OR, token.XOR, token.AND_NOT:
		return constant.BinaryOp(left, e.Op, right)
	default:
		return nil
	}
}

func waitCall(call *ast.CallExpr, file *sourceFile) (string, ast.Expr) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", nil
	}
	if name, expr := eventuallyCall(sel, call.Args, file); expr != nil {
		return name, expr
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", nil
	}
	name := sel.Sel.Name
	if importName(file, id.Name, "time") {
		return timeCall(name, call.Args)
	}
	if importName(file, id.Name, "context") && len(call.Args) > 1 {
		if name == "WithTimeout" {
			return "context." + name, call.Args[1]
		}
		if name == "WithDeadline" {
			return deadlineCall(call.Args[1])
		}
	}
	return "", nil
}

func eventuallyCall(sel *ast.SelectorExpr, args []ast.Expr, file *sourceFile) (string, ast.Expr) {
	if sel.Sel.Name != "Eventually" && sel.Sel.Name != "EventuallyWithT" {
		return "", nil
	}
	if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil && testifyPackage(id.Name, file) && len(args) >= 3 {
		return id.Name + "." + sel.Sel.Name, args[2]
	}
	if testifyReceiver(sel.X, file) && len(args) >= 2 {
		return "testify." + sel.Sel.Name, args[1]
	}
	return "", nil
}

func testifyPackage(name string, file *sourceFile) bool {
	return importName(file, name, "github.com/stretchr/testify/assert") ||
		importName(file, name, "github.com/stretchr/testify/require")
}

func singleInitializer(expr ast.Expr) ast.Expr {
	id, ok := expr.(*ast.Ident)
	if !ok || id.Obj == nil {
		return expr
	}
	switch decl := id.Obj.Decl.(type) {
	case *ast.AssignStmt:
		if len(decl.Lhs) == 1 && len(decl.Rhs) == 1 {
			return decl.Rhs[0]
		}
		return nil
	case *ast.ValueSpec:
		if len(decl.Names) == 1 && len(decl.Values) == 1 {
			return decl.Values[0]
		}
		return nil
	}
	return expr
}

func testifyReceiver(expr ast.Expr, file *sourceFile) bool {
	call, ok := singleInitializer(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "New" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && testifyPackage(id.Name, file)
}

func timeCall(name string, args []ast.Expr) (string, ast.Expr) {
	if len(args) == 0 {
		return "", nil
	}
	switch name {
	case "After", "NewTimer", "Sleep", "Tick", "NewTicker", "AfterFunc":
		return "time." + name, args[0]
	default:
		return "", nil
	}
}

func deadlineCall(expr ast.Expr) (string, ast.Expr) {
	add, ok := expr.(*ast.CallExpr)
	if !ok || len(add.Args) != 1 {
		return "", nil
	}
	method, ok := add.Fun.(*ast.SelectorExpr)
	if !ok || method.Sel.Name != "Add" {
		return "", nil
	}
	return "context.WithDeadline", add.Args[0]
}

func scanFile(file *sourceFile, values map[string]constExpr) []finding {
	hits := map[int][]finding{}
	ast.Inspect(file.file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		name, expr := waitCall(call, file)
		if expr == nil {
			return true
		}
		value := evaluate(expr, file, values, map[string]bool{})
		if value == nil || value.Kind() != constant.Int && value.Kind() != constant.Float {
			return true
		}
		limit := int64(1000000000)
		if strings.HasSuffix(name, ".Eventually") || strings.HasSuffix(name, ".EventuallyWithT") {
			limit = 10000000000
		}
		if constant.Compare(value, token.GEQ, constant.MakeInt64(limit)) {
			return true
		}
		line := file.set.Position(call.Pos()).Line
		hits[line] = append(hits[line], finding{file: filepath.ToSlash(file.name), line: line, call: name, duration: value.ExactString() + "ns", problem: unmarkedProblem})
		return true
	})
	applyMarkers(file, hits)
	var result []finding
	for _, lineHits := range hits {
		result = append(result, lineHits...)
	}
	return result
}

func applyMarkers(file *sourceFile, hits map[int][]finding) {
	for _, group := range file.file.Comments {
		for _, comment := range group.List {
			applyMarker(file, hits, comment)
		}
	}
}

func applyMarker(file *sourceFile, hits map[int][]finding, comment *ast.Comment) {
	const marker = "//timing:ok"
	if comment.Text != marker && !strings.HasPrefix(comment.Text, marker+" ") && !strings.HasPrefix(comment.Text, marker+"\t") {
		return
	}
	line := file.set.Position(comment.Pos()).Line
	reason := strings.TrimSpace(strings.TrimPrefix(comment.Text, marker))
	if len(hits[line]) == 0 {
		hits[line] = append(hits[line], finding{file: filepath.ToSlash(file.name), line: line, call: "marker", problem: "stale marker"})
		return
	}
	for i := range hits[line] {
		if reason == "" {
			hits[line][i].problem = "empty marker reason"
		} else {
			hits[line][i].problem = ""
		}
	}
}

func TestNoShortRealTimeWaits(t *testing.T) {
	t.Parallel()
	results, err := checkTiming("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range results {
		if hit.problem != "" {
			t.Errorf("%s:%d: %s %s: %s", hit.file, hit.line, hit.call, hit.duration, hit.problem)
		}
	}
}
