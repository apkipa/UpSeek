package search

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/analysis"
	"github.com/blevesearch/bleve/v2/mapping"
	"github.com/blevesearch/bleve/v2/registry"
	indexapi "github.com/blevesearch/bleve_index_api"
)

// runeAnalyzer adapts the tokenizer to Bleve's Analyzer interface.
type runeAnalyzer struct{ tok analysis.Tokenizer }

func (a *runeAnalyzer) Analyze(input []byte) analysis.TokenStream {
	return a.tok.Tokenize(input)
}

// RuneNGramTokenizer emits one token per codepoint offset so Bleve stores the
// absolute position of every n-gram. The built-in NgramFilter copies the parent
// token's position instead, which collapses every n-gram of the field to one.
type RuneNGramTokenizer struct{ N int }

func (t *RuneNGramTokenizer) Tokenize(input []byte) analysis.TokenStream {
	runes := bytes.Runes(input)
	stream := make(analysis.TokenStream, 0, len(runes))
	runStart := 0
	for idx, r := range runes {
		if r == 0 {
			runStart = idx + 1
			continue
		}
		if idx-runStart+1 >= t.N {
			start := idx + 1 - t.N
			stream = append(stream, &analysis.Token{
				Term:     []byte(string(runes[start : idx+1])),
				Start:    start,
				End:      idx + 1,
				Position: start + 1,
				Type:     analysis.Ideographic,
			})
		}
	}
	return stream
}

var analyzersOnce sync.Once

// registerAnalyzers installs rune1..rune3 in Bleve's process-global registry.
// It runs on open rather than from init because a stored index resolves its
// recorded analyzer names during Open: whatever opens an index has to have
// registered them first.
func registerAnalyzers() {
	analyzersOnce.Do(func() {
		for n := 1; n <= 3; n++ {
			nn := n
			_ = registry.RegisterTokenizer(fmt.Sprintf("rune_ngram_%d", nn),
				func(_ map[string]interface{}, _ *registry.Cache) (analysis.Tokenizer, error) {
					return &RuneNGramTokenizer{N: nn}, nil
				})
			_ = registry.RegisterAnalyzer(fmt.Sprintf("rune%d", nn),
				func(_ map[string]interface{}, cache *registry.Cache) (analysis.Analyzer, error) {
					tok, err := cache.TokenizerNamed(fmt.Sprintf("rune_ngram_%d", nn))
					if err != nil {
						return nil, err
					}
					return &runeAnalyzer{tok: tok}, nil
				})
		}
	})
}

func buildMapping() *mapping.IndexMappingImpl {
	im := bleve.NewIndexMapping()
	im.ScoringModel = indexapi.BM25Scoring

	kw := bleve.NewKeywordFieldMapping()
	kw.Store = false
	kw.IncludeInAll = false
	// A keyword value is one term per document, so positions are dead weight.
	kw.IncludeTermVectors = false

	num := bleve.NewNumericFieldMapping()
	num.Store = false
	num.IncludeInAll = false

	dm := bleve.NewDocumentMapping()
	dm.AddFieldMappingsAt("track", kw)
	dm.AddFieldMappingsAt("platform", kw)
	dm.AddFieldMappingsAt("creator_id", num)
	dm.AddFieldMappingsAt("pub_ts", num)

	// Shared BM25 coarse-recall & DF fields (no term vectors stored for long transcripts).
	for n := 1; n <= 3; n++ {
		f := bleve.NewTextFieldMapping()
		f.Analyzer = fmt.Sprintf("rune%d", n)
		f.Store = false
		f.IncludeTermVectors = false
		f.IncludeInAll = false
		f.DocValues = false
		dm.AddFieldMappingsAt(fmt.Sprintf("g%d", n), f)
	}
	// Positional 2/3-gram fields populated exclusively on short {id}:meta documents
	// so RecallMetaFiltered can run exact contiguous substring PhraseQuery.
	for n := 2; n <= 3; n++ {
		mf := bleve.NewTextFieldMapping()
		mf.Analyzer = fmt.Sprintf("rune%d", n)
		mf.Store = false
		mf.IncludeTermVectors = true
		mf.IncludeInAll = false
		mf.DocValues = false
		dm.AddFieldMappingsAt(fmt.Sprintf("mg%d", n), mf)
	}
	im.DefaultMapping = dm
	return im
}

// OpenIndex opens (or creates) subtitles_v{version}.bleve and drops stale
// version directories, per DESIGN_v2 §6.2.
func OpenIndex(root string, version int) (bleve.Index, error) {
	registerAnalyzers()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	name := fmt.Sprintf("subtitles_v%d.bleve", version)
	path := filepath.Join(root, name)

	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "subtitles_v") && e.Name() != name {
			if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
				return nil, err
			}
		}
	}

	if _, err := os.Stat(path); err == nil {
		return bleve.Open(path)
	}
	return bleve.New(path, buildMapping())
}

// OpenExisting opens an index that was already built, without touching the
// mapping. Tools use it instead of bleve.Open so they cannot open an index whose
// analyzer names (rune1..rune3) are not registered yet.
func OpenExisting(dir string) (bleve.Index, error) {
	registerAnalyzers()
	return bleve.Open(dir)
}

// Meta carries the filter dimensions stored next to the n-grams.
type Meta struct {
	CreatorID uint64
	Platform  string
	PubTS     int64
}

// Upsert writes one track document. Field names match §6.2's table; each g{n}
// receives the whole normalized sequence and the per-field analyzer produces
// the n-grams at their absolute codepoint positions.
func Upsert(index bleve.Index, doc Doc, meta Meta) error {
	return index.Index(DocumentID(doc.VideoItemID, doc.Track), docFields(doc, meta))
}

// UpsertMeta writes the recall-only document for one video. Title, part title
// and each tag are separate values of the same field: Bleve advances the
// position between values, so a phrase never matches across them and no
// separator rune is needed.
func UpsertMeta(index bleve.Index, videoID uint64, parts []string, meta Meta) error {
	return index.Index(DocumentID(videoID, MetaTrack), map[string]interface{}{
		"track":      MetaTrack,
		"platform":   meta.Platform,
		"creator_id": float64(meta.CreatorID),
		"pub_ts":     float64(meta.PubTS),
		"g1":         parts,
		"g2":         parts,
		"g3":         parts,
		"mg2":        parts,
		"mg3":        parts,
	})
}

func docFields(doc Doc, meta Meta) map[string]interface{} {
	return map[string]interface{}{
		"track":      doc.Track,
		"platform":   meta.Platform,
		"creator_id": float64(meta.CreatorID),
		"pub_ts":     float64(meta.PubTS),
		"g1":         doc.NormSeq,
		"g2":         doc.NormSeq,
		"g3":         doc.NormSeq,
	}
}

// BatchUpdate applies the whole video's track documents and removals in one
// Bleve batch, so INDEX never exposes a half-updated pair (§3.3).
func BatchUpdate(index bleve.Index, videoID uint64, docs []Doc, removeTracks []string, meta Meta) error {
	b := index.NewBatch()
	for _, doc := range docs {
		// A failed Index leaves the batch one document short while the batch
		// itself would still commit, so the error has to stop the update here.
		if err := b.Index(DocumentID(doc.VideoItemID, doc.Track), docFields(doc, meta)); err != nil {
			return fmt.Errorf("batch index %s: %w", DocumentID(doc.VideoItemID, doc.Track), err)
		}
	}
	for _, track := range removeTracks {
		b.Delete(DocumentID(videoID, track))
	}
	if b.Size() == 0 {
		return nil
	}
	return index.Batch(b)
}

// MetaTrack marks the recall-only document holding one video's title text.
// It shares the g1/g2/g3 n-gram fields with the subtitle tracks, so the same
// positional tokenizer serves both.
const MetaTrack = "meta"

func DocumentID(videoID uint64, track string) string {
	return fmt.Sprintf("%d:%s", videoID, track)
}

func Remove(index bleve.Index, videoID uint64, track string) error {
	return index.Delete(DocumentID(videoID, track))
}
