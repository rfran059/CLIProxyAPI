//go:build ignore

// audit_hardcode_token.go — AST-based no-hardcode audit for the
// model-efforts plugin. Parses production .go files with go/parser +
// go/ast so declarations, assignments, types, comments, and shift
// expressions are all structural (no two-token heuristics).
//
// Run via audit_hardcode.py (delegates here when a Go toolchain is
// available) or directly:
//
//	go run audit_hardcode_token.go [srcDir]
//
// This file itself is excluded from the scan (its tables are audit data).
//
// Fails (exit 1) on:
//   - model-ID fragments in string literals,
//   - bare 'grok' outside the 'grok-shell' UA markers,
//   - any string literal equal to a reasoning-level word,
//   - port constants: integer literals assigned (const/var/:=/=,
//     typed or untyped, commented or not) to identifiers containing
//     "port" (case-insensitive), full range 1..65535, any Go base;
//     plus bare port-range integers (>=1024) outside shift
//     expressions and their operands.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var required = map[string]bool{
	"plugin.go": true, "selfaddr_windows.go": true,
	"selfaddr_other.go": true, "plugin_nocgo.go": true,
	"plugin_intercept.go": true, "plugin_twin.go": true,
	"plugin_hostcall.go": true,
}

var urlPortRe = regexp.MustCompile(`[a-z][a-z0-9+.-]*://[^/\s"']*:(\d{1,5})(?:[/\s"'?#]|$)|[^"\s/]+:(\d{1,5})(?:[/\s"'?#]|$)`)

var fragments = []string{
	"flint", "crux", "savant", "deepseek", "codex", "claude", "gemini",
	"muse", "beam", "glyph", "commandcode", "openai-compat",
}

var levelWords = map[string]bool{
	"none": true, "minimal": true, "low": true, "medium": true,
	"high": true, "xhigh": true, "max": true, "ultra": true, "auto": true,
}

func main() {
	dir := "."
	if len(os.Args) > 1 {
		dir = os.Args[1]
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		fmt.Printf("FAIL: cannot read dir: %v\n", err)
		os.Exit(1)
	}
	var prod []string
	seen := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if name == "audit_hardcode_token.go" {
			continue
		}
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			prod = append(prod, filepath.Join(dir, name))
			seen[name] = true
		}
	}
	var problems []string
	for req := range required {
		if !seen[req] {
			problems = append(problems, "missing required production file: "+req)
		}
	}
	if len(prod) == 0 {
		problems = append(problems, "no production .go files discovered (empty scan)")
	}
	// Package-scope constant collection (fixpoint): resolves forward
	// references and cross-file constants before any file is audited.
	pkgConsts := collectPackageConsts(prod)
	for _, path := range prod {
		problems = append(problems, auditFileShared(path, pkgConsts)...)
	}
	fmt.Printf("production files scanned: %v\n", basenames(prod))
	if len(problems) > 0 {
		fmt.Println("FAIL:")
		for _, p := range problems {
			fmt.Println(" -", p)
		}
		os.Exit(1)
	}
	fmt.Println("PASS: no hardcoded model IDs, level literals/tables, or ports in production plugin code (AST)")
}

func basenames(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = filepath.Base(p)
	}
	return out
}

type pkgConstSet struct {
	ints map[string]int64
	strs map[string]string
	// Named struct types declared at package level (name -> fields),
	// for positional composite resolution across files.
	structs map[string][]string
	// Function-local declarations (name -> values), collected per
	// function so locals resolve at their use sites without masking
	// package constants of the same name elsewhere.
	locals map[string]map[string]int64
	localStrs map[string]map[string]string
	localStructs map[string]map[string][]string
}

// collectPackageConsts resolves named constants across ALL production
// files with fixpoint iteration to CONVERGENCE (bounded by the spec
// count, not an arbitrary pass cap): forward references and cross-file
// chains settle regardless of declaration order. Scope: only
// package-level declarations are collected (file.Decls GenDecls);
// function-local ValueSpecs are ignored so locals can never mask
// package constants.
func structFields(st *ast.StructType) []string {
	var fields []string
	if st == nil || st.Fields == nil {
		return fields
	}
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			fields = append(fields, "")
		}
		for _, fn := range f.Names {
			fields = append(fields, fn.Name)
		}
	}
	return fields
}

func mergeInts(base, over map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

func mergeStrs(base, over map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

func collectPackageConsts(prod []string) pkgConstSet {
	set := pkgConstSet{
		ints: map[string]int64{}, strs: map[string]string{}, structs: map[string][]string{},
		locals: map[string]map[string]int64{}, localStrs: map[string]map[string]string{},
		localStructs: map[string]map[string][]string{},
	}
	var specs []*ast.ValueSpec
	// Two-phase: FIRST collect package-level specs + struct types
	// from every file; resolve the package fixpoint; THEN walk
	// function bodies so locals can reference package constants
	// (const base = 443; func f() { const fallbackPort = base }).
	type funcBody struct {
		name string
		body *ast.BlockStmt
	}
	var funcs []funcBody
	for _, path := range prod {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			continue
		}
		for _, decl := range file.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
				funcs = append(funcs, funcBody{fd.Name.Name, fd.Body})
				continue
			}
			gd, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, sp := range gd.Specs {
				if spec, ok := sp.(*ast.ValueSpec); ok {
					specs = append(specs, spec)
				}
				if ts, ok := sp.(*ast.TypeSpec); ok {
					if st, ok := ts.Type.(*ast.StructType); ok && st.Fields != nil {
						var fields []string
						for _, f := range st.Fields.List {
							if len(f.Names) == 0 {
								fields = append(fields, "")
							}
							for _, fn := range f.Names {
								fields = append(fields, fn.Name)
							}
						}
						set.structs[ts.Name.Name] = fields
					}
				}
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, spec := range specs {
			for i, name := range spec.Names {
				if i >= len(spec.Values) {
					break
				}
				if _, done := set.ints[name.Name]; !done {
					if v, okv := constIntValue(spec.Values[i], set.ints); okv {
						set.ints[name.Name] = v
						changed = true
					}
				}
				if _, done := set.strs[name.Name]; !done {
					if s, oks := constStringValue(spec.Values[i], set.ints, set.strs); oks {
						set.strs[name.Name] = s
						changed = true
					}
				}
			}
		}
		if !changed {
			break
		}
	}
	// Phase 2: function locals, now that package constants are final.
	// Fixpoint per function (forward refs resolve regardless of order);
	// short declarations (x := ...) are collected too. Bindings are
	// function-scoped overlays: an inner shadow wins inside its
	// function only and never masks the package binding elsewhere.
	for _, fb := range funcs {
		localInts := map[string]int64{}
		localStrs := map[string]string{}
		localStructs := map[string][]string{}
		var localSpecs []*ast.ValueSpec
		var shortDecls []*ast.AssignStmt
		ast.Inspect(fb.body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ValueSpec:
				localSpecs = append(localSpecs, x)
			case *ast.AssignStmt:
				if x.Tok == token.DEFINE {
					shortDecls = append(shortDecls, x)
				}
			case *ast.TypeSpec:
				if st, ok := x.Type.(*ast.StructType); ok && st.Fields != nil {
					localStructs[x.Name.Name] = structFields(st)
				}
			}
			return true
		})
		for changed := true; changed; {
			changed = false
			for _, spec := range localSpecs {
				for i, nm := range spec.Names {
					if i >= len(spec.Values) {
						continue
					}
					merged := mergeInts(set.ints, localInts)
					if _, done := localInts[nm.Name]; !done {
						if v, okv := constIntValue(spec.Values[i], merged); okv {
							localInts[nm.Name] = v
							changed = true
						}
					}
					if _, done := localStrs[nm.Name]; !done {
						if s, oks := constStringValue(spec.Values[i], merged, mergeStrs(set.strs, localStrs)); oks {
							localStrs[nm.Name] = s
							changed = true
						}
					}
				}
			}
			for _, as := range shortDecls {
				for i, lhs := range as.Lhs {
					if i >= len(as.Rhs) {
						continue
					}
					id, ok := lhs.(*ast.Ident)
					if !ok {
						continue
					}
					merged := mergeInts(set.ints, localInts)
					if _, done := localInts[id.Name]; !done {
						if v, okv := constIntValue(as.Rhs[i], merged); okv {
							localInts[id.Name] = v
							changed = true
						}
					}
					if _, done := localStrs[id.Name]; !done {
						if s, oks := constStringValue(as.Rhs[i], merged, mergeStrs(set.strs, localStrs)); oks {
							localStrs[id.Name] = s
							changed = true
						}
					}
				}
			}
		}
		if len(localInts) > 0 {
			set.locals[fb.name] = localInts
		}
		if len(localStrs) > 0 {
			set.localStrs[fb.name] = localStrs
		}
		if len(localStructs) > 0 {
			set.localStructs[fb.name] = localStructs
		}
	}
	return set
}

func auditFileShared(path string, pkg pkgConstSet) []string {
	base := filepath.Base(path)
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return []string{fmt.Sprintf("%s: parse error: %v", base, err)}
	}
	var problems []string

	namedConsts := pkg.ints
	namedStrs := pkg.strs
	// Function-local scopes: while inspecting a FuncDecl body, its
	// locals overlay the package maps (shadowing), so local named
	// constants/strings/structs resolve at their use sites without
	// masking package bindings elsewhere.
	// FuncDecl depth tracking: ast.Inspect calls f(nil) after every
	// node's children. Record the depth at which a FuncDecl was
	// entered; clear curFunc only when inspection rises above it.
	depth := 0
	funcDepth := -1
	curFunc := ""
	effInts := func() map[string]int64 {
		if curFunc != "" {
			if li, ok := pkg.locals[curFunc]; ok {
				return mergeInts(pkg.ints, li)
			}
		}
		return namedConsts
	}
	effStrs := func() map[string]string {
		if curFunc != "" {
			if ls, ok := pkg.localStrs[curFunc]; ok {
				return mergeStrs(pkg.strs, ls)
			}
		}
		return namedStrs
	}
	effStructs := func(name string) []string {
		if curFunc != "" {
			if ls, ok := pkg.localStructs[curFunc]; ok {
				if f, ok2 := ls[name]; ok2 {
					return f
				}
			}
		}
		return pkg.structs[name]
	}

	// Pass 1: collect shift-operand nodes (byte-size arithmetic, never
	// ports) and check every string literal (incl. composites).
	shiftOperands := map[ast.Node]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			depth--
			if funcDepth >= 0 && depth < funcDepth {
				curFunc = ""
				funcDepth = -1
			}
			return true
		}
		if fd, ok := n.(*ast.FuncDecl); ok {
			curFunc = fd.Name.Name
			funcDepth = depth
		}
		depth++
		switch x := n.(type) {
		case *ast.BinaryExpr:
			if x.Op == token.SHL || x.Op == token.SHR {
				shiftOperands[x.Y] = true
			}
			// Constant string concatenation ("lo" + "w") folds to one
			// value and is checked as a whole.
			if x.Op == token.ADD {
				if s, ok := constStringValue(x, effInts(), effStrs()); ok {
					problems = append(problems, checkString(base, s)...)
				}
			}
			return true
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				val, errU := strconv.Unquote(x.Value)
				if errU != nil {
					val = x.Value
				}
				problems = append(problems, checkString(base, val)...)
			}
			return true
		}
		return true
	})

	// Pass 2: port declarations/assignments with AST context.
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			depth--
			if funcDepth >= 0 && depth < funcDepth {
				curFunc = ""
				funcDepth = -1
			}
			return true
		}
		if fd, ok := n.(*ast.FuncDecl); ok {
			curFunc = fd.Name.Name
			funcDepth = depth
		}
		depth++
		switch x := n.(type) {
		case *ast.ValueSpec:
			for i, name := range x.Names {
				if i >= len(x.Values) {
					break
				}
				if strings.Contains(strings.ToLower(name.Name), "port") {
					problems = append(problems, checkPortValue(base, name.Name, x.Values[i], effInts())...)
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range x.Lhs {
				if i >= len(x.Rhs) {
					break
				}
				switch t := lhs.(type) {
				case *ast.Ident:
					if strings.Contains(strings.ToLower(t.Name), "port") {
						problems = append(problems, checkPortValue(base, t.Name, x.Rhs[i], effInts())...)
					}
				case *ast.SelectorExpr:
					if strings.Contains(strings.ToLower(t.Sel.Name), "port") {
						problems = append(problems, checkPortValue(base, t.Sel.Name, x.Rhs[i], effInts())...)
					}
				}
			}
		case *ast.KeyValueExpr:
			if ident, ok := x.Key.(*ast.Ident); ok && strings.Contains(strings.ToLower(ident.Name), "port") {
				problems = append(problems, checkPortValue(base, ident.Name, x.Value, effInts())...)
			}
		case *ast.CompositeLit:
			// Positional (unkeyed) elements: struct{ Port int }{443} —
			// associate by position when the type is an inline struct
			// or a package-level named struct type; flag port fields.
			var fields []string
			if st, ok := x.Type.(*ast.StructType); ok && st.Fields != nil {
				for _, f := range st.Fields.List {
					if len(f.Names) == 0 {
						fields = append(fields, "")
					}
					for _, fn := range f.Names {
						fields = append(fields, fn.Name)
					}
				}
			} else if id, ok := x.Type.(*ast.Ident); ok {
				fields = effStructs(id.Name)
			}
			// Elided element types: []cfg{{443}} / []*cfg{{443}} — the
			// outer composite's element type names the struct.
			if len(fields) == 0 {
				switch t := x.Type.(type) {
				case *ast.ArrayType:
					switch elt := t.Elt.(type) {
					case *ast.Ident:
						fields = effStructs(elt.Name)
					case *ast.StarExpr:
						if id, ok := elt.X.(*ast.Ident); ok {
							fields = effStructs(id.Name)
						}
					}
				}
			}
			for idx, fname := range fields {
				if idx >= len(x.Elts) || fname == "" {
					continue
				}
				if strings.Contains(strings.ToLower(fname), "port") {
					elt := x.Elts[idx]
					if inner, isLit := elt.(*ast.CompositeLit); isLit {
						// Elided element: {{443}} inside []cfg{...} —
						// the inner lit's elements align with fields.
						for i2, fname2 := range fields {
							if i2 >= len(inner.Elts) || fname2 == "" {
								continue
							}
							if strings.Contains(strings.ToLower(fname2), "port") {
								if _, isKV := inner.Elts[i2].(*ast.KeyValueExpr); !isKV {
									problems = append(problems, checkPortValue(base, fname2, inner.Elts[i2], effInts())...)
								}
							}
						}
						continue
					}
					if _, isKV := elt.(*ast.KeyValueExpr); !isKV {
						problems = append(problems, checkPortValue(base, fname, elt, effInts())...)
					}
				}
			}
		case *ast.BasicLit:
			if x.Kind != token.INT || shiftOperands[x] {
				return true
			}
			if v, errP := parseGoInt(x.Value); errP == nil && v >= 1024 && v <= 65535 {
				problems = append(problems, fmt.Sprintf("%s: bare port-range integer %s (value %d)", base, x.Value, v))
			}
		}
		return true
	})
	return problems
}

// checkPortValue evaluates an assigned expression to a constant integer
// where statically possible: direct literals, parenthesized forms,
// type conversions (uint16(443), int(0x1BB)), and constant arithmetic
// on literals (+ - * / % << >> & | ^). Non-constant expressions are
// not flagged (they are not hardcoded values).
func checkPortValue(file, name string, expr ast.Expr, named map[string]int64) []string {
	v, ok := constIntValue(expr, named)
	if !ok {
		return nil
	}
	if v >= 1 && v <= 65535 {
		return []string{fmt.Sprintf("%s: port constant %s (value %d)", file, name, v)}
	}
	return nil
}

// constIntValue folds a constant integer expression. Shifts are
// evaluated (400+43, 0x100<<2, uint16(443) all fold); division by zero
// and non-constant operands yield ok=false. Named constants resolve
// through `named` (collected in Pass 0).
// constFloatValue folds a constant numeric expression as float64.
// Integer literals and named int constants participate exactly;
// fractional intermediates stay fractional until the final result
// is checked for integrality by constIntValue.
func constFloatValue(expr ast.Expr, named map[string]int64) (float64, bool) {
	switch x := expr.(type) {
	case *ast.ParenExpr:
		return constFloatValue(x.X, named)
	case *ast.Ident:
		v, ok := named[x.Name]
		return float64(v), ok
	case *ast.BasicLit:
		switch x.Kind {
		case token.FLOAT:
			f, err := strconv.ParseFloat(strings.ReplaceAll(x.Value, "_", ""), 64)
			return f, err == nil
		case token.INT:
			v, err := parseGoInt(x.Value)
			return float64(v), err == nil
		}
		return 0, false
	case *ast.CallExpr:
		if len(x.Args) == 1 {
			if _, isIdent := x.Fun.(*ast.Ident); isIdent {
				return constFloatValue(x.Args[0], named)
			}
			if _, isSel := x.Fun.(*ast.SelectorExpr); isSel {
				return constFloatValue(x.Args[0], named)
			}
		}
		return 0, false
	case *ast.UnaryExpr:
		v, ok := constFloatValue(x.X, named)
		if !ok {
			return 0, false
		}
		switch x.Op {
		case token.SUB:
			return -v, true
		case token.ADD:
			return v, true
		}
		return 0, false
	case *ast.BinaryExpr:
		l, lok := constFloatValue(x.X, named)
		r, rok := constFloatValue(x.Y, named)
		if !lok || !rok {
			return 0, false
		}
		switch x.Op {
		case token.ADD:
			return l + r, true
		case token.SUB:
			return l - r, true
		case token.MUL:
			return l * r, true
		case token.QUO:
			if r == 0 {
				return 0, false
			}
			return l / r, true
		case token.SHL:
			if r < 0 || r > 62 || r != float64(int64(r)) {
				return 0, false
			}
			return l * float64(uint64(1)<<uint(r)), true
		case token.SHR:
			if r < 0 || r > 62 || r != float64(int64(r)) {
				return 0, false
			}
			return l / float64(uint64(1)<<uint(r)), true
		}
		return 0, false
	}
	return 0, false
}

func mentionsFloat(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.FLOAT {
			found = true
			return false
		}
		return !found
	})
	return found
}

func constIntValue(expr ast.Expr, named map[string]int64) (int64, bool) {
	// Fast path via float folding when the expression mentions any
	// FLOAT literal; integer-only expressions keep exact int64 math.
	if mentionsFloat(expr) {
		f, ok := constFloatValue(expr, named)
		if !ok || f != float64(int64(f)) {
			return 0, false
		}
		return int64(f), true
	}
	switch x := expr.(type) {
	case *ast.ParenExpr:
		return constIntValue(x.X, named)
	case *ast.Ident:
		v, ok := named[x.Name]
		return v, ok
	case *ast.BasicLit:
		if x.Kind == token.FLOAT {
			// Intermediate fractional constants fold as float64 and
			// convert at the end (442.5+0.5 -> 443). The int64 return
			// here is provisional: callers re-check integrality via
			// constFloatValue paths below; a bare fractional literal
			// used directly as a port truncates — Go itself rejects
			// fractional->int constant conversion, so such code would
			// not compile; folding truncates identically.
			f, err := strconv.ParseFloat(strings.ReplaceAll(x.Value, "_", ""), 64)
			if err != nil {
				return 0, false
			}
			return int64(f), true
		}
		if x.Kind != token.INT {
			return 0, false
		}
		v, err := parseGoInt(x.Value)
		return v, err == nil
	case *ast.CallExpr:
		// Conversion: uint16(443), int(0x1BB), ...
		if len(x.Args) == 1 {
			if _, isIdent := x.Fun.(*ast.Ident); isIdent {
				return constIntValue(x.Args[0], named)
			}
			if _, isSel := x.Fun.(*ast.SelectorExpr); isSel {
				return constIntValue(x.Args[0], named)
			}
		}
		return 0, false
	case *ast.UnaryExpr:
		v, ok := constIntValue(x.X, named)
		if !ok {
			return 0, false
		}
		switch x.Op {
		case token.SUB:
			return -v, true
		case token.ADD:
			return v, true
		case token.XOR:
			return ^v, true
		break
	}
	case *ast.BinaryExpr:
		l, lok := constIntValue(x.X, named)
		r, rok := constIntValue(x.Y, named)
		if !lok || !rok {
			return 0, false
		}
		switch x.Op {
		case token.ADD:
			return l + r, true
		case token.SUB:
			return l - r, true
		case token.MUL:
			return l * r, true
		case token.QUO:
			if r == 0 {
				return 0, false
			}
			return l / r, true
		case token.REM:
			if r == 0 {
				return 0, false
			}
			return l % r, true
		case token.SHL:
			if r < 0 || r > 62 {
				return 0, false
			}
			return l << uint(r), true
		case token.SHR:
			if r < 0 || r > 62 {
				return 0, false
			}
			return l >> uint(r), true
		case token.AND:
			return l & r, true
		case token.OR:
			return l | r, true
		case token.XOR:
			return l ^ r, true
		case token.AND_NOT:
			return l &^ r, true
		}
		return 0, false
	}
	return 0, false
}

// constStringValue folds a constant string expression: literals,
// parenthesized forms, named string constants (resolved via
// namedStrs, collected in Pass 0), and `+` concatenations.
func constStringValue(expr ast.Expr, named map[string]int64, namedStrs map[string]string) (string, bool) {
	switch x := expr.(type) {
	case *ast.ParenExpr:
		return constStringValue(x.X, named, namedStrs)
	case *ast.Ident:
		v, ok := namedStrs[x.Name]
		return v, ok
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(x.Value)
		return v, err == nil
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		l, lok := constStringValue(x.X, named, namedStrs)
		r, rok := constStringValue(x.Y, named, namedStrs)
		if !lok || !rok {
			return "", false
		}
		return l + r, true
	}
	return "", false
}

func parseGoInt(lit string) (int64, error) {
	clean := strings.ReplaceAll(lit, "_", "")
	return strconv.ParseInt(clean, 0, 64)
}

func checkString(file, val string) []string {
	var out []string
	low := strings.ToLower(val)
	for _, frag := range fragments {
		if strings.Contains(low, frag) {
			out = append(out, fmt.Sprintf("%s: model-fragment %q in %q", file, frag, val))
		}
	}
	// Grok allowlist is EXACT: only the two protocol markers CPA checks
	// host-side. Any other "grok" occurrence (grok-foo, xgrok-shell,
	// grok-shell-x) is flagged.
	trimmed := strings.TrimSpace(low)
	if strings.Contains(low, "grok") && trimmed != "grok-shell" && trimmed != "grok-shell-compatible" && !strings.HasSuffix(trimmed, " grok-shell-compatible") && !strings.HasSuffix(trimmed, " grok-shell") {
		out = append(out, fmt.Sprintf("%s: non-protocol grok string %q", file, val))
	}
	// URL/hostport literals via real URL parsing: any :port (full
	// 1..65535 range, incl. single-digit) after :// or bare host:port,
	// terminated by /, ?, #, whitespace, or end of string.
	for _, m := range urlPortRe.FindAllStringSubmatch(low, -1) {
		portStr := m[1]
		if portStr == "" {
			portStr = m[2]
		}
		if p, errP := strconv.Atoi(portStr); errP == nil && p >= 1 && p <= 65535 {
			out = append(out, fmt.Sprintf("%s: URL port literal %q in %q", file, m[0], val))
		}
	}
	if levelWords[strings.TrimSpace(low)] {
		out = append(out, fmt.Sprintf("%s: hardcoded level literal %q", file, val))
	}
	words := strings.FieldsFunc(val, func(r rune) bool {
		return r == ' ' || r == ',' || r == '	' || r == '\n'
	})
	if len(words) >= 2 {
		all := true
		for _, w := range words {
			if !levelWords[strings.ToLower(strings.Trim(w, " \"'[]"))] {
				all = false
				break
			}
		}
		if all {
			out = append(out, fmt.Sprintf("%s: level table literal %q", file, val))
		}
	}
	return out
}
