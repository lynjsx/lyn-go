package dev

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lynjsx/lyn-go/internal/source"
	"github.com/lynjsx/lyn-go/src/broadcast"
)

// HMRPayload is broadcast over SSE (`data: {...}\n\n`) and returned by JSON poll fallback on `/_lyn/hmr`.
type HMRPayload struct {
	Code    string             `json:"code"`
	CSS     string             `json:"css"`
	Changed []string           `json:"changed,omitempty"`
	Timing  map[string]float64 `json:"timing,omitempty"`
}

// HMRHub manages connected browser SSE clients and serves `/_lyn/hmr` (SSE push + JSON poll fallback).
type HMRHub struct {
	mu      sync.RWMutex
	current HMRPayload
	clients map[chan []byte]struct{}
}

// NewHMRHub creates an HMRHub with an initial fingerprint.
func NewHMRHub(codeHash, cssHash string) *HMRHub {
	return &HMRHub{
		current: HMRPayload{Code: codeHash, CSS: cssHash},
		clients: make(map[chan []byte]struct{}),
	}
}

// Broadcast updates the current fingerprint and pushes it to all connected SSE clients.
func (h *HMRHub) Broadcast(p HMRPayload) {
	data, _ := json.Marshal(p)
	h.mu.Lock()
	h.current = p
	for ch := range h.clients {
		select {
		case ch <- data:
		default:
			// Drop stale frame if client is slow, replace with newest
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- data:
			default:
			}
		}
	}
	h.mu.Unlock()
}

// Current returns the latest HMRPayload.
func (h *HMRHub) Current() HMRPayload {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.current
}

// ServeHTTP serves GET `/_lyn/hmr`: SSE push when `Accept: text/event-stream`, JSON snapshot otherwise.
func (h *HMRHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(h.Current())
		return
	}

	if _, ok := w.(http.Flusher); !ok {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(h.Current())
		return
	}

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan []byte, 4)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	initData, _ := json.Marshal(h.current)
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.clients, ch)
		h.mu.Unlock()
	}()

	out := broadcast.NewStreamWriter(w, 0)
	_, _ = fmt.Fprintf(out, "retry: 1000\ndata: %s\n\n", initData)
	if out.Flush() != nil {
		return
	}

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-ch:
			_, _ = fmt.Fprintf(out, "data: %s\n\n", msg)
		case <-ping.C:
			_, _ = fmt.Fprint(out, ": ping\n\n")
		}
		if out.Flush() != nil {
			return
		}
	}
}

// FingerprintFiles computes a stable 16-char SHA-256 fingerprint across matching files in dir.
func FingerprintFiles(dir string, exts []string) (string, map[string]time.Time) {
	mtimes := make(map[string]time.Time)
	var paths []string
	extSet := make(map[string]bool, len(exts))
	for _, e := range exts {
		extSet[e] = true
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		// Ignore generated *_lyn.go and lyn_app_gen.go so rebuilds don't self-trigger
		if source.IsGenerated(name) {
			return nil
		}
		if extSet[filepath.Ext(name)] && !strings.HasPrefix(name, ".") || name == "lyn.json" {
			paths = append(paths, p)
			if info, err := d.Info(); err == nil {
				mtimes[p] = info.ModTime()
			}
		}
		return nil
	})
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		rel, _ := filepath.Rel(dir, p)
		h.Write([]byte(rel))
		if b, err := os.ReadFile(p); err == nil {
			h.Write(b)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16], mtimes
}
