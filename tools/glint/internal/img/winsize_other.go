//go:build !unix

package img

// CellAspect returns the default terminal cell height/width ratio.
func CellAspect() float64 { return 2.0 }
