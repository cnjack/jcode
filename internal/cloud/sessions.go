// sessions.go mirrors the local session index (~/.jcode/sessions/session.json)
// to the cloud: one full upsert at startup, then an upsert whenever the index
// file changes (detected by mtime polling — deliberately no fsnotify). The
// upsert response carries each session's last_seq, which seeds the event
// pump's per-session seq allocator (续号).
package cloud

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/session"
)

// collectSessions builds the upsert list from the local session index.
// Status is "running" only for sessions the local web layer marked running;
// everything else reports "idle". Meta is the SessionMeta JSON, sealed into
// an E2E envelope when the CEK cipher is active (plaintext otherwise — the
// server stores it opaquely either way). LastActivityAt remains plaintext so
// cloud clients can order sessions without decrypting metadata.
func (c *Connector) collectSessions() ([]SessionUpsert, error) {
	listFn := c.cfg.ListSessionsFn
	if listFn == nil {
		listFn = session.ListAllSessions
	}
	all, err := listFn()
	if err != nil {
		return nil, err
	}
	upserts := make([]SessionUpsert, 0, len(all))
	for project, metas := range all {
		for _, m := range metas {
			if m.UUID == "" {
				continue
			}
			// Only sessions with an explicit sync opt-in are reported. The
			// request is a full replacement snapshot, so disabling sync or
			// deleting locally also removes the cloud mirror and its event log.
			if !c.syncEnabled(m.UUID) {
				continue
			}
			status := "idle"
			if m.Status == "running" {
				status = "running"
			}
			// The index key is authoritative. Older index rows may predate the
			// redundant Project field; populate it so the unchanged Cloud client can
			// still distinguish ssh:// and docker:// conversations from local ones.
			m.Project = project
			metaJSON, err := json.Marshal(m)
			if err != nil {
				continue
			}
			upserts = append(upserts, SessionUpsert{
				SessionID:      m.UUID,
				Status:         status,
				Meta:           c.sealUplink(metaJSON),
				LastActivityAt: sessionLastActivityAt(m),
			})
		}
	}
	return upserts, nil
}

// sessionLastActivityAt returns the persisted activity instant in canonical UTC
// form. UpdatedAt describes the latest real turn; StartTime is the activity
// time for sessions that have not completed a turn yet.
func sessionLastActivityAt(m session.SessionMeta) string {
	if ts, ok := parseActivityTime(m.UpdatedAt); ok {
		return ts.UTC().Format(time.RFC3339)
	}
	if ts, ok := parseActivityTime(m.StartTime); ok {
		return ts.UTC().Format(time.RFC3339)
	}
	return ""
}

func parseActivityTime(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	ts, err := time.Parse(time.RFC3339, value)
	return ts, err == nil
}

// syncSessions performs one upsert round and seeds the seq allocator from the
// server's last_seq answers. The M12 capabilities mirror rides the same
// request (top-level `capabilities` field), sealed like the session meta when
// the CEK cipher is active. Capabilities collection is best-effort: a failure
// there must not fail the session sync.
func (c *Connector) syncSessions(ctx context.Context) error {
	// Sequence allocation and history projection must observe one stable cloud
	// cursor. Live events hold the read side; the sync round takes the write
	// side and first flushes anything that was already allocated.
	c.historySyncMu.Lock()
	defer c.historySyncMu.Unlock()
	c.batcherMu.Lock()
	batcher := c.eventBatcher
	c.batcherMu.Unlock()
	if batcher != nil {
		batcher.flushAllLocked(ctx)
	}

	upserts, err := c.collectSessions()
	if err != nil {
		return err
	}
	var capsJSON json.RawMessage
	if caps := c.collectCapabilities(ctx); caps != nil {
		if data, err := json.Marshal(caps); err == nil {
			capsJSON = c.sealUplink(data)
		}
	}
	resp, err := c.client.UpsertSessions(ctx, c.token, upserts, capsJSON)
	if err != nil {
		return err
	}
	byID := make(map[string]SessionUpsert, len(upserts))
	for _, upsert := range upserts {
		byID[upsert.SessionID] = upsert
	}
	for _, s := range resp.Sessions {
		lastSeq := s.LastSeq
		upsert, known := byID[s.SessionID]
		// Never snapshot a conversation while a run is writing it, or while a
		// failed live upload remains queued. The next index/sync-store tick will
		// retry once the transcript is stable.
		// Before the event pump starts there is no concurrent local stream, so a
		// stale persisted "running" bit from an earlier crash must not suppress
		// recovery forever. During normal operation only an idle session is safe.
		canBackfill := known && (batcher == nil || upsert.Status == "idle")
		if batcher != nil && batcher.hasPending(s.SessionID) {
			canBackfill = false
		}
		if canBackfill {
			projectedLastSeq, backfillErr := c.backfillSessionHistory(ctx, s.SessionID, lastSeq)
			if backfillErr != nil {
				c.logf("history backfill for session %s skipped: %v", s.SessionID, backfillErr)
			} else {
				lastSeq = projectedLastSeq
			}
		}
		c.seq.Seed(s.SessionID, lastSeq)
	}
	c.logf("session index synced (%d sessions)", len(upserts))
	return nil
}

func (c *Connector) sessionKeyGen() int {
	if cipher := c.cipherSnapshot(); cipher != nil && !c.cfg.CipherDisabled {
		return cipher.KeyGen()
	}
	return 0
}

// sessionSyncLoop re-upserts whenever the session index file's mtime changes.
// It also watches the M19 sync store (~/.jcode/cloud-sessions.json): toggling
// a session's sync switch does not touch the session index, so without this
// an opt-in would only surface on the next index write — with it the freshly
// enabled session's metadata is upserted within one poll interval.
func (c *Connector) sessionSyncLoop(ctx context.Context, syncedGen int) {
	pathFn := c.cfg.IndexPathFn
	if pathFn == nil {
		pathFn = config.SessionsIndexPath
	}
	path, err := pathFn()
	if err != nil {
		c.logf("session index path unavailable, index sync disabled: %v", err)
		return
	}

	// Baseline: Run already did the initial full upsert, so only react to
	// changes after this point.
	lastMod := time.Time{}
	if fi, err := os.Stat(path); err == nil {
		lastMod = fi.ModTime()
	}

	// Sync-store watch baseline (empty when the gate failed to load — nothing
	// syncs anyway, so there is nothing to react to).
	syncPath := ""
	var syncMod time.Time
	var syncSize int64 = -1
	if store := c.syncGate(); store != nil {
		syncPath = store.Path()
		if fi, err := os.Stat(syncPath); err == nil {
			syncMod, syncSize = fi.ModTime(), fi.Size()
		}
	}

	ticker := time.NewTicker(c.indexPollInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// Revocation advances the CEK without touching the session index.
			// Republish metadata and capabilities even for an idle device.
			gen := c.sessionKeyGen()
			changed := gen != syncedGen
			if fi, err := os.Stat(path); err == nil {
				if !fi.ModTime().Equal(lastMod) {
					lastMod = fi.ModTime()
					changed = true
				}
			}
			// index may not exist yet: not an error, just no change.
			if syncPath != "" {
				if fi, err := os.Stat(syncPath); err == nil {
					if !fi.ModTime().Equal(syncMod) || fi.Size() != syncSize {
						syncMod, syncSize = fi.ModTime(), fi.Size()
						changed = true
					}
				}
			}
			if !changed {
				continue
			}
			if err := c.syncSessions(ctx); err != nil {
				if ctx.Err() == nil {
					c.logf("session upsert failed: %v", err)
				}
				continue
			}
			syncedGen = gen
		}
	}
}
