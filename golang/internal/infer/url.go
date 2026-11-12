package infer

import (
	"net/url"
	"strings"
)

// OpenAIBaseURL normalizes an OpenAI-compatible root URL: a bare origin
// (http://host:port or http://host:port/) defaults to /v1, whereas any explicit
// path prefix (/v1, /compatible-mode/v1, /api/v3, /api/paas/v4) is kept as-is
// with trailing slashes stripped.
func OpenAIBaseURL(endpoint string) string {
	base := strings.TrimRight(endpoint, "/")
	u, err := url.Parse(base)
	if err == nil && u.Scheme != "" && u.Host != "" && u.Path == "" {
		return base + "/v1"
	}
	return base
}
