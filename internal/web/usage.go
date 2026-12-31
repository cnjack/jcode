package web

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/cnjack/jcode/internal/config"
	"github.com/cnjack/jcode/internal/session"
	"github.com/cnjack/jcode/internal/usage"
)

// usageHeatmapDays is the fixed lookback for the activity heatmap and streak
// computation, independent of the (smaller) totals window.
const usageHeatmapDays = 365

// handleUsageStats returns aggregated global usage statistics. The ?days=N
// query (default 30, capped at the heatmap window) scopes the totals,
// per-model/project breakdowns and the daily trend; the heatmap and streaks
// always span the full lookback so they read consistently across range toggles.
func (s *Server) handleUsageStats(w http.ResponseWriter, r *http.Request) {
	days := 30
	if v := r.URL.Query().Get("days"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= usageHeatmapDays {
			days = n
		}
	}

	today := usage.Today()
	now := time.Now()
	heatSince := now.AddDate(0, 0, -(usageHeatmapDays - 1)).Format("2006-01-02")
	windowSince := now.AddDate(0, 0, -(days - 1)).Format("2006-01-02")

	store := s.usageStore
	if store == nil {
		store = usage.Default()
	}
	events, err := store.Load(heatSince)
	if err != nil {
		config.Logger().Printf("[usage] load failed: %v", err)
		events = nil
	}
	full := usage.Aggregate(events, today) // heatmap + streaks over the full window

	windowEvents := make([]usage.Event, 0, len(events))
	for _, ev := range events {
		if ev.Date >= windowSince {
			windowEvents = append(windowEvents, ev)
		}
	}
	win := usage.Aggregate(windowEvents, today) // totals scoped to the selected range

	resp := map[string]any{
		"range_days": days,
		"spending":   usage.Summarize(windowEvents),
		"totals": map[string]any{
			"total_tokens":       win.Totals.Total,
			"prompt_tokens":      win.Totals.Prompt,
			"completion_tokens":  win.Totals.Completion,
			"cached_tokens":      win.Totals.Cached,
			"reasoning_tokens":   win.Totals.Reasoning,
			"cache_write_tokens": win.Totals.CacheWrite,
			"calls":              win.Totals.Calls,
			"turns":              win.Totals.Turns,
			"sessions":           countSessions(windowSince),
		},
		"active_days":     win.ActiveDays,
		"current_streak":  full.CurrentStreak,
		"longest_streak":  full.LongestStreak,
		"most_used_model": win.MostUsedModel,
		"cache_hit_rate":  win.CacheHitRate,
		"cache_supported": win.CacheSupported,
		"heatmap":         full.Trend(),
		"daily_trend":     win.Trend(),
		"by_model":        win.ByModel,
		"by_project":      win.ByProject,
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleSessionBudget never activates an engine. In particular an old
// browser tab cannot change the limit for a newly foregrounded task.
func (s *Server) handleSessionBudget(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	eng := s.resolveEngine(id)
	if eng == nil || id == "" || eng.recUUID() != id {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session is not active"})
		return
	}
	eng.emu.Lock()
	rec := eng.recorder
	eng.emu.Unlock()
	ledger := rec.UsageLedgerFor(id)
	if ledger == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "session changed"})
		return
	}
	if r.Method == http.MethodPatch {
		var input struct {
			Limit *int64 `json:"limit"`
		}
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		d.DisallowUnknownFields()
		if err := d.Decode(&input); err != nil || d.Decode(new(any)) != io.EOF || input.Limit == nil || *input.Limit < 0 || *input.Limit > 1<<53-1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expected a non-negative integer token limit"})
			return
		}
		if err := ledger.SetLimit(*input.Limit); err != nil {
			config.Logger().Printf("[usage] save session limit: %v", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save session limit"})
			return
		}
	}
	summary := ledger.Snapshot()
	if r.URL.Query().Get("detail") != "1" {
		summary.Recent = nil
	}
	writeJSON(w, http.StatusOK, summary)
}

// handleTaskStats returns per-task statistics. For the ACTIVE task (the current
// recorder's session) it returns a live context-window breakdown plus the live
// cache hit rate. For any other (historical) task it returns a token rollup +
// aggregate hit rate derived from the event log, with is_active=false and no
// breakdown (tool-schema sizes weren't persisted, so a breakdown isn't
// meaningful after the fact).
func (s *Server) handleTaskStats(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	resp := map[string]any{"uuid": id}
	// Only the expanded context panel requests this replay. Ordinary stats
	// polls should not parse a long session, or receive prompt text.
	if r.URL.Query().Get("checkpoint") == "1" {
		if entries, err := session.LoadSession(id); err == nil {
			if snapshot := session.ReconstructState(entries); snapshot.Checkpoint != nil {
				resp["checkpoint"] = snapshot.Checkpoint
			}
		}
	}

	// Resolve the live engine for this task id: by task id, or (covering a
	// recorder swap) by the active engine's recorder UUID.
	eng := s.resolveEngine(id)
	if eng == nil {
		if a := s.activeEngine(); a != nil && a.recUUID() == id {
			eng = a
		}
	}

	// Any LIVE task engine (not just the foreground one) reports live stats.
	if id != "" && eng != nil {
		full := eng.tokenUsage.GetFull()
		last := eng.tokenUsage.GetLastDetail()

		var bd usage.ContextBreakdown
		if eng.breakdownFn != nil {
			bd = eng.breakdownFn()
		}
		bd.ContextLimit = s.currentModelContextLimit(eng)
		// Messages occupy whatever the last prompt held beyond the static
		// assembly (system prompt + tools + MCP + skills).
		if msg := last.PromptTokens - bd.StaticTotal(); msg > 0 {
			bd.MessagesTokens = msg
		}

		resp["is_active"] = true
		resp["context"] = bd
		resp["cache_hit_rate"] = eng.tokenUsage.CacheHitRate()
		resp["cache_supported"] = eng.tokenUsage.CacheObserved()
		resp["tokens"] = map[string]any{
			"total_tokens":       full.TotalTokens,
			"prompt_tokens":      full.PromptTokens,
			"completion_tokens":  full.CompletionTokens,
			"cached_tokens":      full.CachedTokens,
			"reasoning_tokens":   full.ReasoningTokens,
			"cache_write_tokens": full.CacheWriteTokens,
			"calls":              full.CallCount,
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}

	// Historical task: aggregate this session's events.
	store := s.usageStore
	if store == nil {
		store = usage.Default()
	}
	events, _ := store.Load("")
	sel := make([]usage.Event, 0)
	for _, ev := range events {
		if ev.Session == id {
			sel = append(sel, ev)
		}
	}
	agg := usage.Aggregate(sel, usage.Today())
	resp["is_active"] = false
	resp["cache_hit_rate"] = agg.CacheHitRate
	resp["cache_supported"] = agg.CacheSupported
	resp["tokens"] = map[string]any{
		"total_tokens":       agg.Totals.Total,
		"prompt_tokens":      agg.Totals.Prompt,
		"completion_tokens":  agg.Totals.Completion,
		"cached_tokens":      agg.Totals.Cached,
		"reasoning_tokens":   agg.Totals.Reasoning,
		"cache_write_tokens": agg.Totals.CacheWrite,
		"calls":              agg.Totals.Calls,
		"turns":              agg.Totals.Turns,
	}
	writeJSON(w, http.StatusOK, resp)
}

// countSessions counts sessions across all projects whose start date is on or
// after sinceDate (YYYY-MM-DD). The session index is authoritative for the
// session count; the usage log owns token/day metrics.
func countSessions(sinceDate string) int {
	all, err := session.ListAllSessions()
	if err != nil {
		return 0
	}
	n := 0
	for _, metas := range all {
		for _, m := range metas {
			d := m.StartTime
			if len(d) >= 10 {
				d = d[:10]
			}
			if d >= sinceDate {
				n++
			}
		}
	}
	return n
}
