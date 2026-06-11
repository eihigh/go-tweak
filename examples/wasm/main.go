//go:build js

// Demo wasm client. Build and serve however you like:
//
//	GOOS=js GOARCH=wasm go build -tags tweak -o web/game.wasm ./examples/wasm
//	tweak-server -root . -artifact web/game.wasm
//
// The -artifact flag matters: a wasm module cannot stat its own binary, so
// the server derives the build-time baseline from the artifact's mtime.
package main

import (
	"fmt"
	"time"

	tweak "example.com/tweak"
)

func main() {
	for {
		speed := tweak.Get(2.5)
		label := tweak.Get("wasm tweak demo")
		fmt.Printf("speed=%v label=%q\n", speed, label) // shows in the browser console
		time.Sleep(500 * time.Millisecond)
	}
}
