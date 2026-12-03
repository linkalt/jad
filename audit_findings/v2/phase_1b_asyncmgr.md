# Phase 1b Audit Report — Durable Async Manager (`internal/asyncmgr`)

- **Task Key (`code_context`):** `AUDIT-P1b`
- **Baseline Commit:** `1e8b802c`
- **Fix commits (in order):** `7cdd12ee`, `13211484`, `d7d47f4e`, `a7ead176`, `d7a37dd7`, `0afc1b31`, `bb8ea1e2`, then this docs-only commit
- **Scope:** `internal/asyncmgr` plus the `internal/app` profile-message recovery path touched by AF-1-8 (Step 5b).
- **Auditors:** sol and opus (neon and deepseek were unavailable by the user's constraint for this task).
- **User instruction:** audit, fix including low priority and non-blocking findings, commit, then commit the audit.
- **Status:** fixes committed (Steps 1–6, 5b); verification audit and the performance comparison are pending.

## Audit rounds
- **DISCOVERY_AUDIT round 1:** sol and opus reported findings; the Decider synthesis and ledger are in `tmp/AT-002/decider_plan_3.md` (AF-1-1..23).
- **VERIFICATION_AUDIT:** pending.

## Findings and disposition (AF ledger)
| AF | Finding | Disposition | FIX SHA |
|---|---|---|---|
| AF-1-1 | `recordNames` unlinks every `.tmp-*`, including a live peer's in-flight atomic write, so the peer's Rename fails with ENOENT | FIX (D7) | `7cdd12ee` |
| AF-1-2 | recover keeps the stale index `unread` on a terminal row whose record is read, which gives phantom unread and wrong overflow/drop at enforceUnread | FIX (D8) | `7cdd12ee` |
| AF-1-3 | recover's compact terminal-read rows are trusted without checking the record: deleted/pruned handles come back; a reopened (queued) record is ignored, so the next ResumeProfileMessage gets ErrNotReopenable; an index row that says queued but whose record says running stays queued | FIX (D8, D9) | `7cdd12ee` |
| AF-1-4 | A peer ends a handle that another live server took over, using the cached foreign identity, and `Complete` writes the stale `r.rec` over the new owner's queued record | FIX (D10); cross-process residual DEFER (D11) | `13211484` |
| AF-1-5 | A first unread entry that is still over budget after `fitEntry` (Ref is kept; a JSON-escaped Ref can exceed the budget) blocks every Wait (no signals, More=true); Status returns it over the cap | FIX | `d7a37dd7` |
| AF-1-6 | A failed record unlink (non-ENOENT) still retires the result file (prune/delete work, `Complete(endRemove)`) | FIX | `a7ead176` |
| AF-1-7 | A concurrent second `Close`/`CloseWithin` returns before shutFiles (final index and ioClosed) | FIX in asyncmgr; the same early return in AsyncHost.Close (#43) is DEFER (native package, outside the Phase 1b scope; no asyncmgr fix needs it) | `d7d47f4e` |
| AF-1-8 | ReopenRecoveredQueued bypasses the max_handles / max_handles_total caps that Register enforces | FIX: same CapacityError check under mu before any write, record untouched on refusal (so a later start can retry). #46 already abandons the resume on error | `d7a37dd7`, `0afc1b31` |
| AF-1-9 | Status sets `rec.Cut = rec.SrcCut`, so a stored summary that Complete cut is reported `Cut=false` | FIX: keep the recorded cut; recompute only when a Detailer view replaces the summary | `d7a37dd7` |
| AF-1-10 | Consuming unread signals (Wait, MarkRead, reset) moves rows to finished without applying KeepFinished, so history stays over the bound until some other trigger | FIX: apply prune after consume; record flips before removals under ioMu, retire outside locks | `a7ead176` |
| AF-1-11 | CloseWithin stops with `driver.Stop`, not `stopHandle` with `r.key`, so KeyedStopper drivers never get the key | FIX | `d7d47f4e` |
| AF-1-12 | writeIndex can install a delayed flush timer after shutFiles has cleared it (the indexClosed check happens before flushMu) | FIX: check indexClosed again under flushMu | `d7d47f4e` |
| AF-1-13 | Config.Validate: the `SummaryMaxBytes+EntryOverheadBytes` addition and the ms→Duration conversions can overflow | FIX: subtraction-based budget check plus upper bounds for the ms fields | `bb8ea1e2` |
| AF-1-14 | cancelEach stops and counts foreign live handles through this server's driver | FIX: still raise `r.after` for a foreign row, but leave it out of the targets and the count | `13211484` |
| AF-1-15 | Doc-fact comments: Manager "starts no goroutine" (2/2); foreignLive "neither lost nor counted"; `Result.Detail` "cut to status_summary_max_bytes" (actually detailLimit, as #3 shows); endDeadForeign-vs-Close race note (opus N13); List cursor keyed on `changed` is best-effort (opus N10, document it, do not change the key) | FIX (comments only) | `bb8ea1e2` |
| AF-1-16 | Benchmarks live in scale_test.go (rule #48 wants `*_benchmark_test.go`); benchmarkOpen never closes m2; ListPage ignores the Open error and never closes | FIX: move them to `asyncmgr_benchmark_test.go` with the **same names and workload** (D6 compares them), add Close and error checks | `bb8ea1e2` |
| AF-1-17 | MarkRunning checks `r.rec != nil` but then dereferences it without a check | FIX (nit) | `bb8ea1e2` |
| AF-1-18 | Register's error path does not rewrite the index (a phantom live row until the next write) | FIX: writeIndex on the error path | `bb8ea1e2` |
| AF-1-19 | pruneLocked flips (rewrites) records that it removes in the same pass | FIX: skip flips whose id is also being removed | `a7ead176` |
| AF-1-20 | List sorts all rows per page; scoped Wait sorts all unread rows | DEFER: not measured; rows are bounded by the default caps (keep_finished + unread_max per owner + live); the design specifies a full sort. D6's same-session benchmarks (including BenchmarkListPage10Of10kRows) report the cost; revisit if they show a regression | — |
| AF-1-21 | Wait delivery holds ioMu across up to wait_max_signals record rewrites | DEFER: the ioMu hold is the Close/commit ordering invariant (#4 shutFiles comment); not measured | — |
| AF-1-22 | No directory fsync after rename (power-loss durability) | DEFER: process crashes are covered by the rebuild/adopt design; power-loss guarantees need a platform-specific directory sync (not portable to Windows) and a product-level choice; outside the defect scope | — |
| AF-1-23 | Unreadable record files are never cleaned up | REJECT: "unreadable" includes a valid record of another record version (a newer server sharing the folder); deleting or quarantining it would destroy that server's data. The per-Open warning is the intended outcome | — |

## Known limits
- **Cross-process takeover (D11):** after AF-1-4 (D10) a peer re-reads the record and judges liveness on the record's server. The window between that read and the write that follows is not closed: the package takes no cross-process lock by design, and the same-instant duplicate-delivery trade-off is already accepted. This is a known limit (DEFER).
- **AF-1-7:** the early return in `AsyncHost.Close` (native package) was not changed; see the ledger row.

## Decisions that changed behaviour
- **D8a (Step 1):** recover projects the record onto the row before it is added, instead of through `mutateLocked` afterwards; counters are the same.
- **D15 (Step 4, review of Step 4 delivery):** in Wait delivery the per-signal read marks are still written for a row that the same delivery prunes; the freshness read detects a signal another server already delivered. The AF-1-19 skip applies only inside `applyWorkIOLocked`.
- **D16 (AF-1-5):** `fitEntry` also cuts `Label` after the summary, and `popLocked` always takes the first candidate; `ID`, `Kind`, `State`, `OK`, `Code`, `Reason`, `Ref`, `RefError` are never cut.
- **D17 (AF-1-9):** Status keeps the recorded `rec.Cut`; `rec.Cut = rec.SrcCut` only on the Detailer branch.
- **D18 (AF-1-8):** `ReopenRecoveredQueued` refuses with the same `CapacityError` as Register, for `max_handles` and `max_handles_total`.
- **D19 (AF-1-8 follow-up, `0afc1b31`):** the app recovery keeps the queued profile message (Warn log naming the capacity refusal) when reopen returns `ErrCapacity`.
- **D20 (AF-1-16):** the moved benchmarks keep their names and timed workload; `StopTimer`/`StartTimer` surround `m2.Close` so the timed body equals the base.

## Performance
Pending (Step 8: same-session benchmark comparison against `1e8b802c`, D6).
