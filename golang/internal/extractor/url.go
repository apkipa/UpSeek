package extractor

import "fmt"

// RenderURL builds the exact-second jump link from stored metadata, mirroring
// each Extractor's Render without loading an extractor instance (§2.2).
func RenderURL(platform, externalID string, pageNo int, sourceURL string, sec int) string {
	switch platform {
	case "bilibili":
		if externalID != "" {
			if pageNo < 1 {
				pageNo = 1
			}
			return fmt.Sprintf("https://www.bilibili.com/video/%s?p=%d&t=%d", externalID, pageNo, sec)
		}
	case "youtube":
		if externalID != "" {
			return fmt.Sprintf("https://www.youtube.com/watch?v=%s&t=%ds", externalID, sec)
		}
	}
	return sourceURL
}
