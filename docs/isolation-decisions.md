# Decisions on `docs/isolation-sandbox-design.md` §R6

Records the decisions on every item of the design's "Decisions requiring approval" table. The design
document remains the normative source for the mechanisms; this file records what was chosen, why, in
which phase, and what still needs the user.

## D1–D14

| # | Verdict | Decision | Reason | Phase |
|---|---|---|---|---|
| D1 | accept | Overlay + per-run bwrap holder on Linux where probed; `git worktree add` checkout elsewhere. fuse-overlayfs rejected. | Both paths enforce the same rules and differ only in cost; fuse-overlayfs would be host-visible and needs a daemon. P0 must confirm `--overlay` and overlay sources on the host with destinations on tmpfs, else `auto` falls back to checkout. | checkout P3, overlay P4 |
| D2 | accept with correction | Normal calls stay `enabled: false`; a `read_only` or plan-mode exec call runs in the plan-mode environment wherever a backend probes OK, even when the sandbox is off. | Turning the sandbox on for writer calls would change every install's environment; narrowing only `read_only`/plan-mode calls narrows only. | P5 |
| D3 | accept (user, 2026-11-09) | Remove `read_only_calls` together with the D2 correction; `read_only` then counts only where a sandbox enforces it. On a host where no bwrap or seatbelt works, plan mode refuses every exec call with code, with an error that says why. | Removal alone would make every `read_only` call a writer on a default install and plan mode would refuse all exec. Lands after P1 closes S3. | P5 (implemented) |
| D4 | accept | `sandbox.read.paths` is deny-by-default as a key with default `["/"]`; a write path is always readable. `hide_paths` and the fixed `.git/hooks`/`.git/config` protections still beat `write`. | This is the user's `read → paths`; the `["/"]` default keeps today's behaviour and write-wins is applied where the environment is built. | P2 |
| D5 | accept with correction | The credential list is the **default value** of `hide_paths` (so it is overridable) and is longer: `{home}/.ssh`, `.gnupg`, `.aws`, `.kube`, `.config/gcloud`, `.azure`, `.config/gh`, `.git-credentials`, `.netrc`, `.npmrc`, `.pypirc`, `.cargo/credentials`, `.docker/config.json`, `.jad/auth` (jad's credential directory, `{home}/.jad/auth`, where the since-removed `openai-auth`/`claude-auth` tools wrote `openai-codex.json` and `claude-oauth.json`; it stays hidden so a leftover file is unreadable to children). | Hiding narrows the environment and changes no tool; as a default a profile that needs ssh/gh can replace it. | P2 |
| D6 | accept | `isolation.share_paths` defaults to empty; guessing dependency folders is speculative. Document that an `npm install`-style write fails in a run. | Prefer backend defaults over speculative abstraction. | P4 |
| D7 | accept as first scope **[USER]** | Sandboxing confines every profile run including the interactive session; only the private worktree is delegated-only (subagents, `profile_message` targets). | The confinement half of the request is met for every profile run; a session-lifetime worktree needs an integrate step and is additive later. | P2 sandbox, P3 delegated isolation |
| D8 | accept | No new tool argument for a run's base branch; dependencies via resume or merge. | Resume and merge already cover dependent runs. | P3 |
| D9 | accept | exec/tool_smith `paths` stays the working-directory gate. | An existing key unsandboxed sessions still need; refusing it under a sandbox would add a tool-level limit. | — |
| D10 | accept with correction | An isolated run uses the session's stdio MCP servers (documented), and such a run **counts as changing the workspace** so it is never scheduled or checkpointed as a reader. Per-run stdio servers for isolated runs: P6 (done 2026-11-10, see "P6 implementation"); the scheduling rule stays. | Without the scheduling rule an isolated run can write the session folder through an MCP server. | doc P3, fix P6 (done) |
| D11 | accept with sunset | Old spellings `writable_paths`/`plan_writable_paths` accepted now; both forms set is refused; refused by name in P5. | Existing configs keep loading and the old names disappear on a schedule. | P2, refusal P5 |
| D12 | accept | `isolation.base` defaults to `head`; `working` is opt-in. | Keeps current behaviour for existing isolated agents. | P3 |
| D13 | accept | Agents' git works on a detached HEAD; branches and tags fail by environment, and the tool description says so. | Refused by a read-only directory, not by a tool. | P3 |
| D14 | accept | Depend on `nsenter` to join the holder; `jad check` reports it missing and `auto` falls back to checkout. | Go cannot join a user namespace itself; a C helper is more to maintain. | P0 check, P4 |

## D15–D28

| # | Verdict | Decision | Reason | Phase | [USER] |
|---|---|---|---|---|---|
| D15 | accept | Templates are flat files `.jad/sandbox/<name>.json` referenced as `<name>`; a sub-folder is refused. | Follows the user's example and agent-folder naming; cheap to reverse before release. | P2 | |
| D16 | accept with correction | A reference may override a template per key with `{"template": n, …}`, merged like settings layers (objects per key, arrays replace) before normalising; "write implies read" is applied once, after the merge. | A profile can adjust one environment without copying it; applying the rule after the merge means an override can never write a path it cannot read. | P2 | |
| D17 | accept | No template chaining: `template` inside a template is refused. | `extends` costs little later; chains hide what a run can touch. | P2 | |
| D18 | accept with correction | An agent template that widens its parent is refused at load, naming agent, template and path; read containment is checked against the parent's read ∪ write, write against the parent's write. | Silently cutting it would run the agent in an environment nobody wrote. | P2 | |
| D19 | accept | A template file must state `enabled` or is refused. | A file named to confine runs must say whether it confines them. | P2 | |
| D20 | **reverse the design** (user: yes, 2026-11-09) | A `profile_message` target is narrowed by the caller's resolved sandbox exactly like a sub-agent: a target with no sandbox inherits the caller's; a target whose own template is wider is refused (`widens:`); a per-call `sandbox` narrows further. | Otherwise a confined profile can delegate to an unconfined one — the same kind of escape as the writable `.git/hooks`, against "limit the environment". | P2 | [USER] |
| D21 | accept | `sandbox_choice` is an explicit list of template names. | The config owner decides which environments are offered; dropping a file in `.jad/sandbox/` never offers it. | P2b | |
| D22 | accept with correction | A resume without `sandbox` keeps the source run's recorded template, re-resolved by name and narrowed again by the current agent and session; a missing or now-widening template refuses the resume, as does a choice that changes `isolation.mode`. | Falling back to the agent's default could silently widen a run started narrower. | P2b | |
| D23 | accept with correction | Child tools and MCP servers for a chosen template are built lazily and cached per (agent, template); `NarrowSandbox` for every (agent, choice) pair is computed at load. | Choices nobody makes start no MCP servers, while a broken environment is still caught at load. | P2b | |
| D24 | accept with correction | `Resolve`/`LoadSessionSettings` take `sessionfs.RunChoice{ModelPath, Sandbox, Ceiling}` where `Ceiling` is the caller's resolved sandbox; `lockedConfigKey` hashes both. | The sandbox travels as a resolved object, not a string, and two adjacent strings could be swapped silently. | P2 struct + Ceiling, P2b Sandbox | |
| D25 | accept (user) | `sandbox.tools` is independent of the run's tool set: a listed tool the profile (`tools.allow`/`deny`), toolset or agent catalog does not have is accepted and has no effect; any tool name is accepted (one that starts no child does nothing), a duplicate counts once; only a non-array, empty array or blank name is refused. | One template must serve profiles and sub-agents with different tool sets; the user ruled the list is a filter, not a check. | implemented 2026-11-09 (loader + schema) | user |
| D26 | accept (user) | Additive `read.add_paths`, `write.add_paths`, `write.add_plan_paths` and `add_hide_paths`: concatenated across template and layers, folded into their keys by `normalizeSandbox` after the merge, before "write implies read". `paths` and `hide_paths` still replace (D16, D5). | A profile or session adds one path without copying the template's list; `add_hide_paths` adds a secret without dropping the D5 defaults. | P2 | user |
| D27 | accept (user) | `{session_dir}` placeholder = the session's state folder (`ExecutionContext.SessionDir`); the session's records and settings stay read-only in a sandbox even under a writable path. | Per-session paths without per-session lists; a run must not rewrite its own transcript or settings. | P2 | user |
| D28 | accept (user) | `catalogs.sandbox` is an absolute path, a path relative to the root setting's directory, or `{cwd}/…` resolved per session against the session's `cwd` (never a sub-agent's worktree); the resolved folder is bound read-only in every sandbox. | Project-local templates; a sandboxed run must not widen its own next environment by editing a template. | P2 | user |

## Corrections to the design

1. **D2/D3 coupling.** §12 P5 as written either keeps the promise or breaks plan mode on a default
   install. Enforce `read_only`/plan-mode calls wherever a backend probes OK, then remove
   `read_only_calls`.
2. **D5** is the default value of `hide_paths`, not a fixed rule, and the list is longer (see D5).
3. **D10** needs the scheduling rule: an isolated run using stdio MCP counts as changing the
   workspace.
4. **D20** is reversed: targets are narrowed by the caller (see D20).
5. **§14.4 step 3:** apply "write implies read" in `normalizeSandbox` after the layers are merged,
   never inside a single layer's `{template, …}` expansion.
6. **§14.5 table:** split the combined `read.paths`, `write.paths`, `write.plan_paths` row into a
   read row and a write row: every child `read.paths` entry must lie inside the parent's
   read ∪ write; child `write.paths`/`write.plan_paths` entries inside the parent's write.
7. **§14.4 step 6:** replace "they are separate sessions and are not narrowed by the caller (D20)"
   with the D20 rule: the target's resolved sandbox is narrowed by the caller's (§14.5, compared
   as in correction 8); a target with no sandbox inherits the caller's, and a wider target template
   is refused with `widens:`.
8. **§14.5 (new note):** for a target in another session root compare expanded absolute paths, not
   placeholders; `{tmp}` stays per-run scratch and is compared by placeholder.
9. **§14.3, last paragraph:** keep "a catalog with `profile_message` is never a reader" even after
   D20, but replace its reason "(which reaches another session the template does not confine, D20)":
   after D20 the target is narrowed by the caller, and the rule holds because the target still runs
   its own session's stdio MCP servers (D10).
10. **§15.4 profile_message step 5:** replace the whole sentence "It is not narrowed by the
    caller's (D20 stands); a caller that wants its delegate confined names a template." with: the
    target's resolved sandbox is first narrowed by the caller's (`RunChoice.Ceiling`, D20/D24) — a
    target with no sandbox inherits the caller's, a wider target template is refused with
    `widens:` — and a per-call `sandbox` then narrows it further.
11. **§15.4 subagent step 5:** a resume re-resolves the recorded template by name and narrows it
    again by the current agent and session; no fallback to the default; a missing or now-widening
    template refuses the resume, as does a choice that changes `isolation.mode` (D22).
12. **§15.4 subagent step 4:** narrowing for every (agent, choice) pair is computed at load; only
    tools and MCP are lazy; the cache is dropped with the settings stamp (D23).
13. **§15.4 profile_message step 4 and §12 (P2/P2b):** add `Ceiling` to `RunChoice` and to the
    `lockedConfigKey` hash in P2; P2b adds `Sandbox` (D24, D20).

## Needs the user

1. **D3 — answered 2026-11-09: yes.** On a host with no working sandbox plan mode refuses exec
   code, with a clear error; everywhere else plan mode runs every exec call in the plan-mode
   environment (see "P5 implementation").
2. **D7:** "Profiles' sandboxes will confine the interactive session, but it keeps editing your
   checkout in place. Do you also want interactive sessions to work in a private worktree with an
   explicit integrate step?"
3. **D20 — answered 2026-11-09: yes, narrow by the caller.** A profile reached through
   `profile_message` from a sandboxed caller is confined by the caller's sandbox; a target with no
   sandbox inherits the caller's, and a target whose own template is wider is refused with `widens:`.
   Corrections 7, 8, 10 and 13 and D24's `Ceiling` are therefore part of P2, no longer waiting.

## Implementable now without user input

D1, D2 (normal calls stay off), D4, D5, D6, D7 (delegated scope), D8, D9, D10 (with the scheduling
rule), D11 (with the sunset), D12, D13, D14, D15, D16, D17, D18, D19, D21, D22, D23, D26, D27, D28, D24 (`RunChoice`
and `Sandbox`; `Ceiling` waits on D20).

P0, P1, P3 and P4 can start now in the order of §12, and so can all of P2 (D20 is answered, so the
narrowing of `profile_message` targets by the caller and D24's `Ceiling` are in it). D3's removal of
`read_only_calls` (P5) was implemented once D3 was answered.

## Phase risk

The S5 fix relies on bwrap `--bind-fd`, which is unverified. This record places the S5 fix in P1,
following §12 (P1 "Depends on: P0 for S5 only"), because S5 already exists with today's
`writable_paths`. If P0 finds the installed bwrap lacks `--bind-fd`, P1 must refuse write paths that
lie under a writable parent instead of binding them, and P2 keeps that refusal for `write.paths`.

## P0 results (2026-11-09, the cloud container this phase was built in)

Measured with `bwrap` and the commands of P1's tests; nothing here was measured on the design's own
machine (§1.8), on macOS or on Ubuntu with AppArmor.

| Check | Result |
|---|---|
| bwrap | 0.9.0 (Ubuntu package `bubblewrap 0.9.0-1ubuntu0.3`), unprivileged user namespaces work, kernel 6.18 |
| `--overlay-src`/`--overlay` | **absent** (needs bwrap ≥ 0.10): the overlay materialiser (P4) cannot be tested here; `auto` must fall back to checkout on this host |
| `--bind-fd` | present, and the descriptor is **not** inherited by the child (`/proc/self/fd` of the child has no fd 7) |
| `nsenter` | present (`/usr/bin/nsenter`) |
| git | 2.43.0, so `merge-tree --write-tree` (≥ 2.38) is available for P3 |
| A read-only bind of `.git/hooks` alone | does **not** stop the run renaming `.git` itself away (rename of a folder that holds a mount point succeeds) — so S1 needs `.git` pinned by its own bind; pinned, rename, unlink and writes fail with `EBUSY`/`EROFS` |
| `--tmpfs X`, then a bind inside X, then `--remount-ro X` | works: X is empty and read-only, the bind inside keeps its own mode |
| A named pipe on a read-only bind | **is still writable** (`echo > fifo` succeeds): S3 cannot be closed by read-only binds, the other sessions' temp folders must be hidden |
| AppArmor user-namespace restriction, seatbelt `(deny file-read*)`, `{system}` on macOS | not testable here (no AppArmor profile in the container, no macOS) |

## P1 implementation (2026-11-09)

What P1 changed, and where it departs from the design text:

1. **S1/S2 host git** (`worktree/worktree.go`): every git command of `worktree` runs with
   `-c core.hooksPath=/dev/null -c core.fsmonitor=false`. With `commit_hooks` on, the commit Finish
   makes keeps the repository's hooks (it is what the setting asks for) and only drops the fsmonitor;
   the design moves those hooks into the run's environment in P3. Checkpoint git is unchanged
   (accepted in R2: own `GIT_DIR`, fixed config).
2. **S1/S2 sandbox** (`tools/native/sandbox_rules.go`): when a writable path covers the git common
   directory it is pinned (`--bind` onto itself; seatbelt: write of the folder's own name denied),
   `hooks` is read-only (a missing one becomes an empty read-only folder, which bwrap creates as an
   empty folder on the host), and `config`, `config.worktree` and the linked worktree's own
   `config.worktree` are read-only when they exist. Not covered: a `core.hooksPath` that the
   repository's config already points into the workspace (for example husky's `.githooks`) stays
   writable under `{workspace}`; jad's own host git ignores it (item 1), the user's git does not.
   *T-104 `SEC-06` closed this:* a configured `core.hooksPath` inside a writable folder is bound
   read-only.
3. **S3** — `{tmp}` is the call's own folder `<temp>/jad-sandbox-<uid>/<16 hex>` (0700, owner
   checked), keyed by session key, workspace root **and plan-mode form**: the design keys it per
   session and run only; the form is added because a `read_only`/plan-mode call sharing a folder with
   writer calls could feed a waiting writer standby's code pipe (P0: pipes stay writable on read-only
   binds), which R1 requires closed before `read_only_calls` goes. The whole `jad-sandbox-<uid>`
   folder is hidden in every bwrap/seatbelt sandbox except the call's own folder; the child's
   `TMPDIR` is set to it (bwrap `--setenv`, seatbelt through `/usr/bin/env`); exec and tool_smith
   scratch dirs (and standbys) are made in it. The uid is in the name so users of one machine never
   share the root. A process outside a call (stdio MCP server, `jad check`) keeps the system temp
   folder as `{tmp}`. Folders untouched for `staleScratchAge` are swept at startup with the other
   scratch.
4. **S4** — `<common>/worktrees` and `<common>/jad-worktrees` are hidden (empty, read-only) in every
   sandbox; the call's own admin folder and own run folder are shown again, writable when they were.
   A configured `tools.native.subagent.worktree.dir` outside the common directory is not hidden.
   *T-104 `SEC-06` closed this:* such a directory is hidden too, except the call's own run.
5. **S5** — **not** `--bind-fd`: a writable path is left out of the binds when resolving it, name by
   name, looks a name up in a folder another writable path covers (so a sandboxed call could have
   renamed or replaced it). The covering bind already makes whatever is really there writable, so
   nothing legitimate is lost, and a symlink planted in its place no longer redirects a bind. Kept
   paths are bound by their resolved name. The rule closes the swap from inside one session's
   sandboxes without passing descriptors through every launch path (MCP's `SandboxCommand` has no way
   to pass files). Left open: a swap by a *different* session whose writable set covers this
   session's writable path's parent, during the microseconds between resolving and bwrap's own open;
   `--bind-fd` (present here, P0) would close it and stays the follow-up. *T-104 `SEC-05` closed this
   follow-up:* bwrap gets `openat2`-pinned bind fds (`--bind-fd`/`--ro-bind-fd`, and the holder's
   launcher through `ExtraFiles`); a holder launch resolves inside the holder's mount, and
   read-only and network covers stay bound by name. Changed behaviour: a
   writable path that is a symlink out of another writable path (e.g. `{workspace}/cache` →
   `~/.cache`) is no longer made writable; list its target instead.
6. **U1** — hooks fired for a tool call (`pre_tool`/`post_tool`, `post_edit`) start in
   `callSandbox` of that call, so plan mode and `read_only` reach them, with the call's `{tmp}`. Run
   events (`run_start`, `stop`, …) carry no call and still use the configured sandbox.
7. **Recover** — a run that was queued or running when the server stopped, and has a worktree
   record without an outcome, is finished at the next start (`worktree.Open` + `Finish`: committed to
   its branch, folder removed); a folder that is gone is recorded as a worktree error. It uses the
   `tools.native.subagent.worktree` settings of the session that builds the manager, the only ones
   known at startup (as `keep_finished`).
8. **Not covered in P1 (P2):** the in-process `write`/`edit` tools are not sandboxed and no default
   path rule refuses `.git` (the only `.git` default is the file listing's ignore list,
   `sessionfs/file_settings.go:53`), so a model can still write `.git/hooks/*` through them; P2's
   in-process mirror of the environment (§2.4, §9.3) closes it. **Corrected in P2:** this was
   wrong. `write` and `edit` were removed before P1 (`sessionfs/tool_shape.go`, `removedNativeTools`:
   every write goes through `exec`), so no in-process tool writes the project. The in-process
   tools left (code_context, read_image, the lsp tool's file view, transcript) only read; P2
   mirrors the environment for them (item 9 of the P2 record).

## P2 implementation (2026-11-09)

What P2 changed, and where it departs from the design text. Verified on this container's
bwrap 0.9.0; nothing was run on macOS.

1. **Settings** (`sessionfs/sandbox.go`): `read.paths` / `read.add_paths` (default `["/"]`),
   `write.paths` / `write.add_paths` / `write.plan_paths` / `write.add_plan_paths` (the older
   `writable_paths` / `plan_writable_paths` still load; one object with both spellings of one
   list is refused, D11), `add_hide_paths`, `isolation.mode`, `template`; `lsp` in `SandboxTools`;
   placeholders `{session_dir}` and `{system}` (a read path of its own only). Each `add_` list is
   folded into its list, then every write path (both forms) is added to the read paths unless
   `"/"` is readable (D16 correction). `hide_paths` defaults to the D5 credential list.
   `isolation` accepts only `mode` (`base`, `materialize`, `share_paths` are P3/P4 and refused);
   it is read even when `enabled` is false. A sandbox built in code with nil `ReadPaths` reads the
   whole file system.
2. **Templates** (`sessionfs/sandbox_template.go`): `catalogs.sandbox` (default `.jad/sandbox`;
   absolute, relative to the root setting, or `{cwd}/…` per session, D28); a name is read with
   `readRegularFile` after `noteFile`, so an edited template changes the settings stamp; flat
   names only (D15), `enabled` required (D19), no `template` inside (D17), `schema_version` 1
   when given. Each layer (root defaults, session, profile) is expanded before the merge; the
   merge is per key with the `add_` lists concatenated, a layer that sets a list clears the
   `add_` lists below it, and `null` drops the layers below (§14.9, D26). As D16 says, a template
   named on an upper layer merges *over* the lower layers, so a key the template does not set
   (for example `network` from the defaults) still comes from below.
3. **Backends** (`tools/native/sandbox.go`, `sandbox_rules.go`, `sandbox_seatbelt.go`): with read
   paths, bwrap starts from an empty root and ro-binds each existing read path by its resolved
   name, recreating a top-level symlink (`/lib` → `/usr/lib`) with `--symlink`; a read path under
   a writable path is left to that bind (its name could have been swapped, as S5). jad's own
   network forwarder is bound read-only whatever the read paths. Hidden paths outside the
   environment are skipped. seatbelt gets `(deny file-read*)`, `(allow file-read-metadata)` and an
   allow per read root and writable root (unverified on macOS).
4. **Configuration read-only (D27, D28, broader than the design):** under a writable path, the root
   setting, the session file, the catalogs (profiles, models, toolsets, MCP servers, remotes,
   sandbox templates) and the whole state folder are read-only in every bwrap/seatbelt sandbox;
   the session's own state folder comes last, so its transcripts stay read-only even when
   `{session_dir}` is listed. A writable path inside one of them is writable again when no
   symlink lies on the way and no other such path holds it (in a read-only folder its name cannot
   be swapped). The design named only the template folder and the session's records; a writable
   toolset (hooks run outside the sandbox unless `tools` lists `hooks`), MCP server file (its
   command) or model file (its endpoint) is the same kind of escape. Agent folders are **not**
   protected: an agent's sandbox is narrowed by the session's, so an edited `agent.json` cannot
   widen the environment, and agents may keep files there. A protected path that does not exist
   is not created.
5. **LSP** (`lsp.go`, `lsp_client.go`): with `lsp` in `tools`, a language server starts through
   `sandboxed()` in the call's sandbox (plan-mode form in plan mode) with the call's `{tmp}`; the
   pool key includes `sandboxKey`, so a server never serves another sandbox.
6. **Agents** (`layout_load.go` `resolveAgentSandboxes`, `sandbox_narrow.go`): agent key
   `sandbox` (name, `{template, …}` or object), expanded like a layer and narrowed by the
   session's at load (D18, correction 6: read ⊆ parent read ∪ write, write ⊆ parent write; and,
   stricter than the design, plan-mode write ⊆ parent plan-mode write). `sandbox.isolation.mode`
   sets the agent's isolation; with the agent key `isolation` too it is refused. At run time
   (`subagent_call.go` `childEnvironment`) the agent's sandbox is narrowed again by the calling
   run's environment, so a narrow agent cannot start a wider one (`sandbox_widens`). An agent
   whose sandbox is bwrap/seatbelt, writes only under `{tmp}` and has no `profile_message` is a
   reader (`SandboxReader`, §14.3).
   **Departure (§14.4 step 5):** no derived tool set per (toolset, template). The child's calls
   follow `ExecutionContext.Environment` (item 7) for every process they start, so confinement
   is the agent's. The model-facing text and the toolset servers follow the agent too (P2
   follow-up): the exec/tool_smith descriptions in an agent's catalog are rebuilt from the
   definition text plus the agent's sandbox sentence (`describeAgentSandbox`, base texts from
   the session's and each toolset's definitions), and a toolset agent whose own sandbox covers
   `mcp` gets that toolset's stdio servers started for it, in its sandbox (`ToolsetMCPKey` =
   toolset + agent name; `native.NewAgentToolConfigs`). Keyed by agent, not by sandbox, so an edited sandbox
   restarts the servers (the manager compares the wrapper key) instead of leaving old ones;
   the toolset's other agents share its servers as before (U4: in the toolset's sandbox).
   Still the session's: the MCP servers of an agent without a toolset (D10; an isolated run's own start in its worktree, P6 implementation); the text of an
   agent without its own sandbox when its caller is narrower at run time (a nested agent, a
   confined `profile_message` target), as the catalogs are built at load.
7. **`ExecutionContext.Environment`** (`tools/catalog.go`): `{Sandbox}` only (holder, tmp and the
   rest come with P3/P4). The bound runner and the remote API set it from the session's sandbox;
   `ForNested` copies it; `callSandbox(tool, configured, execution)` uses it when set (if it
   covers the tool), else the tool's configured sandbox.
8. **D20 / D24 departure:** no `RunChoice{…, Ceiling}` through `Resolve`/`LoadSessionSettings` and
   no `lockedConfigKey` change. `Prepare` refuses a target whose sandbox would widen the caller's
   (`sandbox_widens`, before any handle or queue place), and the run request carries a `Confine`
   hook that httpapi applies to the target's runner after it is resolved: its config's sandbox is
   replaced by the narrowed one (paths compared expanded, `{tmp}`/`{system}` by name, correction 8;
   a target without a sandbox inherits the caller's with the caller's paths and keeps its own
   session file read-only). A cached config is therefore never a narrowed one, and the cache key
   needs no ceiling. A plan-mode caller narrows by its plan-mode form. Not covered: a remote
   target (another server), and the target session's stdio MCP servers when `tools` does not list
   `mcp` (D10).
9. **In-process mirror** (`path_scope.go` `environmentPolicy`): with an environment, hidden paths,
   the `{tmp}` root and other runs' worktrees are denied, and with read paths only what they and
   the writable paths show is within reach (intersected with any existing scope). This replaces
   P1 item 8, which was wrong (see there). tool_smith bridge calls carry the environment through
   `ForNested`; no test runs a bridge call under it.
10. **Catalog API**: kind `sandbox` (`/api/catalog/sandbox/<name>`), flat IDs; a save is
    checked by the template loader (an enabled template needs its program on this machine); a
    delete is refused while the root defaults, a session, a profile or an agent inline in a toolset
    names it (agent folders are not searched; such a session then fails to load naming the
    template). With `{cwd}` the folder is per session and the API refuses to list it.
11. **Schemas**: `setting.schema.json` (`$defs.sandbox_fields`, `sandbox` as name, null or object;
    agent key `sandbox` in both agent schemas), `root-setting.schema.json` (`catalogs.sandbox`),
    new `sandbox.schema.json` (`schema_version` optional, as in the loader). Sample templates
    `sample/jad/sandbox/{workspace-writer,reader}.json`.
12. **`jad check`** starts sandboxes that differ only in their per-session read-only paths once.

Not done in P2 (later phases or follow-ups): `isolation.materialize/share_paths` (P4) and delegated
profile-run isolation (P3 remainder; `isolation.base` came with P3); per-call `sandbox` / `sandbox_choice` (P2b); `--bind-fd` for S5
(done in T-104 `SEC-05`: `openat2`-pinned bwrap bind fds); seatbelt read rules on a Mac. (The agent-specific tool descriptions and toolset MCP servers were
done as a P2 follow-up; see item 6.)

## P3 implementation, sub-agent runs (2026-11-09)

Checkout materialiser only (P0: no `--overlay` here). Verified with bwrap 0.9.0 and git 2.43.0.

1. **Private git** (`worktree/{worktree,finish,snapshot,git}.go`): detached HEAD; the run's objects
   in `<common>/worktrees/<R>/jad-objects` with the shared objects as alternate (`Tree.RunEnvironment`,
   also `gc.auto=0`, `maintenance.auto=false`, C9). The design's `<R>/objects` sits inside the admin
   folder instead, so P1's S4 rule (own admin folder shown, others hidden) covers it unchanged.
2. **Collect in the environment** (§3 step 8): status/add/commit/rev-parse/`pack-objects` through the
   run's sandbox (`collectLauncher`), with `GIT_DIR`, `GIT_COMMON_DIR`, `GIT_WORK_TREE` set so no
   run-written pointer is followed; the admin folder is added to the write set for these commands
   only. Host: `index-pack --fix-thin`, `rev-list --objects` check, `update-ref` with an empty old
   value, `merge-tree` (§5.3), folders removed with `os.RemoveAll` (git's own removal would read the
   worktree), `worktree prune`. A run without a sandbox, and recovery, collect on the host with the
   same variables (no sandbox is known at startup).
3. **Write narrowing** (§9.3 step 6): `{git_common_dir}` in an isolated run's write set is its
   admin folder; a sub-path is kept only inside it. The run's folders come from jad's record
   (`isolatedRunOf`), never from its `.git` file. **Found while tracing:** P1/P2 found
   `{git_common_dir}` and the run's own admin folder through the `.git` file and `commondir`, which
   the run could rewrite, so a sandboxed call could make its next call's writable set any folder.
   Closed for isolated runs by the record, and for a session in a linked worktree by keeping
   `.git`, `commondir` and `gitdir` read-only.
4. **`base: "working"`** (D12, §5.2): as designed. The check against a dirty-session snapshot W′
   came with the P3 completion (below).
5. **D10**: an isolated (or sandbox-reader) agent with MCP tools counts as changing the workspace.
6. **D13**: an isolated agent's exec description says it works on a detached HEAD and that
   branches, tags and stashes are not taken back.
7. **Result lines**: `worktree_target`, `worktree_conflicts`, `worktree_start` (isolated runs only).

Not done in this part: delegated profile runs in a worktree (`app/bound_runner.go`, §9.7), the
W′ check, P4. (Delegated profile runs: see the next section.)

## P3 implementation, delegated profile runs (2026-11-09)

1. **Which runs** (§9.7, D7): only a run a `profile_message` starts. The `Confine` hook of every
   profile_message run (`app/profile_delegation.go`, `targetRunner`) marks the target's bound
   runner as delegated, with the target's own `sandbox.isolation` (`SessionConfig.Isolation`, read
   whether or not the sandbox is enabled, as for agents). A user's run of the same profile is never
   isolated. Isolation comes from the target's settings, not from the caller's sandbox it may
   inherit (D20 narrows where it writes, not whether it is isolated).
2. **Run** (`boundRunner.runLocked`): after the run's tools are prepared, `native.OpenDelegatedWorktree`
   makes the worktree from the target's `tools.native.subagent.worktree` settings (defaults when
   absent; branch `jad/profile-<random>`), points `WorkspaceRoot`/`WorkspaceOrigin`/`PathScope` at it,
   registers the run (§9.3 step 6), and drops the checkpoint. A target that cannot get a worktree
   (not a repository) fails the run with a client-safe message.
3. **Sandbox move (departure, found while tracing):** a target that inherits its caller's sandbox
   carries the caller's paths filled in (`InheritSandbox`), so `{workspace}` became the session's
   folder by absolute path, and an isolated run could write the real session folder. The run's
   environment sandbox is rewritten (`DelegatedWorktree.Sandbox`): a write path inside the session
   folder moves into the worktree, a write path that holds it becomes the worktree (siblings are
   left out), read/hidden/read-only paths inside it are kept and moved. Verified with real bwrap.
4. **End:** after the run and its process groups end, the async handles the run registered (by
   start time on the manager's clock, `asyncmgr.CancelOwnerSince`) are stopped, then `Close`
   finishes the worktree in the run's sandbox. The caller's result (direct or async) carries the
   same `worktree_*` lines as an isolated sub-agent; the async summary starts with the worktree
   line. The target's own transcript is unchanged.
5. **Signing (regression of the sub-agent part, fixed):** with `commit.gpgsign` on, jad's collect
   commit inside a run's sandbox failed (no agent, no network), leaving the work in a kept folder.
   The collect commit through a launcher is now made with `commit.gpgsign=false`; on the host
   signing applies as configured.
6. **Not done:** a message from a remote server's profile (`app/remote_api.go`, `SendMessage`)
   starts the target without the hook, so it runs in the profile's cwd (the remote API has no
   field for the worktree lines yet); no record of a delegated run's worktree is kept, so a server stop during such a
   run leaves its worktree (listed by `git worktree list`) unfinished; hooks run in the session's
   folder; an LSP or MCP server of the target sees the session's folder (D10); W′; P4.

## P3 completion: W′, recovery of delegated worktrees, remote runs (2026-11-09)

1. **W′ check** (§5.3): when a run's branch changed something, `Finish` also checks it against the
   session's uncommitted files: a snapshot of them on HEAD (`workingSnapshot`, the same temporary
   index as `base: "working"`; the session's index, files and refs are not touched). It reports
   the paths the branch changes that also have uncommitted changes (`git merge` refuses those
   until they are committed or stashed) and those of them a three-way merge with the snapshot
   conflicts on (`merge-tree -z`). **Departure:** the design asked only for the conflicts; the
   overlap is added because a clean merge-tree still leaves `git merge` refused. New result line
   `worktree_uncommitted` (and a sentence in the async summary), only for a run whose session had
   uncommitted files when it ended; the run record keeps it (`uncommitted`).
2. **Recovery of delegated worktrees** (§10.3): while a delegated profile run goes, its worktree is
   recorded in the target session's state folder (`<state>/<id>/delegated-worktrees/<name>.json`:
   the folders `worktree.Open` needs, the server's identity and the commit message), written
   atomically and removed at the run's end. The state folder is read-only in every sandbox (D27),
   so a run cannot plant a record that points the host's git at folders of its choosing; a record
   is still checked (absolute folders, admin folder inside `<common>/worktrees`) and dropped
   otherwise. The first `Resolve` of a session in a server finishes, once per state folder, the
   records whose server has stopped (`RecoverDelegatedWorktrees`): the work is committed on the
   host to the run's branch (message "… (finished after the server stopped)") and the folders
   removed. A record of this server, or of another server that still runs, is left alone. Each
   record is tried once and the outcome is logged; nobody is waiting for the run any more.
   A record that cannot be written stops the run before it starts (and removes the new worktree).
3. **Remote messages** (`app/remote_api.go`, `SendMessage`): a message from another server's
   profile now goes through the same `Confine` hook (`targetRunner` without a caller sandbox:
   the caller's sandbox is on its own server), so a target whose `sandbox.isolation.mode` is
   `worktree` works in a worktree there too. The remote API's run view gains `worktree`, a list of
   `{key, value}` lines, for a message or a sub-agent run that worked in a worktree; an older
   client ignores it and an older server sends none. The calling side keeps only `worktree_*` keys
   (at most 16, each value on one line and at most 2048 bytes) and adds `worktree_remote: remote
   <name>: the branch and the commands below are in that server's repository`, so a caller does
   not run `git merge` in its own repository. Remote sub-agent results (`renderRemoteOutcome`,
   async summary) carry the same lines.
4. **Still not done:** hooks of a delegated run run in the session's folder, and its LSP and MCP
   servers see the session's folder (D10; its MCP servers are per-run since P6 implementation); a delegated run's worktree is
   not narrowed by a remote caller's sandbox (it is not known here); P4.

## P2b implementation, per-call sandbox choice (2026-11-09)

P4 came next in §12, but its overlay materialiser needs bwrap ≥ 0.10 and this container has 0.9.0
(P0), so P2b was done first.

1. **Settings** (`sessionfs/sandbox_choice.go`): `tools.native.subagent.sandbox_choice` and
   `tools.native.profile_message.sandbox_choice`, arrays of template names (D21). Absent or null
   is off; an empty list, a duplicate, a bad name or a name without a template file is refused
   at load, naming the tool. The layout loader (`finishSandbox`) resolves each name in the
   session's template folder into `SandboxChoices` (`[]SandboxChoice{Name, Description,
   Sandbox, Isolation}`), with the session's configuration paths read-only, like an agent's
   sandbox. A template with `enabled: false` adds no confinement; its `isolation` still
   applies. Toolset values compose into the session's settings before this, so they are
   checked at session load.
2. **Definitions**: `sandbox` is a schema line after `model`, offered only with the list set;
   `optionalPropertiesSchema` replaces `modelChoiceSchema`, and
   `requireOptionalPropertiesDefinition` accepts a definition file with the full schema, without
   `sandbox`, or without `sandbox` and `model`. With both switches off the schema the model sees
   equals the old one byte for byte (test). The description lists `Sandboxes for sandbox: name
   (description); …`. The sample definition files have the full schema.
3. **subagent** (`tools/native/sandbox_choice.go`): a remote agent with `sandbox` is refused. An
   unknown name is `sandbox_unavailable` with `available:`. `withCallSandbox` narrows the agent's
   sandbox by the template; an agent without one takes the template, which `childEnvironment`
   then narrows by the calling run's environment. A widening choice is `sandbox_unavailable`
   with `widens:`, before any run starts. The template's `isolation.mode worktree` puts a writer
   in a worktree of its own, with the template's base. `none` cannot take an isolated agent out
   of its worktree (`widens: isolation.mode none`). `callMayChangeFiles` applies the same
   choice, so a writer called with a reader template is scheduled as a reader (§14.3).
4. **Child tools (D23, partly):** the catalogs for an (agent, choice) are built on the first call
   that picks it and cached until the agent's own catalogs are rebuilt (`choiceAgent`). They
   differ from the agent's only in the exec and tool_smith descriptions, which tell the chosen
   environment, and in the isolation sentence. As in P2 (item 6), confinement comes from
   `ExecutionContext.Environment`, not from derived tools. **Departure:** no MCP servers per
   (agent, template): an agent's MCP tools are those of its session or toolset, started where
   P2 starts them. An agent with MCP tools stays a writer (D10). The `sandbox_choice` schema
   text says the choice does not confine MCP servers.
5. **Resume (D22):** the run record keeps the choice (`subagentRun.sandbox`, manifest
   `sandbox`). A resume without `sandbox` re-resolves that name among the current choices and
   narrows it again. A name no longer offered, or one that now widens, refuses the resume
   (`sandbox_unavailable`, "Run … ran in sandbox …"), never falling back to the default. A resume
   naming a choice that changes whether the run is isolated is refused (`widens: isolation.mode`).
6. **Output:** the result's information gains `sandbox: <name>`, and the async summary a
   `sandbox: <name>` line after the worktree line, only for a run with a choice.
7. **profile_message:** a remote profile with `sandbox` is refused, and an unknown name is refused
   before `Prepare`. The resolved choice travels in `ProfileMessageRequest.Sandbox` (the caller's
   template, as D24 wants). **D24 departure, as in P2 item 8:** no `RunChoice` through
   `Resolve`/`LoadSessionSettings` and no `lockedConfigKey` change. `confineTarget` narrows the
   target by the caller's sandbox, then by the choice (`chooseTargetSandbox`; the template's
   placeholders stand for the target's places). This runs in `Prepare`, so a widening choice is
   refused before a handle or queue place (`ProfileSandboxError.Choice` → `sandbox_unavailable`
   with `widens:`), and again in the run's `Confine` hook. A cached config is never a chosen one,
   so the target's next run without a choice is not confined by it (test, real bwrap). A
   template's `isolation.mode worktree` runs that message in a worktree (§9.7, `targetRunner`
   now reads the isolation after narrowing). `none` cannot take an isolated target out of its
   worktree.
8. **Fix found while tracing (P2 gap):** `SandboxReader` made an agent a reader when its sandbox
   wrote only scratch, even if the sandbox's `tools` did not cover `exec` or `tool_smith`.
   Those tools then run outside it and can write anywhere. An agent's own sandbox could already
   do this; a choice makes it easy to hit. Now each of `exec` and `tool_smith` that the agent
   may have must be covered (test fails without it).
9. **Not done:** the target's exec description still tells its own sandbox, not the chosen one
   (as for a target confined by its caller, P2 item 6). The choice does not confine MCP servers
   (D10; P6 implementation starts an isolated run's stdio servers in its worktree, but the choice does not confine them). Remote targets and remote sub-agents cannot take a choice.

## P5 implementation, enforced read_only and plan mode (2026-11-09)

1. **D2 correction.** Where no sandbox covers exec (sandbox off, absent, or its `tools` leave exec
   out), exec's settings carry a fallback (`NativeBashSettings.PlanSandbox`,
   `sessionfs.PlanFallbackSandbox`): bwrap on Linux, seatbelt on macOS, every path readable,
   nothing hidden, the network open, and only the plan-mode writable paths writable, plus the
   session's configuration read-only. It keeps the project from being written and changes
   nothing else a call sees. A disabled sandbox object of the same backend lends it its
   `executable`, `write.plan_paths` and `check_timeout_ms`. A `read_only` call, and every exec
   call of a plan-mode run, starts in it (`childCallSandbox`) where it works on the host: exec
   makes one trial start per fallback the first time a call needs it (`planSandboxWorks`, kept
   for the life of the process, a failure logged once). Calls without `read_only` outside plan
   mode are not affected (D2: normal calls stay unsandboxed).
2. **D3.** `tools.native.exec.read_only_calls` is removed and refused by name with a hint
   (`removedReadOnlyCallsHint`). `read_only` counts (the call is scheduled beside other reads)
   only where the call is held: a bwrap or seatbelt sandbox covers exec, or none covers it and the
   fallback starts. A command backend is never counted (jad cannot narrow it).
3. **Plan mode runs any exec call** where it is held (P5 step 2): the guard no longer asks for
   `read_only`. A tool may now decide its plan-mode calls itself (`Tool.PlanModeRefusal`, used by
   `Catalog.PlanMode` in place of `MayChangeFiles`); exec's refuses a call with code only where no
   sandbox holds it, naming the reason (no bwrap or seatbelt on the host, or a command sandbox).
   Calls it allows are scheduled as reads and take no checkpoint. A helper listing always runs.
   An `allow_tools` entry still keeps exec whole, without the refusal.
4. **Per-call environment.** Before a plan-mode call runs, the refusal is decided again with the
   call's own environment (a sub-agent's sandbox, a `profile_message` caller's), so a run whose
   sandbox covers exec with a command backend is refused even where the session's settings would
   hold the call. Scheduling, which has no call context, still judges by the session's settings:
   outside plan mode a `read_only` call of such a run may be scheduled beside reads though its
   command sandbox does not make it read-only (the person's own sandbox; accepted).
5. **Texts.** exec's `read_only` description and the default plan-mode instructions say the call
   runs in a sandbox that keeps the project read-only and that plan mode refuses exec code where
   there is none. A definition file with the previous `read_only` text still loads
   (`execInputSchemaIgnorable`). The exec definition changes, so the agent fingerprint does too:
   a resume of a sub-agent run started before gets the existing "definition changed" note.
6. **Standby.** A call outside plan mode also warms the plan-mode form where the fallback holds
   read_only calls, so a session without a sandbox now keeps one more waiting interpreter per
   runner (bounded by `standby_max`, as before).
7. **Not done:** tool_smith gets no fallback (in plan mode its calls with code are still refused
   by its own `MayChangeFiles`); hooks in plan mode are not confined by the fallback; `jad check`
   does not report whether the fallback starts.

## P4 implementation, overlay materialiser (2026-11-10)

Built and tested on a host with bubblewrap 0.13.1, kernel 7.4, util-linux 2.42.4 (`nsenter`
with `--wdns`) and git 2.56.0, where the overlay trial passes; the tests that need it skip on a
host without `bwrap --overlay`, `nsenter --wdns` or user namespaces, and the suites were also run
with bwrap off `PATH` (then every isolated run checks out).

1. **Settings (D6).** `sandbox.isolation` takes `materialize` (`auto`, default; `checkout`;
   `overlay`) and `share_paths` (slash-separated folders relative to the session's working
   directory, no `.`/`..` names or placeholders; default empty). Agents copy both from their own
   sandbox and from a per-call sandbox choice (`IsolationMaterialize`, `IsolationShare`, left out
   of JSON when empty, so fingerprints of existing agents are unchanged); delegated runs read
   them from the target's `SandboxIsolation`.
2. **Materialiser (worktree, `overlay.go`, `base.go`).** `Options.Materialize` is `checkout` or
   `overlay`; the owner resolves `auto` because only it can try the overlay. An overlay run gets a
   worktree registered with `git worktree add --no-checkout --detach` (same admin folder, private
   objects and `State` as a checkout, so the records and `Open` are unchanged), the base
   checkout's index (C5), its own `.git` file in its upper layer, and `<dir>/.overlay/<run>/`
   with `upper`, `work`, `lock` (flock held from `Create` to the end of `Finish`, C2) and
   `jad-run.json` (start commit, lower, phase, holder identity), which `Open` reads to rebuild
   the layers.
   `Finish` refuses an overlay tree without a launcher (git on the host would see every file
   deleted) and keeps it. `Tree.OnCollected` lets the owner stop the mount before the folders go.
3. **Base cache (revised in "P4 review follow-ups" below).** `<git dir>/jad-worktrees/.base/<commit>/`
   holds `tree/` (the commit's files, the overlay's lower), `index` and `refs`; it is built with
   `read-tree` + `checkout-index`, so no git worktree is registered for it. See follow-up F2/F7.
4. **Holder and join (D14, `tools/native/sandbox_holder.go`).** The holder is
   `bwrap --die-with-parent --unshare-user --unshare-pid --dev-bind / / --proc /proc --overlay-src
   <base> --overlay <upper> <work> <worktree> [--ro-bind <share> …] --chdir / -- cat`: it confines
   nothing by itself (everything stays where the host has it) and only owns the mount. A process
   of the run joins it with `nsenter -t <pid> -U -m -p --preserve-credentials --wdns=<cwd>` and
   starts from `/` on the host. `sandboxed()` adds the join for every child whose workspace is an
   overlay run, sandboxed or not; a sandboxed call then starts its own bwrap in there with the
   same arguments as for a checkout, so both materialisers enforce the same rules (D1) — the
   design's holder-as-confinement (§9.5) was not used. The holder is ready only once `cat`
   echoes a line jad writes (bwrap reports its pid before it has mounted anything). Stopping it
   closes `cat`'s input; the pid namespace takes every process the run left with it. The
   design's hidden `jad sandbox-hold` subcommand was replaced by `cat`, which needs no wiring and
   cannot start a test binary.
5. **Collection and recovery.** At the end of a run its holder is stopped and the work is
   collected in a second holder of the same layers without the share binds (so shared folders
   never reach the branch), through the run's collect launcher, which now joins that holder (with
   the run's sandbox when it has one, without one otherwise). Recovery at the next start
   (sub-agent runs and delegated runs) opens the record, starts such a holder with the default
   bwrap and finishes the same way. Import, rebase onto HEAD, checks and branch are unchanged.
6. **`auto` and failures (§10.1, R3).** The overlay trial (`ProbeOverlay`: a one-file overlay in
   a holder, a joined read with `--wdns`, an in-process `openat2` read) runs once per bwrap
   executable per process; `auto` takes overlay only where it passed. `overlay` where it fails
   fails the run with the reason. A holder that fails to start removes the new worktree, fails
   the run and marks the overlay as not working for later `auto` runs. The holder's start and
   stop are bounded by `tools.native.subagent.worktree.timeout_ms`.
7. **In-process view.** `resolveExistingTarget` resolves an overlay run's paths inside
   `/proc/<holder>/root` (links resolved there, `realPath` stays the logical path for policy,
   display and children) and its readers open them with `openat2(RESOLVE_IN_ROOT)`
   (`resolvedTarget.open`); `code_context`, `read_image`, `lsp` (and its result view), `transcript`,
   exec/tool_smith cwd checks, the `hooks.shell_changes` scan, the exec/tool_smith function
   library, a post-edit hook's `nearest:` marker, spill files and the `hide_paths` stat of
   `bwrapArguments` all go through it.
8. **`jad check`** writes `note:` lines (not problems) when the overlay trial fails with the
   default or a configured bwrap, and when the P5 plan-mode fallback does not start; nothing is
   written where both work.
9. **Not done:** the delta layer of `base: working` (accepted departure F5 below); the design's
   `Validate`/`Recover`/`Probe`/`Wrap` API names (the native package owns the probe and the
   holder); materialiser benchmarks; macOS (no overlay there, checkout).

### P4 review follow-ups (2026-11-10)

The first P4 report was reviewed; every finding is closed by a fix with a regression test or by an
accepted departure written down here. Nothing is committed.

**F1, `share_paths` are never dropped.** `share_paths` need the overlay materialiser and are
refused, not skipped, wherever they cannot be given:

- `materialize: checkout` with a non-empty `share_paths` is a configuration error at load
  (`sessionfs.sandboxIsolation`, strict like an unknown key; the schema says the same with
  `if materialize const checkout then share_paths maxItems 0`). Checked on the merged object, so
  a template with `share_paths` and an override `checkout` is refused too.
- `auto` that would fall back to a checkout (overlay trial failed, or turned off) while
  `share_paths` is non-empty refuses the run with an error naming the bwrap and the probe's
  reason (`resolveMaterialize`). `overlay` where it does not work already failed the run.
- A `share_paths` entry that is missing, is not a folder, or resolves outside the working
  directory fails the run (`shareBinds`; formerly logged and left out). It is checked before the
  worktree is made, so a refused run leaves nothing behind.
- `jad check` reports a **problem** (not a note) for every session, profile, agent and
  `sandbox_choice` template whose isolation has `share_paths` on a host where the overlay trial
  fails with the bwrap that run would use (`app.shareProblems`).
- No symlink is ever made from a checkout into the session (there is no sharing into a checkout).

**F2, base cache across servers.** Every change of an entry is made under an exclusive `flock` on
`<commit>.lock` (waiting, bounded by the caller's context; the lock file is removed with its entry
and a waiter that opened the removed file reopens, so two processes never hold "the" lock of one
entry). An entry is built in `<commit>.build-<random>/`, given its `complete` marker last and
renamed to `<commit>/`; a reader never uses an entry without the marker (it is removed and built
again) and garbage collection removes unmarked entries, build folders and half-removed
`<commit>.gc-*` folders under the entry's lock. `refs` lists the holders as absolute overlay
folders; a holder counts while its `<dir>/.overlay/<run>` folder exists, which `addOverlay` makes
(and locks) before it takes the entry, so another server's collection never takes a base from
under a run that is starting. Collection runs at every overlay `Create` and release and removes
unheld entries other than HEAD's. `worktree` tests run with `-race`.

**F3, failed collection persists and retries.** `Finish` of an overlay run writes
`phase: collect-pending` into `jad-run.json` before it collects and leaves it there on failure;
`Tree.Remove` refuses a pending run, so the upper layer (the run's work) is never deleted after a
failure, and `Open` reads the phase back. Callers keep the run's record when the collection fails
instead of dropping it: a sub-agent manifest keeps `worktree.path` and counts `attempts`
(`keep_finished` never drops a run whose folder is kept); a delegated run's record is rewritten as
`pending` with `attempts`. Retries happen at server start (`SubagentManager.recover`,
`RecoverDelegatedWorktrees`) and before the next isolated run starts of the same manager or state
folder, each at most once at a time (a flock on the record's `.lock` file, and a flag on the run),
and a run another process still holds (`worktree.ErrHeld`) is skipped without counting. After
`tools.native.subagent.worktree.collect_attempts` tries (new setting, default 3, 1..100; the first
try is the end of the run) the folders and the record stay for manual recovery, logged at each
start, and nothing is deleted.

**F4, holder identity.** A holder is a pid, its start time (`/proc/<pid>/stat` field 22) and a
pidfd where `pidfd_open` exists (`processIdentity`). The identity is checked before every
`nsenter` join (`joinHolder` fails with "the holder is gone"), before every kill (a pidfd signal;
a mismatching pid is left alone), before every `/proc/<pid>/root` read (`root()` becomes
`/proc/0/root`, which no read can succeed in), and in recovery: the state file records the
holder's pid and start time, and `recoverIsolatedTree` ends only a process that matches before it
collects (a holder that outlived its server is killed; a reused pid is not touched). The window
between a check and the use of the pid (microseconds, and only where there is no pidfd and the
holder is not jad's own unreaped child) remains open for `nsenter -t`, which takes a pid.

**F5, accepted departure: `base: working` uses a full shared checkout, not a delta layer.** A run
of `base: working` mounts a base checkout of the snapshot commit `W` itself (shared by runs of the
same `W`), not the design's HEAD checkout plus a delta layer of the working-state changes (§5.2).
It is correct, only costlier for large repositories with a dirty session. Follow-up: build
`.base/<HEAD>` plus a refcounted `.delta/<W>` lower with a one-shot bwrap, with a test that the
delta's deletes are whiteouts.

**F6, confinement parity between overlay and checkout runs.** The differences under one profile,
enumerated:

1. A sandboxed call starts the same bwrap with the same arguments inside the holder as it does on
   a checkout; the sandbox's read, write, hide and plan-mode rules are computed from the same
   code. Tested: `TestOverlayAndCheckoutRunsAreConfinedAlike` (and `…InPlanMode`) runs the same write
   and read probes in both materialisers and asserts the allowed and blocked sets are identical
   and equal to the expected ones.
2. The overlay's own folders (the upper and work layers, the lock, the base checkout) have no
   counterpart in a checkout. A sandboxed call can neither read nor write them: they sit in
   `<git dir>/jad-worktrees`, which every sandbox hides (S4), and the same test asserts it.
3. An unsandboxed call is unconfined in both (it can write any path its user can, the other runs'
   folders and, for an overlay run, the layers and the base checkout too). Parity, not a new
   hole: `TestUnsandboxedOverlayAndCheckoutRunsAreUnconfinedAlike`. A user who needs the shared
   base protected from an unsandboxed run needs a sandbox, as for every other folder.
4. Namespaces: processes of an overlay run live in the holder's user and pid namespaces (setuid
   programs do not elevate, `/proc` lists the run's processes only, a process the run leaves is
   killed when the run ends). This confines more; accepted.
5. `share_paths`: overlay only; read-only binds; refused for checkout (F1).
6. On the host the overlay worktree folder holds only `.git`; in-process readers see the files
   through the holder root (tested earlier); a program looked up by path before a call starts is
   resolved on the host. Less access than a checkout run, never more.

Overlay confines more or equally in every row; no write outside the run is allowed by one
materialiser and blocked by the other. Accepted as departures: rows 3 (unconfined is unconfined),
4 and 6.

**F7, the cache is not a worktree.** It is built with `git read-tree` and `git checkout-index -u`
(index with stat data, files with the repository's filters and attributes, sparse checkout off),
registers nothing, lives in `<git dir>/jad-worktrees/.base` whatever `worktree.dir` says (never in
the working directory), does not show in `git worktree list` or `git status` (test:
`TestBaseCacheIsNotAWorktreeAndStaysInTheGitDirectory`), and is collected as F2 says.

## P6 implementation, per-run stdio MCP servers (2026-11-10)

Scope: the per-run stdio MCP half of design §12 P6 (D10). The clone materialiser half is not
built and has no Linux use (reflink needs btrfs or XFS, and overlay is the Linux default). Not
covered: LSP servers and hooks of an isolated run (they still see the session's folder), remote
targets, and the cross-host protocol (a serving server runs the same local code).

1. **What changed.** A run in a git worktree of its own (an isolated sub-agent, fresh or resumed,
   and a delegated profile run whose profile has `sandbox.isolation.mode` worktree) calls its MCP
   tools on stdio servers started in that worktree, not on the session's. A server starts with
   the run's workspace (the session's folder inside the worktree) as its folder, in the sandbox
   the session's servers start in (when `sandbox.tools` lists `mcp`), and joins an overlay run's
   holder with or without a sandbox. Its own manager (`app/run_mcp.go`) holds the connections;
   nothing is shared with another run, a resumed run included.
2. **Mechanism.** `ExecutionContext.MCPRoute` is a run's route to its servers. An MCP tool listed
   by a session's manager asks it before calling its own connection (`tools/mcp/run_servers.go`),
   so every catalog the run uses (the profile's, a child's, plan mode, `load_tool run`, a nested
   child's) goes through it without being rebuilt. The route answers by server set key (empty for
   the session's servers, else `ToolsetMCPKey`) and by the call's own execution: covered with a tool,
   covered with an error (a tool the run's server stopped offering, no set was started for this
   caller's sandbox and workspace, or the run has ended: the call fails and never reaches the
   session's server), or not covered. `native.runMCP` (`tools/native/run_mcp.go`) owns the sets
   of one run: a set starts once when an agent of the run (or a child that works in its worktree)
   needs it, and all stop together before the worktree is collected (`closeWorktree`,
   `DelegatedWorktree.Close`, and `forgetIsolatedRun` as a backstop).
2a. **A set is for one sandbox.** A set is identified by the server set key, the workspace and the
   effective sandbox of the agent it starts for (its `Environment.Sandbox`, as narrowed for it:
   `childEnvironment`; a delegated run's, moved into the worktree). A child with a narrower
   sandbox than the run's first agent gets servers of its own, started under its sandbox when that
   lists `mcp` (`native.MCPSandbox`, the rule native tools use: a run with an environment is bound
   by its sandbox if it lists `mcp`, by none if it does not; the session's configured sandbox
   applies only to a run without one), and never calls the wider agent's servers; an agent with the
   same sandbox (by content) and workspace shares the set, as do siblings and a resume's child in
   the same run. A caller no set was started for fails, and does not fall to another agent's set or
   the session's. A toolset's servers keep the toolset's own sandbox as well when it lists `mcp`: an
   agent sandbox that reaches more than it does not start them (`runServerSandbox`).
   Plan mode does not change a server's sandbox: a server is long-lived, so it has no per-call
   plan-mode form. No plan-mode run has run servers (a delegated run is never one, and a user's
   plan-mode run uses the session's); a sub-agent that plan mode lets run has its servers in the
   sandbox its `exec` has, and a `profile_message` target of a plan-mode caller has the caller's
   plan-mode sandbox, so its servers start in that form (`callerEnvironment`).
3. **Start failure fails the run.** A sub-agent whose servers do not start is `failed` with
   "the run's MCP servers could not be started: …" before its child runs; a delegated run returns
   the error. Both finish their worktree as for any failed run. A run never falls back to the
   session's servers after the loader was asked.
4. **Which servers.** Stdio servers only (`Manager.LoadStdioTools`). A streamable HTTP server is a
   remote endpoint with no folder: a run keeps calling the session's connection to it, and the
   route does not cover it. A configured stdio `cwd` below the session's folder moves into the
   worktree; one elsewhere does not; a relative one is taken from the worktree. The host does not
   check the folder (an overlay's files exist only inside the mount).
5. **Scheduling is unchanged.** An isolated agent with MCP tools is still a writer (D10): a stdio
   server of a session without a sandbox that lists `mcp` is only started in the worktree, not
   kept out of the session's folder (`TestRunMCPLoaderServersAreConfinedByTheSessionsSandbox`
   shows an absolute path still reaches it, checkout and overlay alike), and an HTTP server may
   change anything its endpoint owns. The cwd alone is not a boundary; the sandbox is.
6. **No setting.** Per-run servers apply to every isolated run with stdio MCP tools. The cost is
   one set of server processes per run (and per toolset or agent sandbox key a nested child
   needs); a server that keeps state (an index, a browser) starts empty each time. Recorded as
   an open gap in `backend-go/DECISIONS.md`.
7. **Process groups.** A run's servers stop when the run ends, a start is cancelled, or a start
   times out: each stdio server is in its own process group, and the group is killed once the
   SDK has closed the server (a server that exits when its stdin closes ends at once). A connect
   that is cancelled or times out kills the group immediately (`tools/mcp/stdio_kill.go`), not
   after the SDK's 5s terminate delay. A server that ignores stdin closing and SIGTERM keeps the run's end
   waiting for the SDK's three delays (about 15s) before the group is killed (tested, checkout and
   overlay, sandboxed). **Not done.** After a hard stop of the server, nothing records the pids of a run's servers. A
   server in a bwrap sandbox (`--die-with-parent`) or an overlay holder (`--die-with-parent`, own
   pid namespace) ends with its namespace by the way those are started, not by a test of a crash;
   an unsandboxed checkout-run server ends only if it exits when its stdin closes (untested).
   Hooks and LSP servers of a delegated or isolated run are as before: they see the session's folder.
