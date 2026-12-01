# JAD Gap Remediation Plan (Filtered for Autonomous Linux VPS Operation)

> **Source inventory:** `docs/system-limitations-and-open-gaps.md` (149 open items across Domains 1–10; Domain 11 `HIST-*` excluded).
> **Target audience:** Decider (`jad/decider`) and Executor (`jad/executor`).
> **Scope:** Filtered remediation plan converting the 149 open inventory items into concrete, single-run executor steps (P0 + P1), an ops/live verification checklist, a deferred P2 backlog, and an explicit exclusion list.
> **Execution status (T-104):** Steps 1–15 are done (45 of the 46 planned items fixed, `SEC-13` rejected) and the inventory was reconciled in Stage 10. The counts in §1 below are the **pre-T-104 baseline**; the resulting inventory (131 open items in Domains 1–10, 45 in Domain 11) is in the "T-104 Execution & Reconciliation Summary" at the end of §1, and the commits are in the §3 roadmap.

---

## 1. JAD Target Architecture & Filtering Rules

Every item in `docs/system-limitations-and-open-gaps.md` was triaged against six binding goals:

1. **80% autonomous agent / 20% human:** Prioritize unattended reliability, self-healing, crash/restart recovery, runaway cost/concurrency protection, and memory/disk bounds. Deprioritize human Web UI polish.
2. **Remote profile connections (local or outside):** First-class support for connecting profiles across local and external/VPS JAD servers, including transport security, real-network verification, durable async results, and cross-hop cancellation.
3. **Linux-only:** Exclude all macOS (`seatbelt`), Windows, BSD, and non-Linux cross-build items.
4. **Tools are for agents only:** Fix misleading tool descriptions, schema mismatches, stale config-key error messages, and agent observability (`profile_info`, `profile_transcript`). Exclude human-only CLI/IDE polish.
5. **Limit the environment, not the tools:** Security is enforced by the container/sandbox (`bwrap`/overlay/namespaces), never by approval prompts or soft tool restrictions. Therefore, Linux sandbox escapes, races, and process leaks are **P0**, while approval/plan-mode/unsandboxed-tool limits are **Excluded**.
6. **1 master agent operating JAD + VPS admin:** One trusted master agent administers JAD and the VPS. Prioritize hot-reload/no-restart administration (workspaces, remote bindings, keys, rules, tool paths), admin API hardening, and 24/7 daemon stability.

### Accounting Summary (All 149 Open Items)

| Disposition | Count | Where Handled |
|---|---:|---|
| **P0 — Must Fix (Code + Integration Tests)** | 17 | Steps 1–10 |
| **P0 — Live Verification (Ops)** | 2 | Phase 6 (`TEST-01`, `TEST-02`) |
| **P1 — Should Fix (Code + Tests)** | 29 | Steps 2, 4, 6, 8, 9, 10, 11–15 |
| **P1 — Live / VPS Verification (Ops)** | 5 | Phase 6 (`SEC-10`, `PLAT-05`, `PLAT-08`, `PLAT-09`, `TOOL-08`) |
| **P2 — Fix Only When Hit** | 17 | Section 5 (Deferred Backlog) |
| **Excluded — Do Not Fix** | 79 | Section 6 (Explicit Exclusions) |
| **Total** | **149** | **100% of Domains 1–10** |

### T-104 Execution & Reconciliation Summary

The table above is the input baseline and is kept as it was. T-104 worked through it as follows (commits are in the §3 roadmap):

- **Delivered:** 45 of the 46 planned P0 + P1 items are fixed across Steps 1–15 (`3c0a485f` to `92a00f55`), each with tests. `SEC-13` was **rejected** at the Stage 8 decision gate (`OI-03`, Decision 78): a remote peer stays its own trust boundary and a remote caller cannot narrow or choose its sandbox. `SEC-17` was resolved with Option B (an enforced tunnel guard: `allow_insecure_tcp`, Decision 33), not TLS. Stage 10 reconciled the schema wording and the secondary design docs (`479f6854`) and this plan and the inventory (Step 16B, the commit that carries this summary).
- **Resulting inventory (`docs/system-limitations-and-open-gaps.md`):** Domains 1–10 went from 149 to **131** open items (`Active limitation` 48, `Open gap` 13, `Deferred` 22, `Accepted departure` 37, `Unverified` 11). 18 items were closed completely and moved to Domain 11 as `HIST-29` to `HIST-46` (`SEC-03`, `SEC-05`, `SEC-06`, `SEC-09`, `SEC-15`, `SEC-26`, `CORE-09`, `CORE-12`, `CORE-13`, `AGENT-03`, `AGENT-06`, `AGENT-15`, `WS-09`, `PROV-25`, `PERF-05`, `TEST-03`, `TEST-04`, `TEST-06`), so Domain 11 holds 45 items. The other 28 planned items (27 fixed, plus `SEC-13`, rejected) stay in Domains 1–10 with their residual boundary and an updated status.
- **Not part of T-104's code work:** the 7 Phase 6 live and VPS verification items (operator action), the 17 deferred P2 items (§5) and the 79 excluded items (§6).

---

## 2. Executor Operating Rules (Mandatory for Every Step)

When executing any step below, follow `EXECUTOR.md` strictly:

- **One step per run:** Execute only the single named `Current step`. Do not combine steps or pull in P2/Excluded items.
- **No hardcoded limits, timeouts, or toggles:** Every new cap, timeout, retention window, or guard must be backed by configuration with documented defaults, updated JSON schemas under `sample/schemes/`, and config validation tests.
- **Golden & regression discipline:**
  - Treat `messages.jsonl` as a golden contract (`messages-golden-diff` when affected).
  - Every bug fix requires a regression test checked with `mutate-check.sh`.
- **Verification gate:**
  - Iterate with `go test ./internal/<pkg>/...` (never raw `go test ./...`).
  - Finish with `verify-go.sh --race "<affected pkgs>"` and `git diff --check`.
  - Never run `npm run build` inside agent sessions (`EXECUTOR.md` rule); `UI-07` is a build/deploy script or doc update only.
- **Decision gates:** Steps marked **[DECISION GATE]** require explicit Decider/user selection before implementation; stop and return `NEEDS_DECISION` if the choice is not yet recorded in `task.md`.
- **Ledger & inventory sync:** When a step closes an item, record the decision/closure in `backend-go/DECISIONS.md` and update `docs/system-limitations-and-open-gaps.md` in the same step (or dedicated reconciliation commit if instructed).

---

## 3. Execution Roadmap (Steps 1–15)

Commits are verified against `git log` (T-104 ran the plan as sub-steps, so a few items ran in a different step than the plan lists, as noted). Stage 10 (schema wording and secondary design docs `479f6854`; this plan and the inventory, Step 16B) closed the task.

| Step | Priority | Gap IDs | Theme | Primary Packages / Areas | Status / Commits |
|---|---|---|---|---|---|
| **Step 1** | P0 | `CORE-16`, `AGENT-06` | Global budget cap + queue timeout | `internal/app`, `internal/sessionfs`, `sample/schemes/` | Done: `CORE-16` `3c0a485f`; `AGENT-06` `101c4847` |
| **Step 2** | P0/P1 | `SEC-03`, `SEC-15`, `SEC-26` | Sandbox validation, MCP confinement, worktree path guards | `internal/sessionfs`, `internal/tools/native`, `cmd/jad` | Done: `SEC-03` `29c53e69`; `SEC-15` `bfb38e89`; `SEC-26` `f8e904da` |
| **Step 3** | P0 | `SEC-05`, `SEC-06`, `WS-02` | Linux `bwrap` bind races, `core.hooksPath`, MCP/LSP data isolation | `internal/sessionfs`, `internal/worktree`, `internal/execenv` | Done: `SEC-06` `c20356a8`; `SEC-05` and `WS-02` `6bf88ee9` (`SEC-05` launcher part `8c29fbf3`) |
| **Step 4** | P0/P1 | `SEC-09`, `SEC-14`, `TOOL-01` | Overlay/holder crash cleanup, MCP PID reaping, `setsid` kill-escape | `internal/worktree`, `internal/tools/native`, `internal/asyncmgr` | Done: `SEC-09` `8c29fbf3`; `SEC-14` `cf80cbe9`; `TOOL-01` `9f51c31a` |
| **Step 5** | P0 | `SEC-17` **[DECISION GATE — CLOSED]** | Outside remote transport security (TLS/mTLS vs enforced tunnel) | `internal/remote`, `internal/remoteapi`, `internal/httpapi` | Done, Option B: `35838333` (client), `e7474a89` (server) |
| **Step 6** | P0/P1 | `PERF-05`, `PROV-25` | Sub-agent overflow compaction + stop false-positive overflow matches | `internal/app`, `internal/session`, `internal/tools/native` | Done: `PROV-25` `cbf4042d` (schema wording `479f6854`); `PERF-05` `f084087b` |
| **Step 7** | P0 | `CORE-11` | Persist queued `profile_message` & run-tree depth across restarts | `internal/app`, `internal/session`, `internal/asyncmgr` | Done: `2d4983db` (persistence), `14b1e8c3` (start recovery) |
| **Step 8** | P0/P1 | `WS-01` (partial), `WS-11`, `WS-09` | Master-agent hot ops: hot-add workspaces, rule/path reload, key CLI, admin hardening | `internal/app`, `internal/sessionfs`, `internal/httpapi`, `cmd/jad` | Done: `WS-01` `04b9780d`, `9483acc8`, `5a965987`; `WS-09` and `WS-11` `9483acc8`; `WS-11` `jad key` `914c690b` |
| **Step 9** | P0/P1 | `AGENT-12`, `AGENT-13`, `AGENT-05` | Remote API hot enable, durable remote async results, remote cancel cascade | `internal/remote`, `internal/remoteapi`, `internal/app`, `internal/tools/native` | Done: `AGENT-05` `75db2896`; `AGENT-13` `fc8d7a12`; `AGENT-12` `6d3428de`, `c2da206e` |
| **Step 10** | P0/P1 | `AGENT-03`, `AGENT-15`, `TEST-06` | Remote + real `bwrap` chain tests (§6), 2-hop key hiding, standby/info tests | `internal/app`, `internal/tools/native`, `internal/remote` | Done (tests only): `TEST-06` `6d207d56`; `AGENT-15` `c51ce041`; `AGENT-03` `ef672378` |
| **Step 11** | P1 | `CORE-04`, `CORE-07`, `CORE-12` | Checkpoint deadlock/recovery, mid-stream retry, corrupt backup self-heal | `internal/checkpoint`, `internal/session`, `internal/app` | Done: `CORE-04` `5d8896e5`; `CORE-07` `b52ea342`; `CORE-12` `7a46e695` (with `CORE-13` `d43943d6`) |
| **Step 12** | P1 | `CORE-09`, `CORE-13`, `CORE-17`, `CORE-18`, `SEC-25`, `PERF-01` | 24/7 VPS bounds: RAM/disk/metrics/debug/concurrency caps & delete cleanup | `internal/app`, `internal/session`, `internal/httpdebug`, `internal/serverconfig` | Done: `CORE-09` and `PERF-01` `49d4ce68`; `CORE-17` `9b52cd19`; `SEC-25` `5a8244fb`; `CORE-18` `eaabc9e9`; `CORE-13` `d43943d6` (run with Step 11) |
| **Step 13** | P1 | `SEC-12`, `SEC-13` **[DECISION GATE — CLOSED: rejected]**, `SEC-18`, `SEC-24` | Delegated hook/LSP confinement, same-host detection, harness git env, remote sandbox | `internal/sessionfs`, `internal/remote`, `internal/worktree`, `internal/tools/native` | Done: `SEC-12` `9b3c29aa`; `SEC-18` `e282c3f1`; `SEC-24` `fe0d5167`; `SEC-13` rejected (`OI-03`, Decision 78), no code |
| **Step 14** | P1 | `AGENT-09`, `AGENT-10`, `AGENT-17`, `AGENT-18`, `TOOL-12`, `TOOL-14` | Agent tool accuracy: MCP schema, resume, loop guard, `profile_info`, HTTP MCP SSE, `profile_transcript` | `internal/tools/native`, `internal/app`, `internal/plugins` | Done: `AGENT-09` and `TOOL-14` `2c455722`; `AGENT-10` and `AGENT-17` `098aa05e`; `AGENT-18` `cc036e67`; `TOOL-12` `881a03a1` |
| **Step 15** | P1 | `TEST-03`, `TEST-04`, `UI-07` | Verify/close race timeout doc, deflake 2 tests, deploy build pipeline doc/script | `.jad/exec/bash/verify-go.sh`, `internal/tools/native`, `internal/worktree`, docs | Done: `92a00f55` |

---

## 4. Detailed Step Specifications

### Phase 1 — Safety, Budget & Linux Sandbox Boundary (P0)

#### Step 1 — Autonomous Runaway Guardrails (`CORE-16`, `AGENT-06`)
- **Goal:** Prevent unattended 80% autonomous runs from burning unbounded API money or deadlocking forever in queues.
- **Changes:**
  1. **`CORE-16`:** Add a server-wide global budget cap across all workspaces/sessions (configurable cost & token ceilings, persistent storage, explicit reset/status API or CLI for the master agent). Count sub-agent tokens alongside sub-agent cost in session and server budgets.
  2. **`AGENT-06`:** Add a configurable queue wait timeout (`queue_timeout_ms` or equivalent) for top-level queued starts so queued runs fail cleanly with a structured timeout error instead of waiting indefinitely.
- **Schemas & Config:** Add new config keys and defaults to `sample/schemes/` and config loader validation tests.
- **Acceptance Criteria:**
  - Exceeding the server-wide cap across two different sessions blocks new turns/sub-agents cleanly and reports the cap error.
  - Sub-agent token usage is reflected in budget accounting.
  - A blocked top-level queued start times out after the configured queue wait bound and releases resources cleanly.
  - Regression tests verified with `mutate-check.sh`; `verify-go.sh --race "./internal/app/ ./internal/sessionfs/"` passes.

#### Step 2 — Sandbox Validation, MCP Confinement & Worktree Path Guards (`SEC-03`, `SEC-15`, `SEC-26`)
- **Goal:** Eliminate silent sandbox misconfigurations and ensure agents see accurate sandbox boundaries.
- **Changes:**
  1. **`SEC-03`:** Validate `sandbox.tools` names against known tool/hook identifiers during `jad check` (and emit loud warnings or fail on unknown names according to config validation conventions) so a typo like `exc` cannot silently leave `exec` unsandboxed.
  2. **`SEC-15`:** Propagate per-call `sandbox` overrides to MCP stdio servers started for that run, and update the target's `exec` tool description dynamically so it reflects the *active* sandbox rather than the agent's default sandbox.
  3. **`SEC-26`:** Reject or resolve `{workspace_dir}` safely in worktree-isolated `write.paths` (or fail `jad check`/load loudly when a worktree run grants writes to root `W` unintentionally) and check canonicalized absolute paths against `{profile_state}` in `write.paths` and `plan_write.paths`.
- **Acceptance Criteria:**
  - Misspelt `sandbox.tools` entry is caught by `jad check` and config tests.
  - Per-call `sandbox` confines MCP stdio tools and updates `exec` description text.
  - Absolute path pointing to `{profile_state}` is rejected just like the `{profile_state}` placeholder.
  - `verify-go.sh --race "./internal/sessionfs/ ./internal/tools/native/"` passes.

#### Step 3 — Linux `bwrap` Hardening (`SEC-05`, `SEC-06`, `WS-02`)
- **Goal:** Close real Linux `bwrap` isolation escapes and profile-folder write leaks.
- **Changes:**
  1. **`SEC-05` & `WS-02`:** Replace pre-bind path checks vulnerable to symlink-swap TOCTOU races with FD-pinned binds (`O_PATH` / `openat2` + `bwrap --bind-fd` / `--ro-bind-fd` on Linux) for session/profile data folders and write targets. Ensure MCP/LSP servers started in a session sandbox do not get other profiles' or unintended profile data folders writable. *(Ignore macOS `seatbelt` notes.)*
  2. **`SEC-06`:** Protect repository git hook execution by making resolved `core.hooksPath` read-only/blocked when it points into the workspace, and hide configured external worktree directories outside the git common dir.
- **Acceptance Criteria:**
  - Symlink swap between validation and `bwrap` exec cannot redirect binds outside intended directories (regression test).
  - Repo setting `core.hooksPath` inside the workspace cannot be modified by a sandboxed run.
  - External worktree dir outside git common dir is hidden inside sandbox.
  - `verify-go.sh --race "./internal/sessionfs/ ./internal/worktree/ ./internal/execenv/"` passes.

#### Step 4 — Linux Overlay, Holder, MCP & `setsid` Process Cleanup (`SEC-09`, `SEC-14`, `TOOL-01`)
- **Goal:** Guarantee zero leaked overlays, orphaned MCP servers, or escaped `setsid` child processes on a 24/7 Linux VPS.
- **Changes:**
  1. **`SEC-09`:** Make overlay `.overlay/<run>` registration crash-safe (write intent/marker before creation and sweep unregistered dirs on startup/reap); add periodic/bounded base-cache GC (not only on run start/end); use Linux `pidfd` for holder identity (Linux 5.3+); lock dead-server sub-agent manifest adoption with flock so two servers cannot both adopt it.
  2. **`SEC-14`:** Record per-run stdio MCP server PIDs/process-group info for crash reaping, add configurable option/grace for per-run stdio MCP shutdown (avoiding fixed 15s hangs), and add crash-cleanup integration tests on Linux.
  3. **`TOOL-01` *(Linux `setsid` reap only)*:** Ensure `exec` child processes that call `setsid` cannot escape kill/timeout cleanup on Linux (using PID namespace via `bwrap`/unshare, Linux `PR_SET_CHILD_SUBREAPER`, or cgroup kill where available, with tests verifying a `setsid sleep 60` child dies when `exec` is cancelled or times out). *(Explicitly EXCLUDE `fetch`/`notebook` helpers and `exec` tool bridge.)*
- **Acceptance Criteria:**
  - Simulated crash mid-`Create` is swept cleanly on next startup/reap.
  - Concurrent manifest adoption test passes under `-race` with single winner.
  - `setsid`-detached child launched by `exec` is terminated on cancel/timeout.
  - Unsandboxed/sandboxed per-run stdio MCP server is reaped on shutdown/crash.
  - `verify-go.sh --race "./internal/worktree/ ./internal/tools/native/ ./internal/asyncmgr/"` passes.

#### Step 5 — Outside Remote Transport Security (`SEC-17`) **[DECISION GATE — CLOSED: Option B]**
- **Status (T-104): CLOSED.** Option B (enforced tunnel/proxy guard) was chosen (Decision 33) and delivered in `35838333` (client) and `e7474a89` (server); Option A (TLS/mTLS) was not taken because the 2026-10-30 user decision removed HTTPS and the deployment runs over a VPN. Recorded in `backend-go/DECISIONS.md` "Cleartext remote transport needs `allow_insecure_tcp`" (lines 6717-6727). The option text below is kept as the record of the choice.
- **Goal:** Prevent bearer tokens and prompts from traversing the public/outside internet in cleartext HTTP.
- **Decision required before coding (select one in `task.md`):**
  - **Option A (Native TLS / mTLS):** Add optional TLS (server cert/key + client CA / pinned cert) to `remoteapi` and `https://` support in `remote` client, keeping plain HTTP allowed only for unix sockets / loopback (or explicit opt-in).
  - **Option B (Enforced Tunnel / Proxy Guard):** Keep JAD itself plain HTTP/unix-socket, but **refuse by default** to send bearer tokens over non-loopback/non-unix plain HTTP unless an explicit config flag (`allow_insecure_tcp: true` or trusted CIDR/VPN interface check) is set, and document the mandatory WireGuard/Tailscale/Caddy TLS setup for outside connections.
- **Acceptance Criteria:**
  - Plain HTTP bearer token leakage over public/external TCP is prevented by default.
  - Config schema (`sample/schemes/`) and tests cover loopback, unix socket, and external remote endpoints.
  - `verify-go.sh --race "./internal/remote/ ./internal/remoteapi/ ./internal/httpapi/"` passes.

---

### Phase 2 — 80% Autonomous Reliability & Recovery (P0)

#### Step 6 — Sub-Agent Overflow Compaction & False-Positive Guard (`PERF-05`, `PROV-25`)
- **Goal:** Let autonomous sub-agents survive long context runs without crashing, while preventing quota/rate-limit errors from triggering destructive compaction.
- **Changes:**
  1. **`PERF-05`:** Wire overflow compaction recovery into sub-agent runs (sharing the runner's compaction/overflow mechanism with configurable settings/defaults for sub-agents).
  2. **`PROV-25`:** Restrict overflow compaction triggering so HTTP/provider error classes that are clearly non-overflow (e.g., quota exceeded, billing, auth, rate limit 429) never trigger compaction even if their message text matches a substring pattern in `compaction.overflow.patterns`. Prefer structured adapter error codes (`context_length_exceeded`) first and scope substring fallback safely.
- **Acceptance Criteria:**
  - A sub-agent receiving `context_length_exceeded` compacts and continues its turn to completion.
  - A quota/429 error containing an overflow substring does NOT start compaction (verified with `mutate-check.sh`).
  - `verify-go.sh --race "./internal/app/ ./internal/session/ ./internal/tools/native/"` passes.

#### Step 7 — Restart-Resilient Queued Messages & Run Tree (`CORE-11`)
- **Goal:** Survive JAD restarts (e.g., master agent upgrading/restarting JAD or VPS reboot) without silently losing queued `profile_message` work or resetting lineage depth to 0.
- **Changes:**
  1. Persist pending queued `profile_message` requests and active run-tree depth/lineage state to disk under workspace/state storage with atomic writes + flock.
  2. On startup, restore queued `profile_message` entries (re-dispatching or marking recoverable per config) and preserve depth/chain counters for recovered runs so recursion/depth limits still hold across restarts.
- **Acceptance Criteria:**
  - Queued `profile_message` written before shutdown is recovered and executed after server restart.
  - Restored nested run preserves its pre-restart `depth` and enforces `max_depth`.
  - `verify-go.sh --race "./internal/app/ ./internal/session/ ./internal/asyncmgr/"` passes.

---

### Phase 3 — Remote Profile Connections & Master-Agent Hot Ops (P0/P1)

#### Step 8 — Master-Agent Dynamic Administration (`WS-01` [partial], `WS-11`, `WS-09`)
- **Goal:** Enable the 1 master agent to administer workspaces, remote bindings, keys, rules, and tool paths without restarting JAD, while hardening the admin surface on a VPS.
- **Changes:**
  1. **`WS-01` *(2 items only)*:**
     - Support adding/registering workspaces at runtime without restarting JAD (API/reload path with proper locking).
     - Harden the admin API (bind restrictions / auth token enforcement / explicit admin auth middleware so remote/VPS exposure cannot be hit unauthenticated).
     - *(Explicitly EXCLUDE: global profiles, automatic workspace discovery, same-user confidentiality, profile import command.)*
  2. **`WS-11`:**
     - Add a `jad` CLI subcommand (and/or authenticated admin endpoint) to issue/rotate remote binding keys and update server token-table rows cleanly without hand-editing.
     - Hot-reload `workspace.json` and `global.json` `profile_message` access/deny rules without restarting JAD.
  3. **`WS-09`:** Hot-reload `libraries.tool_definition_paths` changes (or reload on explicit admin reload call) without requiring a server restart.
- **Acceptance Criteria:**
  - New workspace added live is immediately usable via `profile_message` and HTTP API without restart.
  - Admin endpoints reject unauthenticated requests when hardened.
  - Key-issuing CLI generates valid client key + server token row that passes remote auth end-to-end.
  - Rule changes in `workspace.json`/`global.json` and `tool_definition_paths` take effect without restart.
  - `verify-go.sh --race "./internal/app/ ./internal/sessionfs/ ./internal/httpapi/ ./cmd/jad/"` passes.

#### Step 9 — Remote Profile, Async Results & Cancel Cascade Hardening (`AGENT-12`, `AGENT-13`, `AGENT-05` [remote])
- **Goal:** Make remote profile connections rock-solid for autonomous multi-host orchestration.
- **Changes:**
  1. **`AGENT-12`:** Allow toggling/reloading the remote API configuration without a full server restart; support listing/inspecting remote sub-agent runs where authorized (including configurable visibility for `persist_runs` and clear remote `profile`+`subagent` handling).
  2. **`AGENT-13`:** Add `ref_transcript` support for remote async runs; ensure missing result files return an explicit error/status rather than an empty `ref` with `cut: true`; add a configurable hub-side total size cap for remote result files and tie file cleanup to record retirement/explicit retention rather than losing results prematurely after `run_retention_ms`.
  3. **`AGENT-05` *(remote cancellation cascade only)*:** When a parent run is explicitly stopped/cancelled, propagate cancellation across remote hops so remote descendants stop instead of running orphaned and spending tokens. *(Keep normal-end background descendants running by design.)*
- **Acceptance Criteria:**
  - Hub-side remote result store enforces configured total-byte cap and retains result files for the configured durability window.
  - Cancelling a local parent run stops an active remote child run on a second test server.
  - Remote API can be enabled/reconfigured cleanly without losing running local sessions.
  - `verify-go.sh --race "./internal/remote/ ./internal/remoteapi/ ./internal/app/ ./internal/tools/native/"` passes.

#### Step 10 — Remote + Real `bwrap` Integration Tests (`AGENT-03`, `AGENT-15`, `TEST-06`)
- **Goal:** Close the missing integration test coverage across your core pillars (Linux `bwrap` + remote hops + state/info).
- **Changes:**
  1. **`AGENT-03`:** Implement unified-agent-runs design §6 tests: nesting pairs at multiple depths across a remote hop, real Linux `bwrap` execution at every chain level (skipped cleanly only if host lacks `bwrap`), pre-R3 manifest resume, and older remote caller compatibility.
  2. **`AGENT-15`:** Add tests verifying model-key hiding across all run events on targets and across two profile hops.
  3. **`TEST-06`:** Add a sandboxed `tool_smith` standby spill-mount test (T-069 M3-1) and an `app` integration test starting a live `SubagentManager` run to verify `profile_info` live-over-disk `status` precedence.
- **Acceptance Criteria:**
  - All new integration tests pass with `-race` on Linux.
  - `verify-go.sh --race "./internal/app/ ./internal/tools/native/ ./internal/remote/"` passes.

---

### Phase 4 — 24/7 VPS Daemon Stability & Hygiene (P1)

#### Step 11 — Self-Healing Checkpoints, Stream Retry & Backup Recovery (`CORE-04`, `CORE-07`, `CORE-12`)
- **Goal:** Ensure autonomous runs don't get permanently wedged by transient network drops, full checkpoint budgets, or one corrupt backup line.
- **Changes:**
  1. **`CORE-04`:** Resolve the `max_total_bytes` checkpoint refusal deadlock (allow controlled GC/pruning of oldest eligible checkpoints when over budget instead of staying permanently refused, and document/improve `interrupted` checkpoint recovery).
  2. **`CORE-07`:** Add configurable mid-stream retry/recovery behavior when a provider stream drops cleanly before committing tool execution (or safe turn retry with idempotency guard, configurable via provider retry settings).
  3. **`CORE-12`:** Add a configurable recovery mode or master-agent repair command/hook for a corrupt compaction backup record so a single malformed line does not permanently wedge all future compactions until manual file surgery.
- **Acceptance Criteria:**
  - Checkpoint store over `max_total_bytes` can prune and recover automatically without human intervention.
  - Simulated mid-stream provider EOF triggers configured retry and succeeds cleanly.
  - Corrupt backup record can be diagnosed and repaired cleanly via the new recovery path.
  - `verify-go.sh --race "./internal/checkpoint/ ./internal/session/ ./internal/app/"` passes.

#### Step 12 — Bounded Memory, Disk, Metrics & Concurrency for 24/7 VPS (`CORE-09`, `CORE-13`, `CORE-17`, `CORE-18`, `SEC-25`, `PERF-01`)
- **Goal:** Prevent slow memory leaks, disk exhaustion, and runaway concurrency on an always-on VPS daemon.
- **Changes:**
  1. **`CORE-09`:** Add configurable count and/or byte caps for finished-run retention, content cache, and `liveImages` (evicting oldest retired entries under pressure).
  2. **`CORE-13`:** Enforce a configurable maximum single-record byte limit in `scanBackupTurns` so one huge line cannot OOM the process.
  3. **`CORE-17`:** Bound `server.metrics` tool-name label cardinality (configurable max distinct labels with overflow bucket) and include sub-agent runs in run metrics.
  4. **`CORE-18`:** Clean up tool-manager directories and manifests when deleting a session *(skip session rename)*.
  5. **`SEC-25`:** Run `http_debug` pruning periodically/on write instead of once per process so long-lived daemons stay within `max_total_bytes`.
  6. **`PERF-01`:** Add a safe, documented default/guard for `server.max_concurrent_runs` (configurable; prevents unbounded goroutine fanout on a VPS; do not chase the N=1000 micro-benchmark refactor).
- **Schemas & Config:** Update `sample/schemes/` for all new caps/defaults.
- **Acceptance Criteria:**
  - Unit/stress tests verify eviction/caps for finished runs, `scanBackupTurns` huge lines, metrics overflow bucket, session-delete disk cleanup, `http_debug` ongoing pruning, and `max_concurrent_runs` enforcement.
  - `verify-go.sh --race "./internal/app/ ./internal/session/ ./internal/httpdebug/ ./internal/serverconfig/"` passes.

#### Step 13 — Isolation & Remote Boundary Refinements (`SEC-12`, `SEC-13` **[DECISION GATE — CLOSED: rejected]**, `SEC-18`, `SEC-24`)
- **Status (T-104): CLOSED.** `SEC-12` (`9b3c29aa`), `SEC-18` (`e282c3f1`) and `SEC-24` (`fe0d5167`) are done. `SEC-13` was **rejected** at the Stage 8 decision gate (`OI-03`, Decision 78): remote targets always govern their own sandbox, remote `sandbox` choices stay refused (`sandbox_unavailable`), and operators restrict remote callers with tighter remote profiles and token grants. Recorded in `backend-go/DECISIONS.md` "Stage 8: delegated worktree hooks/LSP, same-host remote identity, harness git env allowlists, and SEC-13 rejection" (lines 6862-6882).
- **Goal:** Tighten remaining Linux isolation and remote-routing edge cases.
- **Changes:**
  1. **`SEC-12`:** Ensure hooks and LSP servers of delegated/isolated runs are scoped to the isolated worktree/run directory rather than seeing the parent session folder.
  2. **`SEC-18`:** Improve same-host remote detection beyond loopback literals (e.g., server instance ID / host-workspace fingerprint handshake over `remoteapi`) so LAN/DNS/tunnel calls to the same JAD host/workspace still serialize and checkpoint properly.
  3. **`SEC-24`:** Strip sensitive model/API env vars from harness `git` subprocess environments (closing the remaining harness-git gap from the model-key filter work).
  4. **`SEC-13` *(Optional — [DECISION GATE]; rejected, see the status above)*:** Decide whether remote callers should be allowed to request a tighter named `sandbox` profile on a remote target, or whether remote targets always govern their own sandbox exclusively. Implement only if approved.
- **Acceptance Criteria:**
  - Delegated run hooks/LSP cannot read sibling session files outside the isolated root.
  - Same-host call over LAN/custom DNS name is detected via server fingerprint and serialized.
  - Harness `git` subprocess receives filtered environment without provider API keys.
  - `verify-go.sh --race "./internal/sessionfs/ ./internal/remote/ ./internal/remoteapi/ ./internal/worktree/"` passes.

---

### Phase 5 — Agent-Facing Tool Accuracy & Test Hygiene (P1)

#### Step 14 — Agent Ergonomics, MCP HTTP SSE & Tool Consistency (`AGENT-09`, `AGENT-10`, `AGENT-17`, `AGENT-18`, `TOOL-12`, `TOOL-14`)
- **Goal:** Make every agent-facing tool accurate, predictable, and reliable for autonomous agents and the master agent.
- **Changes:**
  1. **`AGENT-09`:** Ensure a toolset child with its own MCP server exposes its own tool schema to the model rather than the owner's mismatched schema (eliminating `validation_failed`).
  2. **`AGENT-10`:** Support resuming remote/child agent runs where persistence is enabled (or document/enforce exact resume contract cleanly).
  3. **`AGENT-17`:** Extend wait-for cycle detection beyond synchronous `profile_message` to cover async waits and cross-session cycles where trackable.
  4. **`AGENT-18`:** Make `profile_info` truncate cleanly (with truncation indicator) instead of failing hard with `too_large`; add timestamps and configurable status retention for local profile status; allow authorized master/admin profile full cross-profile inspection.
  5. **`TOOL-12`:** Fix `streamable_http` MCP capture wrapper so it preserves the SDK's standalone SSE stream hook and supports subscriptions over HTTP MCP servers.
  6. **`TOOL-14`:** Fix the stale retired key name (`tools.extension.transcript.line_max_bytes` → `tools.extension.profile_transcript.line_max_bytes`) in `backend-go/internal/tools/native/transcript_steps.go`, add a unit test for the `profile_transcript` constructor error wrap text, and add a flag to re-show the full tail on async "latest" blocks.
- **Acceptance Criteria:**
  - Regression tests for each of the 6 items pass, including `mutate-check.sh` on `AGENT-09`, `AGENT-18`, `TOOL-12`, and `TOOL-14`.
  - `verify-go.sh --race "./internal/tools/native/ ./internal/app/ ./internal/plugins/"` passes.

#### Step 15 — Test Gate, Flake Stabilization & Deploy Build Hygiene (`TEST-03`, `TEST-04`, `UI-07`)
- **Goal:** Make automated verification reliable for autonomous coding agents and prevent stale UI bundles on VPS deploys.
- **Changes:**
  1. **`TEST-03`:** Verify `.jad/exec/bash/verify-go.sh` already passes `-timeout 60m` on `--race` (confirmed present at line 17); run `./internal/tools/native/` race check if feasible and close `TEST-03` in `backend-go/DECISIONS.md` and `docs/system-limitations-and-open-gaps.md`.
  2. **`TEST-04`:** Stress-run and root-cause/stabilize `native.TestResumedRunIsAnAsyncHandleAndWaitStatusStopWorkOnIt` and `worktree.TestBaseCacheSurvivesServersChurningTogether` under `-race` load (eliminating timing races/sleeps).
  3. **`UI-07`:** Add/update the VPS deployment/release script or Makefile target to run `npm run build` in `frontend_new/` during **release/deployment** so `frontend_new/dist` cannot go stale on VPS deploys. *(Do NOT run `npm run build` inside the executor session; keep the `EXECUTOR.md` dev rule intact.)*
- **Acceptance Criteria:**
  - Both former flaky tests pass repeated `-race` stress runs reliably.
  - `TEST-03` reconciled accurately in docs.
  - Deploy build step documented/wired cleanly without breaking agent workflow.

---

### Phase 6 — Live & Target-VPS Verification Checklist (Ops — 7 Items)

These items require live LLM API keys, real external networks, or the target Linux VPS kernel and **cannot be satisfied with offline mocks**. Run them with the master agent / human operator once Phases 1–3 land:

| ID | Priority | Verification Action |
|---|---|---|
| **TEST-01** | **P0** | Run live end-to-end calls against all 4 protocols (OpenAI/OpenRouter Responses, Anthropic Messages, Chat Completions, Gemini Interactions) and record results & any field/error-wording fixes in `DECISIONS.md`. |
| **TEST-02** | **P0** | Run V10 live prompt-cache eval: verify OpenAI `cached_tokens` across multi-step turns and Anthropic `cache_creation_*` / `cache_read_*` across a 3-turn `anthropic-1h` session; record measurements. |
| **PLAT-05** | **P1** | *(Real-network remote test only; Windows excluded)* Test `profile_message`, remote `subagent`, `profile_transcript`, and `profile_list` over a real network between two Linux hosts. |
| **TOOL-08** | **P1** | *(Live second-server test only; UI/accuracy benchmark excluded)* Verify lazy tool loading/calls across a live two-server remote setup. |
| **SEC-10** | **P1** | *(Linux subset only; APFS/macOS excluded)* Run `jad check` and overlay/sandbox smoke tests on the target Linux VPS (bwrap version, AppArmor profile, unprivileged overlay, Git submodules/LFS if used). |
| **PLAT-08** | **P1** | Confirm target Linux VPS has `bwrap 0.10+`, `nsenter`, and working unprivileged user namespaces (or Ubuntu AppArmor override configured). |
| **PLAT-09** | **P1** | Confirm Go `1.27.x` toolchain version in the VPS build/deployment environment. |

**Status (T-104 closure):** all 7 items stay open for operator execution on the live environment; nothing in T-104 closed or waived them. `PLAT-09` was refreshed by T-103 (`577e0fcc`: `go.mod` requires `go 1.27.0`, tested locally on go1.27.4) and stays `Unverified` in the inventory until the deployment toolchain is confirmed.

---

## 5. Deferred Backlog — P2 (17 Items: Fix Only When Hit)

Do **not** include these in executor steps unless explicitly promoted by Decider:

- **SEC-19:** Hook coverage limits (`post_edit` off by default, run hooks not firing on sub-agents).
- **CORE-06:** Multiple JAD servers sharing one tool-storage folder (`handle_foreign`, simultaneous signal read).
- **CORE-10:** `beginSubscribe` encodes frames under `r.mu` (P3-06).
- **CORE-19:** Fork holds a single very large turn in memory.
- **CORE-21:** `jad` has no `--help` or `version` command *(adding `jad version` is trivial if master agent wants it)*.
- **AGENT-11:** Zero-step handed-off child answers 404 after prune.
- **WS-06:** Own models pin/ambiguity and unserved-workspace deletion guard.
- **TOOL-05:** `tool_smith` bridge cannot reach MCP tools *(Windows part excluded)*.
- **TOOL-10:** `code_context` unbuilt stale flag & cross-process task-file lock.
- **TOOL-13:** *(MCP header timeout only; `eval`/web command items excluded)*.
- **PROV-11:** *(Anthropic `tool_result.is_error` mapping only; batch/`count_tokens`/prefill excluded)*.
- **PROV-28:** *(`image_store` file pruning only; URL/gif/tiling excluded)*.
- **PERF-06:** MCP client sends no progress tokens / no in-run tool-list refresh.
- **PERF-07:** Start-time scan reading every session/profile `setting.json` (monitor as VPS session count grows).
- **UI-02:** Open Web UI panel loses link when live message commits.
- **UI-04:** Sub-agent transcript panel polling rescans from 0; closed button doesn't show running state.
- **UI-06:** One-time real-browser smoke check of recent Web UI changes for the 20% human dashboard.

---

## 6. Explicitly Excluded — Do Not Implement (79 Items)

Executors and Deciders must **not** spend time on these items unless project goals change:

1. **Non-Linux / Platform Portability (6 items):** `SEC-04`, `PLAT-01`, `PLAT-02`, `PLAT-03`, `PLAT-04`, `PLAT-06`.
2. **Aligned with "Limit Environment, Not Tools" (7 items):** `SEC-01`, `SEC-02`, `SEC-16`, `SEC-22`, `SEC-23`, `AGENT-14`, `TOOL-04`.
3. **Human-Only / 20% Web UI Polish / Non-Agent Features (9 items):** `WS-08`, `WS-10`, `WS-14`, `TOOL-11`, `PROV-27`, `PERF-03`, `UI-01`, `UI-03`, `UI-05`.
4. **Provider Edge Features & Accepted Protocol Departures (24 items):** `PROV-01`, `PROV-02`, `PROV-03`, `PROV-04`, `PROV-05`, `PROV-06`, `PROV-07`, `PROV-08`, `PROV-09`, `PROV-10`, `PROV-12`, `PROV-13`, `PROV-14`, `PROV-15`, `PROV-16`, `PROV-17`, `PROV-18`, `PROV-19`, `PROV-20`, `PROV-21`, `PROV-22`, `PROV-23`, `PROV-24`, `PROV-26`.
5. **Accepted Architecture Trade-offs, Refactors & Legacy Debt (33 items):** `SEC-07`, `SEC-08`, `SEC-11`, `SEC-20`, `SEC-21`, `PLAT-07`, `CORE-02`, `CORE-03`, `CORE-05`, `CORE-08`, `CORE-14`, `CORE-15`, `CORE-20`, `AGENT-01`, `AGENT-02`, `AGENT-04`, `AGENT-07`, `AGENT-08`, `AGENT-16`, `WS-05`, `WS-07`, `WS-12`, `WS-13`, `WS-15`, `TOOL-02`, `TOOL-03`, `TOOL-06`, `TOOL-09`, `TOOL-15`, `TOOL-16`, `PERF-02`, `PERF-04`, `TEST-05`.
