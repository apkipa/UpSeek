package cluster

import (
	"container/heap"
	"runtime"
	"sync"
	"sync/atomic"
)

const (
	// DefaultClusterTau is the default Medoid-Ball cosine threshold (DESIGN_v2 §4.1).
	DefaultClusterTau = 0.96
	// enableParallelInitialMatrix stays false until the DESIGN_v2 §4.1 large-n
	// benchmark is settled: keeping a single VISUAL worker single-threaded avoids
	// oversubscribing CPU cores when multiple pipeline tasks run concurrently,
	// while preserving the verified row-parallel fill behind a compile-time gate.
	enableParallelInitialMatrix = false
	// pruneSlack widens the exact 2*tau^2-1 bound slightly so that pairs just
	// below it survive when embeddings are only approximately unit norm.
	pruneSlack = 0.02
)

// Cluster is one representative frame group: the medoid index plus members.
type Cluster struct {
	Medoid  int
	Members []int
}

type activeCluster struct {
	Medoid  int
	Members []int
	Alive   bool
}

type mergePair struct {
	A, B int32
	Sim  float64
}

type mergeHeap []mergePair

func (h mergeHeap) Len() int { return len(h) }
func (h mergeHeap) Less(i, j int) bool {
	if h[i].Sim != h[j].Sim {
		return h[i].Sim > h[j].Sim
	}
	if h[i].A != h[j].A {
		return h[i].A < h[j].A
	}
	return h[i].B < h[j].B
}
func (h mergeHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *mergeHeap) Push(x any)   { *h = append(*h, x.(mergePair)) }
func (h *mergeHeap) Pop() any {
	old := *h
	n := len(old)
	p := old[n-1]
	*h = old[:n-1]
	return p
}

// ClusterMedoidBall implements the greedy merge from DESIGN_v2 §4.1: pairs of
// clusters are merged from highest medoid similarity down, and a merge is only
// accepted when every member stays within tau of the new medoid.
//
// This pass returns a maximal valid partition, not a minimum-cluster one. The
// exact minimum has no known polynomial algorithm: dropping the medoid
// constraint gives minimum dominating set, which is NP-hard on unit disk graphs
// (Clark, Colbourn & Johnson, doi:10.1016/0012-365X(90)90358-O) with only
// high-complexity PTASs, and high-dimensional unit-ball instances have ETH lower
// bounds (arXiv:2601.08425). Medoids dominate their members, so the minimum
// cluster count is at least the minimum dominating number; the converse does
// not hold because a dominating center need not be the union's argmax medoid,
// so those approximations do not carry over.
//
// The original implementation rescanned every cluster pair after each merge and
// recomputed the union medoid from the full union square. Here a max-heap keeps
// the candidate pairs, only pairs involving the merged cluster are reinserted,
// and each live member carries its current similarity sum so a merge costs
// O(|A||B|) instead of O((|A|+|B|)^2). An invalid pair is discarded: while both
// clusters stay unchanged it can never become valid.
func ClusterMedoidBall(vecs [][]float32, tau float64) []Cluster {
	n := len(vecs)
	if n == 0 {
		return nil
	}
	sim := make([][]float64, n)
	for i := 0; i < n; i++ {
		sim[i] = make([]float64, n)
		sim[i][i] = 1
	}
	// The initial pair matrix dominates the run once merging is cheap. Each
	// cell is independent, and a row only writes its upper triangle plus the
	// mirrored lower cell, so row workers never touch the same index. The
	// parallel branch is deliberately short-circuited for now.
	if n < 64 || !enableParallelInitialMatrix {
		for i := 0; i < n; i++ {
			for j := i + 1; j < n; j++ {
				s := cosine(vecs[i], vecs[j])
				sim[i][j], sim[j][i] = s, s
			}
		}
	} else {
		workers := runtime.GOMAXPROCS(0)
		if workers > n {
			workers = n
		}
		var next int64 = -1
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for {
					i := int(atomic.AddInt64(&next, 1))
					if i >= n {
						return
					}
					for j := i + 1; j < n; j++ {
						s := cosine(vecs[i], vecs[j])
						sim[i][j], sim[j][i] = s, s
					}
				}
			}()
		}
		wg.Wait()
	}

	clusters := make([]activeCluster, n, 2*n-1)
	sums := make([]float64, n)
	for i := 0; i < n; i++ {
		clusters[i] = activeCluster{Medoid: i, Members: []int{i}, Alive: true}
		sums[i] = 1
	}

	// A merge needs the new medoid within tau of both old medoids. On the unit
	// sphere that forces cos(mA,mB) >= cos(2*acos(tau)) = 2*tau^2-1. The slack
	// keeps pairs just below the bound when embeddings are only approximately
	// unit norm; lower pairs cannot become valid unless one endpoint merges, at
	// which point a new pair is inserted.
	minSim := 2*tau*tau - 1 - pruneSlack
	count := 0
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if sim[i][j] >= minSim {
				count++
			}
		}
	}
	pairs := make(mergeHeap, 0, count)
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if s := sim[i][j]; s >= minSim {
				pairs = append(pairs, mergePair{A: int32(i), B: int32(j), Sim: s})
			}
		}
	}
	heap.Init(&pairs)

	add := make([]float64, 0, n)
	for pairs.Len() > 0 {
		p := heap.Pop(&pairs).(mergePair)
		a, b := int(p.A), int(p.B)
		if !clusters[a].Alive || !clusters[b].Alive {
			continue
		}
		var medoid int
		var ok bool
		add, medoid, ok = mergeClusterPair(a, b, clusters, sums, sim, tau, add)
		if !ok {
			continue
		}

		ca, cb := clusters[a], clusters[b]
		for i, x := range ca.Members {
			sums[x] += add[i]
		}
		base := len(ca.Members)
		for j, y := range cb.Members {
			sums[y] += add[base+j]
		}
		members := make([]int, 0, len(ca.Members)+len(cb.Members))
		members = append(members, ca.Members...)
		members = append(members, cb.Members...)
		clusters[a].Alive = false
		clusters[a].Members = nil
		clusters[b].Alive = false
		clusters[b].Members = nil
		clusters = append(clusters, activeCluster{Medoid: medoid, Members: members, Alive: true})
		u := len(clusters) - 1
		for c := 0; c < u; c++ {
			if !clusters[c].Alive {
				continue
			}
			s := sim[medoid][clusters[c].Medoid]
			if s >= minSim {
				heap.Push(&pairs, mergePair{A: int32(u), B: int32(c), Sim: s})
			}
		}
	}

	out := make([]Cluster, 0, n)
	for i := range clusters {
		if clusters[i].Alive {
			out = append(out, Cluster{Medoid: clusters[i].Medoid, Members: clusters[i].Members})
		}
	}
	return out
}

// mergeClusterPair returns the union medoid and the per-member cross-cluster
// similarity sums. The caller commits the sums only when the merge is accepted.
func mergeClusterPair(a, b int, clusters []activeCluster, sums []float64, sim [][]float64, tau float64, add []float64) ([]float64, int, bool) {
	ca, cb := clusters[a], clusters[b]
	total := len(ca.Members) + len(cb.Members)
	if cap(add) < total {
		add = make([]float64, total)
	} else {
		add = add[:total]
		for i := range add {
			add[i] = 0
		}
	}
	for i, x := range ca.Members {
		for j, y := range cb.Members {
			v := sim[x][y]
			add[i] += v
			add[len(ca.Members)+j] += v
		}
	}

	best, bestSum := -1, -1.0
	for i, x := range ca.Members {
		if s := sums[x] + add[i]; s > bestSum {
			best, bestSum = x, s
		}
	}
	base := len(ca.Members)
	for j, y := range cb.Members {
		if s := sums[y] + add[base+j]; s > bestSum {
			best, bestSum = y, s
		}
	}
	for _, x := range ca.Members {
		if sim[x][best] < tau {
			return add, 0, false
		}
	}
	for _, y := range cb.Members {
		if sim[y][best] < tau {
			return add, 0, false
		}
	}
	return add, best, true
}

func cosine(a, b []float32) float64 {
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}

// IncrementalThreshold is the n above which the TODO in DESIGN_v2 §4.1 would
// switch to an incremental scheme. The scheme is not part of the contract yet,
// so the code below is gated off (see enableIncrementalClustering).
const IncrementalThreshold = 2000

// enableIncrementalClustering stays false until the §4.1 TODO is resolved. The
// specified Medoid-Ball merge therefore runs for every n; the incremental path
// is kept behind this gate instead of being deleted or silently enabled.
const enableIncrementalClustering = false

// ClusterVectors runs the specified Medoid-Ball merge. The >2000 branch is a
// gated implementation of the design TODO, not the default behavior.
func ClusterVectors(vecs [][]float32, tau float64) []Cluster {
	if enableIncrementalClustering && len(vecs) > IncrementalThreshold {
		return clusterIncremental(vecs, tau)
	}
	return ClusterMedoidBall(vecs, tau)
}

// clusterIncremental is the gated concrete scheme for the §4.1 TODO: frames
// arrive in time order and join the most similar cluster whose medoid is within
// tau, otherwise they start a new cluster. The first frame stays the medoid in
// this scheme, which is not a requirement of online Medoid-Ball clustering: a
// correct online version may change the medoid when members or clusters merge.
func clusterIncremental(vecs [][]float32, tau float64) []Cluster {
	clusters := make([]Cluster, 0, len(vecs)/4+1)
	medoids := make([][]float32, 0, len(vecs)/4+1)
	for i, v := range vecs {
		best, bestSim := -1, -1.0
		for c := range clusters {
			sc := cosine(v, medoids[c])
			if sc > bestSim {
				best, bestSim = c, sc
			}
		}
		if best >= 0 && bestSim >= tau {
			clusters[best].Members = append(clusters[best].Members, i)
			continue
		}
		clusters = append(clusters, Cluster{Medoid: i, Members: []int{i}})
		medoids = append(medoids, v)
	}
	return clusters
}
