package worker

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"upseek/internal/queue"
)

func TestWriteVisualPointsBinaryFile(t *testing.T) {
	dir := t.TempDir()

	cases := []struct {
		name   string
		dim    int
		points []queue.VisualClusterPoint
	}{
		{name: "empty", dim: 3, points: []queue.VisualClusterPoint{}},
		{
			name: "single",
			dim:  3,
			points: []queue.VisualClusterPoint{
				{
					Vector:     []float32{0.25, -0.5, 0.75},
					FrameCount: 4,
					RepSec:     1.25,
					Intervals:  []queue.VisualInterval{{StartSec: 0.0, EndSec: 2.5}},
				},
			},
		},
		{
			name: "multiple",
			dim:  2,
			points: []queue.VisualClusterPoint{
				{
					Vector:     []float32{0.1, 0.2},
					FrameCount: 2,
					RepSec:     0.5,
					Intervals:  []queue.VisualInterval{{StartSec: 0.0, EndSec: 1.0}},
				},
				{
					Vector:     []float32{-0.3, 0.9},
					FrameCount: 5,
					RepSec:     10.2,
					Intervals:  []queue.VisualInterval{{StartSec: 9.0, EndSec: 12.0}},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(dir, tc.name+".bin")
			if err := queue.WriteVisualPointsFile(path, tc.points, tc.dim); err != nil {
				t.Fatalf("WriteVisualPointsFile: %v", err)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer f.Close()
			got, gotDim, err := queue.ReadVisualPoints(f, 1<<20)
			if err != nil {
				t.Fatalf("ReadVisualPoints: %v", err)
			}
			if gotDim != tc.dim {
				t.Fatalf("dim = %d, want %d", gotDim, tc.dim)
			}
			if !reflect.DeepEqual(got, tc.points) {
				t.Fatalf("round-trip mismatch:\ngot:  %#v\nwant: %#v", got, tc.points)
			}
		})
	}
}

func TestFormatVisualFunnelLogs(t *testing.T) {
	if got, want := formatStage1FoldLog(52410, 15799), "静帧折叠完成：解码 52410 帧，折叠 36611 静帧（69.9%），保留 15799 锚点帧"; got != want {
		t.Fatalf("stage1 log = %q, want %q", got, want)
	}
	if got, want := formatStage1FoldLog(0, 0), "静帧折叠完成：解码 0 帧，折叠 0 静帧（0.0%），保留 0 锚点帧"; got != want {
		t.Fatalf("stage1 empty log = %q, want %q", got, want)
	}
	if got, want := formatStage2ClusterLog(52410, 15799, 956, 18200*time.Millisecond), "聚簇完成：15799 锚点帧合并为 956 个代表帧（Stage-2 压缩 16.5×，总压缩 54.8×，耗时 18.20s）"; got != want {
		t.Fatalf("stage2 log = %q, want %q", got, want)
	}
}
