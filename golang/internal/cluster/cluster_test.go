package cluster

import (
	"math"
	"math/rand"
	"reflect"
	"sort"
	"testing"
)

func TestClusterMedoidBallMergesNearDuplicates(t *testing.T) {
	vecs := [][]float32{
		{1, 0, 0},
		{0.999, 0.04, 0},
		{0, 1, 0},
	}
	clusters := ClusterMedoidBall(vecs, 0.96)
	if len(clusters) != 2 {
		t.Fatalf("clusters=%d %+v", len(clusters), clusters)
	}
	sizes := map[int]int{}
	for _, c := range clusters {
		sizes[len(c.Members)]++
	}
	if sizes[2] != 1 || sizes[1] != 1 {
		t.Fatalf("unexpected sizes %v", sizes)
	}
}

func TestClusterMedoidBallKeepsOrthogonal(t *testing.T) {
	vecs := [][]float32{{1, 0}, {0, 1}, {-1, 0}}
	if got := ClusterMedoidBall(vecs, 0.96); len(got) != 3 {
		t.Fatalf("clusters=%d", len(got))
	}
}

func TestClusterMedoidInvariant(t *testing.T) {
	vecs := [][]float32{
		{1, 0, 0},
		{0.98, 0.198, 0},
		{0.97, 0.24, 0},
	}
	clusters := ClusterMedoidBall(vecs, 0.96)
	for _, c := range clusters {
		for _, m := range c.Members {
			if sim := cosine(vecs[m], vecs[c.Medoid]); sim < 0.96 {
				t.Fatalf("member %d below tau: %.4f", m, sim)
			}
		}
	}
}

func TestClusterMedoidBallMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for trial := 0; trial < 3; trial++ {
		vecs := make([][]float32, 80)
		for i := range vecs {
			v := make([]float32, 8)
			var norm float64
			for j := range v {
				x := rng.NormFloat64()
				v[j] = float32(x)
				norm += x * x
			}
			norm = math.Sqrt(norm)
			for j := range v {
				v[j] = float32(float64(v[j]) / norm)
			}
			vecs[i] = v
		}
		got := canonicalClusters(ClusterMedoidBall(vecs, 0.75))
		want := canonicalClusters(clusterReference(vecs, 0.75))
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("trial %d: optimized cluster partition differs from reference; got=%v want=%v", trial, got, want)
		}
	}
}

func canonicalClusters(clusters []Cluster) []Cluster {
	out := make([]Cluster, len(clusters))
	for i, c := range clusters {
		members := append([]int(nil), c.Members...)
		sort.Ints(members)
		out[i] = Cluster{Medoid: c.Medoid, Members: members}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Members[0] < out[j].Members[0] })
	return out
}

func clusterReference(vecs [][]float32, tau float64) []Cluster {
	n := len(vecs)
	clusters := make([]Cluster, n)
	sim := make([][]float64, n)
	for i := 0; i < n; i++ {
		clusters[i] = Cluster{Medoid: i, Members: []int{i}}
		sim[i] = make([]float64, n)
		sim[i][i] = 1
	}
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			s := cosine(vecs[i], vecs[j])
			sim[i][j], sim[j][i] = s, s
		}
	}
	for {
		bestA, bestB := -1, -1
		bestSim := -2.0
		for a := 0; a < len(clusters); a++ {
			for b := a + 1; b < len(clusters); b++ {
				s := sim[clusters[a].Medoid][clusters[b].Medoid]
				if s <= bestSim {
					continue
				}
				if _, ok := referenceMerge(clusters[a], clusters[b], sim, tau); ok {
					bestA, bestB, bestSim = a, b, s
				}
			}
		}
		if bestA < 0 {
			return clusters
		}
		medoid, ok := referenceMerge(clusters[bestA], clusters[bestB], sim, tau)
		if !ok {
			return clusters
		}
		merged := Cluster{Medoid: medoid, Members: append(append([]int{}, clusters[bestA].Members...), clusters[bestB].Members...)}
		clusters = append(clusters[:bestB], clusters[bestB+1:]...)
		clusters[bestA] = merged
	}
}

func referenceMerge(a, b Cluster, sim [][]float64, tau float64) (int, bool) {
	union := append(append([]int{}, a.Members...), b.Members...)
	best, bestSum := -1, -1.0
	for _, m := range union {
		total := 0.0
		for _, o := range union {
			total += sim[m][o]
		}
		if total > bestSum {
			best, bestSum = m, total
		}
	}
	for _, m := range union {
		if sim[m][best] < tau {
			return 0, false
		}
	}
	return best, true
}

func TestIncrementalClusteringKeepsBall(t *testing.T) {
	e1 := []float32{1, 0, 0}
	e2 := []float32{0, 1, 0}
	near1 := []float32{0.99, 0.1, 0}
	vecs := [][]float32{e1, near1, e2, e1, e2}
	clusters := clusterIncremental(vecs, 0.96)
	if len(clusters) != 2 {
		t.Fatalf("clusters = %d, want 2", len(clusters))
	}
	for _, c := range clusters {
		for _, m := range c.Members {
			if dot := cosine(vecs[m], vecs[c.Medoid]); dot < 0.96 {
				t.Fatalf("member %d outside ball: %.3f", m, dot)
			}
		}
	}
}

func TestComputeSimMatrixMatchesPureGo(t *testing.T) {
	rng := rand.New(rand.NewSource(19))
	if got := computeSimMatrix(nil); got != nil {
		t.Fatalf("nil input returned %v, want nil", got)
	}
	for _, tc := range []struct{ n, d int }{
		{1, 0},
		{1, 7},
		{5, 13},
		{70, 64},
		{70, 129},
		{70, 2048},
	} {
		vecs := make([][]float32, tc.n)
		for i := range vecs {
			v := make([]float32, tc.d)
			var norm float64
			for j := range v {
				x := rng.NormFloat64()
				v[j] = float32(x)
				norm += x * x
			}
			if norm > 0 {
				inv := float32(1.0 / math.Sqrt(norm))
				for j := range v {
					v[j] *= inv
				}
			}
			vecs[i] = v
		}
		got := computeSimMatrix(vecs)
		want := computeSimMatrixPureGo(vecs)
		if len(got) != tc.n*tc.n || len(want) != tc.n*tc.n {
			t.Fatalf("n=%d d=%d len mismatch %d vs %d", tc.n, tc.d, len(got), len(want))
		}
		for i := 0; i < tc.n; i++ {
			for j := 0; j < tc.n; j++ {
				diff := math.Abs(float64(got[i*tc.n+j] - want[i*tc.n+j]))
				if diff > 1e-4 {
					t.Fatalf("n=%d d=%d (%d,%d): got=%v want=%v diff=%g", tc.n, tc.d, i, j, got[i*tc.n+j], want[i*tc.n+j], diff)
				}
				if got[i*tc.n+j] != got[j*tc.n+i] {
					t.Fatalf("n=%d d=%d asymmetric at (%d,%d): %v vs %v", tc.n, tc.d, i, j, got[i*tc.n+j], got[j*tc.n+i])
				}
			}
		}
	}
}

func TestClusterMedoidBallConcertLikeMatchesReference(t *testing.T) {
	rng := rand.New(rand.NewSource(99))
	const n = 90
	const d = 128
	base := make([]float32, d)
	var bNorm float64
	for j := 0; j < d; j++ {
		x := rng.NormFloat64()
		base[j] = float32(x)
		bNorm += x * x
	}
	invB := float32(1.0 / math.Sqrt(bNorm))
	for j := range base {
		base[j] *= invB
	}

	vecs := make([][]float32, n)
	for i := 0; i < n; i++ {
		v := make([]float32, d)
		var norm float64
		for j := 0; j < d; j++ {
			// Concentrated around one stage vector so many pairs fall in [0.85, 0.99]
			x := float64(base[j]) + 0.19*rng.NormFloat64()/math.Sqrt(d)
			v[j] = float32(x)
			norm += x * x
		}
		inv := float32(1.0 / math.Sqrt(norm))
		for j := range v {
			v[j] *= inv
		}
		vecs[i] = v
	}

	got := canonicalClusters(ClusterMedoidBall(vecs, DefaultClusterTau))
	want := canonicalClusters(clusterReference(vecs, DefaultClusterTau))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("concert-like partition differs from reference;\ngot =%v\nwant=%v", got, want)
	}
}
