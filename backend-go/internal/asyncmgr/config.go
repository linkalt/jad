// Package asyncmgr is the one manager behind every async native tool: it owns the
// handles, their persisted records and the queue of completion signals, and answers
// "wake me when any of them has something". It has no tool wiring; drivers (process,
// subagent, ...) register handles and report completions. See design_async_manager.md.
package asyncmgr

import (
	"fmt"
	"math"
	"time"
)

// MaxSSEIDs is the largest sse_max_ids: the event is a hint, not a listing.
const MaxSSEIDs = 100

// Config is every number the manager uses. Each field is a tools.native.async key.
type Config struct {
	MaxHandles      int64 `json:"max_handles"`
	MaxHandlesTotal int64 `json:"max_handles_total"`
	DefaultWaitMs   int64 `json:"default_wait_ms"`
	MaxWaitMs       int64 `json:"max_wait_ms"`
	// MinWaitMs floors an explicit positive wait_ms of a start tool or of the async wait
	// action; zero disables it and max_wait_ms still wins. It never applies to an omitted
	// wait_ms (default_wait_ms applies) or to wait_ms 0 (an immediate background start or poll).
	MinWaitMs          int64 `json:"min_wait_ms"`
	WaitMaxSignals     int64 `json:"wait_max_signals"`
	ListDefaultLimit   int64 `json:"list_default_limit"`
	ListMaxLimit       int64 `json:"list_max_limit"`
	SummaryMaxBytes    int64 `json:"summary_max_bytes"`
	StatusSummaryBytes int64 `json:"status_summary_max_bytes"`
	ResponseMaxBytes   int64 `json:"response_max_bytes"`
	// KeepFinished bounds the terminal records kept; RetentionDays prunes older ones
	// (0 = no age pruning).
	KeepFinished  int64 `json:"keep_finished"`
	RetentionDays int64 `json:"retention_days"`
	// UnreadMax bounds the undelivered signals per owner; UnreadTTLDays expires older
	// ones (0 = never).
	UnreadMax     int64 `json:"unread_max"`
	UnreadTTLDays int64 `json:"unread_ttl_days"`
	// StopWaitMs is how long a stop, and a shutdown, waits for a driver to report the
	// end of the handles it was told to stop (0 = do not wait). A shutdown waits at least
	// the longest stop of a running exec or tool_smith child (its kill grace, kill deadline
	// and output drain), so a child killed at the end of its grace still records its stop.
	StopWaitMs int64 `json:"stop_wait_ms"`
	// SSEMaxIDs bounds the active handle ids a run stream's async_state event carries
	// (0 = counts only).
	SSEMaxIDs int64 `json:"sse_max_ids"`
	// IndexFlushMs delays index.json rewrites so a burst of state changes costs one
	// write (0 = write at every change). Record files are always written at once.
	IndexFlushMs int64 `json:"index_flush_ms"`
	// PeerCheckMs is how often, while handles of another running server that shares the
	// folder are kept live, the manager checks whether that server still runs, so a dead
	// one's handles end without waiting for a call, and while it runs reads those handles'
	// records again to take an end it recorded (0 = only when a call reads or adds handles,
	// and then only whether that server stopped).
	PeerCheckMs int64 `json:"peer_check_ms"`
	// LatestBytes is the most new output a "latest" block shows per stream (and the longest
	// preview line of an agent's activity); LatestLines the most activity lines of one block;
	// LatestTotalBytes the most block text one wait, list or status response adds;
	// LatestValueBytes the longest argument value shown in an activity line; LatestScanMaxBytes
	// the largest transcript an activity block will scan.
	LatestBytes        int64 `json:"latest_bytes"`
	LatestLines        int64 `json:"latest_lines"`
	LatestTotalBytes   int64 `json:"latest_total_bytes"`
	LatestValueBytes   int64 `json:"latest_value_bytes"`
	LatestScanMaxBytes int64 `json:"latest_scan_max_bytes"`
	// ResultMaxTotalBytes bounds the result files (Ref) of every results folder of one async
	// folder together: a new one evicts the oldest, and one larger than the cap is not saved
	// (ref_error result_cap_exceeded). 0 turns the cap off.
	ResultMaxTotalBytes int64 `json:"result_max_total_bytes,omitempty"`
	// WaitingConversation configures whether interactive runs expose per-call Stop
	// controls and manual conversation messages during long async waits.
	WaitingConversation WaitingConversationConfig `json:"waiting_conversation"`
}

// WaitingConversationConfig configures manual conversation during async waits.
type WaitingConversationConfig struct {
	Enabled   bool  `json:"enabled"`
	MinWaitMs int64 `json:"min_wait_ms"`
}

// MaxIndexFlushMs is the largest index_flush_ms.
const MaxIndexFlushMs = 60_000

// MaxDurationMs is the largest value of a millisecond field that becomes a time.Duration
// (the waits, stop_wait_ms, peer_check_ms): one more and the conversion would overflow.
const MaxDurationMs = math.MaxInt64 / int64(time.Millisecond)

// EntryOverheadBytes is the room one entry needs beside its summary: the fixed fields, a
// label, a reference and the JSON syntax. ResponseMaxBytes must hold one full entry.
const EntryOverheadBytes = 1024

// DefaultConfig returns the defaults of design_async_manager.md section 11.
func DefaultConfig() Config {
	return Config{
		MaxHandles: 16, MaxHandlesTotal: 64,
		DefaultWaitMs: 120_000, MaxWaitMs: 120_000, MinWaitMs: 10_000,
		WaitMaxSignals: 10, ListDefaultLimit: 10, ListMaxLimit: 50,
		SummaryMaxBytes: 512, StatusSummaryBytes: 4096, ResponseMaxBytes: 8192,
		KeepFinished: 200, RetentionDays: 14, UnreadMax: 100, UnreadTTLDays: 7,
		StopWaitMs: 2_000, SSEMaxIDs: 10, IndexFlushMs: 150, PeerCheckMs: 5_000,
		LatestBytes: 500, LatestLines: 3, LatestTotalBytes: 2000, LatestValueBytes: 80, LatestScanMaxBytes: 8 << 20,
		ResultMaxTotalBytes: 128 << 20,
		WaitingConversation: WaitingConversationConfig{Enabled: true, MinWaitMs: 30_000},
	}
}

// Validate rejects a Config whose bounds contradict each other.
func (c Config) Validate() error {
	positive := []struct {
		name  string
		value int64
	}{
		{"max_handles", c.MaxHandles}, {"max_handles_total", c.MaxHandlesTotal},
		{"default_wait_ms", c.DefaultWaitMs}, {"max_wait_ms", c.MaxWaitMs},
		{"wait_max_signals", c.WaitMaxSignals}, {"list_default_limit", c.ListDefaultLimit},
		{"list_max_limit", c.ListMaxLimit}, {"summary_max_bytes", c.SummaryMaxBytes},
		{"status_summary_max_bytes", c.StatusSummaryBytes}, {"response_max_bytes", c.ResponseMaxBytes},
		{"keep_finished", c.KeepFinished}, {"unread_max", c.UnreadMax},
		{"latest_bytes", c.LatestBytes}, {"latest_lines", c.LatestLines}, {"latest_total_bytes", c.LatestTotalBytes},
		{"latest_value_bytes", c.LatestValueBytes}, {"latest_scan_max_bytes", c.LatestScanMaxBytes},
	}
	for _, field := range positive {
		if field.value < 1 {
			return fmt.Errorf("%s must be at least 1", field.name)
		}
	}
	if c.MinWaitMs < 0 {
		return fmt.Errorf("min_wait_ms must not be negative")
	}
	// Each of these becomes a time.Duration; max_wait_ms bounds default_wait_ms (checked below).
	for _, field := range []struct {
		name  string
		value int64
	}{
		{"max_wait_ms", c.MaxWaitMs}, {"min_wait_ms", c.MinWaitMs}, {"stop_wait_ms", c.StopWaitMs},
		{"peer_check_ms", c.PeerCheckMs}, {"waiting_conversation.min_wait_ms", c.WaitingConversation.MinWaitMs},
	} {
		if field.value > MaxDurationMs {
			return fmt.Errorf("%s must be at most %d", field.name, MaxDurationMs)
		}
	}
	if c.RetentionDays < 0 || c.UnreadTTLDays < 0 || c.StopWaitMs < 0 || c.PeerCheckMs < 0 {
		return fmt.Errorf("retention_days, unread_ttl_days, stop_wait_ms and peer_check_ms must not be negative")
	}
	if c.ResultMaxTotalBytes < 0 {
		return fmt.Errorf("result_max_total_bytes must not be negative")
	}
	if c.IndexFlushMs < 0 || c.IndexFlushMs > MaxIndexFlushMs {
		return fmt.Errorf("index_flush_ms must be between 0 and %d", MaxIndexFlushMs)
	}
	if c.SSEMaxIDs < 0 || c.SSEMaxIDs > MaxSSEIDs {
		return fmt.Errorf("sse_max_ids must be between 0 and %d", MaxSSEIDs)
	}
	if c.MaxWaitMs < c.DefaultWaitMs {
		return fmt.Errorf("max_wait_ms must be greater than or equal to default_wait_ms")
	}
	if c.ListMaxLimit < c.ListDefaultLimit {
		return fmt.Errorf("list_max_limit must be greater than or equal to list_default_limit")
	}
	if c.StatusSummaryBytes < c.SummaryMaxBytes {
		return fmt.Errorf("status_summary_max_bytes must be greater than or equal to summary_max_bytes")
	}
	// ResponseMaxBytes is at least 1 here, so the subtraction cannot wrap, as the sum could.
	// The envelope is reserved in every response (detailLimit), so one full entry must fit
	// after it as well.
	if c.ResponseMaxBytes-envelopeBytes-EntryOverheadBytes < c.SummaryMaxBytes {
		return fmt.Errorf("response_max_bytes must be at least summary_max_bytes + %d so one full entry fits", envelopeBytes+EntryOverheadBytes)
	}
	if c.LatestTotalBytes < c.LatestBytes {
		return fmt.Errorf("latest_total_bytes must be greater than or equal to latest_bytes")
	}
	if c.LatestValueBytes > c.LatestBytes {
		return fmt.Errorf("latest_value_bytes must be less than or equal to latest_bytes")
	}
	if c.UnreadMax < c.WaitMaxSignals {
		return fmt.Errorf("unread_max must be greater than or equal to wait_max_signals")
	}
	if c.WaitingConversation.MinWaitMs < 0 {
		return fmt.Errorf("waiting_conversation.min_wait_ms must not be negative")
	}
	return nil
}
