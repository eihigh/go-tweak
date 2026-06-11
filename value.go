// Package tweak enables live tuning of literal values: wrap a literal in
// tweak.Get and, while tweak-server is running, editing the literal in the
// source file and saving is reflected in the running program immediately —
// no rebuild, no reload.
//
// Usage rules (enforced by tweak-server's static analysis):
//
//   - at most one tweak.Get per source line
//   - the call must be the sole right-hand side of a single assignment
//     (x := tweak.Get(1.5), x = tweak.Get(1.5), var x = tweak.Get(1.5)),
//     or the value of a keyed composite-literal field reachable from such
//     an assignment (Config{Gravity: tweak.Get(9.8)})
//   - the argument must be a basic literal (number, string, true/false,
//     optionally negated)
//   - named functions and methods only; closures are not supported in v1
//
// For values read across functions or every frame from many places, use
// New instead, which returns a live handle suited to package-level vars:
//
//	var Gravity = tweak.New(9.8)   // *tweak.Var[float64]
//	vy += Gravity.Get() * dt       // atomic load
//
// New follows the same placement and literal rules as Get. Package-level
// tweak.Get is rejected by the analyzer: it would be evaluated once at
// init and never update.
//
// Sites are identified by the stable path "dir/pkg.Func.var(.field...)",
// so edits elsewhere in the file that shift line numbers do not break the
// binding. When a binding cannot be established safely it is simply left
// unbound (the compiled-in default keeps being returned) — rebuilding
// always restores it. The failure mode is "unbound", never "misbound".
//
// Build with -tags tweak during development. Without the tag, Get compiles
// to an identity function and no networking code is linked in.
package tweak

// Value is the set of types a tweak site can carry: the types whose values
// can be written as a single basic literal.
type Value interface {
	~int | ~int32 | ~int64 | ~float32 | ~float64 | ~string | ~bool
}
