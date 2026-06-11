// Command tweak-server watches a Go module's sources for tweak.Get sites
// and serves live value updates to running programs (native or wasm).
//
//	tweak-server -root . [-addr 127.0.0.1:7333] [-artifact game.wasm] [-interval 300ms]
//
// It is a pure sidecar: it neither builds nor serves your program, so it
// composes with any build pipeline. Point -artifact at your wasm output so
// browser clients (which cannot know their own build time) get an accurate
// baseline; native clients report their executable's mtime themselves.
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"example.com/tweak/internal/server"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:7333", "listen address")
	root := flag.String("root", ".", "module root to watch")
	artifact := flag.String("artifact", "", "build artifact whose mtime supplies buildTime for wasm clients (e.g. web/game.wasm)")
	interval := flag.Duration("interval", 300*time.Millisecond, "file poll interval")
	flag.Parse()
	log.SetFlags(log.Ltime)
	log.SetPrefix("tweak-server: ")

	absRoot, err := filepath.Abs(*root)
	if err != nil {
		log.Fatal(err)
	}
	if fi, err := os.Stat(absRoot); err != nil || !fi.IsDir() {
		log.Fatalf("root %s is not a directory", absRoot)
	}

	srv := server.New(server.Config{Root: absRoot, Artifact: *artifact, Interval: *interval})
	go srv.NewWatcher().Run(context.Background())
	go srv.RunGC()

	log.Printf("watching %s, listening on http://%s (status page at /)", absRoot, *addr)
	if err := http.ListenAndServe(*addr, srv.Handler()); err != nil {
		log.Fatal(err)
	}
}
