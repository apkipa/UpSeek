package search

import (
	"context"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// memIndex is an in-memory IndexStore used by unit tests to exercise Service
// recall, metadata filtering, and IDF smoothing without an external ES server.
type memIndex struct {
	mu       sync.RWMutex
	metaDocs map[uint64]memMetaDoc
	subDocs  map[string]memSubDoc
}

type memMetaDoc struct {
	videoID uint64
	parts   []string
	meta    Meta
}

type memSubDoc struct {
	videoID uint64
	track   string
	normSeq string
	meta    Meta
}

func newMemIndex() *memIndex {
	return &memIndex{
		metaDocs: make(map[uint64]memMetaDoc),
		subDocs:  make(map[string]memSubDoc),
	}
}

func (m *memIndex) EnsureIndices(context.Context) error { return nil }
func (m *memIndex) Ping(context.Context) error          { return nil }

func (m *memIndex) UpsertMeta(_ context.Context, videoID uint64, parts []string, meta Meta) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := make([]string, len(parts))
	copy(cp, parts)
	m.metaDocs[videoID] = memMetaDoc{videoID: videoID, parts: cp, meta: meta}
	return nil
}

func (m *memIndex) BatchUpdateSubtitles(_ context.Context, videoID uint64, docs []Doc, removeTracks []string, meta Meta) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, doc := range docs {
		m.subDocs[DocumentID(doc.VideoItemID, doc.Track)] = memSubDoc{
			videoID: doc.VideoItemID,
			track:   doc.Track,
			normSeq: doc.NormSeq,
			meta:    meta,
		}
	}
	for _, track := range removeTracks {
		delete(m.subDocs, DocumentID(videoID, track))
	}
	return nil
}

func (m *memIndex) DeleteVideo(_ context.Context, videoID uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.metaDocs, videoID)
	delete(m.subDocs, DocumentID(videoID, "cc"))
	delete(m.subDocs, DocumentID(videoID, "asr"))
	return nil
}

func (m *memIndex) DeleteSubtitleDocs(_ context.Context, videoID uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.subDocs, DocumentID(videoID, "cc"))
	delete(m.subDocs, DocumentID(videoID, "asr"))
	return nil
}

func (m *memIndex) SubtitleTrackExists(_ context.Context, videoID uint64, track string) (bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.subDocs[DocumentID(videoID, track)]
	return ok, nil
}

func (m *memIndex) RecallSubtitles(_ context.Context, terms []string, limit int, f Filters) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if f.VideoItemID != nil {
		var ids []string
		for _, t := range []string{"cc", "asr"} {
			if f.Track != "" && f.Track != t {
				continue
			}
			id := DocumentID(*f.VideoItemID, t)
			if _, ok := m.subDocs[id]; ok {
				ids = append(ids, id)
			}
		}
		return ids, nil
	}
	type scored struct {
		id    string
		score int
	}
	var hits []scored
	for id, doc := range m.subDocs {
		if !matchFilters(doc.meta, doc.track, f, true) {
			continue
		}
		sc := 0
		for _, t := range terms {
			if t != "" && strings.Contains(doc.normSeq, t) {
				sc++
			}
		}
		if sc > 0 {
			hits = append(hits, scored{id: id, score: sc})
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].id < hits[j].id
	})
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.id
	}
	return out, nil
}

func (m *memIndex) RecallMeta(_ context.Context, terms []string, limit int, f Filters) ([]uint64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []uint64
	for vid, doc := range m.metaDocs {
		if !matchFilters(doc.meta, "", f, false) {
			continue
		}
		allMatch := true
		for _, t := range terms {
			if t == "" {
				continue
			}
			found := false
			for _, p := range doc.parts {
				if strings.Contains(p, t) {
					found = true
					break
				}
			}
			if !found {
				allMatch = false
				break
			}
		}
		if allMatch {
			out = append(out, vid)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *memIndex) BuildIDF(_ context.Context, _ []string) IDFFunc {
	m.mu.RLock()
	defer m.mu.RUnlock()
	total := len(m.subDocs)
	seqs := make([]string, 0, total)
	for _, d := range m.subDocs {
		seqs = append(seqs, d.normSeq)
	}
	return func(gram string, n int) float64 {
		if n < 1 || n > 3 {
			return 0
		}
		df := 0
		for _, seq := range seqs {
			if strings.Contains(seq, gram) {
				df++
			}
		}
		return math.Log(1 + float64(total+1)/(float64(df)+1))
	}
}

func (m *memIndex) MetaCount(context.Context) (int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return int64(len(m.metaDocs)), nil
}

func (m *memIndex) SubtitleCount(context.Context) (int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return int64(len(m.subDocs)), nil
}

func (m *memIndex) ListMetaIDs(_ context.Context, limit int) ([]string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ids := make([]string, 0, len(m.metaDocs))
	for vid := range m.metaDocs {
		ids = append(ids, strconv.FormatUint(vid, 10))
	}
	sort.Strings(ids)
	if limit > 0 && len(ids) > limit {
		ids = ids[:limit]
	}
	return ids, nil
}

func (m *memIndex) DeleteMetaID(_ context.Context, docID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if vid, err := strconv.ParseUint(docID, 10, 64); err == nil {
		delete(m.metaDocs, vid)
	}
	return nil
}

func matchFilters(meta Meta, track string, f Filters, includeTrack bool) bool {
	if includeTrack && f.Track != "" && f.Track != track {
		return false
	}
	if f.Platform != "" && f.Platform != meta.Platform {
		return false
	}
	if f.CreatorID != nil && *f.CreatorID != meta.CreatorID {
		return false
	}
	if f.FromUnix != nil && meta.PubTS < *f.FromUnix {
		return false
	}
	if f.ToUnix != nil && meta.PubTS > *f.ToUnix {
		return false
	}
	return true
}
