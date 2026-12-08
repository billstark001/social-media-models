package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"smp/model"
	"smp/simulation"
)

func jobReadyPath(job *persistentJob) string {
	return filepath.Join(job.BasePath, ".smp-storage", job.Metadata.UniqueName, "storage-ready.json")
}

func TestPersistentPublicationWaitsForCheckedClose(t *testing.T) {
	_, job := fixtureJob(t)
	s := simulation.NewScenarioWithOptions(job.BasePath, job.Metadata, simulation.ScenarioOptions{
		EnableDumps: true, Quiet: true, FixedHorizon: true,
		Research: &simulation.ResearchOptions{ObserveAt: job.ObserveAt},
	})
	if err := s.InitError(); err != nil {
		t.Fatal(err)
	}
	run := s.StepTillEndResult(context.Background())
	if !run.Completed {
		t.Fatalf("run did not complete: %+v", run)
	}
	// Inject a buffered persistence error after the terminal snapshot. The
	// logical finish mark alone must never authorize a successful result.
	if err := s.DB.StoreEvent(&model.EventRecord{Type: "unknown", Step: run.Step}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if code, err := publishResearchResult(&output, job, s, run); code != 1 || err == nil || !strings.Contains(err.Error(), "unknown event type") {
		t.Fatalf("published before close: code=%d err=%v", code, err)
	}
	if output.Len() != 0 {
		t.Fatal("failed seal emitted a successful result frame")
	}
	if _, err := os.Stat(jobReadyPath(job)); !os.IsNotExist(err) {
		t.Fatalf("failed seal published readiness: %v", err)
	}
}

type failingResultWriter struct{}

func (failingResultWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestPersistentCancellationAndOutputFailureNeverPublishReadiness(t *testing.T) {
	for _, cancellation := range []bool{false, true} {
		path, job := fixtureJob(t)
		writeJob(t, path, job)
		ctx, cancel := context.WithCancel(context.Background())
		if cancellation {
			cancel()
		}
		code, err := runJob(ctx, path, failingResultWriter{})
		cancel()
		if cancellation && (code != 130 || err != nil) || !cancellation && (code != 1 || !errors.Is(err, io.ErrClosedPipe)) {
			t.Fatalf("unexpected failure outcome: cancel=%v code=%d err=%v", cancellation, code, err)
		}
		if _, err := os.Stat(jobReadyPath(job)); !os.IsNotExist(err) {
			t.Fatalf("unsuccessful publication retained readiness: %v", err)
		}
		var resumed bytes.Buffer
		if code, err := runJob(context.Background(), path, &resumed); code != 0 || err != nil {
			t.Fatalf("retry failed: code=%d err=%v", code, err)
		}
		if _, err := os.Stat(jobReadyPath(job)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPositionalCLICompletionAndCancellation(t *testing.T) {
	_, job := fixtureJob(t)
	metadata, err := json.Marshal(job.Metadata)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{job.BasePath, string(metadata), "true"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var output bytes.Buffer
	if code, err := runCLI(ctx, args, &output, io.Discard); code != 130 || err != nil {
		t.Fatalf("cancelled positional run: code=%d err=%v", code, err)
	}
	if _, err := os.Stat(jobReadyPath(job)); !os.IsNotExist(err) {
		t.Fatal("cancelled positional run claimed storage ready")
	}
	output.Reset()
	if code, err := runCLI(context.Background(), args, &output, io.Discard); code != 0 || err != nil {
		t.Fatalf("positional retry: code=%d err=%v", code, err)
	}
	if strings.Count(output.String(), `"t":"done"`) != 1 || !strings.Contains(output.String(), `"r":"horizon"`) {
		t.Fatalf("unexpected final frame: %s", output.String())
	}
	if _, err := os.Stat(jobReadyPath(job)); err != nil {
		t.Fatal(err)
	}
}
