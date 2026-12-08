package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"smp/progress"
	"smp/simulation"
	"strings"
	"syscall"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code, err := runCLI(ctx, os.Args[1:], os.Stdout, os.Stderr)
	cancel()
	if err != nil {
		log.Printf("Run failed: %v", err)
	}
	os.Exit(code)
}

func runCLI(ctx context.Context, args []string, output, diagnostics io.Writer) (int, error) {
	if len(args) > 0 && args[0] == "--job" {
		flags := flag.NewFlagSet("smp job", flag.ContinueOnError)
		flags.SetOutput(diagnostics)
		path := flags.String("job", "", "persistent job JSON")
		mapping := flags.String("path-map", os.Getenv("EHK_PATH_MAP"), "explicit legacy-root mapping JSON")
		legacyTraceBase := flags.String("legacy-trace-base", "", "explicit absolute execution anchor for old relative snapshot traces")
		if err := flags.Parse(args); err != nil || *path == "" || flags.NArg() != 0 {
			return 2, errors.Join(err, errors.New("expected --job <persistent_job.json>"))
		}
		return runJobWithExecutionPaths(ctx, *path, *mapping, *legacyTraceBase, output)
	}
	metadata := simulation.DefaultScenarioMetadata()
	if len(args) < 2 || len(args) > 3 {
		return 2, errors.New("usage: smp <base_path> <metadata_json> [json_progress]")
	}
	if err := json.Unmarshal([]byte(args[1]), metadata); err != nil {
		return 2, fmt.Errorf("decode metadata: %w", err)
	}
	if err := metadata.Validate(); err != nil {
		return 2, fmt.Errorf("invalid metadata: %w", err)
	}
	outputJSONProgress := false
	if len(args) == 3 {
		v := strings.ToLower(strings.TrimSpace(args[2]))
		outputJSONProgress = v == "1" || v == "yes" || v == "true" || v == "ok"
	}
	return runPositional(ctx, args[0], metadata, outputJSONProgress, output)
}

func runPositional(ctx context.Context, basePath string, metadata *simulation.ScenarioMetadata, outputJSONProgress bool, output io.Writer) (code int, err error) {
	scenario := simulation.NewScenarioWithOptions(
		basePath,
		metadata,
		simulation.ScenarioOptions{
			OutputJSONProgress:      outputJSONProgress,
			EnableDumps:             true,
			DeferCompletionProgress: true,
		},
	)

	defer func() {
		if closeErr := scenario.Close(); closeErr != nil {
			code, err = 1, errors.Join(err, fmt.Errorf("close positional run: %w", closeErr))
		}
	}()
	if _, err := initializeScenario(scenario); err != nil {
		return 1, fmt.Errorf("initialize scenario: %w", err)
	}
	run := scenario.StepTillEndResult(ctx)
	if !run.Completed {
		if err := scenario.Close(); err != nil {
			return 1, err
		}
		if run.StopReason != "cancelled" {
			return 1, fmt.Errorf("simulation failed: %s", run.StopReason)
		}
		if outputJSONProgress {
			if err := writePositionalDone(output, metadata, run); err != nil {
				return 1, err
			}
		}
		return 130, nil
	}
	if run.StopReason == "already_finished" {
		run.StopReason = "horizon"
		if scenario.NaturalStopReached() {
			run.StopReason = "halt"
		}
	}
	if _, err := scenario.FinalizeStorage(context.Background(), run); err != nil {
		return 1, err
	}
	if outputJSONProgress {
		if err := writePositionalDone(output, metadata, run); err != nil {
			return 1, errors.Join(err, scenario.InvalidateStorageReady())
		}
	} else {
		log.Printf("Simulation storage ready (reason: %s, step: %d)", run.StopReason, run.Step)
	}
	return 0, nil
}

func writePositionalDone(output io.Writer, metadata *simulation.ScenarioMetadata, run simulation.RunResult) error {
	return progress.WriteJSONL(output, progress.Event{RequestID: metadata.UniqueName,
		Type: progress.TypeDone, Step: run.Step, MaxStep: metadata.MaxSimulationStep, StopReason: run.StopReason})
}
