package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/vmihailenco/msgpack/v5"
	"smp/dynamics"
	"smp/model"
	"smp/simulation"
)

func copyJobTree(t *testing.T, source, destination string) {
	t.Helper()
	if err := os.CopyFS(destination, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
}

func TestPortableJobMovesAndIgnoresWorkingDirectory(t *testing.T) {
	path, job := fixtureJob(t)
	job.PathBase, job.BasePath = "job", "."
	job.ExposureTrace = "feed.jsonl.gz"
	writeJob(t, path, job)
	var first bytes.Buffer
	if code, err := runJob(context.Background(), path, &first); code != 0 || err != nil {
		t.Fatalf("first: %d %v", code, err)
	}
	destination := filepath.Join(t.TempDir(), "renamed dataset")
	copyJobTree(t, filepath.Dir(path), destination)
	t.Chdir(t.TempDir())
	var second bytes.Buffer
	if code, err := runJob(context.Background(), filepath.Join(destination, "fixture", "job.json"), &second); code != 0 || err != nil {
		t.Fatalf("moved frozen job: %d %v", code, err)
	}
	if first.String() != second.String() {
		t.Fatal("result/trace reference changed after moving data")
	}
	var frame researchResultFrame
	if err := json.Unmarshal(second.Bytes(), &frame); err != nil {
		t.Fatal(err)
	}
	if frame.Result.ExposureTrace.Version != 2 || frame.Result.ExposureTrace.PathBase != "run" || frame.Result.ExposureTrace.Path != "feed.jsonl.gz" {
		t.Fatal("trace receipt lacks its relative base")
	}
}

func TestPortableJobRetainsExplicitSiblingTraceReference(t *testing.T) {
	path, job := fixtureJob(t)
	job.PathBase, job.BasePath = "job", "."
	job.ExposureTrace = "../traces/feed.jsonl.gz"
	writeJob(t, path, job)
	var first, second bytes.Buffer
	if code, err := runJob(context.Background(), path, &first); code != 0 || err != nil {
		t.Fatalf("sibling trace: %d %v", code, err)
	}
	moved := filepath.Join(t.TempDir(), "copy")
	copyJobTree(t, filepath.Dir(path), moved)
	t.Chdir(t.TempDir())
	if code, err := runJob(context.Background(), filepath.Join(moved, "fixture", "job.json"), &second); code != 0 || err != nil {
		t.Fatalf("moved sibling trace: %d %v", code, err)
	}
	if first.String() != second.String() {
		t.Fatal("sibling trace reference changed on relocation")
	}
}

func TestLegacyCheckpointMovesWithExplicitMapAndRetainsState(t *testing.T) {
	path, job := fixtureJob(t)
	source := filepath.Dir(path)
	job.ExposureTrace = filepath.Join(source, "fixture", "feed.jsonl.gz")
	writeJob(t, path, job)
	options := simulation.ScenarioOptions{EnableDumps: true, Quiet: true, FixedHorizon: true,
		Research: &simulation.ResearchOptions{ObserveAt: job.ObserveAt, ExposureTrace: job.ExposureTrace}}
	scenario := simulation.NewScenarioWithOptions(source, job.Metadata, options)
	if err := scenario.InitError(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		scenario.Step()
	}
	if err := scenario.DumpError(); err != nil {
		t.Fatal(err)
	}
	legacy, err := scenario.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	legacy.Research.Trace.SHA256 = "" // old checkpoints did not record a prefix hash.
	legacy.Research.Options.ExposureTrace = job.ExposureTrace
	legacy.Research.Options.TracePathBase = "" // pre-portability snapshot fixture.
	if err := scenario.Serializer.SaveRawSnapshot(legacy); err != nil {
		t.Fatal(err)
	}
	if err := scenario.Close(); err != nil {
		t.Fatal(err)
	}
	// A real legacy run froze the absolute JSON. Keep those bytes unchanged.
	frozenPath := filepath.Join(source, "fixture", "job.json")
	writeJob(t, frozenPath, job)
	frozen, err := os.ReadFile(frozenPath)
	if err != nil {
		t.Fatal(err)
	}
	container := t.TempDir()
	moved := filepath.Join(container, "moved")
	copyJobTree(t, source, moved)
	mapping := filepath.Join(container, "locations.json")
	data, _ := json.Marshal(map[string]any{"schema": 1, "roots": []any{map[string]string{"from": source, "to": "moved"}}})
	if err := os.WriteFile(mapping, data, 0644); err != nil {
		t.Fatal(err)
	}
	if code, err := runJobWithPathMap(context.Background(), filepath.Join(moved, "input.json"), "", io.Discard); code == 0 || err == nil || !strings.Contains(err.Error(), "explicit path map") {
		t.Fatalf("unmapped legacy job touched its original root: %d %v", code, err)
	}
	var control, relocated bytes.Buffer
	if code, err := runJob(context.Background(), path, &control); code != 0 || err != nil {
		t.Fatalf("control: %d %v", code, err)
	}
	t.Chdir(t.TempDir())
	if code, err := runJobWithPathMap(context.Background(), filepath.Join(moved, "input.json"), mapping, &relocated); code != 0 || err != nil {
		t.Fatalf("relocated resume: %d %v", code, err)
	}
	if control.String() != relocated.String() {
		t.Fatal("observations, final physical state or trace counts changed")
	}
	left, right := filepath.Join(source, "fixture"), filepath.Join(moved, "fixture")
	a, err := os.ReadFile(filepath.Join(left, "feed.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(right, "feed.jsonl.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("trace gzip prefix/continuation changed")
	}
	for _, root := range []string{left, right} {
		got, err := os.ReadFile(filepath.Join(root, "job.json"))
		if err != nil || !bytes.Equal(got, frozen) {
			t.Fatal("legacy frozen job was rewritten")
		}
	}
	// Compare complete microscopic dumps, including RNG and the active observer,
	// rather than only the final aggregate result.
	load := func(root string) (model.SMPModelDumpData[float64, dynamics.HKParams], *simulation.ResearchState) {
		s := simulation.NewScenarioWithOptions(root, job.Metadata, simulation.ScenarioOptions{
			EnableDumps: true, Quiet: true, FixedHorizon: true,
			Research: &simulation.ResearchOptions{ObserveAt: job.ObserveAt, ExposureTrace: "feed.jsonl.gz", TracePathBase: "run"}})
		defer s.Close()
		if !s.Load() {
			t.Fatal("could not reload completed comparison snapshot")
		}
		snapshot, err := s.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		var dump model.SMPModelDumpData[float64, dynamics.HKParams]
		if err := msgpack.Unmarshal(snapshot.Data, &dump); err != nil {
			t.Fatal(err)
		}
		dump.RecsysDumpData = nil // recommender cache wire ordering is not physical state.
		return dump, snapshot.Research
	}
	leftDump, leftResearch := load(source)
	rightDump, rightResearch := load(moved)
	if !reflect.DeepEqual(leftDump, rightDump) || !reflect.DeepEqual(leftResearch, rightResearch) {
		t.Fatal("physical/RNG/research checkpoint state changed after moving")
	}
	// A changed observation schedule must still be rejected after relocation.
	job.ObserveAt = []int{1, 4, 6}
	writeJob(t, filepath.Join(moved, "input.json"), job)
	if code, err := runJobWithPathMap(context.Background(), filepath.Join(moved, "input.json"), mapping, io.Discard); code == 0 || err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("changed schedule accepted: %d %v", code, err)
	}
}

func TestPortableJobAdaptsLegacyRelativeSnapshotWithExecutionAnchor(t *testing.T) {
	path, job := fixtureJob(t)
	source := filepath.Dir(path)
	job.PathBase, job.BasePath, job.ExposureTrace = "job", ".", "feed.jsonl.gz"
	writeJob(t, path, job)
	s := simulation.NewScenarioWithOptions(source, job.Metadata, simulation.ScenarioOptions{
		EnableDumps: true, Quiet: true, FixedHorizon: true,
		Research: &simulation.ResearchOptions{ObserveAt: job.ObserveAt, ExposureTrace: job.ExposureTrace}})
	if err := s.InitError(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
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
	legacy.Research.Options.ExposureTrace = "fixture/feed.jsonl.gz"
	if err := s.Serializer.SaveRawSnapshot(legacy); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	resolved, err := readJob(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := freezeJob(filepath.Join(source, "fixture", "job.json"), resolved); err != nil {
		t.Fatal(err)
	}
	container := t.TempDir()
	moved := filepath.Join(container, "moved")
	copyJobTree(t, source, moved)
	mapPath := filepath.Join(container, "locations.json")
	data, _ := json.Marshal(map[string]any{"schema": 1, "roots": []any{map[string]string{"from": source, "to": "moved"}}})
	if err := os.WriteFile(mapPath, data, 0644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	movedJob := filepath.Join(moved, "input.json")
	if code, err := runJobWithPathMap(context.Background(), movedJob, mapPath, io.Discard); code == 0 || err == nil {
		t.Fatal("portable job guessed the anchor of an old relative snapshot")
	}
	if code, err := runJobWithExecutionPaths(context.Background(), movedJob, mapPath, ".", io.Discard); code != 2 || err == nil {
		t.Fatal("relative execution anchor was accepted")
	}
	var result bytes.Buffer
	if code, err := runJobWithExecutionPaths(context.Background(), movedJob, mapPath, source, &result); code != 0 || err != nil {
		t.Fatalf("explicit legacy anchor: %d %v", code, err)
	}
	frozen, err := os.ReadFile(filepath.Join(moved, "fixture", "job.json"))
	if err != nil || bytes.Contains(frozen, []byte(source)) || bytes.Contains(frozen, []byte("legacy_trace")) || bytes.Contains(frozen, []byte("LegacyTrace")) {
		t.Fatal("execution anchor entered the frozen job")
	}
	var frame researchResultFrame
	if err := json.Unmarshal(result.Bytes(), &frame); err != nil || frame.Result.ExposureTrace.PathBase != "run" || frame.Result.ExposureTrace.Path != "feed.jsonl.gz" {
		t.Fatal("legacy relative snapshot did not produce a portable receipt")
	}
}
