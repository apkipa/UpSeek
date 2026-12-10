package db

import "strings"

// NormalizeTags folds an incoming tag list into the form that is stored in
// video_item.tags_json and indexed in the Elasticsearch meta document: trimmed, blanks
// dropped, and one entry per tag when two differ only by case (first spelling
// wins). Both writers go through here, so the archive list and the search index
// cannot disagree about what counts as the same tag.
func NormalizeTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		raw := strings.TrimSpace(tag)
		if raw == "" {
			continue
		}
		key := strings.ToLower(raw)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, raw)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
