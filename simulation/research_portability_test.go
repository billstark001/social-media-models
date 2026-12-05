package simulation_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/vmihailenco/msgpack/v5"
	"smp/dynamics"
	"smp/model"
	"smp/simulation"
	"smp/utils"
)

func portableResearchOptions(trace string) simulation.ScenarioOptions {
	return simulation.ScenarioOptions{EnableDumps: true, Quiet: true, FixedHorizon: true,
		Research: &simulation.ResearchOptions{ObserveAt: []int{0, 5, 12}, ExposureTrace: trace}}
}

func copyResearchTree(t *testing.T, source, destination string) {
	t.Helper()
	if err := os.CopyFS(destination, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
}

func finishResearch(t *testing.T, s *simulation.Scenario) (*simulation.ResearchResult, model.SMPModelDumpData[float64, dynamics.HKParams], *simulation.ResearchState) {
	t.Helper()
	defer s.Close()
	result, err := s.ResearchResult(s.StepTillEndResult(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	var dump model.SMPModelDumpData[float64, dynamics.HKParams]
	if err := msgpack.Unmarshal(snapshot.Data, &dump); err != nil {
		t.Fatal(err)
	}
	dump.RecsysDumpData = nil // cache serialization map order is not physical state.
	return result, dump, snapshot.Research
}

func TestResearchAPIDefaultTracePathsMoveAndResumeWithoutCwd(t *testing.T) {
	for _, kind := range []string{"absolute", "relative", "sibling"} {
		t.Run(kind, func(t *testing.T) {
			workspace := t.TempDir()
			t.Chdir(workspace)
			source := filepath.Join(workspace, "source")
			ref := "feed.jsonl.gz"
			if kind == "sibling" {
				ref = "../traces/feed.jsonl.gz"
			}
			input := func(root string) string {
				if kind == "absolute" {
					return filepath.Join(root, "run", ref)
				}
				return ref
			}
			options := portableResearchOptions(input(source))
			// The runtime base argument may itself be relative. Its meaning is
			// fixed at construction, before initialization or a later cwd change.
			s := simulation.NewScenarioWithOptions("source", researchMetadata(), options)
			t.Chdir(t.TempDir())
			if err := s.InitError(); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 4; i++ {
				s.Step()
			}
			if err := s.DumpError(); err != nil {
				t.Fatal(err)
			}
			saved, err := s.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if saved.Research.Options.TracePathBase != "run" || saved.Research.Options.ExposureTrace != ref || saved.Research.Trace.Offset == 0 || saved.Research.Trace.SHA256 == "" {
				t.Fatalf("API snapshot did not persist portable authenticated trace: %+v", saved.Research)
			}
			if options.Research.ExposureTrace != input(source) || options.Research.TracePathBase != "" {
				t.Fatal("normalization changed caller-owned options")
			}
			// Leave two updates' uncheckpointed tail; recovery must use the saved
			// prefix/offset, not the bytes most recently flushed by Close.
			s.Step()
			s.Step()
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			moved := filepath.Join(t.TempDir(), "renamed")
			copyResearchTree(t, source, moved)
			load := func(root string) *simulation.Scenario {
				s := simulation.NewScenarioWithOptions(root, researchMetadata(), portableResearchOptions(input(root)))
				if !s.Load() {
					t.Fatal("could not restore API-created research checkpoint")
				}
				got, err := s.Snapshot()
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got.Research, saved.Research) {
					t.Fatal("trace offset, observation state or portable options changed on load")
				}
				return s
			}
			fullResult, fullDump, fullResearch := finishResearch(t, load(source))
			t.Chdir(t.TempDir())
			movedResult, movedDump, movedResearch := finishResearch(t, load(moved))
			if !reflect.DeepEqual(fullResult, movedResult) || !reflect.DeepEqual(fullDump, movedDump) || !reflect.DeepEqual(fullResearch, movedResearch) {
				t.Fatal("moving API run changed result, physical/RNG or research state")
			}
			if movedResult.ExposureTrace.Version != 2 || movedResult.ExposureTrace.PathBase != "run" || movedResult.ExposureTrace.Path != ref {
				t.Fatal("API receipt did not retain its relative reference")
			}
			a, err := os.ReadFile(filepath.Join(source, "run", filepath.FromSlash(ref)))
			if err != nil {
				t.Fatal(err)
			}
			b, err := os.ReadFile(filepath.Join(moved, "run", filepath.FromSlash(ref)))
			if err != nil || !bytes.Equal(a, b) {
				t.Fatal("copied API trace continuation differs byte for byte")
			}
		})
	}
}

func TestLegacyRelativeResearchTraceRequiresExplicitAnchor(t *testing.T) {
	source := t.TempDir()
	s := simulation.NewScenarioWithOptions(source, researchMetadata(), portableResearchOptions("feed.jsonl.gz"))
	if err := s.InitError(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		s.Step()
	}
	if err := s.DumpError(); err != nil {
		t.Fatal(err)
	}
	legacy, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	legacy.Research.Options.TracePathBase = ""
	legacy.Research.Options.ExposureTrace = "run/feed.jsonl.gz"
	legacy.Research.Trace.SHA256 = "" // actual pre-portability wire shape.
	if err := s.Serializer.SaveRawSnapshot(legacy); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	container := t.TempDir()
	moved := filepath.Join(container, "moved")
	copyResearchTree(t, source, moved)
	mapPath := filepath.Join(container, "locations.json")
	data, _ := json.Marshal(map[string]any{"schema": 1, "roots": []any{map[string]string{"from": source, "to": "moved"}}})
	if err := os.WriteFile(mapPath, data, 0644); err != nil {
		t.Fatal(err)
	}
	mapping, err := utils.LoadPathMap(mapPath)
	if err != nil {
		t.Fatal(err)
	}
	// Even cwd containing the right old relative filename is not an anchor.
	t.Chdir(moved)
	partial := filepath.Join(moved, "run", "feed.jsonl.gz.partial")
	prefix, err := os.ReadFile(partial)
	if err != nil {
		t.Fatal(err)
	}
	snapshots, err := filepath.Glob(filepath.Join(moved, "run", "snapshot-*.msgpack"))
	if err != nil || len(snapshots) == 0 {
		t.Fatal("legacy fixture snapshot is missing")
	}
	originals := map[string][]byte{}
	for _, path := range snapshots {
		originals[path], err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, anchor := range []string{"", "."} {
		options := portableResearchOptions("feed.jsonl.gz")
		options.LegacyTraceBase, options.RelocatePath = anchor, mapping.Resolve
		attempt := simulation.NewScenarioWithOptions(moved, researchMetadata(), options)
		if attempt.Load() {
			t.Fatal("old relative trace accepted a missing/relative execution anchor")
		}
		attempt.Close()
	}
	for path, before := range originals {
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("legacy load rewrote original snapshot bytes")
		}
	}
	after, err := os.ReadFile(partial)
	if err != nil || !bytes.Equal(prefix, after) {
		t.Fatal("rejected legacy load altered trace prefix")
	}
	load := func(root string, relocate func(string) (string, error)) *simulation.Scenario {
		options := portableResearchOptions("feed.jsonl.gz")
		options.LegacyTraceBase, options.RelocatePath = source, relocate
		s := simulation.NewScenarioWithOptions(root, researchMetadata(), options)
		if !s.Load() {
			t.Fatal("explicit legacy execution anchor did not restore")
		}
		current, err := s.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		before, upgraded := *legacy.Research, *current.Research
		before.Options, upgraded.Options = simulation.ResearchOptions{}, simulation.ResearchOptions{}
		// Reading old SHA-less prefixes may authenticate them for new snapshots;
		// offset, counters and every scientific/recovery field remain identical.
		upgraded.Trace.SHA256 = ""
		if !reflect.DeepEqual(before, upgraded) {
			t.Fatal("legacy adaptation changed state outside locator/hash representation")
		}
		wire, _ := json.Marshal(current.Research)
		if bytes.Contains(wire, []byte(source)) || bytes.Contains(wire, []byte("LegacyTraceBase")) {
			t.Fatal("runtime execution anchor leaked into research persistence")
		}
		return s
	}
	control, controlDump, controlResearch := finishResearch(t, load(source, nil))
	t.Chdir(t.TempDir())
	relocated, relocatedDump, relocatedResearch := finishResearch(t, load(moved, mapping.Resolve))
	if !reflect.DeepEqual(control, relocated) || !reflect.DeepEqual(controlDump, relocatedDump) || !reflect.DeepEqual(controlResearch, relocatedResearch) {
		t.Fatal("explicitly anchored legacy copy changed the continuation")
	}
}

func TestLegacyAbsoluteResearchTraceMapsCurrentAndSavedOptions(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(map[bool]string{false: "native", true: "posix"}[foreign], func(t *testing.T) {
			source := t.TempDir()
			s := simulation.NewScenarioWithOptions(source, researchMetadata(), portableResearchOptions("feed.jsonl.gz"))
			if err := s.InitError(); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 4; i++ {
				s.Step()
			}
			if err := s.DumpError(); err != nil {
				t.Fatal(err)
			}
			legacy, err := s.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			oldRoot := source
			if foreign {
				oldRoot = "/old/posix-dataset"
			}
			oldTrace := strings.TrimRight(filepath.ToSlash(oldRoot), "/") + "/run/feed.jsonl.gz"
			legacy.Research.Options.TracePathBase = ""
			legacy.Research.Options.ExposureTrace = oldTrace
			if err := s.Serializer.SaveRawSnapshot(legacy); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			container := t.TempDir()
			copyResearchTree(t, source, filepath.Join(container, "moved"))
			load := func(root, mapDirectory, target string) *simulation.Scenario {
				mapPath := filepath.Join(mapDirectory, "locations.json")
				data, _ := json.Marshal(map[string]any{"schema": 1, "roots": []any{map[string]string{"from": oldRoot, "to": target}}})
				if err := os.WriteFile(mapPath, data, 0644); err != nil {
					t.Fatal(err)
				}
				mapping, err := utils.LoadPathMap(mapPath)
				if err != nil {
					t.Fatal(err)
				}
				options := portableResearchOptions(oldTrace)
				options.RelocatePath = mapping.Resolve
				s := simulation.NewScenarioWithOptions(root, researchMetadata(), options)
				if !s.Load() {
					t.Fatal("old absolute current/saved trace references did not both use the explicit map")
				}
				if s.ResearchOptions.TracePathBase != "run" || s.ResearchOptions.ExposureTrace != "feed.jsonl.gz" {
					t.Fatal("mapped API locator leaked into persistent research options")
				}
				return s
			}
			control, controlDump, controlState := finishResearch(t, load(source, source, "."))
			t.Chdir(t.TempDir())
			relocated, relocatedDump, relocatedState := finishResearch(t, load(filepath.Join(container, "moved"), container, "moved"))
			if !reflect.DeepEqual(control, relocated) || !reflect.DeepEqual(controlDump, relocatedDump) || !reflect.DeepEqual(controlState, relocatedState) {
				t.Fatal("explicit old absolute path map changed the continuation")
			}
		})
	}
}

func TestResearchAPIRejectsCrossVolumeTrace(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows volume-relative representation")
	}
	dir := t.TempDir()
	other := "Z:"
	if strings.EqualFold(filepath.VolumeName(dir), other) {
		other = "Y:"
	}
	s := simulation.NewScenarioWithOptions(dir, researchMetadata(), portableResearchOptions(other+`\unrelated\feed.jsonl.gz`))
	defer s.Close()
	if err := s.InitError(); err == nil || !strings.Contains(err.Error(), "share a filesystem") {
		t.Fatalf("cross-volume trace was not rejected explicitly: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "run")); !os.IsNotExist(err) {
		t.Fatal("invalid cross-volume trace initialized run persistence")
	}
}
