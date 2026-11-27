package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpSDK "github.com/modelcontextprotocol/go-sdk/mcp"

	"jad/backend-go/internal/execenv"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/sessionfs/layouttest"
)

func requirePython3(t *testing.T) (string, string) {
	t.Helper()
	path, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not installed")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = path
	}
	return path, real
}

// execProbeReport is the structured report written by the Python probe inside exec to $JAD_RESULT.
type execProbeReport struct {
	Env           map[string]string `json:"env"`
	Manifest      map[string]any    `json:"manifest"`
	Snapshots     map[string]string `json:"snapshots"`
	MissingPaths  []string          `json:"missing_paths"`
	PromptSHA256  string            `json:"prompt_sha256"`
	PromptBytes   int               `json:"prompt_bytes"`
	MessagesLines []string          `json:"messages_lines"`
}

const execContextProbePython = `import os, sys, json, hashlib

env = {k: v for k, v in os.environ.items() if k.startswith("JAD_")}
manifest = {}
if "JAD_CONTEXT_FILE" in env:
    with open(env["JAD_CONTEXT_FILE"], "r", encoding="utf-8") as f:
        manifest = json.load(f)

snapshots = {}
for k in ("JAD_SETTINGS_FILE", "JAD_SUBAGENT_FILE", "JAD_MODEL_RESOLVED_FILE", "JAD_TOOLS_FILE", "JAD_SYSTEM_PROMPT_FILE"):
    p = env.get(k)
    if p:
        with open(p, "r", encoding="utf-8") as f:
            snapshots[k] = f.read()

missing = []
for v in manifest.get("variables", []):
    name = v.get("name")
    kind = v.get("kind")
    if name not in env:
        continue
    val = env[name]
    if kind in ("path", "snapshot"):
        if not os.path.isabs(val) or not os.path.exists(val):
            missing.append(name + "=" + val)
    elif kind == "path_list":
        for item in val.split(os.pathsep):
            if not os.path.isabs(item) or not os.path.exists(item):
                missing.append(name + "=" + item)

prompt_text = snapshots.get("JAD_SYSTEM_PROMPT_FILE", "")
prompt_sha = hashlib.sha256(prompt_text.encode("utf-8")).hexdigest() if prompt_text else ""

msg_lines = []
if "JAD_MESSAGES_FILE" in env and os.path.isfile(env["JAD_MESSAGES_FILE"]):
    with open(env["JAD_MESSAGES_FILE"], "r", encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if not line:
                continue
            try:
                obj = json.loads(line)
                summary = {"type": obj.get("type"), "call_id": obj.get("call_id")}
                if obj.get("type") == "message":
                    summary["text"] = str(obj.get("content", ""))[:120]
                elif obj.get("type") == "response.completed":
                    resp = obj.get("response", {})
                    summary["outputs"] = [o.get("call_id") for o in resp.get("output", []) if isinstance(o, dict)]
                msg_lines.append(json.dumps(summary))
            except Exception:
                msg_lines.append(line[:200])

report = {
    "env": env,
    "manifest": manifest,
    "snapshots": snapshots,
    "missing_paths": missing,
    "prompt_sha256": prompt_sha,
    "prompt_bytes": len(prompt_text.encode("utf-8")),
    "messages_lines": msg_lines,
}
with open(os.environ["JAD_RESULT"], "w", encoding="utf-8") as f:
    json.dump(report, f, indent=2)
`

func execProbeCallArgs(t *testing.T, readOnly bool) string {
	t.Helper()
	args := map[string]any{"lang": "python", "code": execContextProbePython}
	if readOnly {
		args["read_only"] = true
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func withPrivateTempDir(t *testing.T) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "jad-app-")
	if err != nil {
		dir = t.TempDir()
	} else {
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	t.Setenv("TMPDIR", dir)
}

func extractExecContent(rawOutput string) string {
	const startMarker = "--- CONTENT "
	if idx := strings.Index(rawOutput, startMarker); idx >= 0 {
		rest := rawOutput[idx:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			body := rest[nl+1:]
			if end := strings.Index(body, "\n--- END CONTENT"); end >= 0 {
				return body[:end]
			}
			return body
		}
	}
	// v2: a one-line JSON head, then the body.
	if head, body, found := strings.Cut(rawOutput, "\n"); found && json.Valid([]byte(head)) && strings.HasPrefix(head, "{") {
		return body
	}
	return rawOutput
}

func parseProbeReport(rawOutput string) (execProbeReport, error) {
	body := strings.TrimSpace(extractExecContent(rawOutput))
	body = strings.TrimPrefix(body, "[result]\n")
	body = strings.TrimSpace(body)
	var report execProbeReport
	if err := json.Unmarshal([]byte(body), &report); err != nil {
		return execProbeReport{}, fmt.Errorf("parse exec probe report: %w\nraw:\n%s", err, rawOutput)
	}
	if len(report.MissingPaths) > 0 {
		return execProbeReport{}, fmt.Errorf("set path/snapshot variables point to missing/non-abs paths: %v", report.MissingPaths)
	}
	return report, nil
}

type recordedProviderRequest struct {
	Model string
	Tools []json.RawMessage
	Input []json.RawMessage
}

func decodeProbeToolOutputs(req recordedProviderRequest) (map[string]execProbeReport, error) {
	out := make(map[string]execProbeReport)
	for _, raw := range req.Input {
		var item struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
			Output string `json:"output"`
		}
		if json.Unmarshal(raw, &item) == nil && item.Type == "function_call_output" {
			if strings.Contains(item.CallID, "-sub") {
				continue
			}
			report, err := parseProbeReport(item.Output)
			if err != nil {
				return nil, fmt.Errorf("call %s: %w", item.CallID, err)
			}
			out[item.CallID] = report
		}
	}
	return out, nil
}

func runHTTPSession(t *testing.T, apiURL, payload string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, apiURL+"/api/sessions/local:demo/run", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+integrationAPIToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "event: completed") {
		t.Fatalf("run status=%d body=%s", resp.StatusCode, body)
	}
}

func manifestVarSetMap(t *testing.T, manifest map[string]any) map[string]bool {
	t.Helper()
	rawList, ok := manifest["variables"].([]any)
	if !ok {
		t.Fatalf("manifest missing variables list: %v", manifest)
	}
	out := make(map[string]bool, len(rawList))
	for _, item := range rawList {
		m, _ := item.(map[string]any)
		name, _ := m["name"].(string)
		set, _ := m["set"].(bool)
		out[name] = set
	}
	return out
}

func assertNoSecretLeak(t *testing.T, report execProbeReport, secrets ...string) {
	t.Helper()
	manifestJSON, _ := json.Marshal(report.Manifest)
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		if strings.Contains(string(manifestJSON), secret) {
			t.Errorf("secret %q leaked into manifest", secret)
		}
		for k, v := range report.Env {
			if strings.Contains(v, secret) {
				t.Errorf("secret %q leaked into env %s", secret, k)
			}
		}
		for k, v := range report.Snapshots {
			if strings.Contains(v, secret) {
				t.Errorf("secret %q leaked into snapshot %s", secret, k)
			}
		}
	}
}

func assertToolsSnapshotMatchesRequest(t *testing.T, toolsSnapshotJSON string, reqTools []json.RawMessage, expectedLazy ...string) {
	t.Helper()
	var doc struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"input_schema"`
			Kind        string          `json:"kind"`
			Source      string          `json:"source"`
			Server      string          `json:"server"`
			Lazy        bool            `json:"lazy"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(toolsSnapshotJSON), &doc); err != nil {
		t.Fatalf("unmarshal tools.json: %v", err)
	}
	var nonLazy []string
	byName := make(map[string]int, len(doc.Tools))
	for i, entry := range doc.Tools {
		byName[entry.Name] = i
		if !entry.Lazy {
			nonLazy = append(nonLazy, entry.Name)
		}
	}
	var reqNames []string
	for _, raw := range reqTools {
		var rt struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		}
		if err := json.Unmarshal(raw, &rt); err != nil {
			t.Fatal(err)
		}
		reqNames = append(reqNames, rt.Name)
		idx, ok := byName[rt.Name]
		if !ok {
			t.Fatalf("tools.json missing sent tool %q", rt.Name)
		}
		got := doc.Tools[idx]
		if got.Lazy {
			t.Errorf("sent tool %q marked lazy in tools.json", rt.Name)
		}
		if got.Description != rt.Description {
			t.Errorf("tool %q description mismatch", rt.Name)
		}
		var wantSchema, gotSchema any
		_ = json.Unmarshal(rt.Parameters, &wantSchema)
		_ = json.Unmarshal(got.InputSchema, &gotSchema)
		wantBytes, _ := json.Marshal(wantSchema)
		gotBytes, _ := json.Marshal(gotSchema)
		if string(wantBytes) != string(gotBytes) {
			t.Errorf("tool %q input_schema != sent parameters:\ngot:  %s\nwant: %s", rt.Name, gotBytes, wantBytes)
		}
	}
	if !slices.Equal(nonLazy, reqNames) {
		t.Errorf("tools.json non-lazy tools = %v, want exact sent order %v", nonLazy, reqNames)
	}
	for _, lazyName := range expectedLazy {
		idx, ok := byName[lazyName]
		if !ok || !doc.Tools[idx].Lazy {
			t.Errorf("expected lazy tool %q marked lazy:true in tools.json (present=%v)", lazyName, ok)
		}
	}
}

// §13: Profile run, own model with base (@high), tools snapshot (exact round tools, kind/source,
// lazy tools, plan mode difference), configured state/messages path, redaction, scratch cleanup.
func TestExecContextIntegrationProfileOwnModelToolsAndPlanMode(t *testing.T) {
	withPrivateTempDir(t)
	requirePython3(t)

	mcpCalls := &atomic.Int32{}
	// Two servers: "fixture" (lookup, eager) and "archive" (rare), which a load_tool toolset declares so that
	// every tool of it is lazy. A toolset makes a whole server lazy, so the lazy tool has a server of its own.
	startMCP := func(name, tool string) *httptest.Server {
		server := mcpSDK.NewServer(&mcpSDK.Implementation{Name: name, Version: "1.0.0"}, nil)
		server.AddTool(&mcpSDK.Tool{
			Name:        tool,
			Description: "MCP " + tool,
			InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"additionalProperties":false}`),
		}, func(context.Context, *mcpSDK.CallToolRequest) (*mcpSDK.CallToolResult, error) {
			mcpCalls.Add(1)
			return &mcpSDK.CallToolResult{Content: []mcpSDK.Content{&mcpSDK.TextContent{Text: "ok"}}}, nil
		})
		serverHTTP := httptest.NewServer(mcpSDK.NewStreamableHTTPHandler(func(*http.Request) *mcpSDK.Server { return server }, nil))
		t.Cleanup(serverHTTP.Close)
		return serverHTTP
	}
	mcpHTTP := startMCP("fixture", "lookup")
	archiveHTTP := startMCP("archive", "rare")

	var mu sync.Mutex
	var reqs []recordedProviderRequest
	var reportsByCallID = map[string]execProbeReport{}
	var callCounter atomic.Int32

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string            `json:"model"`
			Tools []json.RawMessage `json:"tools"`
			Input []json.RawMessage `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rec := recordedProviderRequest{Model: body.Model, Tools: body.Tools, Input: body.Input}
		mu.Lock()
		reqs = append(reqs, rec)
		if decoded, err := decodeProbeToolOutputs(rec); err == nil {
			for k, v := range decoded {
				reportsByCallID[k] = v
			}
		} else {
			mu.Unlock()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		hasOutput := false
		for i := len(body.Input) - 1; i >= 0; i-- {
			raw := string(body.Input[i])
			if strings.Contains(raw, `"function_call_output"`) {
				hasOutput = true
				break
			}
			if strings.Contains(raw, `"role":"user"`) {
				break
			}
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		var events []string
		if !hasOutput {
			n := callCounter.Add(1)
			callID := fmt.Sprintf("call-exec-%d", n)
			readOnly := n == 2
			args := execProbeCallArgs(t, readOnly)
			item, _ := json.Marshal(map[string]any{
				"type":      "function_call",
				"call_id":   callID,
				"name":      "exec",
				"arguments": args,
			})
			events = []string{
				`{"type":"response.output_item.done","output_index":0,"item":` + string(item) + `}`,
				`{"type":"response.completed","response":{"id":"r1","status":"completed","model":"gpt-base","output":[]}}`,
			}
		} else {
			events = []string{
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}}`,
				`{"type":"response.completed","response":{"id":"r2","status":"completed","model":"gpt-base","output":[]}}`,
			}
		}
		for _, ev := range append(events, "[DONE]") {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	t.Cleanup(provider.Close)

	workspace := t.TempDir()
	customStateDir := filepath.Join(t.TempDir(), "custom-state")
	sampleTool := func(name string) string { return subagentSampleTool(t, name) }
	defs := []string{
		sampleTool("exec.json"),
		sampleTool("skill.json"),
		sampleTool("load_tool.json"),
		sampleTool("profile_message.json"),
		sampleTool("async.json"),
	}
	spec := layouttest.Spec{
		SessionID:           "demo",
		Workspace:           workspace,
		CWD:                 workspace,
		ToolDefinitionPaths: defs,
		Models: map[string]map[string]any{
			"openai/base": {
				"provider":    "openai",
				"model":       "gpt-base",
				"efforts":     []string{"low", "high"},
				"api_key_env": "FIXTURE_OPENAI_KEY",
				"base_url":    provider.URL + "/v1",
			},
		},
		MCP: map[string]map[string]any{"m/fixture": {"deny_tools": []string{}}, "m/archive": {"deny_tools": []string{}}},
		MCPConfig: map[string]map[string]any{
			"m/fixture": {
				"schema_version": 1,
				"transport":      map[string]any{"type": "streamable_http", "url": mcpHTTP.URL},
				"timeout_ms":     5000,
			},
			"m/archive": {
				"schema_version": 1,
				"transport":      map[string]any{"type": "streamable_http", "url": archiveHTTP.URL},
				"timeout_ms":     5000,
			},
		},
		Settings: map[string]any{
			"max_tool_rounds":      4,
			"project_instructions": map[string]any{"enabled": true},
		},
		ProfileModels: []string{"openai/base", "profile:openai/fast"},
		ProfileExtra: map[string]any{
			"model_default":    "profile:openai/fast@high",
			"instructions":     "Profile inline instructions.",
			"prompt_documents": []string{"doc.md"},
			"toolset":          []string{"dev/override", "dev/base"},
		},
	}
	fixture := layouttest.Write(t, spec)
	writeFile(t, filepath.Join(workspace, "doc.md"), []byte("profile prompt document"))
	writeFile(t, filepath.Join(workspace, "AGENTS.md"), []byte("project agents instructions"))
	writeFile(t, pinOwnModel(workspace, "fast"), []byte(`{"based_on":"global:openai/base","set":{"request":{"temperature":0.2}}}`))
	profileDataDir := filepath.Join(workspace, ".jad", "data", "profiles", "dev", "coder")
	if err := os.MkdirAll(profileDataDir, 0o755); err != nil {
		t.Fatal(err)
	}

	const envSecret = "secret-env-value-xyz"
	const apiSecret = "secret-api-key-987654"
	writeFile(t, filepath.Join(fixture.GlobalDir, "tools", "dev", "override.json"), mustJSONBytes(t, map[string]any{
		"native": map[string]any{
			"exec": map[string]any{
				"spill":            map[string]any{"enabled": false},
				"result_max_bytes": 262144,
				"env":              map[string]string{"MY_CONFIG_SECRET": envSecret},
			},
			"load_tool": map[string]any{"toolset": []string{"dev/lazy"}},
		},
		"mcp": map[string]any{"m/fixture": map[string]any{"deny_tools": []string{}}},
	}))
	// The payload load_tool names: its server's tools are lazy, so rare is listed in tools.json as lazy.
	writeFile(t, filepath.Join(fixture.GlobalDir, "tools", "dev", "lazy.json"), mustJSONBytes(t, map[string]any{
		"mcp": map[string]any{"m/archive": map[string]any{"deny_tools": []string{}}},
	}))
	writeFile(t, filepath.Join(fixture.GlobalDir, "tools", "dev", "base.json"), mustJSONBytes(t, map[string]any{
		"extension": map[string]any{"skill": map[string]any{}},
		"native": map[string]any{
			"profile_message": map[string]any{},
			"async":           map[string]any{},
		},
	}))

	config, err := LoadConfig(sessionfs.LoadOptions{
		WorkingDir: fixture.Workspace,
		GlobalDir:  fixture.GlobalDir,
		Environment: map[string]string{
			"JAD_API_TOKEN":      integrationAPIToken,
			"FIXTURE_OPENAI_KEY": apiSecret,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	config.Roots[0].Layout.State = customStateDir

	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(service.Handler)
	t.Cleanup(func() { service.Close(); api.Close() })

	// 1. Normal mode run.
	runHTTPSession(t, api.URL, `{"input":"inspect context"}`)
	// 2. Plan mode run.
	runHTTPSession(t, api.URL, `{"input":"inspect plan context","plan":true}`)

	mu.Lock()
	normalReq := reqs[0]
	normalReport := reportsByCallID["call-exec-1"]
	planReq := reqs[2]
	planReport := reportsByCallID["call-exec-2"]
	mu.Unlock()

	wantMessages := filepath.Join(customStateDir, "demo", "dev", "coder", "messages.jsonl")
	// JAD_TOOLSET_FILES is the profile's toolsets in order, then the payload toolset its load_tool names.
	wantExpected := map[string]string{
		"JAD_ENV_VERSION":           execenv.EnvVersion,
		"JAD_GLOBAL_DIR":            fixture.GlobalDir,
		"JAD_GLOBAL_FILE":           fixture.GlobalSetting,
		"JAD_WORKSPACE_DIR":         workspace,
		"JAD_WORKSPACE_FILE":        fixture.WorkspaceSetting,
		"JAD_WORK_ROOT":             workspace,
		"JAD_SESSION_FILE":          fixture.SessionFile,
		"JAD_SESSION_STATE_DIR":     filepath.Join(customStateDir, "demo"),
		"JAD_MESSAGES_FILE":         wantMessages,
		"JAD_PROFILE_FILE":          filepath.Join(workspace, ".jad", "profiles", "dev", "coder.json"),
		"JAD_PROFILE_DIR":           filepath.Join(workspace, ".jad", "profile-own", "dev", "coder"),
		"JAD_PROFILE_DATA_DIR":      profileDataDir,
		"JAD_MODEL_FILE":            pinOwnModel(workspace, "fast"),
		"JAD_MODEL_BASE_FILE":       filepath.Join(fixture.GlobalDir, "models", "openai", "base.json"),
		"JAD_REASONING_EFFORT":      "high",
		"JAD_TOOLSET_FILES":         strings.Join([]string{filepath.Join(fixture.GlobalDir, "tools", "dev", "override.json"), filepath.Join(fixture.GlobalDir, "tools", "dev", "base.json"), filepath.Join(fixture.GlobalDir, "tools", "dev", "lazy.json")}, string(os.PathListSeparator)),
		"JAD_TOOL_DEFINITION_FILES": strings.Join(defs, string(os.PathListSeparator)),
		"JAD_PROMPT_FILES":          strings.Join([]string{filepath.Join(workspace, "doc.md"), filepath.Join(workspace, "AGENTS.md")}, string(os.PathListSeparator)),
		"JAD_AGENT_KIND":            "profile",
		"JAD_PLAN_MODE":             "0",
	}
	for k, want := range wantExpected {
		if got := normalReport.Env[k]; got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	for _, snapVar := range []string{"JAD_CONTEXT_FILE", "JAD_SETTINGS_FILE", "JAD_MODEL_RESOLVED_FILE", "JAD_TOOLS_FILE", "JAD_SYSTEM_PROMPT_FILE"} {
		if normalReport.Env[snapVar] == "" {
			t.Errorf("%s is unset", snapVar)
		}
	}
	for _, unsetVar := range []string{
		"JAD_SUBAGENT_SOURCE", "JAD_SUBAGENT_RUN_DIR", "JAD_SUBAGENT_FILE",
		"JAD_SUBAGENT_DEPTH", "JAD_PARENT_RUN_DIR", "JAD_MODEL_CONFIGURED_FILE",
	} {
		if v, ok := normalReport.Env[unsetVar]; ok {
			t.Errorf("%s = %q in profile run, want unset", unsetVar, v)
		}
	}
	if _, hasSub := normalReport.Manifest["subagent"]; hasSub {
		t.Errorf("profile run manifest contains subagent section: %v", normalReport.Manifest["subagent"])
	}
	for _, sec := range []string{"workspace", "session", "profile", "model", "tools", "prompt", "run"} {
		if _, ok := normalReport.Manifest[sec]; !ok {
			t.Errorf("manifest missing section %q", sec)
		}
	}
	varSet := manifestVarSetMap(t, normalReport.Manifest)
	for name, set := range varSet {
		_, envSet := normalReport.Env[name]
		if set != envSet {
			t.Errorf("manifest variables[%q].set = %v, env present = %v", name, set, envSet)
		}
	}

	// Model snapshot reflects merged base model and effort.
	var modelSnap map[string]any
	if err := json.Unmarshal([]byte(normalReport.Snapshots["JAD_MODEL_RESOLVED_FILE"]), &modelSnap); err != nil {
		t.Fatal(err)
	}
	if modelSnap["provider"] != "openai" || modelSnap["model"] != "gpt-base" || modelSnap["effort"] != "high" || modelSnap["api_key_env"] != "FIXTURE_OPENAI_KEY" {
		t.Errorf("model.json = %v", modelSnap)
	}
	assertNoSecretLeak(t, normalReport, apiSecret, envSecret, integrationAPIToken)

	// Tools snapshot matches sent request.Tools, marks lazy tool, and maps kind/source.
	mcpLookupName := mcpToolNameFor("fixture", "lookup")
	mcpRareName := mcpToolNameFor("archive", "rare")
	assertToolsSnapshotMatchesRequest(t, normalReport.Snapshots["JAD_TOOLS_FILE"], normalReq.Tools, mcpRareName)
	var toolsDoc struct {
		Tools []struct {
			Name   string `json:"name"`
			Kind   string `json:"kind"`
			Source string `json:"source"`
			Lazy   bool   `json:"lazy"`
		} `json:"tools"`
	}
	if err := json.Unmarshal([]byte(normalReport.Snapshots["JAD_TOOLS_FILE"]), &toolsDoc); err != nil {
		t.Fatal(err)
	}
	byName := map[string]struct{ Kind, Source string }{}
	for _, entry := range toolsDoc.Tools {
		byName[entry.Name] = struct{ Kind, Source string }{entry.Kind, entry.Source}
	}
	if byName["exec"].Kind != "definition" || byName["exec"].Source != sampleTool("exec.json") {
		t.Errorf("exec route = %+v, want definition %s", byName["exec"], sampleTool("exec.json"))
	}
	wantMCPCfg := filepath.Join(fixture.GlobalDir, "mcp", "m", "fixture.json")
	if byName[mcpLookupName].Kind != "mcp" || byName[mcpLookupName].Source != wantMCPCfg {
		t.Errorf("mcp lookup route = %+v, want mcp %s", byName[mcpLookupName], wantMCPCfg)
	}
	wantArchiveCfg := filepath.Join(fixture.GlobalDir, "mcp", "m", "archive.json")
	if byName[mcpRareName].Kind != "mcp" || byName[mcpRareName].Source != wantArchiveCfg {
		t.Errorf("mcp rare route = %+v, want mcp %s", byName[mcpRareName], wantArchiveCfg)
	}

	// Scratch directory cleaned up after call.
	scratchDir := filepath.Dir(normalReport.Env["JAD_CONTEXT_FILE"])
	if _, err := os.Stat(scratchDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("scratch dir %s survived exec call: %v", scratchDir, err)
	}

	// Plan mode run differs in tools.json and sets JAD_PLAN_MODE=1.
	if planReport.Env["JAD_PLAN_MODE"] != "1" || planReport.Manifest["plan_mode"] != true {
		t.Errorf("plan mode JAD_PLAN_MODE=%q manifest.plan_mode=%v", planReport.Env["JAD_PLAN_MODE"], planReport.Manifest["plan_mode"])
	}
	assertToolsSnapshotMatchesRequest(t, planReport.Snapshots["JAD_TOOLS_FILE"], planReq.Tools)
	if strings.Contains(planReport.Snapshots["JAD_TOOLS_FILE"], `"name":"profile_message"`) || strings.Contains(planReport.Snapshots["JAD_TOOLS_FILE"], `"name":"`+mcpLookupName+`"`) {
		t.Errorf("plan mode tools.json should omit non-read-only profile_message")
	}
}

// §13: Named folder subagent, inline subagent, and nested subagent (depth 2):
// exact set/unset variables, subagent transcript, parent run dir, manifest sections, narrowed tools.
func TestExecContextIntegrationSubagentsNamedInlineAndNested(t *testing.T) {
	requirePython3(t)

	runSubagentScenario := func(t *testing.T, named bool) {
		t.Helper()
		var mu sync.Mutex
		var childReqs []recordedProviderRequest
		reports := map[string]execProbeReport{}
		var execCalls atomic.Int32

		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Model string            `json:"model"`
				Tools []json.RawMessage `json:"tools"`
				Input []json.RawMessage `json:"input"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			rec := recordedProviderRequest{Model: body.Model, Tools: body.Tools, Input: body.Input}
			var rawInput strings.Builder
			for _, item := range body.Input {
				rawInput.Write(item)
			}
			text := rawInput.String()

			mu.Lock()
			if body.Model == "child-model" {
				childReqs = append(childReqs, rec)
			}
			if decoded, err := decodeProbeToolOutputs(rec); err == nil {
				for k, v := range decoded {
					reports[k] = v
				}
			} else {
				mu.Unlock()
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			mu.Unlock()

			outputs := strings.Count(text, `"function_call_output"`)
			var events []string
			switch {
			case body.Model == "parent-model" && outputs == 0:
				events = functionCallEvents("call-parent-sub", "subagent", `{"agent":"explore","task":"depth1 task"}`)
			case body.Model == "parent-model" && outputs == 1:
				// After the sub-agent ran, so the storage folder exists and the variable is set.
				events = functionCallEvents("call-parent-exec", "exec", execProbeCallArgs(t, false))
			case body.Model == "parent-model":
				events = messageEvents("parent complete", 1)
			case body.Model == "child-model" && strings.Contains(text, "depth1 task"):
				switch outputs {
				case 0:
					n := execCalls.Add(1)
					events = functionCallEvents(fmt.Sprintf("call-d1-exec-%d", n), "exec", execProbeCallArgs(t, false))
				case 1:
					if named {
						events = functionCallEvents("call-d1-sub", "subagent", `{"agent":"explore","task":"depth2 task"}`)
					} else {
						events = messageEvents("inline child complete", 2)
					}
				default:
					events = messageEvents("depth1 complete", 3)
				}
			case body.Model == "child-model" && strings.Contains(text, "depth2 task"):
				if outputs == 0 {
					n := execCalls.Add(1)
					events = functionCallEvents(fmt.Sprintf("call-d2-exec-%d", n), "exec", execProbeCallArgs(t, false))
				} else {
					events = messageEvents("depth2 complete", 4)
				}
			}

			w.Header().Set("Content-Type", "text/event-stream")
			for _, ev := range append(events, "[DONE]") {
				_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
			}
		}))
		t.Cleanup(provider.Close)

		workspace := t.TempDir()
		defs := []string{
			subagentSampleTool(t, "exec.json"),
			subagentSampleTool(t, "subagent.json"),
			subagentSampleTool(t, "async.json"),
			subagentSampleTool(t, "skill.json"),
		}
		execCfg := map[string]any{"spill": map[string]any{"enabled": false}, "result_max_bytes": 262144}
		var subagentCfg map[string]any
		if named {
			subagentCfg = map[string]any{
				"agents_dir": []string{"agent-files"},
				"max_depth":  3,
			}
		} else {
			subagentCfg = map[string]any{
				"agents": map[string]any{
					"explore": map[string]any{
						"description":  "Inline explorer.",
						"model":        "openai/child",
						"instructions": "Inline agent instructions.",
						"tools":        []string{"exec"},
					},
				},
			}
		}

		spec := layouttest.Spec{
			SessionID:           "demo",
			Workspace:           workspace,
			CWD:                 workspace,
			ToolDefinitionPaths: defs,
			Models: map[string]map[string]any{
				"openai/parent": {"provider": "openai", "model": "parent-model", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL + "/v1"},
				"openai/child":  {"provider": "openai", "model": "child-model", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL + "/v1"},
			},
			ProfileModels: []string{"openai/parent", "openai/child"},
			Native: map[string]any{
				"exec":     execCfg,
				"subagent": subagentCfg,
				"async":    map[string]any{},
			},
			Extension: map[string]any{"skill": map[string]any{}},
			Settings:  map[string]any{"max_tool_rounds": 5},
		}
		fixture := layouttest.Write(t, spec)
		if named {
			writeFile(t, filepath.Join(workspace, "agent-files", "explore", "agent.json"),
				[]byte(`{"description":"Named folder explorer.","model":"child.json","tools":["exec","subagent"],"prompt_documents":["format.md"]}`))
			writeFile(t, filepath.Join(workspace, "agent-files", "explore", "prompt.md"), []byte("Folder prompt."))
			writeFile(t, filepath.Join(workspace, "agent-files", "explore", "format.md"), []byte("Folder format doc."))
			writeFile(t, filepath.Join(workspace, "agent-files", "explore", "child.json"),
				mustJSONBytes(t, map[string]any{"provider": "openai", "model": "child-model", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL + "/v1"}))
		}

		config, err := LoadConfig(sessionfs.LoadOptions{
			WorkingDir:  fixture.Workspace,
			GlobalDir:   fixture.GlobalDir,
			Environment: map[string]string{"JAD_API_TOKEN": integrationAPIToken, "FIXTURE_KEY": "k"},
		})
		if err != nil {
			t.Fatal(err)
		}
		service, err := NewService(config)
		if err != nil {
			t.Fatal(err)
		}
		api := httptest.NewServer(service.Handler)
		t.Cleanup(func() { service.Close(); api.Close() })

		runHTTPSession(t, api.URL, `{"input":"start subagent"}`)

		mu.Lock()
		parent := reports["call-parent-exec"]
		d1 := reports["call-d1-exec-1"]
		d2 := reports["call-d2-exec-2"]
		firstChildReq := childReqs[0]
		mu.Unlock()

		if d1.Env["JAD_AGENT_KIND"] != "subagent" || d1.Env["JAD_SUBAGENT_DEPTH"] != "1" {
			t.Fatalf("depth-1 kind=%q depth=%q", d1.Env["JAD_AGENT_KIND"], d1.Env["JAD_SUBAGENT_DEPTH"])
		}
		if d1.Env["JAD_SUBAGENT_RUN_DIR"] == "" || d1.Env["JAD_MESSAGES_FILE"] != filepath.Join(d1.Env["JAD_SUBAGENT_RUN_DIR"], "messages.jsonl") {
			t.Errorf("depth-1 run_dir=%q messages=%q", d1.Env["JAD_SUBAGENT_RUN_DIR"], d1.Env["JAD_MESSAGES_FILE"])
		}
		if d1.Env["JAD_PARENT_RUN_DIR"] != profileState(fixture) {
			t.Errorf("depth-1 JAD_PARENT_RUN_DIR = %q, want %q", d1.Env["JAD_PARENT_RUN_DIR"], profileState(fixture))
		}
		if d1.Env["JAD_PROFILE_FILE"] == "" || d1.Env["JAD_SUBAGENT_FILE"] == "" {
			t.Errorf("depth-1 missing profile/subagent snapshot: %v", d1.Env)
		}
		assertToolsSnapshotMatchesRequest(t, d1.Snapshots["JAD_TOOLS_FILE"], firstChildReq.Tools)

		// The agent directory is shared with sub-agents; the run-folder state directory is the profile's own.
		wantAgentDirs := ""
		if named {
			wantAgentDirs = filepath.Join(workspace, "agent-files")
		}
		if got := parent.Env["JAD_SUBAGENTS_DIR"]; got != wantAgentDirs {
			t.Errorf("profile JAD_SUBAGENTS_DIR = %q, want %q", got, wantAgentDirs)
		}
		if got := parent.Env["JAD_SUBAGENTS_STATE_DIR"]; got == "" || got == wantAgentDirs || filepath.Base(filepath.Dir(d1.Env["JAD_SUBAGENT_RUN_DIR"])) != filepath.Base(got) {
			t.Errorf("profile JAD_SUBAGENTS_STATE_DIR = %q, want the folder holding the run dir %q", got, d1.Env["JAD_SUBAGENT_RUN_DIR"])
		}
		for label, report := range map[string]execProbeReport{"depth-1": d1, "depth-2": d2} {
			if label == "depth-2" && !named {
				continue
			}
			if got := report.Env["JAD_SUBAGENTS_DIR"]; got != wantAgentDirs {
				t.Errorf("%s JAD_SUBAGENTS_DIR = %q, want %q", label, got, wantAgentDirs)
			}
			if got, ok := report.Env["JAD_SUBAGENTS_STATE_DIR"]; ok {
				t.Errorf("%s JAD_SUBAGENTS_STATE_DIR = %q in a sub-agent run, want unset", label, got)
			}
		}

		if named {
			wantSrc := filepath.Join(workspace, "agent-files", "explore", "agent.json")
			if d1.Env["JAD_SUBAGENT_SOURCE"] != wantSrc {
				t.Errorf("named JAD_SUBAGENT_SOURCE = %q, want %q", d1.Env["JAD_SUBAGENT_SOURCE"], wantSrc)
			}
			if !strings.Contains(d1.Env["JAD_PROMPT_FILES"], filepath.Join(workspace, "agent-files", "explore", "format.md")) {
				t.Errorf("named JAD_PROMPT_FILES = %q, missing format.md", d1.Env["JAD_PROMPT_FILES"])
			}
			// Depth 2 checks:
			if d2.Env["JAD_AGENT_KIND"] != "subagent" || d2.Env["JAD_SUBAGENT_DEPTH"] != "2" {
				t.Fatalf("depth-2 kind=%q depth=%q", d2.Env["JAD_AGENT_KIND"], d2.Env["JAD_SUBAGENT_DEPTH"])
			}
			if d2.Env["JAD_PARENT_RUN_DIR"] != d1.Env["JAD_SUBAGENT_RUN_DIR"] {
				t.Errorf("depth-2 JAD_PARENT_RUN_DIR = %q, want depth-1 run dir %q", d2.Env["JAD_PARENT_RUN_DIR"], d1.Env["JAD_SUBAGENT_RUN_DIR"])
			}
			if d2.Env["JAD_SUBAGENT_RUN_DIR"] == "" || d2.Env["JAD_SUBAGENT_RUN_DIR"] == d1.Env["JAD_SUBAGENT_RUN_DIR"] {
				t.Errorf("depth-2 JAD_SUBAGENT_RUN_DIR = %q should differ from depth-1 %q", d2.Env["JAD_SUBAGENT_RUN_DIR"], d1.Env["JAD_SUBAGENT_RUN_DIR"])
			}
			if d2.Env["JAD_MESSAGES_FILE"] != filepath.Join(d2.Env["JAD_SUBAGENT_RUN_DIR"], "messages.jsonl") {
				t.Errorf("depth-2 JAD_MESSAGES_FILE = %q", d2.Env["JAD_MESSAGES_FILE"])
			}
		} else {
			wantSrc := filepath.Join(fixture.GlobalDir, "tools", "coding", "default.json")
			if d1.Env["JAD_SUBAGENT_SOURCE"] != wantSrc {
				t.Errorf("inline JAD_SUBAGENT_SOURCE = %q, want %q", d1.Env["JAD_SUBAGENT_SOURCE"], wantSrc)
			}
			if !strings.Contains(d1.Snapshots["JAD_SUBAGENT_FILE"], `"Inline explorer."`) {
				t.Errorf("inline subagent.json = %s", d1.Snapshots["JAD_SUBAGENT_FILE"])
			}
		}
	}

	t.Run("named folder and nested depth 2", func(t *testing.T) { runSubagentScenario(t, true) })
	t.Run("inline agent", func(t *testing.T) { runSubagentScenario(t, false) })
}

// §13: Fallback answering: JAD_MODEL_FILE names the fallback model file,
// JAD_MODEL_CONFIGURED_FILE names the primary model file, and model.json reflects the fallback.
func TestExecContextIntegrationFallbackAnswering(t *testing.T) {
	requirePython3(t)

	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"primary down"}}`)
	}))
	t.Cleanup(primary.Close)

	var mu sync.Mutex
	var reports = map[string]execProbeReport{}
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string            `json:"model"`
			Tools []json.RawMessage `json:"tools"`
			Input []json.RawMessage `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rec := recordedProviderRequest{Model: body.Model, Tools: body.Tools, Input: body.Input}
		mu.Lock()
		if decoded, err := decodeProbeToolOutputs(rec); err == nil {
			for k, v := range decoded {
				reports[k] = v
			}
		} else {
			mu.Unlock()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		hasOutput := len(reports) > 0
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		var events []string
		if !hasOutput {
			events = functionCallEvents("call-fb-exec", "exec", execProbeCallArgs(t, false))
		} else {
			events = messageEvents("fallback done", 1)
		}
		for _, ev := range append(events, "[DONE]") {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	t.Cleanup(fallback.Close)

	spec := layouttest.Spec{
		SessionID:           "demo",
		ToolDefinitionPaths: []string{subagentSampleTool(t, "exec.json")},
		Models: map[string]map[string]any{
			"openai/primary": {"provider": "openai", "model": "primary-model", "api_key_env": "FIXTURE_KEY", "base_url": primary.URL + "/v1"},
			"spare/backup":   {"provider": "openai", "model": "spare-model", "efforts": []string{"low", "medium"}, "api_key_env": "SPARE_KEY", "base_url": fallback.URL + "/v1"},
		},
		ProfileModels: []string{"openai/primary"},
		Native:        map[string]any{"exec": map[string]any{"spill": map[string]any{"enabled": false}, "result_max_bytes": 262144}},
		Settings: map[string]any{
			"max_tool_rounds": 4,
			"provider_retry":  map[string]any{"max_retries": 0},
			"model_fallback":  map[string]any{"models": []string{"spare/backup@medium"}, "cooldown_ms": 0},
		},
	}
	config, fixture := layoutConfig(t, spec, map[string]string{
		"JAD_API_TOKEN": integrationAPIToken,
		"FIXTURE_KEY":   "primary-secret-key",
		"SPARE_KEY":     "spare-secret-key",
	})
	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(service.Handler)
	t.Cleanup(func() { service.Close(); api.Close() })

	runHTTPSession(t, api.URL, `{"input":"trigger fallback"}`)

	mu.Lock()
	report := reports["call-fb-exec"]
	mu.Unlock()

	wantFallbackFile := filepath.Join(fixture.GlobalDir, "models", "spare", "backup.json")
	wantPrimaryFile := filepath.Join(fixture.GlobalDir, "models", "openai", "primary.json")
	if report.Env["JAD_MODEL_FILE"] != wantFallbackFile {
		t.Errorf("JAD_MODEL_FILE = %q, want %q", report.Env["JAD_MODEL_FILE"], wantFallbackFile)
	}
	if report.Env["JAD_MODEL_CONFIGURED_FILE"] != wantPrimaryFile {
		t.Errorf("JAD_MODEL_CONFIGURED_FILE = %q, want %q", report.Env["JAD_MODEL_CONFIGURED_FILE"], wantPrimaryFile)
	}
	if report.Env["JAD_REASONING_EFFORT"] != "medium" {
		t.Errorf("JAD_REASONING_EFFORT = %q, want medium", report.Env["JAD_REASONING_EFFORT"])
	}
	var modelSnap map[string]any
	if err := json.Unmarshal([]byte(report.Snapshots["JAD_MODEL_RESOLVED_FILE"]), &modelSnap); err != nil {
		t.Fatal(err)
	}
	if modelSnap["model"] != "spare-model" || modelSnap["api_key_env"] != "SPARE_KEY" {
		t.Errorf("fallback model.json = %v", modelSnap)
	}
	modelSec, _ := report.Manifest["model"].(map[string]any)
	if modelSec["fallback"] != true {
		t.Errorf("manifest model.fallback = %v, want true", modelSec["fallback"])
	}
	confSec, _ := modelSec["configured"].(map[string]any)
	confFile, _ := confSec["file"].(map[string]any)
	if confSec["alias"] != "openai/primary" || confFile["path"] != wantPrimaryFile {
		t.Errorf("manifest model.configured = %v, want alias openai/primary file %s", confSec, wantPrimaryFile)
	}
	assertNoSecretLeak(t, report, "primary-secret-key", "spare-secret-key")
}

// §13 & §6.3: Prompt snapshot equals sent prompt > 128 KiB, and during a 2-call batch
// JAD_MESSAGES_FILE holds earlier rounds + current assistant response (both calls) with no
// function_call_output yet; outputs appear after the batch completes.
func TestExecContextIntegrationLargePromptAndBatchVisibility(t *testing.T) {
	requirePython3(t)

	var mu sync.Mutex
	var firstPromptSent string
	reports := map[string]execProbeReport{}

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []json.RawMessage `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		if firstPromptSent == "" && len(body.Input) > 0 {
			var msg struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal(body.Input[0], &msg) == nil && len(msg.Content) > 0 {
				firstPromptSent = msg.Content[0].Text
			}
		}
		if decoded, err := decodeProbeToolOutputs(recordedProviderRequest{Input: body.Input}); err == nil {
			for k, v := range decoded {
				reports[k] = v
			}
		} else {
			mu.Unlock()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		hasOutput := len(reports) > 0
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		var events []string
		if !hasOutput {
			args := execProbeCallArgs(t, false)
			argJSON, _ := json.Marshal(args)
			events = []string{
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"call-batch-1","name":"exec","arguments":` + string(argJSON) + `}}`,
				`{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","call_id":"call-batch-2","name":"exec","arguments":` + string(argJSON) + `}}`,
				`{"type":"response.completed","response":{"id":"r-batch","status":"completed","model":"gpt-test","output":[]}}`,
			}
		} else {
			events = messageEvents("batch finished", 1)
		}
		for _, ev := range append(events, "[DONE]") {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	t.Cleanup(provider.Close)

	workspace := t.TempDir()
	largeDoc := strings.Repeat("Prompt line for >128KiB integration snapshot test.\n", 3200) // ~166 KiB
	spec := layouttest.Spec{
		SessionID:           "demo",
		Workspace:           workspace,
		CWD:                 workspace,
		ToolDefinitionPaths: []string{subagentSampleTool(t, "exec.json")},
		Models:              map[string]map[string]any{"openai/default": {"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL + "/v1"}},
		Native:              map[string]any{"exec": map[string]any{"spill": map[string]any{"enabled": false}, "result_max_bytes": 262144}},
		ProfileExtra:        map[string]any{"prompt_documents": []string{"large.md"}},
		Settings:            map[string]any{"max_tool_rounds": 4},
	}
	fixture := layouttest.Write(t, spec)
	writeFile(t, filepath.Join(workspace, "large.md"), []byte(largeDoc))

	config, err := LoadConfig(sessionfs.LoadOptions{
		WorkingDir:  fixture.Workspace,
		GlobalDir:   fixture.GlobalDir,
		Environment: map[string]string{"JAD_API_TOKEN": integrationAPIToken, "FIXTURE_KEY": "k"},
	})
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(service.Handler)
	t.Cleanup(func() { service.Close(); api.Close() })

	start := time.Now()
	runHTTPSession(t, api.URL, `{"input":"check prompt and batch"}`)
	t.Logf("large (>128 KiB) prompt + 2-call exec batch completed in %s", time.Since(start))

	mu.Lock()
	sentPrompt := firstPromptSent
	r1 := reports["call-batch-1"]
	r2 := reports["call-batch-2"]
	mu.Unlock()

	if len(sentPrompt) <= 128*1024 {
		t.Fatalf("sent prompt len = %d, want > 128 KiB", len(sentPrompt))
	}
	sum := sha256.Sum256([]byte(sentPrompt))
	wantSHA := hex.EncodeToString(sum[:])

	for _, r := range []execProbeReport{r1, r2} {
		if r.PromptBytes != len(sentPrompt) || r.PromptSHA256 != wantSHA {
			t.Errorf("system_prompt.txt bytes=%d sha=%s, want bytes=%d sha=%s", r.PromptBytes, r.PromptSHA256, len(sentPrompt), wantSHA)
		}
		joined := strings.Join(r.MessagesLines, "\n")
		if !strings.Contains(joined, "check prompt and batch") || !strings.Contains(joined, "call-batch-1") || !strings.Contains(joined, "call-batch-2") {
			t.Errorf("running JAD_MESSAGES_FILE missing user input or assistant response:\n%s", joined)
		}
		if strings.Contains(joined, `"function_call_output"`) {
			t.Errorf("running JAD_MESSAGES_FILE already contains function_call_output during batch:\n%s", joined)
		}
	}

	finalMessages, err := os.ReadFile(filepath.Join(profileState(fixture), "messages.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(finalMessages), `"function_call_output"`) ||
		!strings.Contains(string(finalMessages), `"call_id":"call-batch-1"`) ||
		!strings.Contains(string(finalMessages), `"call_id":"call-batch-2"`) {
		t.Errorf("final messages.jsonl missing batch outputs:\n%s", finalMessages)
	}
}

// §13: Worktree isolation: JAD_WORK_ROOT is the worktree, JAD_WORKSPACE_DIR is W.
func TestExecContextIntegrationWorktreeIsolation(t *testing.T) {
	requirePython3(t)
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	f := newSubagentFixture(t, map[string]any{
		"model":     "child.json",
		"tools":     []string{"skill", "exec"},
		"isolation": "worktree",
		"__exec":    map[string]any{"spill": map[string]any{"enabled": false}, "result_max_bytes": 262144},
	})
	f.provider.childFirstCall = [2]string{"exec", execProbeCallArgs(t, false)}

	gitIn(t, f.workspace, "init", "--quiet")
	gitIn(t, f.workspace, "add", "notes.txt")
	gitIn(t, f.workspace, "commit", "--quiet", "-m", "init")

	if body := f.run(t); !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}

	childReqs := f.provider.forModel("child-model")
	if len(childReqs) < 2 {
		t.Fatalf("child requests = %d, want >= 2", len(childReqs))
	}
	reports, err := decodeProbeToolOutputs(recordedProviderRequest{Input: childReqs[1].Input})
	if err != nil {
		t.Fatal(err)
	}
	report, ok := reports["call-child-exec"]
	if !ok {
		for _, r := range reports {
			report = r
			ok = true
			break
		}
	}
	if !ok {
		t.Fatalf("no exec probe report found in child output: %s", childReqs[1].Text)
	}
	wantW := filepath.Dir(filepath.Dir(filepath.Dir(f.sessionFile)))
	if report.Env["JAD_WORKSPACE_DIR"] != wantW {
		t.Errorf("JAD_WORKSPACE_DIR = %q, want W %q", report.Env["JAD_WORKSPACE_DIR"], wantW)
	}
	if report.Env["JAD_WORK_ROOT"] == "" || report.Env["JAD_WORK_ROOT"] == f.workspace || report.Env["JAD_WORK_ROOT"] == wantW {
		t.Errorf("JAD_WORK_ROOT = %q, want worktree distinct from W %q", report.Env["JAD_WORK_ROOT"], f.workspace)
	}
}

// §13 & N10.1: Unreadable path under a live bwrap sandbox (both writable and read_only with
// standby_pool > 0): variable unset and manifest records "readable": false.
func TestExecContextIntegrationSandboxUnreadableAndStandbyReadOnly(t *testing.T) {
	withPrivateTempDir(t)
	requireBwrap(t)
	_, realPython := requirePython3(t)

	var mu sync.Mutex
	reports := map[string]execProbeReport{}
	var callNum atomic.Int32

	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []json.RawMessage `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		if decoded, err := decodeProbeToolOutputs(recordedProviderRequest{Input: body.Input}); err == nil {
			for k, v := range decoded {
				reports[k] = v
			}
		} else {
			mu.Unlock()
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		hasOutput := false
		for i := len(body.Input) - 1; i >= 0; i-- {
			raw := string(body.Input[i])
			if strings.Contains(raw, `"function_call_output"`) {
				hasOutput = true
				break
			}
			if strings.Contains(raw, `"role":"user"`) {
				break
			}
		}
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		var events []string
		if !hasOutput {
			n := callNum.Add(1)
			readOnly := n > 1
			callID := fmt.Sprintf("call-sb-%d", n)
			events = functionCallEvents(callID, "exec", execProbeCallArgs(t, readOnly))
		} else {
			events = messageEvents("sandbox done", 1)
		}
		for _, ev := range append(events, "[DONE]") {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	t.Cleanup(provider.Close)

	workspace := t.TempDir()
	if real, err := filepath.EvalSymlinks(workspace); err == nil {
		workspace = real
	}
	outsideDir := t.TempDir()
	if real, err := filepath.EvalSymlinks(outsideDir); err == nil {
		outsideDir = real
	}
	readableDoc := filepath.Join(workspace, "readable-doc.md")
	outsideUnreadable := filepath.Join(outsideDir, "never-read.md")
	hiddenDoc := filepath.Join(workspace, "hidden-doc.md")
	writeFile(t, readableDoc, []byte("readable inside workspace"))
	writeFile(t, outsideUnreadable, []byte("never read"))
	writeFile(t, hiddenDoc, []byte("hidden inside workspace"))

	pythonRoot := filepath.Dir(filepath.Dir(realPython))
	spec := layouttest.Spec{
		SessionID:           "demo",
		Workspace:           workspace,
		CWD:                 workspace,
		ToolDefinitionPaths: []string{subagentSampleTool(t, "exec.json")},
		Models:              map[string]map[string]any{"openai/default": {"provider": "openai", "model": "gpt-test", "api_key_env": "FIXTURE_KEY", "base_url": provider.URL + "/v1"}},
		ProfileExtra:        map[string]any{"prompt_documents": []string{readableDoc, outsideUnreadable, hiddenDoc}},
		Native: map[string]any{
			"exec": map[string]any{
				"spill":            map[string]any{"enabled": false},
				"result_max_bytes": 262144,
				"standby_pool":     1,
				"runners": map[string]any{
					"python": map[string]any{
						"argv":     []string{realPython, "-c", "{code}"},
						"mode":     "arg",
						"ext":      ".py",
						"lib_env":  "PYTHONPATH",
						"template": "python",
						"standby":  "python",
					},
				},
			},
		},
		Settings: map[string]any{
			"max_tool_rounds": 4,
			"sandbox": map[string]any{
				"enabled":    true,
				"backend":    "bwrap",
				"executable": "bwrap",
				"tools":      []string{"exec"},
				"read":       map[string]any{"paths": []string{"{system}", "{workspace}", pythonRoot}},
				"write": map[string]any{
					"paths":      []string{"{workspace}", "{tmp}"},
					"plan_paths": []string{"{tmp}"},
				},
				"hide_paths": []string{hiddenDoc},
			},
		},
	}
	config, _ := layoutConfig(t, spec, map[string]string{"JAD_API_TOKEN": integrationAPIToken, "FIXTURE_KEY": "k"})
	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(service.Handler)
	t.Cleanup(func() { service.Close(); api.Close() })

	// Call 1: read_only=false -> outsideWritable is readable, outsideUnreadable & hiddenDoc are unreadable;
	// standby pool warms both rw and read_only forms.
	runHTTPSession(t, api.URL, `{"input":"writable sandbox call"}`)
	// Brief wait so background prewarmed read_only standby can initialize, then run read_only=true calls.
	time.Sleep(250 * time.Millisecond)
	runHTTPSession(t, api.URL, `{"input":"readonly sandbox call 1"}`)
	runHTTPSession(t, api.URL, `{"input":"readonly sandbox call 2"}`)

	mu.Lock()
	rw := reports["call-sb-1"]
	ro1 := reports["call-sb-2"]
	ro2 := reports["call-sb-3"]
	mu.Unlock()

	checkPromptManifest := func(label string, report execProbeReport, wantReadable map[string]bool) {
		promptSec, _ := report.Manifest["prompt"].(map[string]any)
		files, _ := promptSec["files"].([]any)
		if len(files) != 3 {
			t.Fatalf("%s manifest prompt.files = %v, want 3 entries", label, files)
		}
		for _, item := range files {
			entry, _ := item.(map[string]any)
			path, _ := entry["path"].(string)
			readable, _ := entry["readable"].(bool)
			if want, ok := wantReadable[path]; !ok || readable != want {
				t.Errorf("%s manifest prompt.files[%q].readable = %v, want %v", label, path, readable, want)
			}
		}
	}
	wantReadable := map[string]bool{
		readableDoc:       true,
		outsideUnreadable: false,
		hiddenDoc:         false,
	}
	if rw.Env["JAD_PROMPT_FILES"] != readableDoc {
		t.Errorf("rw JAD_PROMPT_FILES = %q, want %q", rw.Env["JAD_PROMPT_FILES"], readableDoc)
	}
	checkPromptManifest("rw", rw, wantReadable)

	for label, ro := range map[string]execProbeReport{"ro1": ro1, "ro2": ro2} {
		if ro.Env["JAD_PLAN_MODE"] != "0" {
			t.Errorf("%s JAD_PLAN_MODE = %q, want 0", label, ro.Env["JAD_PLAN_MODE"])
		}
		if ro.Env["JAD_PROMPT_FILES"] != readableDoc {
			t.Errorf("%s JAD_PROMPT_FILES = %q in read_only bwrap standby call, want %q", label, ro.Env["JAD_PROMPT_FILES"], readableDoc)
		}
		checkPromptManifest(label, ro, wantReadable)
	}
}

func mustJSONBytes(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
