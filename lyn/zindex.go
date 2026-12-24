package lyn

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// DefaultZLayers defines the semantic z-index stacking hierarchy shared between server SSR and browser JS.
var DefaultZLayers = map[string]int{
	"base":     0,
	"sticky":   100,
	"dropdown": 200,
	"overlay":  300,
	"drawer":   400,
	"modal":    500,
	"popover":  600,
	"toast":    700,
	"tooltip":  800,
}

// maxOpenZ is how many numbers of a layer can be open at once: as many as fit below the next one of the default layers.
// After that they begin again, so that neither they nor the memory they take grow for as long as the server runs.
const maxOpenZ = 99

var (
	zMu           sync.RWMutex
	zLayers       = cloneZMap(DefaultZLayers)
	zStacks       = map[string][]int{}
	zCustomLayers = false
	reValidZLayer = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)
)

func cloneZMap(m map[string]int) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ZIndexConfigure merges (or replaces when replace=true) named z-index layers.
func ZIndexConfigure(layers map[string]int, replace ...bool) error {
	doReplace := len(replace) > 0 && replace[0]
	zMu.Lock()
	defer zMu.Unlock()

	var base map[string]int
	if doReplace {
		base = make(map[string]int, len(layers))
	} else {
		base = cloneZMap(zLayers)
	}
	for name, val := range layers {
		clean := strings.ToLower(strings.TrimSpace(name))
		if clean == "" || !reValidZLayer.MatchString(clean) {
			return fmt.Errorf("invalid z-index layer name %q", name)
		}
		base[clean] = val
	}
	zLayers = base
	zCustomLayers = true
	return nil
}

// ZIndexLayers returns a copy of all configured z-index layers.
func ZIndexLayers() map[string]int {
	zMu.RLock()
	defer zMu.RUnlock()
	return cloneZMap(zLayers)
}

func resolveZLayerLocked(name string) (string, int) {
	if name == "" {
		name = "base"
	}
	key := strings.ToLower(strings.TrimSpace(name))
	val, ok := zLayers[key]
	if !ok {
		known := make([]string, 0, len(zLayers))
		for k := range zLayers {
			known = append(known, k)
		}
		sort.Strings(known)
		panic(fmt.Sprintf("unknown z-index layer %q (known layers: %s)", name, strings.Join(known, ", ")))
	}
	return key, val
}

// ZIndex returns the base z-index for a named UI layer ('base', 'sticky', 'dropdown', 'overlay',
// 'drawer', 'modal', 'popover', 'toast', 'tooltip') plus an optional offset.
// Compiles to __pe.go.zIndex(...) in browser expressions and handlers.
func ZIndex(layer string, offset ...int) int {
	zMu.RLock()
	defer zMu.RUnlock()
	_, base := resolveZLayerLocked(layer)
	if len(offset) > 0 {
		return base + offset[0]
	}
	return base
}

// ZIndexNext allocates and pushes the next top z-index for layer (default "modal"), e.g. for nested modals/drawers.
// Compiles to __pe.go.zIndexNext(...) in browser handlers.
func ZIndexNext(layer ...string) int {
	l := "modal"
	if len(layer) > 0 && layer[0] != "" {
		l = layer[0]
	}
	zMu.Lock()
	defer zMu.Unlock()
	key, base := resolveZLayerLocked(l)
	stack := zStacks[key]
	top := base
	for _, v := range stack {
		if v > top {
			top = v
		}
	}
	next := top + 1
	if len(stack) >= maxOpenZ || next > base+maxOpenZ {
		// On the server nothing gives the numbers back: they came from component bodies, one for each page view
		stack, next = nil, base+1
	}
	zStacks[key] = append(stack, next)
	return next
}

// ZIndexCurrent returns the current highest active z-index in layer (default "modal"), or its base value when empty.
// Compiles to __pe.go.zIndexCurrent(...) in browser expressions and handlers.
func ZIndexCurrent(layer ...string) int {
	l := "modal"
	if len(layer) > 0 && layer[0] != "" {
		l = layer[0]
	}
	zMu.RLock()
	defer zMu.RUnlock()
	key, base := resolveZLayerLocked(l)
	top := base
	for _, v := range zStacks[key] {
		if v > top {
			top = v
		}
	}
	return top
}

// ZIndexRelease releases a previously allocated z-index from layer's active stack (returns true if removed).
// Compiles to __pe.go.zIndexRelease(...) in browser handlers.
func ZIndexRelease(layer string, value int) bool {
	zMu.Lock()
	defer zMu.Unlock()
	key, _ := resolveZLayerLocked(layer)
	stack := zStacks[key]
	for i, v := range stack {
		if v == value {
			zStacks[key] = append(stack[:i], stack[i+1:]...)
			return true
		}
	}
	return false
}

// ZIndexStack returns a copy of the active allocated z-index stack for layer.
func ZIndexStack(layer string) []int {
	zMu.RLock()
	defer zMu.RUnlock()
	key, _ := resolveZLayerLocked(layer)
	s := zStacks[key]
	out := make([]int, len(s))
	copy(out, s)
	return out
}

// ZIndexCSSVars emits CSS custom properties for all configured layers (e.g. `:root{--z-base:0;--z-modal:500;...}`).
func ZIndexCSSVars(selector ...string) string {
	sel := ":root"
	if len(selector) > 0 && selector[0] != "" {
		sel = selector[0]
	}
	zMu.RLock()
	defer zMu.RUnlock()
	type pair struct {
		name string
		val  int
	}
	list := make([]pair, 0, len(zLayers))
	for k, v := range zLayers {
		list = append(list, pair{k, v})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].val != list[j].val {
			return list[i].val < list[j].val
		}
		return list[i].name < list[j].name
	})
	parts := make([]string, len(list))
	for i, p := range list {
		parts[i] = fmt.Sprintf("--z-%s:%d", p.name, p.val)
	}
	return sel + "{" + strings.Join(parts, ";") + "}"
}

// ZIndexReset restores the default z-index layers and clears all active stacks.
func ZIndexReset() {
	zMu.Lock()
	defer zMu.Unlock()
	zLayers = cloneZMap(DefaultZLayers)
	zStacks = map[string][]int{}
	zCustomLayers = false
}

// zIndexBootstrapJS returns a tiny JS seed when custom layers have been configured on the server,
// ensuring browser zIndex*() calls see the exact same custom layer map as server SSR.
func zIndexBootstrapJS() string {
	zMu.RLock()
	custom := zCustomLayers
	if !custom {
		zMu.RUnlock()
		return ""
	}
	layers := cloneZMap(zLayers)
	zMu.RUnlock()
	b, err := json.Marshal(layers)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("window.__lynZ=window.__lynZ||{layers:%s,stacks:{}};window.__lynZ.layers=%s;\n", string(b), string(b))
}
