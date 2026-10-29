package vector

import "math"

// Cluster is one representative frame group: the medoid index plus members.
type Cluster struct {
	Medoid  int
	Members []int
}

// ClusterMedoidBall implements the greedy merge from DESIGN_v2 §4.1: pairs of
// clusters are merged from highest medoid similarity down, and a merge is only
// accepted when every member stays within tau of the new medoid.
func ClusterMedoidBall(vecs [][]float32, tau float64) []Cluster {
	n := len(vecs)
	clusters := make([]Cluster, n)
	sim := make([][]float64, n)
	for i := 0; i < n; i++ {
		clusters[i] = Cluster{Medoid: i, Members: []int{i}}
		sim[i] = make([]float64, n)
	}
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			s := cosine(vecs[i], vecs[j])
			sim[i][j], sim[j][i] = s, s
		}
		sim[i][i] = 1
	}

	for {
		bestA, bestB := -1, -1
		bestSim := -2.0
		for a := 0; a < len(clusters); a++ {
			for b := a + 1; b < len(clusters); b++ {
				s := sim[clusters[a].Medoid][clusters[b].Medoid]
				if s > bestSim {
					medoid, ok := mergeMedoid(clusters[a], clusters[b], sim, tau)
					if ok {
						bestA, bestB, bestSim = a, b, s
						_ = medoid
					}
				}
			}
		}
		if bestA < 0 {
			return clusters
		}
		medoid, ok := mergeMedoid(clusters[bestA], clusters[bestB], sim, tau)
		if !ok {
			return clusters
		}
		merged := Cluster{Medoid: medoid, Members: append(append([]int{}, clusters[bestA].Members...), clusters[bestB].Members...)}
		clusters = append(clusters[:bestB], clusters[bestB+1:]...)
		clusters[bestA] = merged
	}
}

func mergeMedoid(a, b Cluster, sim [][]float64, tau float64) (int, bool) {
	sum := make([]float64, 0, len(a.Members)+len(b.Members))
	union := append(append([]int{}, a.Members...), b.Members...)
	best, bestSum := -1, -1.0
	for _, m := range union {
		total := 0.0
		for _, o := range union {
			total += sim[m][o]
		}
		sum = append(sum, total)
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

func cosine(a, b []float32) float64 {
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}

var _ = math.Sqrt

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
// tau, otherwise they start a new cluster. The first frame stays the medoid, so
// the Medoid-Ball invariant holds for every accepted member.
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
