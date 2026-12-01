# March 2026 deterministic reconstruction

This worktree belongs to `repro/202603-58f8a49-deterministic`, based on `58f8a49784476efe37df489b5e6752a5e09cac82` (2026-03-21). It is a representative implementation from the data3 period, **not an authenticated recovery of the unrecorded data3 producer commit or its original random trajectory**. The next commit `af029b7` only changes Python cleanup tooling, with the same Go sources and module dependencies.

## Patch boundary

The original March HK equation, recommendation eligibility, history-slot selection, score-only sort comparators, M9 split, cached candidate order and cache invalidation remain in place. This branch does not backport the current uniform-per-query exact-tie fix or the modern six-stream RNG/checkpoint system.

`reproseed` replaces March's package-global `math/rand/v2` draws with a seeded PCG generator. The original separately seeded Structure PCG is retained, with its actual state included in the certificate. One audit trajectory runs in one process; this package-global shim must not be shared across concurrent jobs.

March also depended on unspecified graph/map traversal. For the supported audit arms, agent construction order, outgoing-neighbor traversal and Structure's candidate enumeration are replaced by seeded permutations. A separate PCG enumeration stream uses `(seed1 xor 0x9e3779b97f4a7c15, seed2 xor 0xd1b54a32d192ed03)`. IDs establish the permutation input only; they do not become a new explicit tie comparator. The original Opinion and Structure score-only `sort.Slice` calls remain unchanged. Cached Structure order is reused until invalidation; this is not fresh tie sampling on every query.

This traversal convention is an explicit **baseline reconstruction choice**. It is reproducible, but has not been proved distributionally equivalent to Go's historical runtime-dependent map iteration. Results identify this patched baseline, not an exact replay of unseeded archived data3. The supported audit scope is HK with StructureM9 history 0 and OpinionM9 history 0/2/6; determinism of unrelated dynamics/recommendation policies is not claimed.

## Runner

Build from this worktree using the same toolchain as the modern audit adapter:

```powershell
go build -trimpath -o E:/ResearchData/ehk/runtime/march-repro-audit.exe ./cmd/repro-audit
go test ./cmd/repro-audit ./reproseed -count=1
```

`repro-audit` accepts exactly one UTF-8 JSON object on stdin. The model repository owns task generation, public fixtures, provenance, execution timing and metrics. The request has:

```json
{
  "schema": 1,
  "fixture": {"nodes": [0, 1, 2], "edges": [[0, 1]], "opinions": [-0.5, 0, 0.5]},
  "seed1": "0x123", "seed2": "0x456",
  "alpha": 0.05, "q": 0.05, "p": 0.1, "epsilon": 0.45,
  "policy": "OpinionM9", "history": 0, "max_steps": 20000, "cadence": 1
}
```

Node IDs must explicitly contain `0..N-1`, including isolated nodes. Opinions are indexed by ID. Directed edges must be unique and exclude self-loops. Ten recommendation slots, score noise 0.1, M9 exploration fraction 0.1 and Structure caching are fixed in this experiment-owned adapter.

Stdout is JSONL with these record types:

- `initial`: actual initialized logical state (`step=0`, canonical nodes/edges, float64 opinions, actual posts with holder/author/opinion/step, counters and sums), plus opaque `initial_rng` hex states. The model is ready for its first update; its internal March `CurStep=1` corresponds to zero completed updates.
- `step`: every completed update, with float64 opinions, actual committed rewiring deltas and maximum opinion change. Proposal events are filtered against the committed graph and checked against the model's changed count.
- `done`: actual `stop_step`, `stop_reason`, `model_seconds` and `native_seconds`. Natural stopping requires 61 consecutive updates with no committed rewiring and maximum opinion change below `1e-7`; otherwise the runner completes `max_steps` updates.

`model_seconds` sums calls to the original model update and excludes output encoding and certificate creation. `native_seconds` includes request decoding, initialization, state extraction, encoding and prior output flushes. The outer model scheduler separately measures process wall time. Compilation and metric analysis are not simulator runtime. Timing values are not used for determinism checks.

No modern caches are restored, and the JSONL transport does not advertise checkpoint-resume compatibility. After interruption, restart this deterministic trajectory from its certified initial fixture. Freeze the base commit, actual branch HEAD, complete working-source hashes, Go build information and actual binary SHA in the model study before running formal jobs. Keep this historical reconstruction on its dedicated branch rather than merging it into the current simulator.

## Checks

The runner tests execute all four algorithm/history settings in independent processes, compare complete logical traces and actual initial RNG states, retain an isolated node, exercise natural stopping, and reject invalid requests. Temporary test files are managed by Go or the outer smoke harness and are not formal study output.
