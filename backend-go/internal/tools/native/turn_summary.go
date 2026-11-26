package native

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const turnSummaryToolID = "extension.turn_summary"

// Defaults of a turn_summary setting a session struct leaves unset (a zero value, as a test
// builds one). A normalized session always has the real setting.
const (
	descriptionTurnSummaryDefaultTurns = 3
	descriptionTurnSummaryMaxTurns     = 20
	turnSummaryDefaultOutputBytes      = 64 * 1024
)

// turnSummaryTruncated ends a text that was cut to fit the output budget.
const turnSummaryTruncated = "\n...[truncated]"

// turnSummaryMinPartBytes is the least a user message is given when the output budget is cut
// (an assistant summary gets twice as much); it keeps a cut text readable.
const turnSummaryMinPartBytes = 64

var turnSummaryInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "turns":{"type":"integer","minimum":1,"description":"Latest completed turns to return (default {{default_turns}}, max {{max_turns}})."}
  },
  "additionalProperties":false
}`)

type turnSummaryTool struct {
	settings sessionfs.NativeTurnSummarySettings
	// backupPath is the profile's messages backup and storageDir the sub-agent storage
	// directory, both of the configuration the tool was built from. A run's own values win.
	backupPath string
	storageDir string
}

// NewTurnSummaryTool constructs extension.turn_summary: the latest completed turns, each a user
// message and its final assistant message. A profile reads its messages backup (the history
// before the last compactions); a sub-agent reads the latest finished runs of its own agent.
// A turn without a final assistant message is left out.
func NewTurnSummaryTool(config sessionfs.SessionConfig) (tools.Tool, error) {
	validator, err := tools.CompileSchema(turnSummaryInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile extension turn_summary schema: %w", err)
	}
	tool := &turnSummaryTool{backupPath: backupPathOf(config)}
	if config.ExtensionTurnSummary != nil {
		tool.settings = *config.ExtensionTurnSummary
	}
	if config.NativeSubagent != nil {
		tool.storageDir = config.NativeSubagent.StorageDir
	}
	if tool.settings.MaxTurns <= 0 {
		tool.settings.MaxTurns = descriptionTurnSummaryMaxTurns
	}
	if tool.settings.DefaultTurns <= 0 {
		tool.settings.DefaultTurns = min(descriptionTurnSummaryDefaultTurns, tool.settings.MaxTurns)
	}
	if tool.settings.MaxOutputBytes <= 0 {
		tool.settings.MaxOutputBytes = turnSummaryDefaultOutputBytes
	}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          turnSummaryToolID,
			Source:      "extension",
			Name:        "turn_summary",
			Description: turnSummaryDescription,
			InputSchema: append(json.RawMessage(nil), turnSummaryInputSchema...),
		},
		Validator:          validator,
		ReadOnly:           true,
		NormalizeArguments: normalizeTurnSummaryArguments,
		ExampleOperation:   json.RawMessage(`{"turns":3}`),
		ExecuteResult: func(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
			return tool.execute(ctx, arguments, execution), nil
		},
	}, nil
}

const turnSummaryDescription = "Return the latest completed turns (user message and final assistant summary), excluding incomplete turns. Defaults to {{default_turns}} turns (max {{max_turns}}). In a sub-agent: the latest finished runs of the same agent."

func backupPathOf(config sessionfs.SessionConfig) string {
	if config.MessagesBackupPath != "" {
		return config.MessagesBackupPath
	}
	return config.StoragePaths.MessagesBackup
}

func normalizeTurnSummaryArguments(arguments map[string]any) map[string]any {
	normalized := tools.CloneArguments(arguments)
	tools.NormalizeInt(normalized, "turns")
	return normalized
}

func (t *turnSummaryTool) execute(ctx context.Context, arguments map[string]any, execution tools.ExecutionContext) tools.Result {
	limit, clamped := t.settings.DefaultTurns, false
	if value, ok := tools.SafeInteger(arguments["turns"]); ok {
		limit = value
	}
	if limit > t.settings.MaxTurns {
		limit, clamped = t.settings.MaxTurns, true
	}
	limit = max(limit, 1)

	mode := "profile"
	var (
		turns []summaryTurn
		err   error
	)
	if execution.Run != nil && execution.Run.Subagent != nil {
		mode = "subagent"
		turns, err = t.subagentTurns(ctx, execution.Run, int(limit))
	} else {
		turns, err = latestCompletedTurns(ctx, t.profileBackup(execution.Run), int(limit))
	}
	if err != nil {
		if ctx.Err() != nil {
			return tools.Fail("cancelled", "the call was cancelled")
		}
		return tools.Fail("read_failed", "the turn history could not be read")
	}
	head := []tools.Information{{Key: "mode", Value: mode}}
	if len(turns) == 0 {
		return turnSummaryResult(append(head, tools.Information{Key: "empty", Value: true}), "")
	}
	body, shown, cut := renderTurnSummary(turns, mode, int(t.settings.MaxOutputBytes))
	head = append(head, tools.Information{Key: "turns", Value: shown})
	if clamped {
		head = append(head, tools.Information{Key: "clamped", Value: true})
	}
	if cut {
		head = append(head, tools.Information{Key: "truncated", Value: true})
	}
	return turnSummaryResult(head, body)
}

func turnSummaryResult(head []tools.Information, body string) tools.Result {
	return tools.Result{Head: head, Body: body, Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}
}

// profileBackup is the messages backup of the run, or of the configuration the tool was built from.
func (t *turnSummaryTool) profileBackup(run *tools.RunInfo) string {
	if run != nil && run.Config != nil {
		if path := backupPathOf(*run.Config); path != "" {
			return path
		}
	}
	return t.backupPath
}

// subagentStorage is the storage directory the runs of the caller's agent are kept in. A child
// run carries no configuration of its own, so the folder of the run itself is asked first: its
// parent is the storage directory when that holds the run manifests.
func (t *turnSummaryTool) subagentStorage(run *tools.RunInfo) string {
	if dir := run.Subagent.Dir(); dir != "" {
		parent := filepath.Dir(dir)
		if info, err := os.Stat(filepath.Join(parent, subagentManifestDir)); err == nil && info.IsDir() {
			return parent
		}
	}
	if run.Config != nil && run.Config.NativeSubagent != nil && run.Config.NativeSubagent.StorageDir != "" {
		return run.Config.NativeSubagent.StorageDir
	}
	return t.storageDir
}

// subagentTurns returns the newest limit finished runs of the caller's agent, oldest first, each as
// the last turn of its transcript. A run still going, the caller's own run and a run whose last
// turn has no final assistant message are left out.
func (t *turnSummaryTool) subagentTurns(ctx context.Context, run *tools.RunInfo, limit int) ([]summaryTurn, error) {
	storageDir := t.subagentStorage(run)
	if storageDir == "" {
		return nil, nil
	}
	self := run.Subagent
	var candidates []subagentManifest
	for _, manifest := range newSubagentStore(storageDir, nil).load() {
		if manifest.Agent != self.Name || manifest.Dir == "" || manifest.ID == self.RunID ||
			manifest.State == subagentRunQueued || manifest.State == subagentRunRunning {
			continue
		}
		candidates = append(candidates, manifest)
	}
	slices.SortFunc(candidates, func(a, b subagentManifest) int {
		if c := b.StartedAt.Compare(a.StartedAt); c != 0 {
			return c
		}
		if c := b.EndedAt.Compare(a.EndedAt); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	var kept []summaryTurn
	for _, manifest := range candidates {
		if len(kept) == limit {
			break
		}
		turn, ok, err := lastTurn(ctx, filepath.Join(manifest.Dir, "messages.jsonl"))
		if err != nil {
			if ctx.Err() != nil {
				return nil, err
			}
			// A run whose transcript cannot be read is skipped; the others still answer.
			continue
		}
		if !ok || turn.assistant == "" {
			continue
		}
		turn.runID, turn.startedAt = manifest.ID, manifest.StartedAt
		kept = append(kept, turn)
	}
	slices.Reverse(kept)
	return kept, nil
}

// turnHeading is the line that opens a turn in the output.
func turnHeading(turn summaryTurn, mode string) string {
	if mode == "subagent" {
		if turn.startedAt.IsZero() {
			return fmt.Sprintf("=== run %s ===", turn.runID)
		}
		return fmt.Sprintf("=== run %s (%s) ===", turn.runID, turn.startedAt.UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("=== turn %d ===", turn.number)
}

func formatTurn(turn summaryTurn, mode, user, assistant string) string {
	return turnHeading(turn, mode) + "\nuser:\n" + user + "\nassistant:\n" + assistant
}

// renderTurnSummary prints the turns, oldest first, in at most budget bytes. When all of them do
// not fit, the newest are kept and the texts are cut to a share of the budget: an assistant
// summary is given twice the share of a user message, and what a short text leaves unused goes to
// the longer ones. It returns the text, how many turns it shows and whether it left anything out.
func renderTurnSummary(turns []summaryTurn, mode string, budget int) (string, int, bool) {
	full := make([]string, len(turns))
	total := 0
	for index, turn := range turns {
		full[index] = formatTurn(turn, mode, turn.user, turn.assistant)
		total += len(full[index])
	}
	total += 2 * (len(turns) - 1)
	if total <= budget {
		return strings.Join(full, "\n\n"), len(turns), false
	}

	// Keep the most turns, newest first, whose headings leave every text its minimum.
	keep, overhead := 0, 0
	for keep < len(turns) {
		next := turns[len(turns)-1-keep]
		added := len(formatTurn(next, mode, "", ""))
		if keep > 0 {
			added += 2
		}
		if keep > 0 && budget-(overhead+added) < 3*(keep+1)*turnSummaryMinPartBytes {
			break
		}
		overhead += added
		keep++
	}
	kept := turns[len(turns)-keep:]
	parts := make([]int, 0, 2*keep)
	weights := make([]int, 0, 2*keep)
	for _, turn := range kept {
		parts = append(parts, len(turn.user), len(turn.assistant))
		weights = append(weights, 1, 2)
	}
	shares := shareBudget(parts, weights, budget-overhead)
	rendered := make([]string, keep)
	for index, turn := range kept {
		rendered[index] = formatTurn(turn, mode, cutText(turn.user, shares[2*index]), cutText(turn.assistant, shares[2*index+1]))
	}
	return strings.Join(rendered, "\n\n"), keep, true
}

// shareBudget divides budget bytes between texts of the given lengths in proportion to weights.
// A text shorter than its share keeps its length and the rest is divided again between the others.
func shareBudget(lengths, weights []int, budget int) []int {
	shares := make([]int, len(lengths))
	open := make([]int, len(lengths))
	for index := range open {
		open[index] = index
	}
	for len(open) > 0 {
		weight := 0
		for _, index := range open {
			weight += weights[index]
		}
		var rest []int
		for _, index := range open {
			if lengths[index]*weight <= budget*weights[index] {
				shares[index] = lengths[index]
				budget -= lengths[index]
			} else {
				rest = append(rest, index)
			}
		}
		if len(rest) == len(open) {
			for _, index := range rest {
				shares[index] = budget * weights[index] / weight
			}
			break
		}
		open = rest
	}
	return shares
}

// cutText returns text when it fits in limit bytes, otherwise a prefix that ends on a character
// boundary followed by the truncation marker, in limit bytes at most.
func cutText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	keep := max(limit-len(turnSummaryTruncated), 0)
	for keep > 0 && !utf8.RuneStart(text[keep]) {
		keep--
	}
	return text[:keep] + turnSummaryTruncated
}
