# Phase 1a Audit Report — Core Infrastructure, Locks, Gate, Interactions & Observability

- **Task Key (`code_context`):** `AUDIT-P1a` (manifest: `audit_findings/v2/context/phase_1a_map.md`; 211 entries at map time, more were added while fixing)
- **Baseline Commit:** `d56b90a1` (task base; Step 0 baseline in `audit_findings/v2/00_baseline.md`)
- **Fix commits (in order):** `0dea2668`, `058a6ef2`, `8db2016a`, `4c08daa1`, `6a3ce28a`, `c39e8d0a`, `e8081f66`, `a0c704d1`, `c6b818db`, `d000e831`, `82e125a6`, `6654b357`, `d544020b`, `ba8875d4`, `232628c0`, `1ed25381`, `9410ee7d`, `2460201f`, `7bdad12d`, `4ab182b9`, `9468acf4`, `1cd19214`, this commit
- **Scope:** 14 packages, 21 production files, 3,800 LOC, 177 functions/methods (measured at `d56b90a1`, equal to the plan): `fserr`, `serverconfig`, `logging`, `cronexpr`, `sessionlock`, `sessiongate`, `interactions`, `memorytrace`, `tracing`, `httpdebug`, `inprocess`, `responses`, `outputcheck`, `privatefile`. Cross-package callers (#191–#212) were evidence only.
- **DECISIONS.md Checked:** the records mapped as #131–#149 (notably #139/#140 tracing, #141/#142 inprocess panic paths, #145 http_debug (#144 has no entry), #217 triggers/cron (#146 has no entry), #131/#147/#148 session lock, #133/#143 interaction ordering); prior audit item B-C2 (sessionlock) was not re-raised.
- **Severity mapping:** the Decider ledger uses High/Medium/Low; for the §7 tracker High = P1, Medium = P2, Low/Nit/Perf = P3. No P0.
- **Summary Counts:** P0: `0` | P1: `1` | P2: `4` | P3: `14` (13 Low + 1 Perf, AF-1-18) | Decision Challenges: `1` (AF-1-20, rejected). REJECTed items (AF-1-16, 20, 21) are not counted in P1–P3.

## User update (verbatim)
After the first fix plan the user said: "fix with non blocking/ low priority finding". Decision: the Low-severity findings first marked DEFER (AF-1-11..15, 17, 19) and the AF-1-8 residual (AF-1-22) were fixed too. Only AF-1-18 and the cross-process half of D7 remain DEFER (reasons below).

## Audit rounds
- **DISCOVERY_AUDIT round 1:** slots sol (FINDINGS, 13 blocking), deepseek (FINDINGS, 1 blocking), opus (FINDINGS, 2 blocking). Verdict **3/3 FAIL**.
- **neon dropped:** its primary `9router/gemini-4-neon-high` failed with 503/403. The fallback `omniroute/gemini-4-neon-high` was dispatched once (`tmp/AT-001/decider_audit_2.md`) and returned no handover.
- Reports: `tmp/AT-001/audit_r1_sol.md`, `audit_r1_deepseek.md`, `audit_r1_opus.md`; synthesis in `tmp/AT-001/decider_plan_2.md`, re-plan after the user update in `tmp/AT-001/decider_plan_3.md`.
- **VERIFICATION_AUDIT round 3** (the brief calls it audit round 2) over `d56b90a1..020c9ef5`: slots deepseek PASS (0 blocking), opus FAIL (1 Medium), sol FAIL (6 Medium). Verdict **1/3 PASS, 2/3 FAIL**; neon stayed dropped. Reports: `tmp/AT-001/audit_r3_deepseek.md`, `audit_r3_opus.md`, `audit_r3_sol.md`; plan `tmp/AT-001/decider_plan_4.md`.
- **AF-3 ledger (fixes):** AF-3-1 and AF-3-8 `ba8875d4` (cron first pass of a repeated hour; portable overflow test); AF-3-2 `232628c0` (inprocess cancel after status); AF-3-3 and AF-3-7 `1ed25381` (OTLP read bound, rune-safe refusal text, endpoint without credentials); AF-3-4/5/6 `9410ee7d` (httpdebug id seeding, rescan request kept on cap change, `body_file` wording); AF-3-9 `2460201f` (memorytrace test cleanup); AF-3-10 this docs commit.
- **AF-3 not fixed:** AF-3-11 DEFER (darwin directory fsync, no evidence); AF-3-12/13/14 REJECT; AF-3-15 DEFER (test seams, no defect). Reasons are in `decider_plan_4.md`.
- **VERIFICATION_AUDIT round 4** over `d56b90a1..999c3399`: **3/3 PASS** (deepseek, opus, sol); neon stayed dropped. Non-blocking notes became the AF-5 ledger below.
- **AF-5 ledger (fixes):** AF-5-1 and AF-5-2 `7bdad12d` (httpdebug logs `io.ErrShortWrite` on a short body write; prune test with a non-zero cap that changes during the scan); AF-5-3 and AF-5-4 `4ab182b9` (inprocess `body.Close` guards a nil stop; the cronexpr `firstPass` comment states its single-transition limit); AF-5-5..8 this docs commit (report citations and placeholders, header SHAs, DECISIONS record of the endpoint redaction).
- **AF-5 not fixed:** AF-5-9 REJECT (`pruneMu` is held across one `os.Remove` on purpose, D23); AF-5-10 DEFER (no seam to hit the locked remove window; AF-5-2 covers the ordering); AF-5-11 REJECT (the cancel wins once the status was sent, D20); AF-5-12 REJECT (the endpoint path is kept on purpose, D25). Reasons are in `decider_plan_5.md`.
- **VERIFICATION_AUDIT round 5** over `d56b90a1..ba3d3cd3` (sol and opus only, D31): **1/2 PASS** (opus PASS with two notes, sol FAIL on one Medium). Reports: `tmp/AT-001/audit_r7_sol.md`, `tmp/AT-001/audit_r7_opus.md`; triage `tmp/AT-001/decider_audit_8.md`; plan `tmp/AT-001/decider_plan_6.md` (the round cap was lifted by the user, D34).
- **AF-7 ledger (fixes, `9468acf4`):** AF-7-1 FIX (cron `forward` stops at a clock change that jumps forward when the candidate lies past it, so the minutes after a gap that ends inside an hour, as in Pacific/Chatham, are not skipped; test `TestNextAfterAGapThatEndsInsideAnHour`); AF-7-2 FIX (a test comment said "smaller" for a 100 to 250 cap change); AF-7-3 FIX (DECISIONS endpoint sentence says `(unparseable)` when the endpoint cannot be parsed with a host).
- **AF-7 not fixed:** AF-7-4 REJECT (the first `lastPrune`-zero assertion still catches a stale scan that overwrites the rescan request, which is its purpose, D28).
- **VERIFICATION_AUDIT round 6** over `d56b90a1..9468acf4` (sol and opus only, D31): **1/2 PASS** (sol FAIL with one Medium and one Low, opus PASS with three notes). Reports: `tmp/AT-001/audit_r9_sol.md`, `tmp/AT-001/audit_r9_opus.md`; triage `tmp/AT-001/decider_audit_9.md`; plan `tmp/AT-001/decider_plan_7.md`.
- **AF-9 ledger (fixes, `1cd19214`):** AF-9-1 FIX (the fallback step of cron `forward`, taken when `time.Date` normalizes a candidate back to `t`, now also stops at a clock change that jumps forward; America/St_Johns 2010-03-14 `30 1 * * *` and `1 1 * * *` no longer skip a day; test `TestNextAfterAGapThatEndsInsideAnHourFromTheFallback`); AF-9-2 FIX (the `forward` comment no longer claims the extra step never changes the result); AF-9-3 FIX (the Chatham test comment gives the local date and the UTC date separately); AF-9-4 FIX (this list of fix commits includes `9468acf4`).
- **AF-9 not fixed:** AF-9-5 DEFER (D36): a zone change that is not on a whole minute (LMT era) is not reachable from the triggers, which only use current zones; `after.Truncate(time.Minute)` in `Next` has the same limit.
- **VERIFICATION_AUDIT round 7** over `d56b90a1..1cd19214` (sol and opus only, D31): **1/2 PASS** (sol FAIL with one Medium doc finding and two notes, opus PASS with two notes; neon and deepseek excluded per D31). Both slots found the AF-9-1 runtime fix correct. Reports: `tmp/AT-001/audit_r10_sol.md`, `tmp/AT-001/audit_r10_opus.md`; triage `tmp/AT-001/decider_audit_10.md`; plan `tmp/AT-001/decider_plan_8.md`.
- **AF-10 ledger (this commit):** AF-10-1 FIX (the `forward` comment now separates the candidate path, Pacific/Chatham, from the fallback path, America/St_Johns); AF-10-2 FIX (the AF-9 verification line below says what was run: a direct `go test -count=1` plus the `verify-go.sh --race` gate, not two race runs); AF-10-3 DEFER (D39, known limitation: a backward change at local midnight that crosses a date, for example America/St_Johns 2010-11-07, lets the day branch of `Next` skip the repeated Saturday 23:xx for a `*` hour with a day-of-week restriction; same at baseline, not a forward-gap case); AF-10-4 REJECT (D40, documented limit of one offset change after t).
- **D38 override:** the round-7 FAIL is a non-blocking comment defect; this commit changes only a comment and markdown, so no round 8 follows.
- **Status of this phase:** fixes committed through this commit; final verification round 7 triaged under D38, no round 8.

## 1. State, Lock & Boundary Map (observed)
- Interactions: `Broker.mu` protects the single slot, its timer and the per-run Seq; `notify` runs outside `b.mu` (#16), which is why delayed events can arrive out of order at the consumer (AF-1-8, AF-1-22).
- Gate: observed edge `Gate.mu → runRegistry.mu` through `WhileFree` (sol); no reverse edge found.
- httpdebug: nested edge `capture.mu → logger.mu`, no reverse edge. After AF-1-3 one `fileLogger` is shared per directory (process-wide registry under its own mutex, not held during IO).
- Goroutines: metrics ticker goroutine in `SetupMetrics`, ended by its stop function (AF-1-6); httpdebug `writeQueue` goroutine has no Close (accepted, AF-1-17 caps its queue); inprocess handler goroutine ends on body close or request cancel (AF-1-11).
- Persistence/trust boundaries: privatefile 0600 create (no replace), httpdebug files 0600/0700 with redaction, OTLP HTTP export (redirects refused), logging file mode.
- Full flow map: `audit_findings/v2/context/phase_1a_map.md`.

## 2. Coverage
- All 21 production files were read through `code_context` (every file has entries). Six mandatory P1 targets, no line drift: #1 inprocess `RoundTrip`, #2 `Broker.Request`, #3 `SetupMetrics`, #4 `snapshot`, #5 httpdebug `RoundTrip`, #6 `parseField` (measured ranges in the manifest).
- Consensus negatives (no defect found): sessionlock (stale lock by kernel flock drop; B-C2 not re-raised), sessiongate (WhileFree lock order, keyedLocker refcounts, MarkRestoring clear is called), broker settle/timer paths, tool label cap, no prompt/output text in spans or metrics, header redaction list, inprocess `ready` publication, privatefile temp cleanup, memorytrace sampler exit.

## 3. Findings and disposition (AF ledger)
| AF | Sev | Finding | Disposition | FIX SHA |
|---|---|---|---|---|
| AF-1-1 | High | `cronexpr.(*Schedule).Next` could loop forever on a spring-forward gap (`time.Date` normalizes back to `t`) and fired a repeated fall-back hour twice | FIX (D6, D6a) | `0dea2668`, `058a6ef2` |
| AF-1-2 | Low | `parseField` step overflow (`2/MaxInt` set extra bits) | FIX | `0dea2668` |
| AF-1-3 | Medium | one `fileLogger` per `NewTransport`: ids reused, records overwritten, open bodies pruned across transports on one dir | FIX in-process (D7) | `8db2016a`, `4c08daa1` |
| AF-1-4 | Low | `body_file` set although no file was created; `written` counted unwritten bytes | FIX | `8db2016a` |
| AF-1-5 | Low | URL-valued headers (`Location`, `Content-Location`, `Referer`) copied unredacted | FIX | `8db2016a` |
| AF-1-6 | Medium | metrics stop joined an uncancellable tick export and could use up the caller's shutdown budget | FIX | `6a3ce28a` |
| AF-1-7 | Low | OTLP exporters followed redirects (credential headers re-sent, 307/308 replay) | FIX | `6a3ce28a` |
| AF-1-8 | Medium | delayed clear of question A applied after B's announce erased the pending projection | FIX (D8) | `c39e8d0a` |
| AF-1-9 | Medium | memorytrace default sink was stdout, corrupting `jad run` JSON/JSONL output | FIX (D9) | `e8081f66` |
| AF-1-10 | Low | `outputcheck.JSONText` refused a fenced JSON answer containing ``` inside a string | FIX | `e8081f66` |
| AF-1-11 | Low | inprocess handler stayed blocked in `pipe.Write` after request cancel without `Body.Close` | DEFER → FIX (D11) | `c6b818db` |
| AF-1-12 | Low | privatefile `linkNew` check-then-rename fallback window | DEFER → FIX (D13) | `d000e831` |
| AF-1-13 | Low | privatefile directory fsync error ignored | DEFER → FIX (D14, `ErrDirSync`) | `d000e831` |
| AF-1-14 | Low | OTLP `partialSuccess` on a 2xx treated as success | DEFER → FIX (D15) | `82e125a6`, `6654b357` |
| AF-1-15 | Low | OTLP endpoint userinfo echoed in setup errors | DEFER → FIX (D16) | `82e125a6` |
| AF-1-17 | Low | httpdebug metadata queue unbounded, WaitGroup never waited | DEFER → FIX (D17, D17a): cap 4096, drops counted, one warn per episode; `pending` kept and documented as the test flush barrier | `d544020b` |
| AF-1-19 | Low | `logging.New` chmod on a non-regular log path | DEFER → FIX (D12) | `c6b818db` |
| AF-1-22 | Low | AF-1-8 residual: a delayed announce of an already ended question | FIX (D10) | `a0c704d1` |
| AF-1-16 | — | `redactErrorURL` misses the redirect target | **REJECT**: `httpdebug.Transport` is a RoundTripper; each redirect hop is its own `RoundTrip` whose `request.URL` goes through `redactErrorURL`; `*url.Error` wrapping happens in `http.Client`, above the transport | — |
| AF-1-20 | — | cron `*/n` in a day field counts as restricted (OR rule) (decision challenge) | **REJECT**: consistent with the #217 definition (restricted = not `*`); changing it would silently change existing schedules | — |
| AF-1-21 | Nit | `Extend` clones `pending` twice (#13) | **REJECT**: no defect | — |
| AF-1-18 | Perf | `snapshot` holds `mu` for the whole build; `writeBodyFile` is synchronous on the request path (#4, #37) | **DEFER**: unmeasured; the rules forbid speculative optimization and the architecture is accepted (#140). A perf item, not a defect | — |
| D7 (cross-process) | — | the server and a CLI on one profile directory can still reuse httpdebug ids | **DEFER**: the fix would change the on-disk id/file contract (#145). Documented as an accepted limit in the DECISIONS `http_debug` record | — |

## 4. Fix notes
- **Decisions D6–D17** are recorded in `tmp/AT-001/decider_plan_2.md` and `decider_plan_3.md` (D6a, D11a, D16a, D17a refine D6, D11, D16, D17).
- **DECISIONS.md** was edited in `0dea2668`/`058a6ef2` (cron DST semantics, in the #217 triggers record) and `8db2016a` (httpdebug shared logger and capture-failure behaviour, in the `http_debug` record). No new headings were added.
- **`body_capture_failed` schema note:** an httpdebug record (request or response) gets `body_capture_failed: true` when its body file could not be created or fully written (`transport.go`, set in the request, response and capture paths). Such a record carries no `body_file` when the file was never created, and `body_bytes` counts only bytes actually written. A request record omits `body_bytes` when no body file was written; a response record still gets `body_bytes` (0 when the file was never created) and `body_truncated` once the body is read to EOF or closed. Pass-through of the upstream body is unchanged. This field is additive to the record JSON.
- **privatefile (D14):** `Write` returns `ErrDirSync` (wrapped) when the directory open/sync fails after the file is in place; the two non-test callers (`remote.WriteKeyFile`, `remoteapi.WriteTokenRows`) fail on any error and were not changed. On Unix an unopenable directory after a successful write is now an error (previously ignored).
- Goldens (`messages.jsonl`, #188/#190) and SSE payload shapes were not changed.

## 5. Verification Output
- Per step: `go test -race -count=1` over the affected packages, each with mutation checks of the new tests (see `tmp/AT-001/executor_handoff_*.md`).
- **FINAL gate (Step 10):** `./.jad/exec/bash/verify-go.sh --race "./internal/cronexpr/... ./internal/triggers/... ./internal/httpdebug/... ./internal/app/... ./internal/tracing/... ./internal/httpapi/... ./internal/interactions/... ./internal/memorytrace/... ./internal/outputcheck/... ./internal/headless/... ./internal/inprocess/... ./internal/logging/... ./internal/privatefile/..."` → exit 0 (gofmt, vet, test, race, diff-check all 0; 13 packages ok) at `d544020b`.
- Baseline before the audit: `audit_findings/v2/00_baseline.md`.
- **Round-3 fixes:** `go test -race -count=1` per step over the affected packages, plus the race gate after Step 16 (`2460201f`); see `tmp/AT-001/executor_handoff_20.md` to `_27.md`.
- **Round-5 fixes:** `go test -race -count=1` over `./internal/httpdebug/...`, `./internal/inprocess/...`, `./internal/cronexpr/...`, and the race gate (`verify-go.sh --race`, the same 13 packages) exit 0 at `4ab182b9`; see `tmp/AT-001/executor_handoff_29.md` and `_31.md`.
- **Round-7 fixes (AF-7):** `go test -race -count=1` over `./internal/cronexpr/...` and `./internal/httpdebug/...`, then the race gate (`verify-go.sh --race`) over the touched packages; see `tmp/AT-001/executor_handoff_34.md`.
- **Round-9 fixes (AF-9):** direct `go test -count=1 ./internal/cronexpr/... ./internal/triggers/...` (no race), then the `verify-go.sh --race` gate over the same packages; see `tmp/AT-001/executor_handoff_35.md`.
- **Round-10 fixes (AF-10):** comment and markdown only; `go test -count=1 ./internal/cronexpr/...` and `git diff --check`. No race gate (D38).

## 6. Cross-Phase Seams & Phase 15 Handoff Notes
- The AF-1-8/AF-1-22 fixes live in the `httpapi` caller (`interaction_state.go`, `registry.go`), outside the 14 packages, because the cause is the broker's notify-outside-lock contract.
- `privatefile.ErrDirSync` is a new exported sentinel; later phases touching remote key/token writers (Phase 12c) may choose to treat it as written-but-not-durable.
- Cross-process httpdebug id collisions (D7) and AF-1-18 are carried to Phase 15 as open items.

## Performance vs baseline (T-109)

Closes the plan §6 step 5 gap: AT-001 ran race gates but no before/after benchmarks.

**Method.** Baseline = AT-001 base `d56b90a1` (detached worktree under `/tmp`, removed afterwards), measured A/B in the same session on the same host against HEAD `1d2878f0`; base and head runs alternate per benchmark group. `-run '^$' -benchmem -count=10`, medians of 10 (no benchstat installed). Host: AMD Ryzen 5 3600, `nproc`=12, go1.27.4 linux/amd64, load average 0.3–0.9 before/after. `00_baseline.md` medians (other session/host state) are a secondary reference only. Raw outputs: `tmp/T-109/bench/` (not committed).

**Commands** (from `backend-go/`, each in base and head tree):
- `go test -run '^$' -bench 'BenchmarkAcquire(Uncontended|Waiters)' -benchmem -count=10 ./internal/sessionlock` (unchanged package, control). `BenchmarkAcquireWakeLatencyJittered` was excluded: it did not finish within 60 s in either tree (pre-existing, identical code), so it cannot be sampled.
- `go test -run '^$' -bench '^(BenchmarkStreamEventPipeline|BenchmarkPublishFanOut)$' -benchmem -count=10 ./internal/httpapi`
- `go test -run '^$' -bench 'Interaction|Registry|RunRoute' -benchmem -count=10 ./internal/httpapi`
- Benchmarks listed in the eight other changed packages (`cronexpr httpdebug inprocess logging memorytrace outputcheck privatefile tracing`): none exist (`-list '^Benchmark'` empty for each).
- `git diff --stat d56b90a1..1d2878f0` on `transcript`, `session`, `tools/native`, `app`: empty, so the other core baseline packages are unchanged.

**Results** (median base → head; ns/op, B/op, allocs/op):

| Benchmark | ns/op | B/op | allocs/op |
|---|---|---|---|
| sessionlock AcquireUncontended | 6264 → 6183 (-1.3%) | 720 → 720 | 9 → 9 |
| sessionlock AcquireWaiters/1 | 15.52 ms → 15.35 ms (-1.1%) | 55 → 54 | 0 → 0 |
| sessionlock AcquireWaiters/4 | 23.50 ms → 22.64 ms (-3.7%) | 68 → 68 | 0 → 0 |
| sessionlock AcquireWaiters/16 | 40.22 ms → 44.32 ms (+10.2%, flag) | 96 → 121 (+25%, flag) | 0 → 0 |
| httpapi StreamEventPipeline/0 | 4926 → 4874 (-1.1%) | 1660 → 1659 | 24 → 24 |
| httpapi StreamEventPipeline/20 | 7313 → 7828 (+7.0%, note) | 7561 → 7562 | 24 → 24 |
| httpapi StreamEventPipeline/100 | 16212 → 16698 (+3.0%) | 28754 → 28757 | 24 → 24 |
| httpapi PublishFanOut/1 | 1402 → 1418 (+1.1%) | 341 → 341 | 12 → 12 |
| httpapi PublishFanOut/10 | 2937 → 3113 (+6.0%, note) | 996 → 998 | 15 → 15 |
| httpapi PublishFanOut/100 | 19754 → 20367 (+3.1%) | 7366 → 7335 | 78 → 78 |
| httpapi RunLockWaitDuringInteractionPublish/spilled-1MB | 1.060 ms → 1.059 ms | 1321006 → 1345208 (+1.8%) | 9 → 9 |
| httpapi RunLockWaitDuringInteractionPublish/spilled-8MB | 1.059 ms → 1.059 ms | 1392298 → 1392750 | 1 → 1 |
| httpapi RunRouteStreamingDeltas/200 | 6.09 ms → 6.05 ms (-0.5%) | 3896283 → 3897208 | 23068 → 23070 |
| httpapi RunRouteStreamingDeltas/2000 | 48.97 ms → 50.60 ms (+3.3%) | 34571054 → 34579616 | 217710 → 217723 |

**Flags and re-run (rule: allocs any increase; B/op > +2%; ns/op ≤5% noise, 5–10% note, >10% flag).** Only `sessionlock AcquireWaiters/16` crossed a flag threshold. That package has no diff in the range, so the delta can only be noise. Re-run interleaved base/head, 4 × 5 = 20 samples each: ns/op 44.94 ms → 44.61 ms (-0.7%), B/op 124.5 → 141 (0 allocs/op both). The timing delta did not reproduce; the B/op figure is an amortised per-op value of a parked-waiter benchmark and swings run to run between 80 and 142 in both trees. Not a regression. The two 'note' rows (StreamEventPipeline/20 +7.0%, PublishFanOut/10 +6.0%) have identical B/op and allocs/op and their neighbouring sub-benchmarks (0/100 parts, 1/100 subscribers) are within noise, so they are treated as noise. No allocs/op increase anywhere; no ratio near the plan §2 P1 threshold (>2x).

**Hot-path review of the 11 changed production files** (`git diff d56b90a1..1d2878f0`):

| File | Runs per request / turn / stream event? | Delta | Benchmark coverage |
|---|---|---|---|
| `httpapi/interaction_state.go`, `httpapi/registry.go` | Per interaction announce/clear/extend notification (not per stream delta) | One `uint64` compare and `max` under the existing run mutex; one field in the run struct; no new allocation, lock or goroutine | `RunLockWaitDuringInteractionPublish` (no change), `RunRouteStreamingDeltas`, `PublishFanOut` |
| `inprocess/transport.go` | Per in-process request | One `context.AfterFunc` registration per request with a status (one closure + registration, cancelled on `Close`), plus a context error check at handler return | none (no benchmark in the package); cost is bounded per request, not per body chunk |
| `httpdebug/transport.go` | Per outbound HTTP request, only when debug capture is enabled | Bounded write queue, tracked-byte accounting, prune with interval, body-file bookkeeping: extra mutex/atomic work and disk I/O off the request path (writer goroutine) | none; opt-in debug feature |
| `tracing/metrics.go`, `tracing/otlpjson.go` | Per export (periodic push / span batch), not per request | Redirect refusal, bounded answer read, partial-success parsing, tick context; one-time or per-export | none; export cost dominated by network |
| `logging/logging.go` | Once at startup | One extra `Stat` | n/a |
| `memorytrace/trace.go` | Debug trace line only | `Println` → `Fprintln(os.Stderr)` | n/a |
| `outputcheck/outputcheck.go` | Per structured-output check (per turn at most) | One `json.Valid` only when the body contains a fence marker | none; no hot loop |
| `privatefile/privatefile.go` | Per key/token write (admin/CLI) | Extra temp-file and directory sync calls | none; cold path |
| `cronexpr/cronexpr.go` | Per schedule parse and next-run computation (trigger scheduling, not per request) | DST handling and search bound; at most a few extra time computations | none; cold path |

**Verdict.** No confirmed regression. The measured hot paths (`httpapi` stream pipeline, publish fan-out, run route, interaction publish) show unchanged allocs/op and timings within noise. The changed per-request code that no benchmark covers (`inprocess` and `httpdebug` transports) adds bounded per-request work, with no per-chunk cost. No follow-up fix is required; an `inprocess` request microbenchmark could be added later if that transport becomes hot (reported, not planned).
