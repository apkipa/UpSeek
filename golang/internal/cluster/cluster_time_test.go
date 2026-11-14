package cluster

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

func TestClusterTimeProbe(t *testing.T) {
	dir := os.Getenv("UPSEEK_VEC_DIR")
	if dir == "" {
		t.Skip("UPSEEK_VEC_DIR not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.bin"))
	if len(files) == 0 {
		t.Fatalf("no vec files in %s", dir)
	}
	sort.Strings(files)
	var vecs [][]float32
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for off := 0; off+2048*4 <= len(raw); off += 2048 * 4 {
			v := make([]float32, 2048)
			for i := range v {
				v[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[off+i*4:]))
			}
			vecs = append(vecs, v)
		}
	}
	t.Logf("vectors=%d", len(vecs))
	start := time.Now()
	clusters := ClusterMedoidBall(vecs, 0.96)
	t.Logf("clusters=%d elapsed=%s", len(clusters), time.Since(start))
}
