package server

import (
	"strings"
	"testing"
)

func analyzeSrc(t *testing.T, rel, src string) *FileAnalysis {
	t.Helper()
	fa := Analyze(rel, []byte(src))
	if fa.ParseErr != "" {
		t.Fatalf("parse error: %s", fa.ParseErr)
	}
	return fa
}

func findPath(fa *FileAnalysis, p string) *Site {
	for _, s := range fa.Sites {
		if s.Path == p {
			return s
		}
	}
	return nil
}

const header = "package game\n\nimport tweak \"example.com/tweak\"\n\n"

func TestAnalyzeBasicShapes(t *testing.T) {
	src := header + `
type Phys struct{ G, J float64 }

var Debug = tweak.New(false)

func Update() {
	speed := tweak.Get(1.5)
	name := tweak.Get("hero")
	lives := tweak.Get(-3)
	p := Phys{
		G: tweak.Get(9.8),
		J: tweak.Get(4.0),
	}
	m := map[string]float64{
		"dash": tweak.Get(7.5),
	}
	_, _, _, _, _, _ = speed, name, lives, p, m, Debug
}

func (g *Phys) Tune() {
	g2 := tweak.Get(0.5)
	_ = g2
}
`
	fa := analyzeSrc(t, "world/physics.go", src)

	want := map[string]struct {
		kind string
		val  any
	}{
		"world/game.var.Debug":     {"bool", false},
		"world/game.Update.speed":  {"float", 1.5},
		"world/game.Update.name":   {"string", "hero"},
		"world/game.Update.lives":  {"int", int64(-3)},
		"world/game.Update.p.G":    {"float", 9.8},
		"world/game.Update.p.J":    {"float", 4.0},
		"world/game.Update.m.dash": {"float", 7.5},
		"world/game.Phys.Tune.g2":  {"float", 0.5},
	}
	for p, w := range want {
		s := findPath(fa, p)
		if s == nil {
			t.Errorf("path %s not found; got %+v", p, paths(fa))
			continue
		}
		if !s.Valid {
			t.Errorf("path %s invalid: %s", p, s.Diag)
		}
		if s.Kind != w.kind || s.Value != w.val {
			t.Errorf("path %s = (%s, %v), want (%s, %v)", p, s.Kind, s.Value, w.kind, w.val)
		}
	}
	if len(fa.Sites) != len(want) {
		t.Errorf("got %d sites, want %d: %v", len(fa.Sites), len(want), paths(fa))
	}
}

func paths(fa *FileAnalysis) []string {
	var out []string
	for _, s := range fa.Sites {
		out = append(out, s.Path+"!"+s.Diag)
	}
	return out
}

func TestAnalyzeRootDirPrefix(t *testing.T) {
	fa := analyzeSrc(t, "main.go", header+"func F() { x := tweak.Get(1)\n_ = x }\n")
	if s := findPath(fa, "game.F.x"); s == nil || !s.Valid {
		t.Fatalf("root-dir path wrong: %v", paths(fa))
	}
}

func TestAnalyzeInvalidPlacements(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"two per line", "a := tweak.Get(1); b := tweak.Get(2); _, _ = a, b"},
		{"multi assign", "a, b := tweak.Get(1), 2\n_, _ = a, b"},
		{"call argument", "println(tweak.Get(1))"},
		{"binary expr", "a := tweak.Get(1) + 1\n_ = a"},
		{"closure", "f := func() { x := tweak.Get(1); _ = x }\nf()"},
		{"keyless composite", "a := []int{tweak.Get(1)}\n_ = a"},
		{"non literal arg", "v := 1\na := tweak.Get(v)\n_, _ = a, v"},
		{"return stmt", "_ = func() int { return 0 }"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fa := analyzeSrc(t, "x/x.go", header+"func F() {\n"+c.body+"\n}\n")
			for _, s := range fa.Sites {
				if s.Valid {
					t.Errorf("expected all sites invalid, got valid %s", s.Path)
				}
				if s.Diag == "" {
					t.Errorf("invalid site without diagnostic")
				}
			}
		})
	}
}

func TestAnalyzeShadowingConflict(t *testing.T) {
	src := header + `
func F() {
	x := tweak.Get(1)
	_ = x
	if true {
		x := tweak.Get(2)
		_ = x
	}
}
`
	fa := analyzeSrc(t, "x/x.go", src)
	if len(fa.Sites) != 2 {
		t.Fatalf("want 2 sites, got %v", paths(fa))
	}
	for _, s := range fa.Sites {
		if s.Valid {
			t.Errorf("shadowed path %s should be invalid", s.Path)
		}
	}
}

func TestAnalyzeAliasAndInstantiation(t *testing.T) {
	src := "package game\n\nimport tw \"example.com/tweak\"\n\nfunc F() {\n\tx := tw.Get[float64](1.0)\n\t_ = x\n}\n"
	fa := analyzeSrc(t, "x/x.go", src)
	s := findPath(fa, "x/game.F.x")
	if s == nil || !s.Valid || s.Kind != "float" {
		t.Fatalf("alias/instantiation not handled: %v", paths(fa))
	}
}

func TestSignatureValueOnlyInvariance(t *testing.T) {
	a := analyzeSrc(t, "x/x.go", header+"func F() {\n\tx := tweak.Get(1.5)\n\t_ = x\n}\n")
	b := analyzeSrc(t, "x/x.go", header+"func F() {\n\tx := tweak.Get(99.25)\n\t_ = x\n}\n")
	if a.Sig != b.Sig {
		t.Errorf("literal-only edit must keep signature: %q vs %q", a.Sig, b.Sig)
	}
	c := analyzeSrc(t, "x/x.go", header+"func F() {\n\ty := 0\n\t_ = y\n\tx := tweak.Get(1.5)\n\t_ = x\n}\n")
	if a.Sig == c.Sig {
		t.Errorf("line-shifting edit must change signature")
	}
}

func TestAnalyzePackageLevelGetIsATrap(t *testing.T) {
	fa := analyzeSrc(t, "x/x.go", header+"var Debug = tweak.Get(false)\n")
	if len(fa.Sites) != 1 {
		t.Fatalf("want 1 site, got %v", paths(fa))
	}
	s := fa.Sites[0]
	if s.Valid {
		t.Fatalf("package-level Get must be invalid")
	}
	if !strings.Contains(s.Diag, "tweak.New") {
		t.Errorf("diag should point at tweak.New, got %q", s.Diag)
	}
}

func TestAnalyzeNewShapes(t *testing.T) {
	src := header + `
type Cfg struct{ G float64 }

var Tuning = Cfg{
	G: tweak.New(9.8).Get(),
}

func F() {
	h := tweak.New(1.5)
	_ = h
}
`
	// Note: tweak.New(9.8).Get() is New used inside another call chain —
	// the New itself is not the sole RHS, so it must be invalid.
	fa := analyzeSrc(t, "x/x.go", src)
	if s := findPath(fa, "x/game.F.h"); s == nil || !s.Valid || s.Kind != "float" || s.Value != 1.5 {
		t.Fatalf("function-local New should bind: %v", paths(fa))
	}
	for _, s := range fa.Sites {
		if s.Path == "" && s.Valid {
			t.Errorf("chained New should be invalid")
		}
	}
}

func TestAnalyzeMixedGetNewSameLine(t *testing.T) {
	fa := analyzeSrc(t, "x/x.go", header+"var A = tweak.New(1)\n\nfunc F() { x := tweak.Get(2); y := tweak.Get(3); _, _ = x, y }\n")
	valid := 0
	for _, s := range fa.Sites {
		if s.Valid {
			valid++
		}
	}
	if valid != 1 { // only the package-level New survives; the shared line kills both Gets
		t.Fatalf("want exactly 1 valid site, got %v", paths(fa))
	}
}
