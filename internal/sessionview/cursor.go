package sessionview

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"sort"
	"time"

	"github.com/cnjack/jcode/internal/session"
)

// The cursor selects a position, never a file. Every page is intersected
// with current permissions. A new session ahead of the position cannot
// turn a prior page into a duplicate of this one.
type position struct {
	Time  time.Time `json:"t"`
	ID    string    `json:"i"`
	Scope string    `json:"q"`
}

func searchScope(c Caller, q Query) string {
	digest := sha256.Sum256([]byte(c.Project + "\x00" + c.SessionID + "\x00" + q.Text))
	tag := base64.RawURLEncoding.EncodeToString(digest[:12])
	if q.CaseSensitive {
		return tag + "s"
	}
	return tag
}
func nextPage(c Caller, q Query, last session.SessionMeta) string {
	data, err := json.Marshal(position{metaTime(last).UTC(), last.UUID, searchScope(c, q)})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(data)
}

func pageStart(c Caller, q Query, items []candidate, cursor string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	var pos position
	if len(cursor) > 1024 {
		return 0, invalidQuery("invalid cursor")
	}
	decoded, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || json.Unmarshal(decoded, &pos) != nil || pos.Scope != searchScope(c, q) || session.ValidateSessionID(pos.ID) != nil {
		return 0, invalidQuery("repeat the same search with its returned cursor")
	}
	return sort.Search(len(items), func(i int) bool {
		m := items[i].meta
		stamp := metaTime(m)
		return stamp.Before(pos.Time) || (stamp.Equal(pos.Time) && m.UUID > pos.ID)
	}), nil
}
