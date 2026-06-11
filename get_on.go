//go:build tweak

package tweak

import (
	"encoding/json"
	"fmt"
	"reflect"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"

	"example.com/tweak/protocol"
)

// registry maps call-site PC -> *entry[T]. The PC is unique per call site
// and stable for the life of the process; runtime.CallersFrames recovers
// the logical file:line even through inlining.
var registry sync.Map

// applier is the type-erased face of entry[T] used by the path-indexed
// binding table in client_on.go.
type applier interface {
	apply(raw any) error
	kind() string
}

type entry[T Value] struct {
	// val always holds a value of concrete type T once bound.
	val   atomic.Value
	bound atomic.Bool
}

func (e *entry[T]) get(def T) T {
	if !e.bound.Load() {
		return def
	}
	if t, ok := e.val.Load().(T); ok {
		return t
	}
	return def
}

func (e *entry[T]) set(t T) {
	e.val.Store(t)
	e.bound.Store(true)
}

func (e *entry[T]) kind() string { return kindOf[T]() }

// apply converts a JSON-decoded raw value (json.Number / string / bool /
// float64) to T and stores it. A failed conversion leaves the previous
// value untouched: a type-incompatible edit must never disturb the
// running program (it just logs).
func (e *entry[T]) apply(raw any) error {
	var zero T
	rt := reflect.TypeOf(zero)
	rv := reflect.New(rt).Elem()
	switch rt.Kind() {
	case reflect.Int, reflect.Int32, reflect.Int64:
		n, err := toInt64(raw)
		if err != nil {
			return err
		}
		if rv.OverflowInt(n) {
			return fmt.Errorf("value %d overflows %s", n, rt)
		}
		rv.SetInt(n)
	case reflect.Float32, reflect.Float64:
		f, err := toFloat64(raw)
		if err != nil {
			return err
		}
		rv.SetFloat(f)
	case reflect.String:
		s, ok := raw.(string)
		if !ok {
			return fmt.Errorf("expected string, got %T", raw)
		}
		rv.SetString(s)
	case reflect.Bool:
		b, ok := raw.(bool)
		if !ok {
			return fmt.Errorf("expected bool, got %T", raw)
		}
		rv.SetBool(b)
	default:
		return fmt.Errorf("unsupported kind %s", rt.Kind())
	}
	t, ok := rv.Interface().(T)
	if !ok {
		return fmt.Errorf("internal: conversion to %s failed", rt)
	}
	e.set(t)
	return nil
}

func toInt64(raw any) (int64, error) {
	switch v := raw.(type) {
	case json.Number:
		return v.Int64()
	case float64:
		return int64(v), nil
	case int64:
		return v, nil
	}
	return 0, fmt.Errorf("expected number, got %T", raw)
}

func toFloat64(raw any) (float64, error) {
	switch v := raw.(type) {
	case json.Number:
		return v.Float64()
	case float64:
		return v, nil
	case int64:
		return float64(v), nil
	}
	return 0, fmt.Errorf("expected number, got %T", raw)
}

func kindOf[T Value]() string {
	var zero T
	switch reflect.TypeOf(zero).Kind() {
	case reflect.Int, reflect.Int32, reflect.Int64:
		return "int"
	case reflect.Float32, reflect.Float64:
		return "float"
	case reflect.String:
		return "string"
	case reflect.Bool:
		return "bool"
	}
	return "unknown"
}

// Var is a live-tunable handle created by New, intended for package-level
// declarations. Get is an atomic load and is safe to call from any
// goroutine; updates pushed by the server are applied atomically, so —
// unlike returning a raw *T — there is no data race and no torn read for
// multi-word values like strings.
type Var[T Value] struct {
	e   entry[T]
	def T
}

// Get returns the current live value, or the compiled-in default while
// the site is unbound.
func (v *Var[T]) Get() T { return v.e.get(v.def) }

func (v *Var[T]) apply(raw any) error { return v.e.apply(raw) }
func (v *Var[T]) kind() string        { return kindOf[T]() }

// New creates a live-tunable handle:
//
//	var Gravity = tweak.New(9.8)
//
// Placement and argument rules are the same as Get's. Package-level vars
// get the path "pkg.var.Name". Calling New repeatedly from the same call
// site (e.g. inside a function) returns the same shared handle, keyed by
// the call site's PC.
func New[T Value](def T) *Var[T] {
	var pcs [1]uintptr
	if runtime.Callers(2, pcs[:]) == 0 {
		return &Var[T]{def: def}
	}
	pc := pcs[0]
	if v, ok := registry.Load(pc); ok {
		if h, ok := v.(*Var[T]); ok {
			return h
		}
		return &Var[T]{def: def}
	}
	h := &Var[T]{def: def}
	if actual, loaded := registry.LoadOrStore(pc, h); loaded {
		if prev, ok := actual.(*Var[T]); ok {
			return prev
		}
		return h
	}
	frames := runtime.CallersFrames([]uintptr{pc})
	fr, _ := frames.Next()
	enqueueSite(&siteState{
		site: protocol.Site{
			ID:   strconv.FormatUint(uint64(pc), 16),
			File: fr.File,
			Line: fr.Line,
			Kind: kindOf[T](),
			Def:  def,
		},
		app: h,
	})
	return h
}

// Get returns the live value bound to this call site, or def while the
// site is unbound (server absent, not yet resolved, or binding rejected).
//
// Steady-state cost: runtime.Callers(depth 1) + one sync.Map lookup +
// one typed load — tens of nanoseconds, safe to call every frame.
func Get[T Value](def T) T {
	var pcs [1]uintptr
	if runtime.Callers(2, pcs[:]) == 0 {
		return def
	}
	pc := pcs[0]
	if v, ok := registry.Load(pc); ok {
		if e, ok := v.(*entry[T]); ok {
			return e.get(def)
		}
		return def
	}
	return registerSlow(pc, def)
}

// registerSlow runs once per call site: it resolves the logical file:line
// for the PC and queues the site for resolution with the server. It never
// blocks on the network.
func registerSlow[T Value](pc uintptr, def T) T {
	e := &entry[T]{}
	if actual, loaded := registry.LoadOrStore(pc, e); loaded {
		if prev, ok := actual.(*entry[T]); ok {
			return prev.get(def)
		}
		return def
	}
	frames := runtime.CallersFrames([]uintptr{pc})
	fr, _ := frames.Next()
	enqueueSite(&siteState{
		site: protocol.Site{
			ID:   strconv.FormatUint(uint64(pc), 16),
			File: fr.File,
			Line: fr.Line,
			Kind: kindOf[T](),
			Def:  def,
		},
		app: e,
	})
	return def
}
