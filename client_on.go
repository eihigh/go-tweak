//go:build tweak

package tweak

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"example.com/tweak/protocol"
)

// siteState pairs the wire description of a site with its typed applier.
type siteState struct {
	site protocol.Site
	app  applier
}

var (
	stateMu   sync.Mutex
	allSites  []*siteState
	siteByID  = map[string]*siteState{}
	bindings  = map[string][]*siteState{} // path -> sites (rebuilt per resolve)
	overrides struct{ serverURL string }
	warned    = map[string]bool{} // diag dedup, key = site id + msg

	wake     = make(chan struct{}, 1)
	connOnce sync.Once
)

// SetServer overrides the server base URL (e.g. "http://localhost:7333").
// Call it before the first tweak.Get; the connection is established
// lazily on first use. Default resolution order: this override, then the
// TWEAK_SERVER environment variable (native) or the TWEAK_SERVER global
// (js/wasm), then http://localhost:7333.
func SetServer(url string) {
	stateMu.Lock()
	overrides.serverURL = strings.TrimRight(url, "/")
	stateMu.Unlock()
}

func enqueueSite(s *siteState) {
	stateMu.Lock()
	allSites = append(allSites, s)
	siteByID[s.site.ID] = s
	stateMu.Unlock()
	connOnce.Do(func() { go run() })
	select {
	case wake <- struct{}{}:
	default:
	}
}

func currentServerURL() string {
	stateMu.Lock()
	defer stateMu.Unlock()
	if overrides.serverURL != "" {
		return overrides.serverURL
	}
	return platformServerURL()
}

func mainModule() string {
	if bi, ok := debug.ReadBuildInfo(); ok {
		return bi.Main.Path
	}
	return ""
}

func run() {
	client := &http.Client{Timeout: 0} // SSE needs no timeout; POSTs use ctx
	backoff := 500 * time.Millisecond
	loggedFail := false
	for {
		base := currentServerURL()
		sid, note, err := hello(client, base)
		if err != nil {
			if !loggedFail {
				log.Printf("tweak: server not reachable at %s (%v); running with defaults, retrying quietly", base, err)
				loggedFail = true
			}
			time.Sleep(backoff)
			if backoff < 5*time.Second {
				backoff *= 2
			}
			continue
		}
		loggedFail = false
		backoff = 500 * time.Millisecond
		if note != "" {
			log.Printf("tweak: server note: %s", note)
		}
		log.Printf("tweak: connected to %s (session %s)", base, sid)

		// Attach the event stream BEFORE resolving, so updates that race
		// with resolution are not lost.
		ctx, cancel := context.WithCancel(context.Background())
		evCh, errCh := openEvents(ctx, client, base, sid)
		resolveAll(client, base, sid)

	session:
		for {
			select {
			case <-wake:
				resolveAll(client, base, sid)
			case ev, ok := <-evCh:
				if !ok {
					break session
				}
				handleEvent(ev)
			case <-errCh:
				break session
			}
		}
		cancel()
		log.Printf("tweak: disconnected from server; last values kept, reconnecting")
		time.Sleep(backoff)
	}
}

func postJSON(client *http.Client, url string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	return dec.Decode(out)
}

func hello(client *http.Client, base string) (sid, note string, err error) {
	var resp protocol.HelloResp
	err = postJSON(client, base+"/api/hello", protocol.Hello{
		Module:      mainModule(),
		BuildTimeMs: buildTimeMs(),
	}, &resp)
	return resp.SessionID, resp.Note, err
}

// resolveAll (re)binds every known site. It is idempotent; on reconnect it
// simply rebuilds the binding table from scratch.
func resolveAll(client *http.Client, base, sid string) {
	stateMu.Lock()
	sites := make([]protocol.Site, len(allSites))
	for i, s := range allSites {
		sites[i] = s.site
	}
	stateMu.Unlock()
	if len(sites) == 0 {
		return
	}
	var resp protocol.ResolveResp
	if err := postJSON(client, base+"/api/resolve", protocol.ResolveReq{SessionID: sid, Sites: sites}, &resp); err != nil {
		log.Printf("tweak: resolve failed: %v", err)
		return
	}
	stateMu.Lock()
	newBindings := map[string][]*siteState{}
	var toApply []struct {
		s   *siteState
		val any
	}
	for _, r := range resp.Results {
		s := siteByID[r.ID]
		if s == nil {
			continue
		}
		if !r.OK {
			key := r.ID + "|" + r.Diag
			if !warned[key] {
				warned[key] = true
				log.Printf("tweak: %s:%d unbound: %s", s.site.File, s.site.Line, r.Diag)
			}
			continue
		}
		newBindings[r.Path] = append(newBindings[r.Path], s)
		if r.Value != nil {
			toApply = append(toApply, struct {
				s   *siteState
				val any
			}{s, r.Value})
		}
	}
	bindings = newBindings
	stateMu.Unlock()
	for _, a := range toApply {
		if err := a.s.app.apply(a.val); err != nil {
			log.Printf("tweak: %s:%d apply failed: %v", a.s.site.File, a.s.site.Line, err)
		}
	}
}

func handleEvent(ev protocol.Event) {
	switch ev.Type {
	case "update":
		stateMu.Lock()
		sites := append([]*siteState(nil), bindings[ev.Path]...)
		stateMu.Unlock()
		for _, s := range sites {
			if err := s.app.apply(ev.Value); err != nil {
				log.Printf("tweak: update %s rejected: %v (keeping previous value)", ev.Path, err)
			}
		}
	case "diag":
		log.Printf("tweak: server: %s", ev.Message)
	}
}

// openEvents starts the SSE reader. Events arrive on the returned channel;
// any terminal error (including server shutdown) is signalled on errCh.
func openEvents(ctx context.Context, client *http.Client, base, sid string) (<-chan protocol.Event, <-chan error) {
	evCh := make(chan protocol.Event, 64)
	errCh := make(chan error, 1)
	go func() {
		defer close(evCh)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/events?session="+sid, nil)
		if err != nil {
			errCh <- err
			return
		}
		req.Header.Set("Accept", "text/event-stream")
		resp, err := client.Do(req)
		if err != nil {
			errCh <- err
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			errCh <- fmt.Errorf("events: %s", resp.Status)
			return
		}
		r := bufio.NewReader(resp.Body)
		var data strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				errCh <- err
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case line == "":
				if data.Len() > 0 {
					var ev protocol.Event
					dec := json.NewDecoder(strings.NewReader(data.String()))
					dec.UseNumber()
					if err := dec.Decode(&ev); err == nil {
						evCh <- ev
					}
					data.Reset()
				}
			case strings.HasPrefix(line, "data:"):
				data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			default:
				// event: / comment lines — type travels inside the JSON.
			}
		}
	}()
	return evCh, errCh
}
