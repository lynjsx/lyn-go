package ui

import "github.com/lyn-framework/lyn-go/lyn"

// Semantic Z-Index manager aliases mirroring phpeir's Lyn\Ui\ZIndex.

func ZIndexConfigure(layers map[string]int, replace ...bool) error {
	return lyn.ZIndexConfigure(layers, replace...)
}
func ZIndexLayers() map[string]int               { return lyn.ZIndexLayers() }
func ZIndex(layer string, offset ...int) int     { return lyn.ZIndex(layer, offset...) }
func ZIndexNext(layer ...string) int             { return lyn.ZIndexNext(layer...) }
func ZIndexCurrent(layer ...string) int          { return lyn.ZIndexCurrent(layer...) }
func ZIndexRelease(layer string, value int) bool { return lyn.ZIndexRelease(layer, value) }
func ZIndexStack(layer string) []int             { return lyn.ZIndexStack(layer) }
func ZIndexCSSVars(selector ...string) string    { return lyn.ZIndexCSSVars(selector...) }
func ZIndexReset()                               { lyn.ZIndexReset() }
