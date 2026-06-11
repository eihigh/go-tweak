// Package server implements tweak-server: it watches Go sources, extracts
// tweak.Get sites with stable paths, reconciles them with runtime-reported
// file:line pairs against the correct baseline, and pushes value updates.
package server

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"sort"
	"strconv"
	"strings"
)

// Site is one tweak.Get occurrence in a file.
type Site struct {
	// Path is "dir/pkg.Func.var(.field...)" — empty when the placement is
	// invalid and no path could be derived.
	Path  string
	Line  int
	Kind  string // "int" | "float" | "string" | "bool"
	Value any    // int64 | float64 | string | bool
	Valid bool
	Diag  string // reason when !Valid
}

// FileAnalysis is the result of analyzing one file.
type FileAnalysis struct {
	Rel      string // slash-separated path relative to the watch root
	Pkg      string
	Sites    []*Site
	ByLine   map[int]*Site
	Sig      string // structural signature over valid sites, see below
	ParseErr string
}

// Analyze parses src and extracts all tweak.Get sites.
//
// Validity rules (one per line; sole RHS of single assignment / single-name
// var decl; or keyed composite-literal value chained from one of those;
// basic-literal argument; no closures; unique path) are checked here.
// Invalid sites are kept in ByLine so resolution can answer with a precise
// diagnostic instead of a generic miss.
//
// Sig is the list of (path, line, kind) of valid sites. Two versions of a
// file with equal Sig are "value-only equivalent": every binding a binary
// built against one version derives is line-accurate against the other.
// This is the property that lets the running program follow literal edits
// without a rebuild.
func Analyze(rel string, src []byte) *FileAnalysis {
	fa := &FileAnalysis{Rel: rel, ByLine: map[int]*Site{}}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, src, 0)
	if err != nil {
		fa.ParseErr = err.Error()
		return fa
	}
	fa.Pkg = f.Name.Name

	a := &fileAnalyzer{
		fa:      fa,
		fset:    fset,
		prefix:  pathPrefix(rel, f.Name.Name),
		claimed: map[*ast.CallExpr]*Site{},
	}
	a.tweakName = tweakImportName(f)
	if a.tweakName == "" {
		return fa // no tweak import, nothing to do
	}

	// Pass 1: collect every tweak.Get call so that pass 3 can flag the
	// ones that pass 2 (structured extraction) did not claim.
	ast.Inspect(f, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok && a.isGet(call) {
			a.gets = append(a.gets, call)
		}
		return true
	})
	if len(a.gets) == 0 {
		return fa
	}

	// Pass 2: structured extraction along the legal shapes.
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				a.walkFunc(funcName(d), d.Body)
			}
		case *ast.GenDecl:
			if d.Tok == token.VAR {
				a.pkgLevelVar = true
				a.walkVarDecl([]string{"var"}, d)
				a.pkgLevelVar = false
			}
		}
	}

	// Pass 3: anything unclaimed is in an unsupported position.
	for _, call := range a.gets {
		if _, ok := a.claimed[call]; !ok {
			a.claim(call, "", false,
				"tweak.Get/New must be the sole RHS of a single assignment or a keyed composite-literal value")
		}
	}

	// Pass 4: one per line.
	byLine := map[int][]*Site{}
	for _, s := range fa.Sites {
		byLine[s.Line] = append(byLine[s.Line], s)
	}
	for line, sites := range byLine {
		if len(sites) > 1 {
			for _, s := range sites {
				s.Valid = false
				if s.Diag == "" {
					s.Diag = fmt.Sprintf("multiple tweak.Get/New calls on line %d", line)
				}
			}
		}
	}

	// Pass 5: unique path within the file (cross-file duplicates within a
	// directory are detected by the Baseline index).
	byPath := map[string][]*Site{}
	for _, s := range fa.Sites {
		if s.Valid && s.Path != "" {
			byPath[s.Path] = append(byPath[s.Path], s)
		}
	}
	for p, sites := range byPath {
		if len(sites) > 1 {
			for _, s := range sites {
				s.Valid = false
				s.Diag = fmt.Sprintf("path %q is not unique (shadowed or repeated variable); rename to disambiguate", p)
			}
		}
	}

	for _, s := range fa.Sites {
		if _, exists := fa.ByLine[s.Line]; !exists {
			fa.ByLine[s.Line] = s
		}
	}
	fa.Sig = signature(fa.Sites)
	return fa
}

func pathPrefix(rel, pkg string) string {
	dir := path.Dir(rel)
	if dir == "." || dir == "/" {
		return pkg
	}
	return dir + "/" + pkg
}

// tweakImportName returns the local name under which the tweak package is
// imported ("tweak" or an alias), or "" if it is not imported. Detection is
// by import-path last element so the package works regardless of which
// module path it is vendored under.
func tweakImportName(f *ast.File) string {
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if p == "tweak" || strings.HasSuffix(p, "/tweak") {
			if imp.Name != nil {
				if imp.Name.Name == "_" || imp.Name.Name == "." {
					continue
				}
				return imp.Name.Name
			}
			return "tweak"
		}
	}
	return ""
}

func funcName(d *ast.FuncDecl) string {
	if d.Recv != nil && len(d.Recv.List) > 0 {
		if n := recvTypeName(d.Recv.List[0].Type); n != "" {
			return n + "." + d.Name.Name
		}
	}
	return d.Name.Name
}

func recvTypeName(e ast.Expr) string {
	for {
		switch t := e.(type) {
		case *ast.StarExpr:
			e = t.X
		case *ast.ParenExpr:
			e = t.X
		case *ast.IndexExpr: // generic receiver
			e = t.X
		case *ast.IndexListExpr:
			e = t.X
		case *ast.Ident:
			return t.Name
		default:
			return ""
		}
	}
}

type fileAnalyzer struct {
	fa        *FileAnalysis
	fset      *token.FileSet
	prefix    string
	tweakName string
	gets      []*ast.CallExpr
	claimed   map[*ast.CallExpr]*Site
	// pkgLevelVar is set while extracting from a package-level var decl,
	// where tweak.Get is a trap (init-time single evaluation) and only
	// tweak.New makes sense.
	pkgLevelVar bool
}

// tweakCallName returns "Get" or "New" when call is a tweak.Get / tweak.New
// invocation (explicit instantiation like tweak.Get[float64](...) included),
// and "" otherwise. Both share the same placement and literal rules; they
// differ only in that Get is rejected at package level (see walk below).
func (a *fileAnalyzer) tweakCallName(call *ast.CallExpr) string {
	fun := call.Fun
	switch idx := fun.(type) {
	case *ast.IndexExpr:
		fun = idx.X
	case *ast.IndexListExpr:
		fun = idx.X
	}
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Get" && sel.Sel.Name != "New") {
		return ""
	}
	if id, ok := sel.X.(*ast.Ident); ok && id.Name == a.tweakName {
		return sel.Sel.Name
	}
	return ""
}

func (a *fileAnalyzer) isGet(call *ast.CallExpr) bool { return a.tweakCallName(call) != "" }

func (a *fileAnalyzer) line(n ast.Node) int { return a.fset.Position(n.Pos()).Line }

func (a *fileAnalyzer) claim(call *ast.CallExpr, pathStr string, valid bool, diag string) {
	if _, ok := a.claimed[call]; ok {
		return
	}
	if valid && a.pkgLevelVar && a.tweakCallName(call) == "Get" {
		valid = false
		diag = "package-level tweak.Get is evaluated once at init and never updates; use tweak.New"
	}
	s := &Site{Path: pathStr, Line: a.line(call), Valid: valid, Diag: diag}
	if valid {
		kind, val, lerr := literalArg(call)
		if lerr != "" {
			s.Valid = false
			s.Diag = lerr
		} else {
			s.Kind, s.Value = kind, val
		}
	}
	a.claimed[call] = s
	a.fa.Sites = append(a.fa.Sites, s)
}

// invalidateInside claims every unclaimed Get under n as invalid with msg.
func (a *fileAnalyzer) invalidateInside(n ast.Node, msg string) {
	ast.Inspect(n, func(m ast.Node) bool {
		if call, ok := m.(*ast.CallExpr); ok && a.isGet(call) {
			a.claim(call, "", false, msg)
		}
		return true
	})
}

func (a *fileAnalyzer) walkFunc(name string, body *ast.BlockStmt) {
	ast.Inspect(body, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.FuncLit:
			a.invalidateInside(s.Body, "tweak.Get/New inside a function literal is not supported (use a named function or method)")
			return false
		case *ast.AssignStmt:
			if len(s.Lhs) == 1 && len(s.Rhs) == 1 {
				if id, ok := s.Lhs[0].(*ast.Ident); ok {
					a.extract(s.Rhs[0], []string{name, id.Name})
				}
			}
		case *ast.GenDecl:
			if s.Tok == token.VAR {
				a.walkVarDecl([]string{name}, s)
			}
		}
		return true
	})
}

func (a *fileAnalyzer) walkVarDecl(base []string, d *ast.GenDecl) {
	for _, spec := range d.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		if len(vs.Names) == 1 && len(vs.Values) == 1 {
			a.extract(vs.Values[0], append(append([]string{}, base...), vs.Names[0].Name))
			continue
		}
		for _, v := range vs.Values {
			a.invalidateInside(v, "tweak.Get/New requires a single-name, single-value declaration")
		}
	}
}

// extract walks the legal shapes: direct Get call, or keyed composite
// literal values (recursively), possibly behind & or parentheses.
func (a *fileAnalyzer) extract(expr ast.Expr, parts []string) {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		a.extract(e.X, parts)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			a.extract(e.X, parts)
			return
		}
		a.invalidateInside(e, "tweak.Get/New must not be wrapped in an expression")
	case *ast.CallExpr:
		if a.isGet(e) {
			a.claim(e, a.prefix+"."+strings.Join(parts, "."), true, "")
			return
		}
		a.invalidateInside(e, "tweak.Get/New must not be passed to another function")
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			kv, ok := elt.(*ast.KeyValueExpr)
			if !ok {
				a.invalidateInside(elt, "tweak.Get/New requires a keyed composite-literal element (positional elements shift on edit)")
				continue
			}
			key := keyName(kv.Key)
			if key == "" {
				a.invalidateInside(kv.Value, "composite-literal key must be an identifier or string literal")
				continue
			}
			a.extract(kv.Value, append(append([]string{}, parts...), key))
		}
	default:
		a.invalidateInside(expr, "tweak.Get/New must be the sole RHS of an assignment or a keyed composite-literal value")
	}
}

func keyName(e ast.Expr) string {
	switch k := e.(type) {
	case *ast.Ident:
		return k.Name
	case *ast.BasicLit:
		if k.Kind == token.STRING {
			if s, err := strconv.Unquote(k.Value); err == nil && s != "" {
				return s
			}
		}
	}
	return ""
}

// literalArg extracts the Get argument as (kind, value) and reports a
// diagnostic string when the argument is not a basic literal.
func literalArg(call *ast.CallExpr) (kind string, val any, diag string) {
	if len(call.Args) != 1 {
		return "", nil, "tweak.Get/New takes exactly one argument"
	}
	k, v, ok := basicLiteral(call.Args[0], false)
	if !ok {
		return "", nil, "tweak.Get/New argument must be a basic literal (number, string, true/false)"
	}
	return k, v, ""
}

func basicLiteral(e ast.Expr, neg bool) (string, any, bool) {
	switch l := e.(type) {
	case *ast.ParenExpr:
		return basicLiteral(l.X, neg)
	case *ast.UnaryExpr:
		switch l.Op {
		case token.SUB:
			return basicLiteral(l.X, !neg)
		case token.ADD:
			return basicLiteral(l.X, neg)
		}
	case *ast.Ident:
		switch l.Name {
		case "true":
			return "bool", true, !neg
		case "false":
			return "bool", false, !neg
		}
	case *ast.BasicLit:
		switch l.Kind {
		case token.INT:
			n, err := strconv.ParseInt(l.Value, 0, 64)
			if err != nil {
				return "", nil, false
			}
			if neg {
				n = -n
			}
			return "int", n, true
		case token.FLOAT:
			f, err := strconv.ParseFloat(l.Value, 64)
			if err != nil {
				return "", nil, false
			}
			if neg {
				f = -f
			}
			return "float", f, true
		case token.STRING:
			s, err := strconv.Unquote(l.Value)
			if err != nil {
				return "", nil, false
			}
			return "string", s, !neg
		}
	}
	return "", nil, false
}

// signature serializes (path, line, kind) of all valid sites, sorted.
// Equal signatures across file versions mean every binding derived from
// one version is line-accurate against the other ("value-only edit").
func signature(sites []*Site) string {
	var lines []string
	for _, s := range sites {
		if s.Valid {
			lines = append(lines, fmt.Sprintf("%s@%d#%s", s.Path, s.Line, s.Kind))
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}
