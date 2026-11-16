package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"upseek/internal/queue"
)

func TestWriteVisualPointsJSON(t *testing.T) {
	dir := t.TempDir()

	cases := []struct {
		name   string
		points []queue.VisualClusterPoint
	}{
		{name: "empty", points: []queue.VisualClusterPoint{}},
		{
			name: "single",
			points: []queue.VisualClusterPoint{
				{
					ID:         "pt-1",
					Vector:     []float32{0.25, -0.5, 0.75},
					FrameCount: 4,
					RepSec:     1.25,
					Intervals:  []queue.VisualInterval{{StartSec: 0.0, EndSec: 2.5}},
				},
			},
		},
		{
			name: "multiple",
			points: []queue.VisualClusterPoint{
				{
					ID:         "pt-1",
					Vector:     []float32{0.1, 0.2},
					FrameCount: 2,
					RepSec:     0.5,
					Intervals:  []queue.VisualInterval{{StartSec: 0.0, EndSec: 1.0}},
				},
				{
					ID:         "pt-2",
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
			path := filepath.Join(dir, tc.name+".json")
			if err := writeVisualPointsJSON(path, tc.points); err != nil {
				t.Fatalf("writeVisualPointsJSON: %v", err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			var got []queue.VisualClusterPoint
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("Unmarshal(%s): %v", string(raw), err)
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
