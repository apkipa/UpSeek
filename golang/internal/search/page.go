package search

// VideosPerPage and MaxPages fix §5.3 pagination: every page carries exactly 20
// videos and pages past 50 are empty regardless of the cached list length.
const (
	VideosPerPage = 20
	MaxPages      = 50
)

// pageBounds maps a page number onto the cached grouped list. A zero-length
// window means "no such page", which the handlers render as an empty result.
func pageBounds(total, page int) (int, int) {
	if page < 1 || page > MaxPages {
		return 0, 0
	}
	start := (page - 1) * VideosPerPage
	if start >= total {
		return 0, 0
	}
	end := start + VideosPerPage
	if end > total {
		end = total
	}
	return start, end
}
