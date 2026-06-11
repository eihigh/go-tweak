package server

import (
	"strings"
	"testing"
	"time"
)

// helper: build a source with one Get whose literal is val, optionally with
// a padding line above to shift line numbers (structural change).
func srcWith(val string, padded bool) string {
	pad := ""
	if padded {
		pad = "\tvar pad int\n\t_ = pad\n"
	}
	return header + "func F() {\n" + pad + "\tx := tweak.Get(" + val + ")\n\t_ = x\n}\n"
}

// line of the Get call in the unpadded layout: header is 5 lines
// (package, blank, import, blank, plus the leading \n in srcWith body)…
// rather than hardcoding, find it.
func getLine(t *testing.T, src string) int {
	t.Helper()
	for i, l := range strings.Split(src, "\n") {
		if strings.Contains(l, "tweak.Get(") {
			return i + 1
		}
	}
	t.Fatal("no Get in src")
	return 0
}

func mustSet(t *testing.T, b *Baseline, rel string, mt time.Time, src string) []Update {
	t.Helper()
	an := Analyze(rel, []byte(src))
	if an.ParseErr != "" {
		t.Fatalf("parse error: %s", an.ParseErr)
	}
	ups, _ := b.SetFile(rel, mt, an)
	return ups
}

func TestResolveBindsAgainstBuildBaseline(t *testing.T) {
	b := NewBaseline()
	t0 := time.Unix(1000, 0)
	src := srcWith("1.5", false)
	mustSet(t, b, "x/x.go", t0, src)

	// Binary built after t0 sees the t0 snapshot.
	res := b.Resolve("/abs/path/x/x.go", getLine(t, src), t0.Add(time.Second))
	if !res.OK || res.Path != "x/game.F.x" || res.Value != 1.5 {
		t.Fatalf("expected bind to x/game.F.x=1.5, got %+v", res)
	}
}

func TestResolveSurvivesValueOnlyEdits(t *testing.T) {
	b := NewBaseline()
	t0 := time.Unix(1000, 0)
	src := srcWith("1.5", false)
	mustSet(t, b, "x/x.go", t0, src)
	buildTime := t0.Add(time.Second)

	// Two literal-only edits AFTER the build: the chain stays bindable and
	// the resolved value is the current one — the file is the persistence
	// layer, so defs that differ from the file are overridden immediately.
	ups := mustSet(t, b, "x/x.go", buildTime.Add(time.Second), srcWith("2.5", false))
	if len(ups) != 1 || ups[0].Value != 2.5 {
		t.Fatalf("expected one update to 2.5, got %+v", ups)
	}
	mustSet(t, b, "x/x.go", buildTime.Add(2*time.Second), srcWith("3.25", false))

	res := b.Resolve("/abs/x/x.go", getLine(t, src), buildTime)
	if !res.OK || res.Value != 3.25 {
		t.Fatalf("value-only chain should bind to current value 3.25, got %+v", res)
	}
}

func TestResolveRejectsStructuralDrift(t *testing.T) {
	b := NewBaseline()
	t0 := time.Unix(1000, 0)
	src := srcWith("1.5", false)
	mustSet(t, b, "x/x.go", t0, src)
	buildTime := t0.Add(time.Second)

	// Structural edit after the build: lines shifted, must unbind.
	mustSet(t, b, "x/x.go", buildTime.Add(time.Second), srcWith("1.5", true))

	res := b.Resolve("/abs/x/x.go", getLine(t, src), buildTime)
	if res.OK {
		t.Fatalf("structural drift must not bind, got %+v", res)
	}
	if !strings.Contains(res.Diag, "rebuild") {
		t.Errorf("diag should suggest rebuild, got %q", res.Diag)
	}
}

func TestResolveAfterRebuildOnNewStructure(t *testing.T) {
	b := NewBaseline()
	t0 := time.Unix(1000, 0)
	mustSet(t, b, "x/x.go", t0, srcWith("1.5", false))
	padded := srcWith("2.5", true)
	t1 := t0.Add(10 * time.Second)
	mustSet(t, b, "x/x.go", t1, padded)

	// A binary rebuilt after the structural change binds against the new
	// layout's line number.
	res := b.Resolve("/abs/x/x.go", getLine(t, padded), t1.Add(time.Second))
	if !res.OK || res.Value != 2.5 {
		t.Fatalf("rebuilt binary should bind against new layout, got %+v", res)
	}

	// And the OLD line number from the stale layout no longer resolves.
	res = b.Resolve("/abs/x/x.go", getLine(t, srcWith("1.5", false)), t1.Add(time.Second))
	if res.OK {
		t.Fatalf("stale line must not bind after rebuild baseline, got %+v", res)
	}
}

func TestResolveBinaryOlderThanHistory(t *testing.T) {
	b := NewBaseline()
	t0 := time.Unix(1000, 0)
	src := srcWith("1.5", false)
	mustSet(t, b, "x/x.go", t0, src)

	// Binary predates the oldest snapshot: refuse, ask for rebuild.
	res := b.Resolve("/abs/x/x.go", getLine(t, src), t0.Add(-time.Hour))
	if res.OK {
		t.Fatalf("binary older than history must not bind, got %+v", res)
	}
}

func TestResolveAssumeFreshOnZeroBuildTime(t *testing.T) {
	b := NewBaseline()
	src := srcWith("1.5", false)
	mustSet(t, b, "x/x.go", time.Unix(1000, 0), src)

	res := b.Resolve("/abs/x/x.go", getLine(t, src), time.Time{})
	if !res.OK || res.Value != 1.5 {
		t.Fatalf("assume-fresh should bind current snapshot, got %+v", res)
	}
}

func TestResolveAmbiguousFileSuffix(t *testing.T) {
	b := NewBaseline()
	src := srcWith("1.5", false)
	mustSet(t, b, "a/x/x.go", time.Unix(1000, 0), src)
	mustSet(t, b, "b/x/x.go", time.Unix(1000, 0), src)

	// Suffix "x/x.go" matches both -> unbound, never a guess.
	res := b.Resolve("x/x.go", getLine(t, src), time.Time{})
	if res.OK {
		t.Fatalf("ambiguous suffix must not bind, got %+v", res)
	}
	// Longer, unique suffix binds.
	res = b.Resolve("/abs/a/x/x.go", getLine(t, src), time.Time{})
	if !res.OK {
		t.Fatalf("unique suffix should bind, got %+v", res)
	}
}

func TestCrossFileDuplicatePath(t *testing.T) {
	b := NewBaseline()
	src := srcWith("1.5", false)
	mustSet(t, b, "x/a.go", time.Unix(1000, 0), src)
	_, diags := func() ([]Update, []string) {
		an := Analyze("x/b.go", []byte(src))
		return b.SetFile("x/b.go", time.Unix(1001, 0), an)
	}()
	if len(diags) == 0 {
		t.Fatalf("expected a duplicate-path diagnostic")
	}
	res := b.Resolve("/abs/x/a.go", getLine(t, src), time.Time{})
	if res.OK {
		t.Fatalf("cross-file duplicate path must not bind, got %+v", res)
	}
}

func TestParseErrorKeepsLastGood(t *testing.T) {
	b := NewBaseline()
	t0 := time.Unix(1000, 0)
	src := srcWith("1.5", false)
	mustSet(t, b, "x/x.go", t0, src)

	an := Analyze("x/x.go", []byte("package game\nfunc F( {"))
	if an.ParseErr == "" {
		t.Fatal("expected parse error")
	}
	_, diags := b.SetFile("x/x.go", t0.Add(time.Second), an)
	if len(diags) == 0 {
		t.Fatal("expected parse-error diagnostic")
	}

	res := b.Resolve("/abs/x/x.go", getLine(t, src), time.Time{})
	if !res.OK || res.Value != 1.5 {
		t.Fatalf("broken file must keep last good values, got %+v", res)
	}
}
