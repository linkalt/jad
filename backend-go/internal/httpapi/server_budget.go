package httpapi

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"jad/backend-go/internal/session"
)

// ServerBudget is the server-wide budget (server.budget) GET /api/server/budget reports
// and POST /api/server/budget/reset clears; *session.Budget implements it.
type ServerBudget interface {
	Snapshot(now time.Time) (session.BudgetSnapshot, error)
	Reset(scope string, now time.Time) error
}

// ServerBudgetSource is an optional adapter that gives the server-wide budget. It returns
// nil when server.budget sets no cap; without the adapter the budget is off too.
type ServerBudgetSource interface {
	ServerBudget() ServerBudget
}

// serverBudgetStatus is the body of the server budget routes. Only enabled is set when
// server.budget sets no cap.
type serverBudgetStatus struct {
	Enabled         bool                           `json:"enabled"`
	MaxDailyTokens  int64                          `json:"max_daily_tokens,omitempty"`
	MaxDailyCostUSD float64                        `json:"max_daily_cost_usd,omitempty"`
	TimeZone        string                         `json:"time_zone,omitempty"`
	KeepDays        int                            `json:"keep_days,omitempty"`
	Day             string                         `json:"day,omitempty"`
	Today           *session.BudgetUsage           `json:"today,omitempty"`
	Total           *session.BudgetUsage           `json:"total,omitempty"`
	Days            map[string]session.BudgetUsage `json:"days,omitempty"`
}

// handleServer serves the /api/server group: the server info at /api/server, the budget
// routes below it, and 404 for any other path.
func (h *Handler) handleServer(w http.ResponseWriter, r *http.Request, segments []string) {
	switch {
	case len(segments) == 2:
		h.handleServerInfo(w, r)
	case len(segments) == 3 && segments[2] == "budget":
		h.handleServerBudget(w, r)
	case len(segments) == 4 && segments[2] == "budget" && segments[3] == "reset":
		h.handleServerBudgetReset(w, r)
	default:
		writeJSONError(w, &StatusError{Code: http.StatusNotFound, Message: "not found"})
	}
}

// handleServerBudget answers GET /api/server/budget with the server-wide budget's caps and
// counts, or {"enabled":false} when server.budget sets no cap.
func (h *Handler) handleServerBudget(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSONError(w, &StatusError{Code: http.StatusMethodNotAllowed, Message: "the server budget takes GET"})
		return
	}
	h.writeServerBudget(w)
}

// handleServerBudgetReset answers POST /api/server/budget/reset: it clears the counts of
// scope ("today" or "all", the default when the body is empty or names none) and answers
// with the budget as GET /api/server/budget does. With server.budget setting no cap it is
// 409.
func (h *Handler) handleServerBudgetReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSONError(w, &StatusError{Code: http.StatusMethodNotAllowed, Message: "the server budget reset takes POST"})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.maxBodyBytes))
	if err != nil {
		writeJSONError(w, &StatusError{Code: http.StatusRequestEntityTooLarge, Message: "request body is too large"})
		return
	}
	var body struct {
		Scope *string `json:"scope"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeJSONError(w, &StatusError{Code: http.StatusBadRequest, Message: "the server budget reset takes a JSON object such as {\"scope\":\"today\"}"})
			return
		}
	}
	scope := session.BudgetResetAll
	if body.Scope != nil {
		scope = strings.TrimSpace(*body.Scope)
	}
	if scope != session.BudgetResetToday && scope != session.BudgetResetAll {
		writeJSONError(w, &StatusError{Code: http.StatusBadRequest, Message: `scope must be "today" or "all"`})
		return
	}
	if h.serverBudget == nil {
		writeJSONError(w, &StatusError{Code: http.StatusConflict, Message: "server.budget sets no cap, so there is nothing to reset"})
		return
	}
	if err := h.serverBudget.Reset(scope, time.Now()); err != nil {
		writeJSONError(w, err)
		return
	}
	h.writeServerBudget(w)
}

func (h *Handler) writeServerBudget(w http.ResponseWriter) {
	if h.serverBudget == nil {
		writeJSON(w, http.StatusOK, serverBudgetStatus{})
		return
	}
	snapshot, err := h.serverBudget.Snapshot(time.Now())
	if err != nil {
		writeJSONError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, serverBudgetStatus{
		Enabled:         true,
		MaxDailyTokens:  snapshot.Limits.MaxDailyTokens,
		MaxDailyCostUSD: snapshot.Limits.MaxDailyCostUSD,
		TimeZone:        snapshot.Limits.Location.String(),
		KeepDays:        snapshot.Limits.KeepDays,
		Day:             snapshot.Day,
		Today:           &snapshot.Today,
		Total:           &snapshot.Total,
		Days:            snapshot.Days,
	})
}
