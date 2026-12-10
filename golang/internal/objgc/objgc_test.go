package objgc

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeResult int64

func (f fakeResult) LastInsertId() (int64, error) { return 0, nil }
func (f fakeResult) RowsAffected() (int64, error) { return int64(f), nil }

type recordingExec struct {
	queries      []string
	args         [][]any
	rowsAffected int64
}

func (r *recordingExec) ExecContext(_ context.Context, query string, args ...any) (sql.Result, error) {
	r.queries = append(r.queries, query)
	r.args = append(r.args, args)
	return fakeResult(r.rowsAffected), nil
}

func TestUniqueSortedCanonicalOrderAndNoopGuards(t *testing.T) {
	got := uniqueSorted([]string{"videos/2/b.webp", "", "  ", "videos/1/a.webp", "videos/2/b.webp"})
	want := []string{"videos/1/a.webp", "videos/2/b.webp"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("uniqueSorted = %v, want %v", got, want)
	}

	rec := &recordingExec{rowsAffected: 1}
	ctx := context.Background()
	if err := RetireReplaced(ctx, rec, RetireGrace, "", "videos/1/a.webp"); err != nil {
		t.Fatal(err)
	}
	if err := RetireReplaced(ctx, rec, RetireGrace, "videos/1/a.webp", "videos/1/a.webp"); err != nil {
		t.Fatal(err)
	}
	if len(rec.queries) != 0 {
		t.Fatalf("expected noop RetireReplaced when empty or unchanged, got %d queries", len(rec.queries))
	}

	if err := Stage(ctx, rec, StageGrace, "videos/2/cover.webp", "videos/1/video.m4s"); err != nil {
		t.Fatal(err)
	}
	if len(rec.args) != 2 || rec.args[0][0] != "videos/1/video.m4s" || rec.args[1][0] != "videos/2/cover.webp" {
		t.Fatalf("Stage did not acquire PKs in sorted order: %#v", rec.args)
	}

	// ExtendStaged must use UPDATE-only SQL (never INSERT).
	rec.queries = nil
	rec.args = nil
	if err := ExtendStaged(ctx, rec, StageGrace, "uploads/abc.mp4"); err != nil {
		t.Fatal(err)
	}
	if len(rec.queries) != 1 || !strings.HasPrefix(rec.queries[0], "UPDATE obj_gc_queue ") {
		t.Fatalf("ExtendStaged must be UPDATE-only, got %q", rec.queries)
	}

	// DisarmStaged succeeds when RowsAffected == 1 and returns ErrNotStaged when 0.
	if err := DisarmStaged(ctx, rec, "uploads/abc.mp4"); err != nil {
		t.Fatalf("DisarmStaged(1 row): %v", err)
	}
	rec.rowsAffected = 0
	if err := DisarmStaged(ctx, rec, "uploads/reaped.mp4"); !errors.Is(err, ErrNotStaged) {
		t.Fatalf("DisarmStaged(0 rows) = %v, want ErrNotStaged", err)
	}

	rec.queries = nil
	rec.args = nil
	if err := EnqueuePrefix(ctx, rec, 0, "videos/42"); err != nil {
		t.Fatal(err)
	}
	if len(rec.args) != 1 || rec.args[0][0] != "videos/42/" {
		t.Fatalf("EnqueuePrefix did not normalize trailing slash: %#v", rec.args)
	}

	if StageGrace <= 24*time.Hour {
		t.Fatalf("StageGrace (%s) must exceed 24h stale-task ceiling", StageGrace)
	}
	if CancelGrace <= 30*time.Minute {
		t.Fatalf("CancelGrace (%s) must exceed 30m HTTP media transfer timeout", CancelGrace)
	}
}
