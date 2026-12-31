package flow

import (
	"context"
	"crypto/sha256"
	"fmt"
	"regexp"
	"sync/atomic"
	"time"
)

// WaitSpec describes an entry boundary, before any user JS has run. A named
// receiver can only be selected on the automation itself, never by a script.
type WaitSpec struct {
	Kind           string `json:"kind"`
	Seconds        int    `json:"seconds,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
	Event          string `json:"event,omitempty"`
	Receiver       string `json:"receiver,omitempty"`
}

var waitName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,79}$`)

func (w WaitSpec) Timeout() time.Duration {
	if w.TimeoutSeconds == 0 {
		return 24 * time.Hour
	}
	return time.Duration(w.TimeoutSeconds) * time.Second
}

func (w WaitSpec) Validate() error {
	if w == (WaitSpec{}) {
		return nil
	}
	if w.TimeoutSeconds < 0 || w.TimeoutSeconds > 31*24*3600 {
		return fmt.Errorf("wait timeout must be within 31 days")
	}
	if w.Kind != "timer" && w.Seconds != 0 || w.Kind != "event" && w.Event != "" || w.Kind != "approval" && w.Receiver != "" {
		return fmt.Errorf("wait options do not match the selected kind")
	}
	switch w.Kind {
	case "approval":
		if w.Receiver != "" && !waitName.MatchString(w.Receiver) {
			return fmt.Errorf("invalid receiver name")
		}
	case "event":
		if !waitName.MatchString(w.Event) {
			return fmt.Errorf("an event name is required (letters, numbers, dots, underscores or dashes)")
		}
	case "timer":
		if w.Seconds <= 0 || w.Seconds >= int(w.Timeout()/time.Second) {
			return fmt.Errorf("timer must be positive and shorter than its timeout")
		}
	default:
		return fmt.Errorf("select approval, timer or event")
	}
	return nil
}

func (wf Workflow) Revision() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(string(wf.Scope)+"\x00"+wf.Path+"\x00"+wf.Source)))
}

type grantKey struct{}

// Grant is local to one admitted turn. Copying a context shares the same
// consumption bit across competing workflow_run calls and nested agents.
type Grant struct {
	completed atomic.Bool
	revision  string
	used      atomic.Bool
}

func NewGrant(revision string) *Grant { return &Grant{revision: revision} }
func WithGrant(ctx context.Context, g *Grant) context.Context {
	if g == nil {
		return ctx
	}
	return context.WithValue(ctx, grantKey{}, g)
}
func TurnGrant(ctx context.Context) *Grant {
	g, _ := ctx.Value(grantKey{}).(*Grant)
	return g
}
func (g *Grant) Matches(w Workflow) bool { return g != nil && g.revision == w.Revision() }
func (g *Grant) take(w Workflow) bool {
	return g.Matches(w) && g.used.CompareAndSwap(false, true)
}

func (g *Grant) Completed() bool { return g != nil && g.completed.Load() }
