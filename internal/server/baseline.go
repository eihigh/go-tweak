package server

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxVersions = 100

// Version is one successfully-parsed snapshot of a file.
type Version struct {
	MTime time.Time
	An    *FileAnalysis
}

type fileHistory struct {
	versions []*Version // oldest first; only good parses are recorded
	parseErr string     // non-empty while the *current* on-disk file is broken
}

func (h *fileHistory) current() *Version {
	if len(h.versions) == 0 {
		return nil
	}
	return h.versions[len(h.versions)-1]
}

// pathVal is the current source-of-truth value for a path.
type pathVal struct {
	Kind  string
	Value any
	File  string
}

// Update describes a value change to broadcast.
type Update struct {
	Path  string
	Kind  string
	Value any
}

// Baseline owns the version history of every watched file and the global
// path index. Its core job is answering: "a binary built at time T reports
// file:line — which path is that, and is the binding safe?"
type Baseline struct {
	mu        sync.Mutex
	files     map[string]*fileHistory // key: slash rel path
	pathVals  map[string]pathVal
	conflicts map[string]string // path -> diag (duplicate across files)
}

func NewBaseline() *Baseline {
	return &Baseline{
		files:     map[string]*fileHistory{},
		pathVals:  map[string]pathVal{},
		conflicts: map[string]string{},
	}
}

// SetFile records a new snapshot of rel and returns value updates plus
// diagnostics to broadcast. A snapshot that fails to parse does not enter
// the history: the last good version stays authoritative so a momentarily
// broken file never disturbs running clients.
func (b *Baseline) SetFile(rel string, mtime time.Time, an *FileAnalysis) (ups []Update, diags []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.files[rel]
	if h == nil {
		h = &fileHistory{}
		b.files[rel] = h
	}
	if an.ParseErr != "" {
		if h.parseErr != an.ParseErr {
			h.parseErr = an.ParseErr
			diags = append(diags, fmt.Sprintf("parse error in %s (keeping previous values): %s", rel, an.ParseErr))
		}
		return nil, diags
	}
	h.parseErr = ""
	h.versions = append(h.versions, &Version{MTime: mtime, An: an})
	if len(h.versions) > maxVersions {
		h.versions = h.versions[len(h.versions)-maxVersions:]
	}
	ups, newConf := b.reindexLocked()
	for p, d := range newConf {
		diags = append(diags, fmt.Sprintf("path %s: %s", p, d))
	}
	for _, s := range an.Sites {
		if !s.Valid && s.Diag != "" {
			diags = append(diags, fmt.Sprintf("%s:%d: %s", rel, s.Line, s.Diag))
		}
	}
	return ups, diags
}

// RemoveFile drops a deleted file.
func (b *Baseline) RemoveFile(rel string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.files, rel)
	b.reindexLocked()
}

// reindexLocked rebuilds the path index from every file's current version,
// detects cross-file duplicate paths, and diffs values against the
// previous index. Returns updates and *newly appeared* conflicts.
func (b *Baseline) reindexLocked() ([]Update, map[string]string) {
	newVals := map[string]pathVal{}
	newConf := map[string]string{}
	for rel, h := range b.files {
		cur := h.current()
		if cur == nil {
			continue
		}
		for _, s := range cur.An.Sites {
			if !s.Valid || s.Path == "" {
				continue
			}
			if prev, ok := newVals[s.Path]; ok && prev.File != rel {
				newConf[s.Path] = fmt.Sprintf("declared in both %s and %s; both left unbound", prev.File, rel)
				continue
			}
			newVals[s.Path] = pathVal{Kind: s.Kind, Value: s.Value, File: rel}
		}
	}
	for p := range newConf {
		delete(newVals, p)
	}

	var ups []Update
	for p, nv := range newVals {
		if ov, ok := b.pathVals[p]; !ok || ov.Value != nv.Value || ov.Kind != nv.Kind {
			ups = append(ups, Update{Path: p, Kind: nv.Kind, Value: nv.Value})
		}
	}
	sort.Slice(ups, func(i, j int) bool { return ups[i].Path < ups[j].Path })

	appeared := map[string]string{}
	for p, d := range newConf {
		if _, ok := b.conflicts[p]; !ok {
			appeared[p] = d
		}
	}
	b.pathVals = newVals
	b.conflicts = newConf
	return ups, appeared
}

// Resolution is the outcome of binding one runtime site.
type Resolution struct {
	OK    bool
	Path  string
	Kind  string
	Value any
	Diag  string
}

func fail(format string, args ...any) Resolution {
	return Resolution{Diag: fmt.Sprintf(format, args...)}
}

// Resolve binds (clientFile, line) reported by a binary built at buildTime.
//
// Baseline selection: the newest recorded version whose mtime <= buildTime
// is what the compiler saw. Every later version must be value-only
// equivalent to it (equal Sig) — that is exactly the "edited literals,
// didn't rebuild yet" workflow this tool exists for. Any structural drift
// means line numbers can't be trusted, so the site stays unbound and the
// fix is a rebuild. buildTime zero means unknown: we assume the current
// file matches the binary (the server logs a warning at hello time).
func (b *Baseline) Resolve(clientFile string, line int, buildTime time.Time) Resolution {
	b.mu.Lock()
	defer b.mu.Unlock()

	rel, diag := b.matchFileLocked(clientFile)
	if diag != "" {
		return Resolution{Diag: diag}
	}
	h := b.files[rel]
	cur := h.current()
	if cur == nil {
		return fail("%s has never parsed successfully (%s)", rel, h.parseErr)
	}

	base := cur
	if !buildTime.IsZero() {
		base = nil
		for i := len(h.versions) - 1; i >= 0; i-- {
			if !h.versions[i].MTime.After(buildTime) {
				base = h.versions[i]
				break
			}
		}
		if base == nil {
			return fail("no snapshot of %s as old as the binary (built %s, oldest known %s); rebuild",
				rel, buildTime.Format(time.RFC3339), h.versions[0].MTime.Format(time.RFC3339))
		}
		for i := range h.versions {
			if h.versions[i].MTime.After(buildTime) && h.versions[i].An.Sig != base.An.Sig {
				return fail("%s changed structurally since the binary was built; rebuild to rebind", rel)
			}
		}
	}

	site := base.An.ByLine[line]
	if site == nil {
		return fail("no tweak.Get found at %s:%d in the build-time baseline; rebuild", rel, line)
	}
	if !site.Valid {
		return Resolution{Diag: site.Diag}
	}
	if d, ok := b.conflicts[site.Path]; ok {
		return fail("path %s: %s", site.Path, d)
	}
	pv, ok := b.pathVals[site.Path]
	if !ok {
		return fail("path %s vanished from the current file; rebuild", site.Path)
	}
	return Resolution{OK: true, Path: site.Path, Kind: pv.Kind, Value: pv.Value}
}

// matchFileLocked maps a runtime-reported file path (absolute build-machine
// path, or module-relative under -trimpath) onto a watched rel path by
// suffix matching. Ambiguity yields unbound, never a guess.
func (b *Baseline) matchFileLocked(clientFile string) (rel, diag string) {
	norm := filepath.ToSlash(clientFile)
	var hits []string
	for r := range b.files {
		if norm == r || strings.HasSuffix(norm, "/"+r) {
			hits = append(hits, r)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], ""
	case 0:
		return "", fmt.Sprintf("%s is not under the watched root", clientFile)
	default:
		sort.Strings(hits)
		return "", fmt.Sprintf("%s matches multiple watched files (%s)", clientFile, strings.Join(hits, ", "))
	}
}

// Snapshot returns the current path->value table for the status page.
func (b *Baseline) Snapshot() map[string]pathVal {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]pathVal, len(b.pathVals))
	for k, v := range b.pathVals {
		out[k] = v
	}
	return out
}
