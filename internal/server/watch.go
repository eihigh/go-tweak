package server

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Watcher polls the root for *.go changes. Polling (default 300ms) keeps
// the server dependency-free and behaves identically on every platform;
// for a dev tool the latency is imperceptible and the interval doubles as
// a write-debounce. Editors that save atomically (rename) bump both mtime
// and inode, which a fresh stat per scan observes reliably.
type Watcher struct {
	Root     string
	Interval time.Duration
	OnChange func(rel string, mtime time.Time, src []byte)
	OnRemove func(rel string)

	known map[string]fileStamp
}

type fileStamp struct {
	mtime time.Time
	size  int64
}

func skipDir(name string) bool {
	return name != "." && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata")
}

// Scan performs one pass; the first call emits OnChange for every file,
// establishing the startup baseline.
func (w *Watcher) Scan() {
	if w.known == nil {
		w.known = map[string]fileStamp{}
	}
	seen := map[string]bool{}
	_ = filepath.WalkDir(w.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDir(d.Name()) && p != w.Root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(w.Root, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		seen[rel] = true
		st := fileStamp{mtime: info.ModTime(), size: info.Size()}
		if prev, ok := w.known[rel]; ok && prev == st {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		w.known[rel] = st
		w.OnChange(rel, st.mtime, src)
		return nil
	})
	for rel := range w.known {
		if !seen[rel] {
			delete(w.known, rel)
			w.OnRemove(rel)
		}
	}
}

// Run scans immediately, then on every tick until ctx is done.
func (w *Watcher) Run(ctx context.Context) {
	w.Scan()
	t := time.NewTicker(w.Interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			w.Scan()
		}
	}
}
