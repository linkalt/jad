# AT-000 Step 0 — Pre-Audit Baseline

## Environment
- HEAD: `0bfd3f305f5b26385a85ddb0d783748219d8243a` (run from `backend-go/`)
- `go version go1.27.4 linux/amd64`; CPUs: 12 (`nproc`)
- uptime before: `17:49:47 up 5:15, load average: 0.46, 0.30, 0.22`
- uptime after: `17:58:56 up 5:24, load average: 1.36, 1.60, 1.01` (after test/race runs, before benchmarks)

## Commands
| Command | Exit | Duration |
|---|---|---|
| `go build ./internal/... ./cmd/...` | 0 | 2s |
| `go vet ./internal/... ./cmd/...` | 0 | 0s (build cache warm; first attempt in this session was invalid due to a shell redirect error, re-run recorded) |
| `gofmt -l cmd internal` | 0 | 0s |
| `go test -count=1 ./internal/... ./cmd/...` | 0 | 225s |
| `go test -race -count=1 ./internal/... ./cmd/...` | 0 | 317s |
| `git diff --check` | 0 | 0s |

build / vet / gofmt output: clean (empty).

## Test results
45 packages `ok`, 0 FAIL; 3 packages `[no test files]`: `internal/responses`, `internal/serverconfig`, `internal/sessionfs/layouttest`.
Log: `/tmp/jad_audit_base_test.log`

| Package | Result | Time |
|---|---|---|
| internal/anthropicadapter | ok | 0.348s |
| internal/app | ok | 77.709s |
| internal/asyncmgr | ok | 2.942s |
| internal/catalog | ok | 0.007s |
| internal/chatadapter | ok | 0.085s |
| internal/checkpoint | ok | 14.928s |
| internal/contentlibrary | ok | 0.019s |
| internal/cronexpr | ok | 0.002s |
| internal/evalrun | ok | 0.411s |
| internal/execenv | ok | 0.067s |
| internal/extrabody | ok | 0.002s |
| internal/fserr | ok | 0.003s |
| internal/geminiadapter | ok | 1.884s |
| internal/headless | ok | 0.150s |
| internal/httpapi | ok | 20.141s |
| internal/httpdebug | ok | 0.093s |
| internal/imagedata | ok | 0.019s |
| internal/imageresize | ok | 0.983s |
| internal/imagestore | ok | 0.059s |
| internal/inprocess | ok | 0.003s |
| internal/interactions | ok | 0.013s |
| internal/logging | ok | 0.004s |
| internal/memorytrace | ok | 0.003s |
| internal/openaiapi | ok | 1.550s |
| internal/outputcheck | ok | 0.017s |
| internal/plugins | ok | 0.408s |
| internal/privatefile | ok | 0.003s |
| internal/promptcache | ok | 0.171s |
| internal/providerprotocol | ok | 0.004s |
| internal/remote | ok | 2.590s |
| internal/remoteapi | ok | 1.686s |
| internal/session | ok | 1.595s |
| internal/sessionfs | ok | 5.062s |
| internal/sessiongate | ok | 0.002s |
| internal/sessionlock | ok | 0.271s |
| internal/tools | ok | 0.037s |
| internal/tools/extension | ok | 1.034s |
| internal/tools/mcp | ok | 9.928s |
| internal/tools/native | ok | 219.085s |
| internal/tracing | ok | 0.029s |
| internal/transcript | ok | 0.753s |
| internal/triggers | ok | 0.147s |
| internal/webui | ok | 2.358s |
| internal/worktree | ok | 4.607s |
| cmd/jad | ok | 5.141s |

## Race results
45 packages `ok`, 0 FAIL, 0 `DATA RACE` reports; same 3 packages without test files.
Log: `/tmp/jad_audit_base_race.log`

| Package | Result | Time |
|---|---|---|
| internal/anthropicadapter | ok | 1.902s |
| internal/app | ok | 280.897s |
| internal/asyncmgr | ok | 4.766s |
| internal/catalog | ok | 1.047s |
| internal/chatadapter | ok | 1.273s |
| internal/checkpoint | ok | 17.303s |
| internal/contentlibrary | ok | 1.090s |
| internal/cronexpr | ok | 1.034s |
| internal/evalrun | ok | 1.486s |
| internal/execenv | ok | 1.210s |
| internal/extrabody | ok | 1.044s |
| internal/fserr | ok | 1.039s |
| internal/geminiadapter | ok | 3.529s |
| internal/headless | ok | 1.186s |
| internal/httpapi | ok | 51.150s |
| internal/httpdebug | ok | 1.178s |
| internal/imagedata | ok | 1.027s |
| internal/imageresize | ok | 13.619s |
| internal/imagestore | ok | 1.245s |
| internal/inprocess | ok | 1.008s |
| internal/interactions | ok | 1.040s |
| internal/logging | ok | 1.010s |
| internal/memorytrace | ok | 1.009s |
| internal/openaiapi | ok | 2.608s |
| internal/outputcheck | ok | 1.041s |
| internal/plugins | ok | 1.376s |
| internal/privatefile | ok | 1.007s |
| internal/promptcache | ok | 2.479s |
| internal/providerprotocol | ok | 1.012s |
| internal/remote | ok | 3.671s |
| internal/remoteapi | ok | 3.152s |
| internal/session | ok | 7.475s |
| internal/sessionfs | ok | 25.376s |
| internal/sessiongate | ok | 1.006s |
| internal/sessionlock | ok | 2.282s |
| internal/tools | ok | 1.186s |
| internal/tools/extension | ok | 5.933s |
| internal/tools/mcp | ok | 57.486s |
| internal/tools/native | ok | 288.140s |
| internal/tracing | ok | 1.151s |
| internal/transcript | ok | 6.474s |
| internal/triggers | ok | 1.153s |
| internal/webui | ok | 22.722s |
| internal/worktree | ok | 24.705s |
| cmd/jad | ok | 17.463s |

## Flaky tests
None observed: no failure in either run (both exit 0), so no `-count=5` re-run was needed (incl. T-107 `TestSetsidChildGetsTheCallsSIGTERM`).

## Benchmark medians
`go test -run '^$' -bench '^Benchmark<Name>$' -benchmem -count=10 ./internal/<pkg>`; median of 10 runs per (sub-)benchmark. All 8 names found.
Owning packages: ListSessionsProfiles → `internal/app`; JournalAppend, ReadInputItems1000Records, CompactHistory1000Turns → `internal/transcript`; StreamEventPipeline, PublishFanOut → `internal/httpapi`; BuildRequestWithLargeHistory → `internal/session`; BashLargeOutputPeak → `internal/tools/native`.
Note: benchmarks ran after the test/race runs, on an otherwise unmanaged host (no load control).

| Benchmark | ns/op | B/op | allocs/op | extra metrics |
|---|---|---|---|---|
| BashLargeOutputPeak/spill-false/1MB | 21731665 | 110289 | 255 | peak-KiB=106.95, result-B=1085 |
| BashLargeOutputPeak/spill-false/32MB | 318249174 | 182166 | 1120 | peak-KiB=160.8, result-B=1087 |
| BashLargeOutputPeak/spill-false/256MB | 2520799224 | 708824 | 7478 | peak-KiB=650, result-B=1089 |
| BashLargeOutputPeak/spill-true/1MB | 23132807 | 121416 | 366 | peak-KiB=118.35, result-B=1183 |
| BashLargeOutputPeak/spill-true/32MB | 340767798 | 203568 | 1308 | peak-KiB=191.1, result-B=1185 |
| BashLargeOutputPeak/spill-true/256MB | 2558062510 | 751252 | 7789 | peak-KiB=711.55, result-B=1189 |
| BuildRequestWithLargeHistory | 7775532 | 23014850 | 71 |  |
| CompactHistory1000Turns | 11235400 | 8697954 | 126626 |  |
| JournalAppend | 11894 | 784 | 8 | MB/s=7.9 |
| ListSessionsProfiles/conditional/1-profiles/50-turns | 81269 | 19348 | 152 |  |
| ListSessionsProfiles/unconditional/1-profiles/50-turns | 225434 | 73784 | 329 |  |
| ListSessionsProfiles/conditional/4-profiles/50-turns | 158005 | 34950 | 270 |  |
| ListSessionsProfiles/unconditional/4-profiles/50-turns | 322824 | 92684 | 476 |  |
| ListSessionsProfiles/conditional/8-profiles/50-turns | 258180 | 55744 | 422 |  |
| ListSessionsProfiles/unconditional/8-profiles/50-turns | 446297 | 118006 | 664 |  |
| ListSessionsProfiles/conditional/1-profiles/2000-turns | 82312 | 19347 | 152 |  |
| ListSessionsProfiles/unconditional/1-profiles/2000-turns | 765740 | 73567 | 329 |  |
| ListSessionsProfiles/conditional/4-profiles/2000-turns | 160640 | 34956 | 270 |  |
| ListSessionsProfiles/unconditional/4-profiles/2000-turns | 863250 | 92706 | 475 |  |
| ListSessionsProfiles/conditional/8-profiles/2000-turns | 260299 | 55872 | 422 |  |
| ListSessionsProfiles/unconditional/8-profiles/2000-turns | 983602 | 118082 | 664 |  |
| PublishFanOut/1-subscribers | 1436 | 341 | 12 |  |
| PublishFanOut/10-subscribers | 3077 | 998 | 15 |  |
| PublishFanOut/100-subscribers | 18092 | 7343 | 79 |  |
| ReadInputItems1000Records | 1972774 | 1768073 | 28017 |  |
| StreamEventPipeline/0-leading-parts | 4916 | 1658 | 24 | publishes=10 |
| StreamEventPipeline/20-leading-parts | 7750 | 7563 | 24 | publishes=10 |
| StreamEventPipeline/100-leading-parts | 16960 | 28754 | 24 | publishes=10 |

## Drift vs plan header
| Item | Plan (snapshot `09b5ee55`) | Current HEAD |
|---|---|---|
| `backend-go/` commits since snapshot | — | 12 (`git rev-list --count 09b5ee55..HEAD -- backend-go`) |
| Go packages (`go list ./internal/... ./cmd/...`) | 48 | 48 |
| Non-test `.go` files (git-tracked) | 696 | 697 |
| Non-test `.go` LOC (`wc -l`) | 165,425 | 165,887 |
| `*_test.go` files / LOC | not stated in header | 1,298 / 287,247 |
| `Benchmark*` funcs (`^func Benchmark` in `*_test.go`) | not stated in header | 112 |
| Non-test functions/methods (from `backend-go/`: `git ls-files '*.go' ':!*_test.go'` → `grep -c '^func '` summed over the 697 files) | 6,146 | 6,162 |
| Non-test `FuncDecl` count (go/parser AST over the same 697 files, 0 parse errors; cross-check of the grep count) | not stated | 6,162 |
| 263 target functions, embedded scripts (7 files/426 LOC) | as stated | not re-measured (plan-derived inventory) |

Drift: +1 file, +462 LOC, +16 functions/methods. The plan does not state its function counting method; the grep and AST counts agree at 6,162. The plan was not modified.

## Log locations
- `/tmp/jad_audit_base_test.log`
- `/tmp/jad_audit_base_race.log`
