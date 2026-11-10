// Command index-probe opens an existing Bleve index and prints what the pipeline
// wrote: document count, fields, and a few term lookups with their positions.
// It is a debugging tool, so it lives here instead of in the test binary where an
// environment-gated skip made it look like part of the suite.
package main

import (
	"context"
	"fmt"
	"os"

	"upseek/internal/search"
)

func main() {
	dir := os.Getenv("UPSEEK_PROBE_INDEX")
	if len(os.Args) > 1 {
		dir = os.Args[1]
	}
	if dir == "" {
		fmt.Fprintln(os.Stderr, "usage: index-probe <index-dir>   (or set UPSEEK_PROBE_INDEX)")
		os.Exit(2)
	}

	if err := probe(dir); err != nil {
		fmt.Fprintln(os.Stderr, "probe:", err)
		os.Exit(1)
	}
}

func probe(dir string) error {
	// bleve.Open takes a write lock on the directory, so the running server and
	// this tool cannot share one. The copy is made here rather than left to the
	// caller: snapshots are immutable, so a copy taken while the server writes
	// still opens.
	work, err := os.MkdirTemp("", "index-probe-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	if err := os.CopyFS(work, os.DirFS(dir)); err != nil {
		return fmt.Errorf("copy index: %w", err)
	}

	idx, err := search.OpenExisting(work)
	if err != nil {
		return fmt.Errorf("open: %w (pass the directory holding index_meta.json, e.g. <root>/subtitles_v1.bleve)", err)
	}
	defer func() { _ = idx.Close() }()

	adv, err := idx.Advanced()
	if err != nil {
		return fmt.Errorf("probe: %w", err)
	}
	reader, err := adv.Reader()
	if err != nil {
		return fmt.Errorf("probe: %w", err)
	}
	defer func() { _ = reader.Close() }()

	count, _ := reader.DocCount()
	fields, _ := reader.Fields()
	fmt.Printf("docs=%d fields=%v\n", count, fields)

	for _, tc := range []struct{ field, term string }{{"g1", "s"}, {"g3", "stu"}, {"g3", "tub"}} {
		tfr, err := reader.TermFieldReader(context.Background(), []byte(tc.term), tc.field, true, true, true)
		if err != nil {
			return fmt.Errorf("%s: %w", tc.term, err)
		}
		pre, _ := tfr.Next(nil)
		switch {
		case pre == nil:
			fmt.Printf("%s %q: missing\n", tc.field, tc.term)
		case len(pre.Vectors) > 0:
			fmt.Printf("%s %q: pos=%d\n", tc.field, tc.term, pre.Vectors[0].Pos)
		default:
			fmt.Printf("%s %q: present\n", tc.field, tc.term)
		}
		_ = tfr.Close()
	}
	return nil
}
