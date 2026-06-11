package server

import (
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"os"
	"sort"
	"time"

	"example.com/tweak/protocol"
)

// Config configures a tweak-server instance.
type Config struct {
	Root     string        // watched module root
	Artifact string        // optional build artifact (e.g. game.wasm) whose mtime supplies buildTime for clients that report 0
	Interval time.Duration // watch poll interval
}

type Server struct {
	cfg      Config
	baseline *Baseline
	hub      *Hub
}

func New(cfg Config) *Server {
	return &Server{cfg: cfg, baseline: NewBaseline(), hub: NewHub()}
}

// OnFileChange is wired to the Watcher: analyze, fold into the baseline,
// broadcast the resulting value diffs and diagnostics.
func (s *Server) OnFileChange(rel string, mtime time.Time, src []byte) {
	an := Analyze(rel, src)
	ups, diags := s.baseline.SetFile(rel, mtime, an)
	for _, u := range ups {
		log.Printf("update %s = %v", u.Path, u.Value)
		s.hub.Broadcast(protocol.Event{Type: "update", Path: u.Path, Kind: u.Kind, Value: u.Value})
	}
	for _, d := range diags {
		log.Printf("diag: %s", d)
		s.hub.Broadcast(protocol.Event{Type: "diag", Message: d})
	}
}

func (s *Server) OnFileRemove(rel string) {
	s.baseline.RemoveFile(rel)
}

func (s *Server) NewWatcher() *Watcher {
	return &Watcher{
		Root:     s.cfg.Root,
		Interval: s.cfg.Interval,
		OnChange: s.OnFileChange,
		OnRemove: s.OnFileRemove,
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/hello", s.cors(s.handleHello))
	mux.HandleFunc("/api/resolve", s.cors(s.handleResolve))
	mux.HandleFunc("/api/events", s.cors(s.handleEvents))
	mux.HandleFunc("/", s.handleStatus)
	return mux
}

// cors allows browser pages served from any origin (the game's own dev
// server) to talk to tweak-server.
func (s *Server) cors(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

// buildTimeFor implements the layered buildTime policy: trust the client's
// figure when it has one (native: its own executable mtime); otherwise use
// the configured artifact's mtime (wasm); otherwise assume-fresh with a
// warning, since silently misbinding would violate the tool's core promise.
func (s *Server) buildTimeFor(req protocol.Hello) (time.Time, string) {
	if req.BuildTimeMs > 0 {
		return time.UnixMilli(req.BuildTimeMs), ""
	}
	if s.cfg.Artifact != "" {
		fi, err := os.Stat(s.cfg.Artifact)
		if err == nil {
			return fi.ModTime(), ""
		}
		return time.Time{}, fmt.Sprintf("artifact %s not statable (%v); assuming sources are fresh — rebuild before editing code structure", s.cfg.Artifact, err)
	}
	return time.Time{}, "client build time unknown and no -artifact configured; assuming sources match the binary — rebuild before editing code structure"
}

func (s *Server) handleHello(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req protocol.Hello
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	bt, note := s.buildTimeFor(req)
	sess := s.hub.NewSession(bt)
	if note != "" {
		log.Printf("session %s: %s", sess.ID, note)
	}
	btDesc := "unknown(assume-fresh)"
	if !bt.IsZero() {
		btDesc = bt.Format(time.RFC3339)
	}
	log.Printf("hello from %q (build %s) -> session %s", req.Module, btDesc, sess.ID)
	writeJSON(w, protocol.HelloResp{SessionID: sess.ID, Note: note})
}

func (s *Server) handleResolve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	var req protocol.ResolveReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	sess := s.hub.Get(req.SessionID)
	if sess == nil {
		http.Error(w, "unknown session; say hello first", http.StatusBadRequest)
		return
	}
	resp := protocol.ResolveResp{Results: make([]protocol.Result, 0, len(req.Sites))}
	for _, site := range req.Sites {
		res := s.baseline.Resolve(site.File, site.Line, sess.BuildTime)
		out := protocol.Result{ID: site.ID}
		if res.OK && !kindsCompatible(site.Kind, res.Kind) {
			res = Resolution{Diag: fmt.Sprintf("kind mismatch: code expects %s, source literal is %s", site.Kind, res.Kind)}
		}
		if res.OK {
			out.OK, out.Path, out.Kind, out.Value = true, res.Path, res.Kind, res.Value
			log.Printf("bind %s:%d -> %s = %v (session %s)", site.File, site.Line, res.Path, res.Value, sess.ID)
		} else {
			out.Diag = res.Diag
			log.Printf("unbound %s:%d: %s (session %s)", site.File, site.Line, res.Diag, sess.ID)
		}
		resp.Results = append(resp.Results, out)
	}
	writeJSON(w, resp)
}

// kindsCompatible: identical kinds bind; a float site accepts an int
// literal (writing 2 for 2.0). An int site does NOT accept a float
// literal — silent truncation would be confusing, rebind via rebuild.
func kindsCompatible(clientKind, fileKind string) bool {
	if clientKind == fileKind {
		return true
	}
	return clientKind == "float" && fileKind == "int"
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("session")
	sess := s.hub.Attach(id)
	if sess == nil {
		http.Error(w, "unknown session", http.StatusBadRequest)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()
	defer s.hub.Remove(id)

	heartbeat := time.NewTicker(10 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		case ev := <-sess.Events:
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	vals := s.baseline.Snapshot()
	paths := make([]string, 0, len(vals))
	for p := range vals {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, `<!doctype html><meta charset="utf-8"><meta http-equiv="refresh" content="1">
<title>tweak-server</title><style>body{font:14px/1.6 monospace;margin:2em}td,th{padding:2px 12px;text-align:left}</style>`)
	fmt.Fprintf(w, "<h3>tweak-server</h3><p>root: %s | sessions: %d | sites: %d</p><table><tr><th>path</th><th>kind</th><th>value</th><th>file</th></tr>",
		html.EscapeString(s.cfg.Root), s.hub.Count(), len(paths))
	for _, p := range paths {
		v := vals[p]
		fmt.Fprintf(w, "<tr><td>%s</td><td>%s</td><td>%s</td><td>%s</td></tr>",
			html.EscapeString(p), v.Kind, html.EscapeString(fmt.Sprint(v.Value)), html.EscapeString(v.File))
	}
	fmt.Fprint(w, "</table>")
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// RunGC runs the session janitor; call in a goroutine.
func (s *Server) RunGC() {
	for range time.Tick(time.Minute) {
		s.hub.GC(2 * time.Minute)
	}
}
