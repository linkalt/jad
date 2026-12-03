# Phase 1b Audit Report — Durable Async Manager (`internal/asyncmgr`)

- **Task Key (`code_context`):** `AUDIT-P1b`
- **Baseline Commit:** `1e8b802c`
- **Fix commits (in order):** `7cdd12ee`, `13211484`, `d7d47f4e`, `a7ead176`, `d7a37dd7`, `0afc1b31`, `bb8ea1e2`, then this docs-only commit (round 1 ledger); round 2 fixes: `af5402b2`, `27fa6964`, `78e3b480`, and the Step 12 commit (config check, DECISIONS.md, this report)
- **Scope:** `internal/asyncmgr` plus the `internal/app` profile-message recovery path touched by AF-1-8 (Step 5b).
- **Auditors:** sol and opus (neon and deepseek were unavailable by the user's constraint for this task).
- **User instruction:** audit, fix including low priority and non-blocking findings, commit, then commit the audit.
- **Status:** round 1 and round 2 fixes committed (Steps 1–6, 5b, 9–12); the second verification audit and the performance comparison are pending.

## Audit rounds
- **DISCOVERY_AUDIT round 1:** sol and opus reported findings; the Decider synthesis and ledger are in `tmp/AT-002/decider_plan_3.md` (AF-1-1..23).
- **VERIFICATION_AUDIT round 1:** found AF-2-1..8; the ledger and decisions D21–D28 are in `tmp/AT-002/decider_plan_4.md`.
- **VERIFICATION_AUDIT round 2:** pending.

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

## Round 2 ledger (VERIFICATION_AUDIT round 1)
| AF | Finding | Disposition | FIX SHA |
|---|---|---|---|
| AF-2-1 | A Wait's own prune could remove a row it was delivering and retire its result file, so the caller got a Ref that was gone | FIX (D21, D21a) | `af5402b2` |
| AF-2-2 | StopMany consumed each terminal entry before looking up the next id, so the prune could remove a requested id (ErrUnknownHandle); Stop had the AF-2-1 problem for its own Ref | FIX (D21): collect all entries, then one consume of the terminal ids, whose prune keeps every returned row | `af5402b2` |
| AF-2-3 | Close set `closed` while a peer check was paused, the take-over verdict read false, and `Complete(lost)` wrote a stale record over the new owner's | FIX (D22): the verdict comes from the decisive record read, only the cache move is gated | `27fa6964` |
| AF-2-4 | endForeign unlinked a record it could not read (for example a newer version) when `after == endRemove` | FIX (D23): an unreadable record is forgotten in memory only | `27fa6964` |
| AF-2-5 | ReopenRecoveredQueued's index flush could coalesce, so success returned while index.json still had the old compact read row | FIX (D24): blocking indexMu before ioMu, synchronous write, drain of requested writes. A failed write stays a known limit (D25) | `78e3b480` |
| AF-2-6 | DECISIONS.md said shutdown keeps the plain `Stop` and that every other refusal deletes the record; both contradicted the code | FIX (D28): both bullets edited in place | this commit (Step 12) |
| AF-2-7 | A handle reopened after `endDeadForeign` kept `m.foreign[id]`, so Stop refused it with ErrForeignHandle later | FIX (D26): the entry is removed under mu before the row is changed, after the capacity check | `78e3b480` |
| AF-2-8 | Validate's response budget left out the 256-byte envelope, so the detail allowance (`detailLimit()` = R − 1280) fell below the summary allowance for response_max_bytes in [summary+1024, summary+1279]; it is negative only when R < 1280 | FIX (D27): the minimum is summary_max_bytes + 1280 (`envelopeBytes + EntryOverheadBytes`) | this commit (Step 12) |

### Decisions of round 2
- **D21 / D21a:** a row whose entry the current call returns is never removed by that call's prune; older unprotected rows go in its place. D21a: "unprotected" also includes newer rows that were already read (oldest first), so the keep_finished bound holds right after the call when enough unprotected rows exist, at the cost that a newer read row can be retired instead of an older delivered one. MarkRead and reset stay unprotected.
- **D22:** the take-over verdict does not depend on whether the cache may be updated; a nil `Server` keeps D10.
- **D23:** endForeign never unlinks a record it could not read.
- **D24:** reopen's index write is a barrier (order indexMu → ioMu → mu).
- **D26:** a reopened handle is no longer foreign.
- **D27:** `response_max_bytes` must be at least `summary_max_bytes + 1280`; a config in the old gap [+1024, +1279] now fails to load, as for AF-1-13. `sample/schemes/settings/setting.schema.json` states 1280.
- **D28:** the two DECISIONS.md bullets above, edited in place with an "(AT-002)" note.

### Known limits (round 2)
- **D25:** a failed index write (a filesystem error, only logged) can still leave a stale compact row after a reopen. Same class as D11 and AF-1-22.
- **No automatic retry after a capacity refusal (D19):** a profile message kept because reopen returned `ErrCapacity` is retried only at the next recovery scan (normally the next start), within its deadlines. Nothing re-dispatches it when a slot frees.

### Test notes (round 2)
- The unreadable-record test was changed for D23: the file must stay byte-identical instead of being removed.
- The D26 test reads the row state directly, not through `Status`.
- D27: the exact-limit test and the oversized-first-entry test use the new minimum. Several tests that used `summary + EntryOverheadBytes` as a tight budget now add `envelopeBytes`; the two that depend on the exact budget (worst-case entry, tags pagination) lower `summary_max_bytes` to 256 so the budget they check is the same as before.

## Round 3 ledger (VERIFICATION_AUDIT round 2)
| AF | Finding | Disposition | FIX SHA |
|---|---|---|---|
| AF-3-1 | A stale in-flight foreign check could end a handle this server had since reopened | FIX (D29): a foreign check acts only on the generation it judged | `b90703ba` |
| AF-3-2 | A retention eviction could unlink the record of a row another server had reopened | FIX (D30): the eviction re-reads the record and skips unlink and retire unless it is the same terminal generation | `c466a7d2` |
| AF-3-3 | BenchmarkListPage10Of10kRows ran its deferred Close inside the timed region | FIX (D31): the timer stops before Close | this commit (Step 15) |
| AF-3-4 | The D23 tests always had a driver, so a restored driver guard would not be caught | FIX (test only): a driverless D23 test | `b90703ba` |
| AF-3-5 | Doc facts: the AF-2-8 diagnosis, the D15 text, the schema descriptions of `response_max_bytes` and `keep_finished` | FIX (D32) | this commit (Step 15) |
| AF-3-6 | Stop doc comment line past the wrap width | FIX | this commit (Step 15) |
| AF-3-7 | D21 said StopMany protects "every requested id"; the code consumes the terminal ids | FIX: a comment in StopMany and the wording here | this commit (Step 15) |
| — | opus DC1: D21a can retire a newer read row ahead of keep_finished order | REJECT: D21a is a settled, documented trade-off bounded by one response's rows; no new evidence | — |
| — | opus N1: the `kept` map is allocated per protected prune | REJECT: allocated only when keep is non-empty and the prune gate passes; unmeasured, and D6 will show any cost | — |

### Residuals of round 3 (all DEFER, low)
- **D34:** `forgetLocked` does not drop `m.foreign[id]`; `pruneForeignLocked` drops it at the next foreign check, which Register runs before it adds a row. Only a narrow window remains: a caller reuses an id that a concurrent foreign check is ending. The fix, if wanted, is to drop the cache entry and update `foreignN` in `forgetLocked`.
- **D36 (step 14):** (1) between the re-read and the unlink there is a window: the D11 cross-process limit; (2) a different generation with the same state and an equal end time would still be unlinked (real clocks make this negligible); (3) a terminal record with no EndedAt, paired with a row whose `changed` is not StartedAt, is kept (fails safe, and every writer sets EndedAt); (4) records of evicted rows that cannot be read stay on disk, as in D23, and recover drops them from the index.
- **D35 (auditors):** round 3 used sol only; opus was dropped as unavailable.

## Known limits
- **Cross-process takeover (D11):** after AF-1-4 (D10) a peer re-reads the record and judges liveness on the record's server. The window between that read and the write that follows is not closed: the package takes no cross-process lock by design, and the same-instant duplicate-delivery trade-off is already accepted. This is a known limit (DEFER).
- **AF-1-7:** the early return in `AsyncHost.Close` (native package) was not changed; see the ledger row.

## Decisions that changed behaviour
- **D8a (Step 1):** recover projects the record onto the row before it is added, instead of through `mutateLocked` afterwards; counters are the same.
- **D15 (Step 4, review of Step 4 delivery; historical, superseded by D21):** in Wait delivery the per-signal read marks are still written for a row that the same delivery prunes; the freshness read detects a signal another server already delivered. The AF-1-19 skip applies only inside `applyWorkIOLocked`. Since D21 a delivery's own prune keeps the rows it delivers, so the same-pass overlap no longer happens; the freshness read and the read marks stay.
- **D16 (AF-1-5):** `fitEntry` also cuts `Label` after the summary, and `popLocked` always takes the first candidate; `ID`, `Kind`, `State`, `OK`, `Code`, `Reason`, `Ref`, `RefError` are never cut.
- **D17 (AF-1-9):** Status keeps the recorded `rec.Cut`; `rec.Cut = rec.SrcCut` only on the Detailer branch.
- **D18 (AF-1-8):** `ReopenRecoveredQueued` refuses with the same `CapacityError` as Register, for `max_handles` and `max_handles_total`.
- **D19 (AF-1-8 follow-up, `0afc1b31`):** the app recovery keeps the queued profile message (Warn log naming the capacity refusal) when reopen returns `ErrCapacity`.
- **D20 (AF-1-16):** the moved benchmarks keep their names and timed workload; `StopTimer`/`StartTimer` surround `m2.Close` so the timed body equals the base.

## Performance
Pending (Step 8: same-session benchmark comparison against `1e8b802c`, D6).
