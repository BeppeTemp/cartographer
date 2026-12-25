package mcpserver

// apiSearchHit is a search hit as the Atlas route returns it: the tool's
// searchHit without content_hash, which the route never asks for (with_hash).
// TestAPISearchHit_IsSearchHitWithoutContentHash pins the two together.
type apiSearchHit struct {
	ID       string  `json:"id"`
	KB       string  `json:"kb,omitempty"`
	Score    float64 `json:"score"`
	Title    string  `json:"title,omitempty"`
	Snippet  string  `json:"snippet,omitempty"`
	Archived bool    `json:"archived,omitempty"`
	Type     string  `json:"type,omitempty"`
	Status   string  `json:"status,omitempty"`
	Partial  bool    `json:"partial,omitempty"`
	Read     string  `json:"read,omitempty"`
	Bytes    int64   `json:"bytes"`
}

// apiSearchResult is the body of GET /kbs/{kb}/search, which is the search
// tool's result relayed as it is (the tool builds a map). It exists to type the
// route: TestAPIRoutes_BodiesDecodeIntoTheirResponseType fails when the tool
// writes a key this type lacks.
type apiSearchResult struct {
	Query            string         `json:"query"`
	Mode             string         `json:"mode"`
	Count            int            `json:"count"`
	Results          []apiSearchHit `json:"results"`
	ExpandedTo       []string       `json:"expanded_to,omitempty"`
	Related          []relatedHit   `json:"related,omitempty"`
	ArchivedFallback bool           `json:"archived_fallback,omitempty"`
	OrFallback       bool           `json:"or_fallback,omitempty"`
	Note             string         `json:"note,omitempty"`
	Truncated        bool           `json:"truncated,omitempty"`
	TotalAtLeast     int            `json:"total_at_least,omitempty"`
}
