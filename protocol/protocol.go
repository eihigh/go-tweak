// Package protocol defines the wire types shared between the tweak client
// package and tweak-server. Transport is plain HTTP + JSON:
//
//	POST /api/hello    -> Hello / HelloResp      (session establishment)
//	GET  /api/events   -> SSE stream of Event    (server -> client push)
//	POST /api/resolve  -> ResolveReq/ResolveResp (site -> path binding)
//
// HTTP + SSE is chosen over WebSocket so the client works with the pure
// standard library on every platform including js/wasm (net/http maps to
// fetch with streaming response bodies in the browser).
package protocol

// Kind identifies the value category of a tweak site.
// One of: "int", "float", "string", "bool".
//
// Compatibility rule (enforced by the server at resolve time):
// equal kinds always match, and a "float" client site accepts an "int"
// literal in the source (writing 2 to mean 2.0 is common). The reverse
// ("int" client, "float" literal) is rejected to avoid silent truncation.

// Hello is sent once per process/page-load to establish a session.
type Hello struct {
	// Module is the main module path of the client binary, for logging.
	Module string `json:"module,omitempty"`
	// BuildTimeMs is the client's best knowledge of when its binary was
	// built (unix milliseconds). 0 means unknown (typically js/wasm, where
	// the binary cannot stat itself); the server then falls back to the
	// -artifact mtime if configured, or to assume-fresh mode.
	BuildTimeMs int64 `json:"buildTimeMs"`
}

// HelloResp acknowledges a session.
type HelloResp struct {
	SessionID string `json:"sessionID"`
	// Note carries a human-readable warning, e.g. when the server had to
	// fall back to assume-fresh baseline mode.
	Note string `json:"note,omitempty"`
}

// Site describes one tweak.Get call site as observed at runtime.
type Site struct {
	// ID is unique per call site per process (the client uses the PC).
	ID string `json:"id"`
	// File and Line are what runtime.CallersFrames reported, i.e. they
	// refer to the source as of *build time*, not necessarily the file
	// currently on disk. Reconciling the two is the server's job.
	File string `json:"file"`
	Line int    `json:"line"`
	Kind string `json:"kind"`
	// Def is the compiled-in default value, used for sanity checks only.
	Def any `json:"def"`
}

// ResolveReq asks the server to bind runtime sites to source paths.
type ResolveReq struct {
	SessionID string `json:"sessionID"`
	Sites     []Site `json:"sites"`
}

// Result is the binding outcome for one site.
type Result struct {
	ID string `json:"id"`
	OK bool   `json:"ok"`
	// Path is the stable identifier "dir/pkg.Func.var(.field...)".
	Path string `json:"path,omitempty"`
	Kind string `json:"kind,omitempty"`
	// Value is the literal currently written in the source file. It may
	// differ from Def: the source file itself is the persistence layer,
	// so the client should apply it immediately.
	Value any `json:"value,omitempty"`
	// Diag explains why binding failed when OK is false.
	Diag string `json:"diag,omitempty"`
}

// ResolveResp carries one Result per requested Site.
type ResolveResp struct {
	Results []Result `json:"results"`
}

// Event is pushed over the SSE stream.
type Event struct {
	// Type is "update" (value changed in source) or "diag" (warning).
	Type    string `json:"type"`
	Path    string `json:"path,omitempty"`
	Kind    string `json:"kind,omitempty"`
	Value   any    `json:"value,omitempty"`
	Message string `json:"message,omitempty"`
}
