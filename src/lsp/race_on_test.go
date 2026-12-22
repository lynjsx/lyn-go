//go:build race

package lsp

// raceEnabled: go/types runs many times slower under the race detector.
const raceEnabled = true
