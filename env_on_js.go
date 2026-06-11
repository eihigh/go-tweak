//go:build tweak && js

package tweak

import (
	"strings"
	"syscall/js"
)

// buildTimeMs returns 0 on js/wasm: the module cannot stat its own .wasm
// file. Run tweak-server with -artifact path/to/game.wasm so the server
// can derive the build time from the artifact's mtime instead; without
// it the server falls back to assume-fresh mode (with a warning).
func buildTimeMs() int64 { return 0 }

// platformServerURL reads the TWEAK_SERVER global if the page set one:
//
//	<script>globalThis.TWEAK_SERVER = "http://localhost:7333";</script>
func platformServerURL() string {
	v := js.Global().Get("TWEAK_SERVER")
	if v.Type() == js.TypeString {
		if s := strings.TrimRight(v.String(), "/"); s != "" {
			return s
		}
	}
	return "http://localhost:7333"
}
