//go:build !tweak

package tweak

// Get returns def unchanged. Without the "tweak" build tag this is the
// whole implementation: it inlines away to nothing, and none of the
// runtime/reflect/net code in this package is linked into the binary.
func Get[T Value](def T) T { return def }

// Var is the no-op handle without the "tweak" build tag: Get inlines to a
// plain field load.
type Var[T Value] struct{ def T }

// New wraps def in a no-op handle.
func New[T Value](def T) *Var[T] { return &Var[T]{def: def} }

// Get returns the compiled-in default.
func (v *Var[T]) Get() T { return v.def }

// SetServer is a no-op without the "tweak" build tag.
func SetServer(url string) {}
