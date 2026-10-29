package vector

import "testing"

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
