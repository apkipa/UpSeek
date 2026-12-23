package cluster

import "container/heap"

const (
	// DefaultClusterTau is the default Medoid-Ball cosine threshold (DESIGN_v2 §4.1).
	DefaultClusterTau = 0.96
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
	Medoid   int
	Members  []int
	AlivePos int
}

type mergePair struct {
	A, B int32
	Sim  float32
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

// ClusterMedoidBall implements the strictly single-threaded greedy merge from
// DESIGN_v2 §4.1: pairs of clusters are merged from highest medoid similarity
// down, and a merge is only accepted when every member stays within tau of the
// new medoid.
//
// Initial singletons only merge with similarity >= tau (while alive they remain
// size 1), and newly formed cluster pairs are pre-checked via canPossiblyMerge
// before heap insertion, avoiding tens of millions of dead pairs on long
// homogeneous videos without altering the partition.
func ClusterMedoidBall(vecs [][]float32, tau float64) []Cluster {
	n := len(vecs)
	if n == 0 {
		return nil
	}
	sim := computeSimMatrix(vecs)

	clusters := make([]activeCluster, n, 2*n-1)
	alive := make([]int, n)
	sums := make([]float64, n)
	for i := 0; i < n; i++ {
		clusters[i] = activeCluster{Medoid: i, Members: []int{i}, AlivePos: i}
		alive[i] = i
		sums[i] = 1
	}
	removeAlive := func(id int) {
		pos := clusters[id].AlivePos
		last := alive[len(alive)-1]
		alive[pos] = last
		clusters[last].AlivePos = pos
		alive = alive[:len(alive)-1]
		clusters[id].AlivePos = -1
		clusters[id].Members = nil
	}

	// Singletons never grow in-place while alive, so an initial pair (i, j)
	// can merge iff sim[i, j] >= tau. Post-merge pairs use the wider 2*tau^2-1
	// triangle bound plus canPossiblyMerge.
	minSim := 2*tau*tau - 1 - pruneSlack
	count := 0
	for i := 0; i < n; i++ {
		row := sim[i*n : (i+1)*n]
		for j := i + 1; j < n; j++ {
			if float64(row[j]) >= tau {
				count++
			}
		}
	}
	pairs := make(mergeHeap, 0, count)
	for i := 0; i < n; i++ {
		row := sim[i*n : (i+1)*n]
		for j := i + 1; j < n; j++ {
			if s := row[j]; float64(s) >= tau {
				pairs = append(pairs, mergePair{A: int32(i), B: int32(j), Sim: s})
			}
		}
	}
	heap.Init(&pairs)

	add := make([]float64, 0, n)
	for pairs.Len() > 0 {
		p := heap.Pop(&pairs).(mergePair)
		a, b := int(p.A), int(p.B)
		if clusters[a].AlivePos < 0 || clusters[b].AlivePos < 0 {
			continue
		}
		var medoid int
		var ok bool
		add, medoid, ok = mergeClusterPair(a, b, clusters, sums, sim, n, tau, add)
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
		removeAlive(a)
		removeAlive(b)

		u := len(clusters)
		rowMed := sim[medoid*n : (medoid+1)*n]
		for _, c := range alive {
			s := rowMed[clusters[c].Medoid]
			if float64(s) >= minSim && canPossiblyMerge(members, medoid, clusters[c].Members, clusters[c].Medoid, sim, n, tau) {
				heap.Push(&pairs, mergePair{A: int32(u), B: int32(c), Sim: s})
			}
		}
		clusters = append(clusters, activeCluster{Medoid: medoid, Members: members, AlivePos: len(alive)})
		alive = append(alive, u)
	}

	out := make([]Cluster, 0, len(alive))
	for i := range clusters {
		if clusters[i].AlivePos >= 0 {
			out = append(out, Cluster{Medoid: clusters[i].Medoid, Members: clusters[i].Members})
		}
	}
	return out
}

// flattenVectors copies vecs into a contiguous n*d row-major float32 buffer.
//
// TODO: defensively L2-normalize non-unit rows (e.g. |norm^2 - 1| > 1e-4) here
// if an openai_compat embedding provider returns unnormalized vectors, since
// both the dot-product matrix V*V^T and the 2*tau^2-1 pruning bound assume unit norm.
func flattenVectors(vecs [][]float32) ([]float32, int) {
	n := len(vecs)
	d := len(vecs[0])
	if d == 0 {
		return nil, 0
	}
	flat := make([]float32, n*d)
	for i := 0; i < n; i++ {
		copy(flat[i*d:(i+1)*d], vecs[i])
	}
	return flat, d
}

// computeSimMatrixPureGo computes the symmetric float32 dot-product matrix on a
// single thread via 64x64 cache tiling and 4x4 register blocking.
func computeSimMatrixPureGo(vecs [][]float32) []float32 {
	n := len(vecs)
	if n == 0 {
		return nil
	}
	flat, d := flattenVectors(vecs)
	sim := make([]float32, n*n)
	for i := 0; i < n; i++ {
		sim[i*n+i] = 1
	}
	if d == 0 {
		return sim
	}

	const block = 64
	for bi := 0; bi < n; bi += block {
		iEnd := min(n, bi+block)
		for bj := bi; bj < n; bj += block {
			jEnd := min(n, bj+block)
			if bi == bj {
				for i := bi; i < iEnd; i++ {
					ri := flat[i*d : (i+1)*d]
					for j := i + 1; j < jEnd; j++ {
						s := dotFloat32(ri, flat[j*d:(j+1)*d])
						sim[i*n+j] = s
						sim[j*n+i] = s
					}
				}
				continue
			}
			i := bi
			for ; i+3 < iEnd; i += 4 {
				r0 := flat[(i+0)*d : (i+1)*d]
				r1 := flat[(i+1)*d : (i+2)*d]
				r2 := flat[(i+2)*d : (i+3)*d]
				r3 := flat[(i+3)*d : (i+4)*d]
				j := bj
				for ; j+3 < jEnd; j += 4 {
					c0 := flat[(j+0)*d : (j+1)*d]
					c1 := flat[(j+1)*d : (j+2)*d]
					c2 := flat[(j+2)*d : (j+3)*d]
					c3 := flat[(j+3)*d : (j+4)*d]
					var s00, s01, s02, s03 float32
					var s10, s11, s12, s13 float32
					var s20, s21, s22, s23 float32
					var s30, s31, s32, s33 float32
					for k := 0; k < d; k++ {
						a0, a1, a2, a3 := r0[k], r1[k], r2[k], r3[k]
						b0, b1, b2, b3 := c0[k], c1[k], c2[k], c3[k]
						s00 += a0 * b0
						s01 += a0 * b1
						s02 += a0 * b2
						s03 += a0 * b3
						s10 += a1 * b0
						s11 += a1 * b1
						s12 += a1 * b2
						s13 += a1 * b3
						s20 += a2 * b0
						s21 += a2 * b1
						s22 += a2 * b2
						s23 += a2 * b3
						s30 += a3 * b0
						s31 += a3 * b1
						s32 += a3 * b2
						s33 += a3 * b3
					}
					sim[(i+0)*n+(j+0)] = s00
					sim[(i+0)*n+(j+1)] = s01
					sim[(i+0)*n+(j+2)] = s02
					sim[(i+0)*n+(j+3)] = s03
					sim[(i+1)*n+(j+0)] = s10
					sim[(i+1)*n+(j+1)] = s11
					sim[(i+1)*n+(j+2)] = s12
					sim[(i+1)*n+(j+3)] = s13
					sim[(i+2)*n+(j+0)] = s20
					sim[(i+2)*n+(j+1)] = s21
					sim[(i+2)*n+(j+2)] = s22
					sim[(i+2)*n+(j+3)] = s23
					sim[(i+3)*n+(j+0)] = s30
					sim[(i+3)*n+(j+1)] = s31
					sim[(i+3)*n+(j+2)] = s32
					sim[(i+3)*n+(j+3)] = s33
				}
				for ; j < jEnd; j++ {
					cj := flat[j*d : (j+1)*d]
					sim[(i+0)*n+j] = dotFloat32(r0, cj)
					sim[(i+1)*n+j] = dotFloat32(r1, cj)
					sim[(i+2)*n+j] = dotFloat32(r2, cj)
					sim[(i+3)*n+j] = dotFloat32(r3, cj)
				}
			}
			for ; i < iEnd; i++ {
				ri := flat[i*d : (i+1)*d]
				for j := bj; j < jEnd; j++ {
					sim[i*n+j] = dotFloat32(ri, flat[j*d:(j+1)*d])
				}
			}
		}
	}
	for bi := 0; bi < n; bi += block {
		iEnd := min(n, bi+block)
		for bj := bi + block; bj < n; bj += block {
			jEnd := min(n, bj+block)
			for i := bi; i < iEnd; i++ {
				for j := bj; j < jEnd; j++ {
					sim[j*n+i] = sim[i*n+j]
				}
			}
		}
	}
	return sim
}

func dotFloat32(a, b []float32) float32 {
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+3 < len(a); i += 4 {
		s0 += a[i+0] * b[i+0]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	s := (s0 + s1) + (s2 + s3)
	for ; i < len(a); i++ {
		s += a[i] * b[i]
	}
	return s
}

// canPossiblyMerge checks a necessary condition for merging clusters A and B:
// any valid union medoid m* must lie within tau of both old medoids, so if
// m* comes from A then sim[medB, m*] >= tau, else sim[medA, m*] >= tau.
func canPossiblyMerge(memA []int, medA int, memB []int, medB int, sim []float32, n int, tau float64) bool {
	rowMedB := sim[medB*n : (medB+1)*n]
	for _, x := range memA {
		if float64(rowMedB[x]) >= tau {
			return true
		}
	}
	rowMedA := sim[medA*n : (medA+1)*n]
	for _, y := range memB {
		if float64(rowMedA[y]) >= tau {
			return true
		}
	}
	return false
}

// mergeClusterPair returns the union medoid and the per-member cross-cluster
// similarity sums. The caller commits the sums only when the merge is accepted.
func mergeClusterPair(a, b int, clusters []activeCluster, sums []float64, sim []float32, n int, tau float64, add []float64) ([]float64, int, bool) {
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
	base := len(ca.Members)
	for i, x := range ca.Members {
		rowX := sim[x*n : (x+1)*n]
		var sumX float64
		for j, y := range cb.Members {
			v := float64(rowX[y])
			sumX += v
			add[base+j] += v
		}
		add[i] = sumX
	}

	best, bestSum := -1, -1.0
	for i, x := range ca.Members {
		if s := sums[x] + add[i]; s > bestSum {
			best, bestSum = x, s
		}
	}
	for j, y := range cb.Members {
		if s := sums[y] + add[base+j]; s > bestSum {
			best, bestSum = y, s
		}
	}
	rowBest := sim[best*n : (best+1)*n]
	for _, x := range ca.Members {
		if float64(rowBest[x]) < tau {
			return add, 0, false
		}
	}
	for _, y := range cb.Members {
		if float64(rowBest[y]) < tau {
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
