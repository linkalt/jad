# Phase 1a Stage 1 manifest — `AUDIT-P1a`

- **Snapshot at `d56b90a1`, superseded by the fix commits `0dea2668`..`2460201f`:** line ranges and entry IDs here are pre-fix; use `code_context` for current ranges. Ids #144 and #146 have no entry (use #145 and #217).
- Task key: `AUDIT-P1a` (code_context) | Plan: `audit_plan_backend_go.md` §5 Phase 1a | Task: AT-001
- Commit SHA at map time: `d56b90a195ccb6d2fdb3a7bd12abe7d9afa68743` (HEAD `d56b90a1`)
- Scope: 21 production files, 3,800 LOC, 177 functions/methods (measured; equal to plan figures 21 / 3,800 / 177)
- Entries: 211 (IDs 1–212 with #106 dropped; #131–#149 are DECISIONS.md; #150–#175 tests; #176–#190 glue/rules)
- Uncommitted: this file is committed by the Executor in the final audit-doc commit.

## Target ranges (plan §5 vs measured)
| Target | Plan | Measured | Entry |
|---|---|---|---|
| inprocess `(*Transport).RoundTrip` | 37-103 (67L) | 37-103 | #1 |
| interactions `(*Broker).Request` | 66-132 (67L) | 66-132 | #2 |
| tracing `SetupMetrics` | 334-377 (44L) | 334-377 | #3 |
| tracing `(*metricsRecorder).snapshot` | 509-570 (62L) | 509-570 | #4 |
| httpdebug `(*Transport).RoundTrip` | 80-144 (65L) | 80-144 | #5 |
| cronexpr `parseField` | 62-110 (49L) | 62-110 | #6 |

No drift in the six P1 targets. No in-scope function is >=100 LOC (largest: httpdebug `fileLogger.prune`, 82 L, saved as #33).

## IDs by priority
- P1 (deep-trace, 42): #1–#42
- P2 (callers/callees/peers, 85): #43–#105, #191–#212
- P3 (structs/locks/contracts, 20): #107–#126
- P4 (schemas, config, DECISIONS, 23): #127–#149
- P5 (tests/benches, 26): #150–#175
- P6 (glue/rules, 15): #176–#190

## Call & Lock Flow Map
1. Broker: `#2 (*Broker).Request` -> `#58 newInteractionID` (crypto/rand) -> installs `#107` slot under mu -> `timer` (AfterFunc) -> `#14 timeout` -> `#15 settleLocked` -> `#16 notify` (after unlock). Reply `#12`, Extend `#13`, Cancel `#54`, ctx path `#55 settle` all end in `#15`.
2. Broker callers: `#197 runRegistry.beginFrom` (NewBroker, `#53`) under `#196 beginRunFrom` -> `#10 Gate.WhileFree` (gate mu held across fn). HTTP: `#198`/`#199` -> `#12`/`#13`. `#54` called by `activeRun.finish`.
3. inprocess: `#192 newProviderStreamer` and `#205 captureRequest` install `#1 RoundTrip` -> goroutine ServeHTTP -> `#39` responseWriter (ready channel publish) -> body `#38` (Close cancels ctx, closes pipe reader).
4. httpdebug: `#193 providerHTTPClient` -> `#93 NewTransport` -> `#5 RoundTrip` -> `#26 captureRequestBody` (GetBody, LimitReader), `#27 requestHeaders`, `#28 redactURL`, `#29 redactErrorURL`, `#37 writeBodyFile` (sync), `#34 enqueue` -> `#35 writeQueue` goroutine -> `#99 shouldPrune` -> `#33 prune`. Response: `#30 capture` -> `#31 finishLocked` (c.mu then logger mu) -> `#34`; `#36 createBodyFile`.
5. Metrics: `#204 cmd run` / `#203 headlessService` -> `#3 SetupMetrics` -> `#19 newMetricsExporter` -> `#89 parseHeaders`; `#76 InstallMetrics`; ticker goroutine -> `#20 export` (ctx timeout from ExportTimeoutMS); stop func -> final export -> restore. Snapshot `#4` under mu.
6. Metric recording: `#80 StartRun` / `#82` / `#85` wrap spans via `#72 withMetrics`; End paths `#81`, `#83` -> `#73`, `#74`, `#75`, `#18` -> `#17 toolLabelLocked` (cap) -> `#69 seriesFor` -> `#71 observeLocked`.
7. Spans: `#200 executeRun` and `#201 runEphemeral` call `#80`/`#81`; `#210 Runner.Run` -> memorytrace `#61`/`#64`; `#211 sendModelRequest` -> `#82`/`#83` -> `#84 responseAttributes`; `#212 executeToolRound` -> `#85`/`#86`. Disabled path: `#80` returns inactive span, `#83` decodes only when recording.
8. Trace export: `#23 Setup` -> `#79 NewProvider` -> `#21 newJSONExporter` -> `#116` -> `#22 ExportSpans` (batch ctx timeout); shutdown `#87` bounded by export_timeout_ms.
9. Memory trace: `#61 BeginRun` -> `#24 ensureSamplingLocked` goroutine -> `#25 sampleGeneration` -> `#66 write` (WriteLine, default stdout); `#64 Stop` -> `#65 stopSamplingLocked`; `#67 processMemory`. Installed via `#202 newHandler` -> `#60 FromEnvironment`.
10. Session gate: `#191 Resolver.lockSession` -> `#43 TryAcquire` or `#8 Acquire` (`#9 openLockFile`, `#46` flock). `#194 Handler.lockSession` -> `#52 Gate.Lock` -> `#11 keyedLocker.lock`. `#49 Begin/End`, `#51 MarkRestoring`, `#195` delegates.
11. sessionlock: `#8 Acquire` polls each 25 ms (`#148`); no stale detection; `#44 Close` releases; platform `#46`, `#47`, `#48`.
12. privatefile: `#40 Write` -> `#41 linkNew`; callers `#206 WriteKeyFile` (ErrExists `#121`), `#207 WriteTokenRows` (overwrite true).
13. cron: `#102 Parse` -> `#6 parseField` -> `#103 number`; `#7 Next` -> `#104 dayMatches`; callers `#208 schedule`, `#209 serveList`.
14. logging: `#42 logging.New` -> `#128 IsLogLevel/IsLogFormat`. Final answer check: `#105 outputcheck.Check` -> `#186` glue.

## Observed Negative Findings
- No stale-lock detection in sessionlock: no pid or timestamp is written (`#8`).
- sessiongate keyed locks use sync.Mutex per key with no explicit queue or ordering (`#11`); no fairness test (`#169`).
- Broker has no subscriber map: one pending pointer (`#107`); notify runs after mu release on every settle path (`#2`, `#12`, `#13`, `#14`, `#54`).
- Double resolve: `#15` returns nil when entry is no longer current; second Reply returns Unknown (`#12`).
- OTLP exporters have no retry (`#20`, `#22`); `http.Client{}` has no Timeout (`#19`, `#21`); timeouts come from ctx only.
- Disabled tracing: `#23` installs nothing; `#80` returns inactive span; `#158` asserts zero allocations when off.
- Prompt/output text: span attributes built in `#80`, `#84`, `#85`, `#86` carry ids, names, sizes, tokens, status only; output text parsed for status in `#75` and not stored.
- Metric label values include caller-supplied model and run source (`#74`, `#73`); tool label capped by `#17`.
- httpdebug redaction pattern `#127`: matches authorization, api[-_]?key (matches x-api-key and x-goog-api-key by substring), token, secret, cookie, set-cookie, proxy-authorization. Test coverage: `#160` (Authorization, x-api-key), `#162` (X-Goog-Api-Key, token headers).
- Body buffering: request body read through LimitReader(maxBytes+1) (`#26`); response bytes passed through uncapped while the file write stops at cap (`#30`).
- inprocess: pipe writes have no ctx select (`#1`, `#39`); a handler blocked on Write ends only when the reader is closed, by body Close (`#38`) or a pre-status cancel path (`#1`).
- privatefile: temp removed by defer on all paths (`#40`); rename does not follow a symlink at path; link path refuses dangling or live symlinks (`#41`); Rename fallback window documented (`#41`), not covered by a test (`#170`).
- cron Next: bounded by five years and forward steps (`#7`); no explicit DST or leap branch (`#7`); Feb 29 and OR rule tested (`#172`).
- No test name for parseField or for memorytrace sampler goroutine exit (`#172`, `#173`).
- Zero test files: serverconfig, responses (`#128`, `#125` have no test entries).
- No function in scope is >=100 LOC (largest 82).
- `verify-go.sh` is not under backend-go/scripts; it exists at `./.jad/exec/bash/verify-go.sh` (not read in Stage 1).

## Recent git churn (`git log -n 5 --oneline -- backend-go/internal/<pkg>`)
- fserr: 4c51997a auth: unwrap path errors with a shared helper
- serverconfig: 49d4ce68; 67ddd5fd
- logging: f1966df1; ef23cf44; de40168b
- cronexpr: a4204e14
- sessionlock: bd26ba61; 42218be2; 7e5e40aa; 31a67ac6
- sessiongate: 823076db; 5ad5bea4
- interactions: 1d008eff; 1bd1eaa1; f764fb1b; d459b5c2; 99f4517f
- memorytrace: ef23cf44; 31a67ac6
- tracing: 9b52cd19; c80d2349
- httpdebug: 5a8244fb; a6b1ffd7
- inprocess: 8ca11037; d750d714; 11c3aa8f; bf2a82ac; 44af708d
- responses: 0b66f613; 31a67ac6
- outputcheck: 4592332f; b1ebb63f
- privatefile: 914c690b
