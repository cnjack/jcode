package sessionview

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/cnjack/jcode/internal/session"
)

const maxExcerptRunes = 1600

type Excerpt struct {
	Citation   session.Citation `json:"citation"`
	Role       string           `json:"role"`
	Title      string           `json:"title"`
	Timestamp  string           `json:"timestamp"`
	Text       string           `json:"text"`
	Characters int              `json:"characters"`
	Previous   int              `json:"previous,omitempty"`
	Next       int              `json:"next,omitempty"`
}

// Preview projects only human-visible message text. Entry zero selects the
// latest such entry. The whole original message and its position contribute
// to the version even when only part of it is selected.
func (s *Service) Preview(ctx context.Context, c Caller, id string, entry, offset int) (Excerpt, error) {
	var out Excerpt
	if id == "" || entry < 0 || offset < 0 {
		return out, ErrSessionUnavailable
	}
	target, err := s.ResolveTarget(ctx, c, id)
	if err != nil {
		return out, err
	}
	defer func() { _ = target.File.Close() }()
	if info, err := target.File.Stat(); err != nil || info.Size() > maxScanFileBytes {
		return out, ErrSessionUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.TimeBudget)
	defer cancel()
	var selected session.Entry
	last := 0
	_, err = s.scanFile(ctx, target.File, scanOptions{}, func(n int, e session.Entry) bool {
		if ctx.Err() != nil {
			return false
		}
		role, text, ok := matchableText(e)
		if !ok || strings.TrimSpace(text) == "" {
			return true
		}
		if entry == 0 || entry == n {
			e.Images = nil
			e.OpaqueResponseItems = nil
			selected = e
			out = Excerpt{Title: target.Ref.Title, Role: role, Timestamp: e.Timestamp, Text: text, Previous: last, Citation: session.Citation{Session: id, Entry: n}}
		} else if entry < n {
			out.Next = n
			return false
		}
		last = n
		return true
	})
	if ctx.Err() != nil {
		return Excerpt{}, ctx.Err()
	}
	if err != nil || out.Citation.Entry == 0 {
		return Excerpt{}, ErrSessionUnavailable
	}
	raw, err := json.Marshal([]any{id, out.Citation.Entry, selected.Type, selected.Timestamp, out.Text})
	if err != nil {
		return Excerpt{}, err
	}
	sum := sha256.Sum256(raw)
	out.Citation.Version = hex.EncodeToString(sum[:])
	out.Characters = utf8.RuneCountInString(out.Text)
	if offset >= out.Characters {
		return Excerpt{}, ErrSessionUnavailable
	}
	out.Citation.Start = offset
	out.Citation.End = min(offset+maxExcerptRunes, out.Characters)
	out.Text = string([]rune(out.Text)[offset:out.Citation.End])
	return out, nil
}

// ResolveCitation is a fresh access and version check at delivery. A queued
// message cannot silently pick up edited text or an archived source.
func (s *Service) ResolveCitation(ctx context.Context, c Caller, ref session.Citation) (Excerpt, error) {
	if ref.Entry <= 0 || ref.Start < 0 || ref.End <= ref.Start || ref.End-ref.Start > maxExcerptRunes || len(ref.Version) != 64 {
		return Excerpt{}, ErrSessionUnavailable
	}
	x, err := s.Preview(ctx, c, ref.Session, ref.Entry, ref.Start)
	if err != nil || x.Citation.Version != ref.Version || ref.End > x.Citation.End {
		return Excerpt{}, ErrSessionUnavailable
	}
	x.Citation = ref
	x.Text = string([]rune(x.Text)[:ref.End-ref.Start])
	return x, nil
}
