package session

// Citation identifies an immutable excerpt. Entry is a parsed 1-based
// transcript ordinal, Start and End are half-open Unicode character offsets.
// A reference grants no access and never embeds the source body.
type Citation struct {
	Session string `json:"session"`
	Entry   int    `json:"entry"`
	Start   int    `json:"start"`
	End     int    `json:"end"`
	Version string `json:"version"`
	Branch  bool   `json:"branch,omitempty"` // Explicit branch origin, never an access grant.
}
