//go:build !amd64 || !cgo

package cluster

// computeSimMatrix falls back to the single-threaded cache-blocked pure Go
// kernel on non-amd64 platforms or !cgo builds.
func computeSimMatrix(vecs [][]float32) []float32 {
	return computeSimMatrixPureGo(vecs)
}
