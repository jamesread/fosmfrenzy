package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"runtime"
	"time"
)

// buildInfo identifies the running binary for the log: there is no
// version number, so the file's hash and build time tell builds apart
// (e.g. which features a past session had).
func buildInfo() map[string]any {
	info := map[string]any{"go": runtime.Version()}
	exe, err := os.Executable()
	if err != nil {
		info["err"] = err.Error()
		return info
	}
	info["exe"] = exe
	if st, err := os.Stat(exe); err == nil {
		info["built"] = st.ModTime().UTC().Format(time.RFC3339)
		info["bytes"] = st.Size()
	}
	if f, err := os.Open(exe); err == nil {
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err == nil {
			info["sha256"] = hex.EncodeToString(h.Sum(nil))[:16]
		}
	}
	return info
}
