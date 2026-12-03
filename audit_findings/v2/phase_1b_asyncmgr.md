# Phase 1b Audit Report — Durable Async Manager (`internal/asyncmgr`)

- **Task Key (`code_context`):** `AUDIT-P1b`
- **Baseline Commit:** `1e8b802c`
- **Fix commits (every `1e8b802c..HEAD` task commit, in order):**
  - Ledger 1 (discovery): `7cdd12ee`, `13211484`, `d7d47f4e`, `a7ead176`, `d7a37dd7`, `0afc1b31`, `bb8ea1e2`, then `71f9705a` (the docs-only deliverable commit).
  - Ledger 2 (verification round 1): `af5402b2`, `27fa6964`, `78e3b480`, `b6b7410c` (config check, DECISIONS.md, this report).
  - Ledger 3 (verification round 2): `b90703ba`, `c466a7d2`, `9936b0f6`.
  - Ledger 4 (verification round 3): `f2f99c44` (AF-4-1, AF-4-2), `5bca4a4f` (AF-4-3, AF-4-4).
  - Ledger 5 (verification round 4): `6e242d6e` (AF-5-1), `c5b8ffd3` (the ledger 5 docs, Step 19).
  - Ledger 6 (verification round 5): `fe5911c7` (AF-6-1, AF-6-2, AF-6-3, Step 20), `3b88e880` (Step 21: AF-6-4 test and the ledger 6 docs).
  - Ledger 7 (verification round 6): `2baa1a04` (AF-7-2, Step 22), `ca6f54f2` (AF-7-1, AF-7-4, AF-7-5, Step 23), then `48dd7f2e` (Step 24: AF-7-3, AF-7-6, AF-7-7 and the ledger 7 docs).
  - Ledger 8 (verification round 7): `a2934425` (AF-8-1, Step 25), `d3c76893` (AF-8-2, AF-8-3, AF-8-4, Step 26), `2e541585` (Step 27, the ledger 8 docs).
  - Ledger 9 (verification round 8): `0558cbc9` (AF-9-3, AF-9-4, Step 28), `40675752` (Step 29: AF-9-1, AF-9-2, AF-9-5 and the ledger 9 docs).
  - Ledger 10 (verification round 9): `577ad960` and `4fd7065b` (Step 30: AF-10-1), then the Step 31 commit, which is the commit that contains this text (AF-10-2, AF-10-3, AF-10-4 and the ledger 10 docs).
- **Scope:** `internal/asyncmgr` plus the `internal/app` profile-message recovery path touched by AF-1-8 (Step 5b).
- **Auditors:** sol and opus in the discovery round and verification rounds 1–2; sol only from verification rounds 3–9 (D35: opus was unavailable and is dropped); sol and neon from verification round 10 (D48: neon became available).
- **User instruction:** audit, fix including low priority and non-blocking findings, commit, then commit the audit.
- **Status:** the discovery round and verification rounds 1–9 are done. Verification round 9 returned FAIL (AF-10-1..4); its FIXes are committed (AF-10-1 in `577ad960` and `4fd7065b`, AF-10-2..4 in the Step 31 commit). **Still pending: verification round 10 (auditors sol and neon) and Step 8, the D6 performance comparison.** The report is not final until both finish.

## Audit rounds
Ledger "Round N" below holds the findings (AF-N-*) of the audit before it: ledger 1 is the discovery round, ledger N+1 is verification round N. Audit files are `tmp/AT-002/audit_r<k>_*.md`.
- **DISCOVERY_AUDIT round 1** (`audit_r1_*`, sol and opus): ledger 1, AF-1-1..23; the Decider synthesis is in `tmp/AT-002/decider_plan_3.md`.
- **VERIFICATION_AUDIT round 1** (`audit_r2_*`, sol and opus): ledger 2, AF-2-1..8; decisions D21–D28 are in `tmp/AT-002/decider_plan_4.md`.
- **VERIFICATION_AUDIT round 2** (`audit_r3_*`, sol and opus): ledger 3, AF-3-1..7 and two opus rejects; decisions D29–D36 are in `tmp/AT-002/decider_plan_5.md`, `decider_review_17.md` and `decider_review_19.md`.
- **VERIFICATION_AUDIT round 3** (`audit_r4_*`, sol only): ledger 4, AF-4-1..4; decisions D37–D39 are in `tmp/AT-002/decider_plan_6.md`.
- **VERIFICATION_AUDIT round 4** (`audit_r5_*`, sol only; the primary provider failed and the fallback `openai/terra@xhigh` ran; opus dropped, D35): ledger 5, AF-5-1; decisions D40–D41 are in `tmp/AT-002/decider_review_22.md` and `decider_review_23.md`.
- **VERIFICATION_AUDIT round 5** (`audit_r6_sol`, sol only): verdict FAIL, ledger 6, AF-6-1..4 (2 High, 2 Medium); decisions D43–D44 are in `tmp/AT-002/decider_plan_8.md`.
- **VERIFICATION_AUDIT round 6** (`audit_r7_sol`, sol only): verdict FAIL, ledger 7, AF-7-1..7 (1 High, 4 Medium, 2 Low); decisions D45–D48 are in `tmp/AT-002/decider_plan_9.md`.
- **VERIFICATION_AUDIT round 7** (`audit_r8_sol`, sol only): verdict FAIL, ledger 8, AF-8-1..4 (3 Medium, 1 Low); decisions D49–D50 are in `tmp/AT-002/decider_review_33.md` and `decider_plan_10.md`.
- **VERIFICATION_AUDIT round 8** (`audit_r9_sol`, sol only): verdict FAIL, ledger 9, AF-9-1..5 (2 Medium, 2 Low, 1 Nit); fixes in `0558cbc9` and the Step 29 commit.
- **VERIFICATION_AUDIT round 9** (`audit_r10_sol`, sol only): verdict FAIL, ledger 10, AF-10-1..4 (1 Medium, 2 Low, 1 Nit); fixes in `577ad960`, `4fd7065b` and the Step 31 commit.
- **VERIFICATION_AUDIT round 10:** pending (sol `openai/sol@high` and neon, D47/D48), range `1e8b802c..` the Step 31 commit; open accepted blockers after round 11 return the task as BLOCKED with this ledger.
- **Step 8 (D6 performance comparison):** pending, after the verification rounds pass.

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
| AF-2-6 | DECISIONS.md said shutdown keeps the plain `Stop` and that every other refusal deletes the record; both contradicted the code | FIX (D28): both bullets edited in place | `b6b7410c` |
| AF-2-7 | A handle reopened after `endDeadForeign` kept `m.foreign[id]`, so Stop refused it with ErrForeignHandle later | FIX (D26): the entry is removed under mu before the row is changed, after the capacity check | `78e3b480` |
| AF-2-8 | Validate's response budget left out the 256-byte envelope, so the detail allowance (`detailLimit()` = R − 1280) fell below the summary allowance for response_max_bytes in [summary+1024, summary+1279]; it is negative only when R < 1280 | FIX (D27): the minimum is summary_max_bytes + 1280 (`envelopeBytes + EntryOverheadBytes`) | `b6b7410c` |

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
| AF-3-3 | BenchmarkListPage10Of10kRows ran its deferred Close inside the timed region | FIX (D31): the timer stops before Close | `9936b0f6` |
| AF-3-4 | The D23 tests always had a driver, so a restored driver guard would not be caught | FIX (test only): a driverless D23 test | `b90703ba` |
| AF-3-5 | Doc facts: the AF-2-8 diagnosis, the D15 text, the schema descriptions of `response_max_bytes` and `keep_finished` | FIX (D32) | `9936b0f6` |
| AF-3-6 | Stop doc comment line past the wrap width | FIX | `9936b0f6` |
| AF-3-7 | D21 said StopMany protects "every requested id"; the code consumes the terminal ids | FIX: a comment in StopMany and the wording here | `9936b0f6` |
| — | opus DC1: D21a can retire a newer read row ahead of keep_finished order | REJECT: D21a is a settled, documented trade-off bounded by one response's rows; no new evidence | — |
| — | opus N1: the `kept` map is allocated per protected prune | REJECT: allocated only when keep is non-empty and the prune gate passes; unmeasured, and D6 will show any cost | — |

### Residuals of round 3 (all DEFER, low)
- **D34 (superseded by D38, see the Round 4 ledger):** `forgetLocked` did not drop `m.foreign[id]`, and round 3 deferred it as a narrow window needing a concurrent foreign check. Verification round 3 showed that Register's own dead-peer check reaches it with no race (AF-4-2), so it is fixed in `f2f99c44`.
- **D36 (step 14):** (1) between the re-read and the unlink there is a window: the D11 cross-process limit; (2) a different generation with the same state and an equal end time would still be unlinked (real clocks make this negligible); (3) a terminal record with no EndedAt, paired with a row whose `changed` is not StartedAt, is kept (fails safe, and every writer sets EndedAt); (4) records of evicted rows that cannot be read stay on disk, as in D23, and recover drops them from the index.
- **D35 (auditors):** opus was dropped as unavailable from verification round 3 on (the round that produced ledger 4); verdicts are reported as 1/1.

## Round 4 ledger (VERIFICATION_AUDIT round 3, sol only)
| AF | Finding | Disposition | FIX SHA |
|---|---|---|---|
| AF-4-1 | A stale take-over observation restored an old foreign owner: check X judged A and read B's live record while a newer check had moved the cache to C, and `retakenForeign` moved the cache back to B whenever an entry existed, so a later check judging B passed the D29 guard and ended C's live handle as lost | FIX (D37): the cache and `r.rec` move only while the cached server still equals the judged one; the D22 verdict is unchanged | `f2f99c44` |
| AF-4-2 | Register's own dead-peer check left a stale `m.foreign[id]` that attached to the new local handle, so Stop refused it with ErrForeignHandle and a check could end it as lost (no race needed) | FIX (D38, supersedes D34): `forgetLocked` also deletes the cache entry and updates `foreignN` | `f2f99c44` |
| AF-4-3 | The report's front matter and "Audit rounds" still said verification round 2 was pending and listed fixes only through Step 12, against its own Round 3 ledger | FIX (D39): header, status, rounds and the SHA lists agree with the ledgers; ledger and verification rounds are named separately; placeholder "this commit" SHAs in ledgers 2–3 replaced by the real ones | `5bca4a4f` |
| AF-4-4 | The D30 tests did not cover a record another server ended again that also has a same-pass read flip parked in `skipped` (the code was right, the arm untested) | FIX (test only): `TestAnEvictionOfAFlippedRowLeavesTheRecordAnotherServerEndedAgain` | `5bca4a4f` |

### Decisions of round 4
- **D37:** a take-over observation moves the foreign cache only from the server it judged; no generation token. With D29 every mutation point is gated on cached == judged.
- **D38:** forgetting a row also forgets its foreign cache entry (under mu, no I/O). Supersedes D34. The D26 clear on reopen stays.
- **D39:** the report's header, status and rounds must agree with the ledgers (AF-4-3).

### Test notes (round 4)
- AF-4-1 and AF-4-2 each have a regression test in `foreign_cache_test.go` that failed before the fix.
- AF-4-4: the new test expires an unread signal and evicts the same row in one prune; before the prune the record is re-ended on disk (later end, still unread). It asserts the file is byte-identical, no rewrite, nothing retired. Mutation checks: writing the parked flip when the guard skips the record, and disabling the guard, both fail it.

## Round 5 ledger (VERIFICATION_AUDIT round 4, sol only)
| AF | Finding | Disposition | FIX SHA |
|---|---|---|---|
| AF-5-1 | A stale index generation vs id reuse: after a handle was forgotten and its id reused (Register), the index file could still hold the old row, and recover's compact branch or identity-less adoption could trust it for the new handle | FIX (D40 a+b) | `6e242d6e` |

### Decisions of round 5
- **D40 (a):** `forgetLocked` records the id in an `unindexed` set; `indexBody` snapshots it under the same `mu` hold as the rows, and clears it per snapshot only after a successful write (a closed manager or a failed write clears nothing). Register checks the set under ioMu+mu; if the id is there it drops both locks, runs `settleIndexFor` (indexMu, drain, unlock, dirty re-check), retakes ioMu then mu and loops. A closed manager reports false so ErrClosed still wins. Lock order is unchanged and no I/O runs under `mu`; an id never forgotten costs one map lookup.
- **D40 (b):** on the index-ok, non-compact path recover checks identity (owner, kind, `StartedAt.Equal`) and adopts the record whole; `rec.ID` is already enforced by `readRecord`. The compact branch is unchanged (D8).
- **D40a-note (deviations):** the refusal error is a plain `fmt.Errorf` without `%w` (the index write error is only logged, so there is no sentinel). `unindexed` grew while index writes kept failing, bounded by churn; superseded by AF-10-1 (step 30): it now holds only ids that a written index or the snapshot being written lists (per-row first-snapshot number, `okSeq`/`inflight`), so it is bounded by the published index size.
- **D41:** this report carries the Round 5 ledger and the residuals below.

### Residuals of round 5 (DEFER, under D11 and D25)
- Cross-process id reuse in a shared folder (D11 class): no cross-process lock by design.
- A crash between a failed index write and a later Register leaves the stale row (D25 class; process-crash rebuild/adopt covers the rest).
- The compact branch trusts name presence (D8); inside one manager this is safe because of D40a.

### Test notes (round 5)
- AF-5-1 has regression tests that failed before the fix (7 FAIL lines); four mutation checks were CAUGHT; race tests are green; benchmarks are unchanged.

### Result
- Verification round 5 over `1e8b802c..c5b8ffd3` returned FAIL: AF-5-1 was verified fixed for the sequential stale-index case, and four new findings are in ledger 6 below.

## Round 6 ledger (VERIFICATION_AUDIT round 5, sol only)
| AF | Finding | Disposition | FIX SHA |
|---|---|---|---|
| AF-6-1 | HIGH. A delayed `MarkRunning` write replaced the durable record of a later registration of the same id: its skip closure looked the id up again and only checked nil/terminal/finishing | FIX (D43): the write is skipped unless `m.rows[id]` is still the row that was authorised | `fe5911c7` |
| AF-6-2 | HIGH. `Status` read the record after unlock by id only, so it could return the replacement owner's result under the old owner's authorisation | FIX (D43): owner, kind and start of the authorised row are checked against the record and the row is re-checked after the unlocked reads; a mismatch gives the fallback from the authorised snapshot, not the replacement's data | `fe5911c7` |
| AF-6-3 | MEDIUM. `Stop`, `StopMany` and `MarkRead` consumed by id after unlock and could mark a replacement owner's unread result read | FIX (D43): `consume` takes the authorised rows and flips a row only while `m.rows[id]` is still it; MarkRead's owner check moved into the same `mu` hold | `fe5911c7` |
| AF-6-4 | MEDIUM. The D40b `start` case of `TestAnIndexRowOfAnotherHandleGenerationYieldsToTheRecord` did not check the start identity | FIX (test only): the case asserts that the rewritten index row's start is the record's | `3b88e880` |

### Decisions of round 6
- **D43:** an action taken after unlock applies only to the row that was authorised; the `*row` identity (plus owner, kind and start where a record is compared) is checked under `mu` (and `ioMu` where it writes) before the action. No I/O moves under `mu`, the lock order is unchanged, and public signatures and sentinels are unchanged. Behaviour note: `Stop` and `StopMany` of a handle that was replaced under the same id (even by the same owner) now answer `ErrUnknownHandle`, as for a handle that is gone. **Scope of D43:** it covered MarkRunning's write, Status's reads and the consume of Stop, StopMany and MarkRead. It did not cover the driver dispatch of Stop, StopMany and cancel fan-out, a row reopened in place, Stop's own status recheck, or a scoped Wait; those are AF-7-1..4 (D45–D48) in ledger 7.
- **D44:** after the user's "continue AT-002", verification rounds 6 and 7 are allowed. If accepted blockers remain after round 7 the task returns BLOCKED with the ledger.

### Test notes (round 6)
- AF-6-1..3 have gated regression tests that failed before the fix (see Step 20 handover).
- AF-6-4: mutation check removing only the `StartedAt.Equal` conjunct in recover is CAUGHT by the strengthened `start` case; the owner and kind conjuncts are untouched.

### Result
- Verification round 6 over `1e8b802c..3b88e880` returned FAIL: 5 blocking findings and 2 low notes, ledger 7 below.

## Round 7 ledger (VERIFICATION_AUDIT round 6, sol only)
| AF | Finding | Disposition | FIX SHA |
|---|---|---|---|
| AF-7-1 | HIGH. Stop, StopMany and cancel fan-out dispatched the driver stop by id after `mu` was released, so a handle of another owner that took the id meanwhile could be stopped by an ID-only driver, and the wait held the id, not the handle | FIX (D45): the id is pinned under the `mu` hold that authorises the target (`m.pins`); Register refuses a pinned id with the duplicate error; no manager lock is held across the driver call and a reentrant `Complete` takes no pin; the wait follows the authorised row and attempt | `ca6f54f2` |
| AF-7-2 | MEDIUM. Reopen keeps the row pointer, so a delayed running write or read mark of the earlier attempt could hit the reopened attempt | FIX (D46): `row.attempt` is bumped by the reopen and `sameAttemptLocked` (row and attempt) replaces the bare pointer compare in MarkRunning, consume, statusRow, Stop, StopMany | `2baa1a04` |
| AF-7-3 | MEDIUM. An explicit Wait scope kept ids only, so a same-owner handle that took an id after validation was counted pending and delivered | FIX (D48): the scope keeps the authorised row and attempt per id; `popLocked` (normal and drain paths) counts and delivers only that handle; a replaced scoped id behaves as a retired handle; unscoped Wait unchanged | `48dd7f2e` |
| AF-7-4 | MEDIUM. Stop and StopMany answered success when their own status lookup showed the handle replaced | FIX (D47): with a requested handle `statusRow` answers `ErrUnknownHandle` when the handle is no longer current; an unreadable file of a handle still current keeps the in-memory view; standalone `Status` is unchanged | `ca6f54f2` |
| AF-7-5 | MEDIUM (LOW in effect). D43 added allocations to StopMany and to the consume that flips nothing | FIX (D45 follow-up): the authorised attempt lives in the result slot, the dispatch list is reused as the asked list, and the protect list is built only when there are flips | `ca6f54f2` |
| AF-7-6 | LOW. `MarkRead` of an unknown or other owner's id entered `commit` and waited on `ioMu` | FIX: a `mu`-only check returns first; superseded by AF-8-2: the owner check is made once, at capture, and the commit validates the captured row and attempt | `48dd7f2e` |
| AF-7-7 | LOW. The compact Status test changed both row and file identity, and the MarkRunning reuse test had no restart assertion | FIX (tests only): a test that keeps the row current and changes only the file's owner, kind or start; the reuse test reopens the folder and checks Bob's record | `48dd7f2e` |

### Decisions of round 7
- **D45:** a driver stop sent after `mu` is released is pinned: the id cannot be registered again while the call runs. The pin blocks reuse of the id; it does not defer the forget of the row.
- **D46:** a handle's identity is the row and its attempt counter; one helper owns the check.
- **D47:** with a requested handle, Stop and StopMany answer `ErrUnknownHandle` for a handle shown gone during the lookup.
- **D48:** a scoped Wait is for the rows and attempts it validated.

### Test notes (round 7)
- AF-7-3: `TestScopedWaitDoesNotTakeAHandleThatReplacedItsScope` (six cases: pass, timeout drain and release drain, each with the replacement live or ended) failed in all six cases against the old `wait.go` and passes now.
- AF-7-7: mutation checks removing the owner, kind or start comparison in `statusRow` are each CAUGHT by `TestStatusOfACompactRowIgnoresAFileOfAnotherGeneration`.

### Result
- Verification round 7 over `1e8b802c..48dd7f2e` returned FAIL: 3 blocking findings and 1 low note, ledger 8 below.

## Round 8 ledger (VERIFICATION_AUDIT round 7, sol only)
| AF | Finding | Disposition | FIX SHA |
|---|---|---|---|
| AF-8-1 | MEDIUM. A stop pinned for one attempt could stop its reopened successor: `ReopenRecoveredQueued` did not check the D45 pin | FIX: `reopenableLocked` refuses while `m.pins[id] > 0` with the temporary `ErrStopInFlight` (never waits on the pin); app recovery keeps the durable queued record on it, as for a capacity refusal (D19) | `a2934425` |
| AF-8-2 | MEDIUM. `MarkRead` rebuilt `(row, attempt)` inside the commit, so a reopen or re-register between its check and the commit made the identity guard compare the successor with itself and mark it read | FIX: `MarkRead` captures `(row, attempt)` in the same `mu` hold as its owner and unread check and passes it to `consume`; the commit validates the captured row and attempt (`sameAttemptLocked`) and unread before flipping, and a row's owner never changes, so no second owner comparison is needed | `d3c76893` |
| AF-8-3 | MEDIUM. `statusRow` re-checked identity only when the Detailer text was live, so Stop or StopMany answered success after a replacement when the Detailer text was empty | FIX: with a requested handle the identity is re-checked after any Detailer call; standalone `Status` is unchanged | `d3c76893` |
| AF-8-4 | LOW. The scoped-Wait identity cases each used a different row pointer | FIX (tests only): an in-place reopen variant (queued and re-ended) for the six cases | `d3c76893` |

### Decisions of round 8
- **D49:** the user wrote "continue" after the round 7 BLOCKED, which is the authorisation that `decider_review_33.md` asked for.
- **D50:** following D44, rounds 8 and 9 are allowed; the circuit breaker applies at the end of round 9.
- **AF-8-1 behaviour note:** a reopen that meets a pinned id now fails with `ErrStopInFlight`; the record is unchanged and a later start may retry.

### Test notes (round 8)
- Each FIX has regression tests, and the mutation checks of the Step 25 and Step 26 handovers were CAUGHT.

### Result
- Verification round 8 over `1e8b802c..2e541585` returned FAIL: 2 Medium, 2 Low and 1 Nit, ledger 9 below. Sol confirmed AF-8-1..4 fixed.

## Round 9 ledger (VERIFICATION_AUDIT round 8, sol only)
| AF | Finding | Disposition | FIX SHA |
|---|---|---|---|
| AF-9-1 | MEDIUM. DECISIONS.md CORE-11 Redispatch said "any other refusal or a failed start deletes it", but `reopenRefusalKeeps` also keeps the record on `ErrStopInFlight` and `ErrClosed`; the `redispatchQueued` comment omitted them | FIX (docs and a comment): the bullet and the comment name the closed manager and the stop still in flight as keeps (temporary, retried at the next recovery scan) | Step 29 commit |
| AF-9-2 | MEDIUM. The AF-8-2 row said the owner check in the commit stays authoritative; the commit checks only the captured row and attempt and unread | FIX (docs): the AF-8-2 cell is rewritten and the AF-7-6 row notes that it is superseded | Step 29 commit |
| AF-9-3 | LOW. `fitEntry` ran `encodedSize` (json.Marshal) six times for an entry that already fits | FIX: it returns at once when the entry fits; the cut order is unchanged | `0558cbc9` |
| AF-9-4 | LOW. `TestAReopenIsRefusedWhileAStopOfTheHandleIsInFlight` released the gate only after fatal asserts and called the reopen synchronously, so a failing or waiting mutant could hang until the suite timeout | FIX (test only): the release is a `sync.Once` also registered with `t.Cleanup`; the reopen runs in a goroutine with a 5 s bounded wait | `0558cbc9` |
| AF-9-5 | NIT. The status line repeated the round 7 FAIL clause | FIX (docs): the status line is rewritten once | Step 29 commit |

## Round 10 ledger (VERIFICATION_AUDIT round 9, sol only)
| AF | Finding | Disposition | FIX SHA |
|---|---|---|---|
| AF-10-1 | MEDIUM. After an index-only write failure the D40a reuse guard (`unindexed`) kept every forgotten id, even ids no index ever listed, so memory and the work under `mu` per flush grew with all historical churn | FIX: an id is guarded only when a written or in-flight index lists it (the row's `firstSnap` is at most the larger of the last written and the in-flight snapshot number); a written snapshot clears the forgotten ids it covered, a failed one drops ids first listed after the last written snapshot; the index found at Open counts as snapshot 1. A published id stays refused until a checkpoint succeeds (D40 semantics kept) | `577ad960`, `4fd7065b` |
| AF-10-2 | LOW (decision challenge). `fitEntry` serialised an oversized entry once more before the first cut | FIX: the first cut checks only `ConfigNote != ""`; cut order and output unchanged | Step 31 commit |
| AF-10-3 | LOW. `TestAReopenIsRefusedWhileAStopOfTheHandleIsInFlight` waited for the first driver call and for the stop join without a bound | FIX (test only): both waits select on a 5 s deadline, the first also on an early return of Stop | Step 31 commit |
| AF-10-4 | NIT. The AF-8-2 row repeated the capture invariant | FIX (docs): one statement | Step 31 commit |

### Pending
- Verification round 10 (sol and neon, D48) over `1e8b802c` to the Step 31 commit, delta `40675752` to it, and Step 8 (D6 performance comparison). The Performance section below stays empty until Step 8.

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
