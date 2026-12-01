package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"smp/dynamics"
	smprng "smp/rng"
	"smp/simulation"
)

func fixtureJob(t *testing.T) (string, *persistentJob) {
	t.Helper()
	root := t.TempDir()
	metadata := simulation.DefaultScenarioMetadata()
	metadata.UniqueName = "fixture"
	metadata.DynamicsType = simulation.DynamicsTypeHK
	metadata.HKParams = dynamics.HKParams{Influence: .05, Tolerance: .45, RewiringRate: .1, RepostRate: .1}
	metadata.MaxSimulationStep = 6
	metadata.NodeCount, metadata.NodeFollowCount = 12, 3
	metadata.RNG = smprng.FixedSpec(10, 20)
	metadata.RecSysParams = map[string]any{"LogRecommendations": false}
	return filepath.Join(root, "input.json"), &persistentJob{
		BasePath: root, Metadata: metadata, ObserveAt: []int{2, 4, 6}, FixedHorizon: true,
		ResultProtocol: "smp-research-result-v1",
	}
}

func writeJob(t *testing.T, path string, job *persistentJob) {
	t.Helper()
	data, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
}

func TestPersistentJobFreezesNativeConfigurationAndRebuildsSummary(t *testing.T) {
	path, job := fixtureJob(t)
	writeJob(t, path, job)
	var first bytes.Buffer
	if code, err := runJob(context.Background(), path, &first); code != 0 || err != nil {
		t.Fatalf("first run: code=%d err=%v", code, err)
	}
	if _, err := os.Stat(filepath.Join(job.BasePath, "fixture", "observations.json")); !os.IsNotExist(err) {
		t.Fatal("native runner created obsolete observations.json")
	}
	var second bytes.Buffer
	if code, err := runJob(context.Background(), path, &second); code != 0 || err != nil {
		t.Fatalf("restore: code=%d err=%v", code, err)
	}
	if first.String() != second.String() {
		t.Fatal("finished-run summary changed after recovery")
	}
	job.Metadata.HKParams.Influence = .3
	writeJob(t, path, job)
	if code, err := runJob(context.Background(), path, io.Discard); code == 0 || err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("native job accepted changed dynamics: code=%d err=%v", code, err)
	}
}

func TestCancelledPersistentJobHasRecoverySnapshotAndNoFinishMark(t *testing.T) {
	path, job := fixtureJob(t)
	writeJob(t, path, job)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if code, err := runJob(ctx, path, io.Discard); code != 130 || err != nil {
		t.Fatalf("cancel: code=%d err=%v", code, err)
	}
	files, err := filepath.Glob(filepath.Join(job.BasePath, job.Metadata.UniqueName, "snapshot-*.msgpack"))
	if err != nil || len(files) == 0 {
		t.Fatalf("missing initial recovery snapshot: %v", err)
	}
	finished, _ := filepath.Glob(filepath.Join(job.BasePath, job.Metadata.UniqueName, "finished-*"))
	if len(finished) != 0 {
		t.Fatal("cancelled run was marked finished")
	}
	if code, err := runJob(context.Background(), path, io.Discard); code != 0 || err != nil {
		t.Fatalf("resume: code=%d err=%v", code, err)
	}
}

func TestNaturalPersistentJobRetainsActualEndpointAndFinishedReason(t *testing.T) {
	for _, cap := range []int{61, 100} {
		t.Run(fmt.Sprint(cap), func(t *testing.T) {
			path, job := fixtureJob(t)
			job.FixedHorizon = false
			job.Metadata.HKParams.Influence, job.Metadata.HKParams.RewiringRate = 0, 0
			job.Metadata.MaxSimulationStep = cap
			job.ObserveAt = []int{0, 16, 32, 48, cap}
			writeJob(t, path, job)
			var first, second bytes.Buffer
			if code, err := runJob(context.Background(), path, &first); code != 0 || err != nil {
				t.Fatalf("natural run: code=%d err=%v", code, err)
			}
			var frame researchResultFrame
			if err := json.Unmarshal(first.Bytes(), &frame); err != nil {
				t.Fatal(err)
			}
			result := frame.Result
			if result.StopReason != "halt" || result.StoppedAt != 61 || result.Endpoints[len(result.Endpoints)-1].Step != 61 {
				t.Fatalf("natural result lost terminal state: %+v", result)
			}
			if code, err := runJob(context.Background(), path, &second); code != 0 || err != nil {
				t.Fatalf("natural recovery: code=%d err=%v", code, err)
			}
			if first.String() != second.String() {
				t.Fatal("natural completion changed after recovery")
			}
		})
	}
}

func TestPersistentJobRejectsInvalidVersionsAndPaths(t *testing.T) {
	for _, version := range []int{-1, simulation.CurrentDataVersion + 1} {
		path, job := fixtureJob(t)
		job.Metadata.DataVersion = version
		writeJob(t, path, job)
		if _, err := readJob(path); err == nil {
			t.Fatalf("accepted DataVersion %d", version)
		}
	}
	path, job := fixtureJob(t)
	job.ResultProtocol = "obsolete-file-output"
	writeJob(t, path, job)
	if _, err := readJob(path); err == nil {
		t.Fatal("accepted obsolete result protocol")
	}
}

func TestPersistentJobTraceAcceptsRelativeBasePath(t *testing.T) {
	path, job := fixtureJob(t)
	t.Chdir(job.BasePath)
	job.BasePath = "."
	job.ExposureTrace = filepath.Join(job.BasePath, job.Metadata.UniqueName, "feed.jsonl")
	writeJob(t, path, job)
	if _, err := readJob(path); err != nil {
		t.Fatalf("rejected a trace inside its relative run directory: %v", err)
	}
	job.ExposureTrace = filepath.Join(job.BasePath, "feed.jsonl")
	writeJob(t, path, job)
	if _, err := readJob(path); err == nil || !strings.Contains(err.Error(), "inside its run directory") {
		t.Fatalf("accepted a trace outside its run directory: %v", err)
	}
}

func TestPositionalEntryRefusesResearchHistoryWithoutOptions(t *testing.T) {
	path, job := fixtureJob(t)
	writeJob(t, path, job)
	if code, err := runJob(context.Background(), path, io.Discard); code != 0 || err != nil {
		t.Fatalf("first run: %d %v", code, err)
	}
	metadataPath := filepath.Join(job.BasePath, job.Metadata.UniqueName, "metadata.json")
	before, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	scenario := simulation.NewScenarioWithOptions(job.BasePath, job.Metadata, simulation.ScenarioOptions{EnableDumps: true, Quiet: true})
	defer scenario.Close()
	if _, err := initializeScenario(scenario); err == nil {
		t.Fatal("positional entry accepted a research run without its recovery options")
	}
	after, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("failed positional load changed metadata")
	}
}

func TestPersistentCancelFilePreservesRecoveryState(t *testing.T) {
	path, job := fixtureJob(t)
	job.Metadata.MaxSimulationStep = 100000
	job.ObserveAt = []int{0, 100000}
	writeJob(t, path, job)
	if err := os.WriteFile(path+".cancel", nil, 0644); err != nil {
		t.Fatal(err)
	}
	if code, err := runJob(context.Background(), path, io.Discard); code != 130 || err != nil {
		t.Fatalf("file cancel: %d %v", code, err)
	}
	files, _ := filepath.Glob(filepath.Join(job.BasePath, job.Metadata.UniqueName, "snapshot-*.msgpack"))
	if len(files) == 0 {
		t.Fatal("file cancellation lost the complete recovery snapshot")
	}
}
