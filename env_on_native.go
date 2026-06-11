//go:build tweak && !js

package tweak

import (
	"os"
	"strings"
)

// buildTimeMs reports the mtime of the running executable. `go build` and
// `go run` both rewrite the output binary, so this is a faithful "when was
// this code compiled" signal without any ldflags ceremony.
func buildTimeMs() int64 {
	exe, err := os.Executable()
	if err != nil {
		return 0
	}
	fi, err := os.Stat(exe)
	if err != nil {
		return 0
	}
	return fi.ModTime().UnixMilli()
}

func platformServerURL() string {
	if v := strings.TrimRight(os.Getenv("TWEAK_SERVER"), "/"); v != "" {
		return v
	}
	return "http://localhost:7333"
}
