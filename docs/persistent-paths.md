# Portable persistent jobs

Persistent jobs can be moved with their data without making the new mount path
part of their frozen configuration. New writers should use:

```json
{
  "path_base": "job",
  "base_path": "..",
  "exposure_trace": "feed.jsonl.gz",
  "metadata": {"UniqueName": "example"},
  "result_protocol": "smp-research-result-v1"
}
```

The example omits the required scientific configuration. `base_path` is POSIX
relative to the job JSON's parent, and `exposure_trace` is relative to the run
directory (`base_path / metadata.UniqueName`). Both `.jobs/example.json` and
`example/job.json` therefore use `base_path: ".."`. The native runner validates
the complete scientific configuration, freezes this portable form, and never
rewrites an existing frozen job. Relative paths do not depend on the process
working directory. Portable trace receipts have `version: 2`, `path_base: "run"`
and a run-relative `path`.

An explicitly anchored trace may use `..` to refer to a sibling trace directory
on the same filesystem. That related directory must be copied with the run;
its path is never interpreted against cwd. Legacy jobs without `path_base`
retain their former restriction to a trace directly inside the run directory.

For old JSON and old snapshots containing absolute paths, provide an explicit
root map:

```json
{
  "schema": 1,
  "roots": [{"from": "E:/old-dataset", "to": "copied-dataset"}]
}
```

`to` is relative to this map file. The most specific matching `from` root wins,
with path-component boundaries and Windows drive/case handling even on another
operating system. No basename search or automatic batch substitution occurs.

```powershell
smp.exe --job D:/data/copied-dataset/.jobs/example.json --path-map D:/data/locations.json
```

`EHK_PATH_MAP` supplies the same explicit map when `--path-map` is omitted.
Unmapped legacy jobs outside their recorded base are rejected before opening a
run; a copied legacy JSON cannot silently resume the original source directory.
Legacy jobs with relative paths and no `path_base` retain their historical cwd
semantics only while they still refer to their recorded data.

The snapshot adapter resolves legacy trace references in memory. It preserves
the model, RNG, observation windows, policy switch state, and trace offset and
counters. Research options still compare strictly after path normalization.
The direct Go `NewScenarioWithOptions` research API also defaults to this
convention. A new `ExposureTrace` without `TracePathBase` is run-relative;
an absolute input is converted to a run-relative reference before saving.
The runtime run directory is anchored once when constructing the scenario.
An absolute trace on a different filesystem is rejected because it cannot be
represented relative to the run. Explicit `TracePathBase: "run"` inputs use
POSIX relative paths, including `..` when the related trace directory is copied.

An old snapshot with a relative trace and no `TracePathBase` needs its original
execution anchor, supplied as the runtime-only Go `ScenarioOptions.LegacyTraceBase`
or CLI `--legacy-trace-base ABSOLUTE_DIRECTORY`. This anchor may be combined
with the explicit root map after moving the data. It never enters a frozen job,
research options or snapshot. Recovery rejects a missing or relative anchor;
it does not infer one from the current working directory. A legacy relative job
can supply its known invocation anchor when its old cwd semantics apply.

New snapshots store `TracePathBase: "run"`; runtime-resolved absolute paths are
not persisted in these options. New trace checkpoints include a SHA256 of the
sealed gzip prefix, verified before truncating an interrupted tail or resuming.
Missing or altered authenticated prefixes are rejected. Old snapshots without
this optional hash retain their original length/offset checks; they still need
an independently authenticated copy for historical byte provenance.

The Go job reader, checkpoint implementation and Python binding types must be
used together. Older producer binaries do not support the new `path_base` field.
The updated binary has a new producer SHA and must be recorded as such; this
compatibility adapter does not claim that a replaced producer is the original
frozen binary. No migration command is run by importing these libraries.
