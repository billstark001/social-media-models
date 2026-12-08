package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"smp/simulation"
	"smp/utils"
)

// persistentJob is the file protocol for reproducible full-history runs.
// Policy and observer state share the model's recovery snapshot.
type persistentJob struct {
	PathBase        string                       `json:"path_base,omitempty"`
	BasePath        string                       `json:"base_path"`
	Metadata        *simulation.ScenarioMetadata `json:"metadata"`
	PolicyChange    *simulation.PolicyChange     `json:"policy_change,omitempty"`
	FixedHorizon    bool                         `json:"fixed_horizon"`
	ObserveAt       []int                        `json:"observe_at"`
	ResultProtocol  string                       `json:"result_protocol"`
	ExposureTrace   string                       `json:"exposure_trace,omitempty"`
	TraceStart      int                          `json:"trace_start,omitempty"`
	base            string
	trace           string
	pathMap         *utils.PathMap
	legacyTraceBase string
}

type researchResultFrame struct {
	Type     string                     `json:"type"`
	Protocol string                     `json:"protocol"`
	Result   *simulation.ResearchResult `json:"result"`
}

func readJob(path string) (*persistentJob, error) {
	return readJobWithMap(path, nil)
}

func readJobWithMap(path string, mapping *utils.PathMap) (*persistentJob, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	job := &persistentJob{Metadata: simulation.DefaultScenarioMetadata()}
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(job); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("job file must contain exactly one JSON object")
	}
	if job.BasePath == "" || job.Metadata == nil || job.ResultProtocol != "smp-research-result-v1" {
		return nil, fmt.Errorf("job requires base_path, metadata and result_protocol=smp-research-result-v1; migrate frozen file-output jobs explicitly")
	}
	if job.Metadata.RNG.IsZero() {
		return nil, fmt.Errorf("persistent jobs require explicit RNG seeds")
	}
	if job.Metadata.DataVersion < 0 || job.Metadata.DataVersion > simulation.CurrentDataVersion {
		return nil, fmt.Errorf("unsupported job DataVersion %d", job.Metadata.DataVersion)
	}
	job.Metadata.DataVersion = simulation.CurrentDataVersion
	if err := job.Metadata.PrepareForNewRun(); err != nil {
		return nil, err
	}
	if err := job.Metadata.Validate(); err != nil {
		return nil, err
	}
	if err := job.resolvePaths(path, mapping); err != nil {
		return nil, err
	}
	return job, nil
}

func (job *persistentJob) resolvePaths(path string, mapping *utils.PathMap) error {
	job.pathMap = mapping
	base := job.BasePath
	switch job.PathBase {
	case "":
		var err error
		base, err = mapping.Resolve(base)
		if err != nil {
			return err
		}
	case "job":
		if utils.AbsolutePath(base) || strings.Contains(base, "\\") {
			return fmt.Errorf("job-relative base_path must use a POSIX relative path")
		}
		base = filepath.Join(filepath.Dir(path), filepath.FromSlash(base))
	default:
		return fmt.Errorf("unsupported job path_base %q", job.PathBase)
	}
	var err error
	job.base, err = filepath.Abs(base)
	if err != nil {
		return err
	}
	if job.PathBase == "" {
		manifest, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(job.base, manifest)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return fmt.Errorf("legacy job is outside its recorded base_path; supply an explicit path map or a portable job")
		}
	}
	job.trace = ""
	if job.ExposureTrace != "" {
		trace := job.ExposureTrace
		if job.PathBase == "job" {
			if utils.AbsolutePath(trace) || strings.Contains(trace, "\\") {
				return fmt.Errorf("portable exposure_trace must be run-relative")
			}
			trace = filepath.Join(job.base, job.Metadata.UniqueName, filepath.FromSlash(trace))
		} else {
			if !utils.AbsolutePath(trace) {
				// An old relative job explicitly uses this invocation's cwd. Carry
				// that known anchor into its old snapshot adapter, never the wire.
				job.legacyTraceBase, err = os.Getwd()
				if err != nil {
					return err
				}
			}
			trace, err = mapping.Resolve(trace)
			if err != nil {
				return err
			}
		}
		job.trace, err = filepath.Abs(trace)
		if err != nil {
			return err
		}
		if job.PathBase == "" && filepath.Dir(job.trace) != filepath.Join(job.base, job.Metadata.UniqueName) {
			return fmt.Errorf("exposure_trace must be inside its run directory")
		}
	}
	return nil
}

func (job *persistentJob) portable() persistentJob {
	result := *job
	result.PathBase, result.BasePath = "job", ".."
	if job.ExposureTrace != "" {
		if job.PathBase == "job" {
			result.ExposureTrace = filepath.ToSlash(filepath.Clean(filepath.FromSlash(job.ExposureTrace)))
		} else {
			result.ExposureTrace = filepath.Base(job.trace)
		}
	}
	return result
}

func runJob(ctx context.Context, path string, output io.Writer) (int, error) {
	return runJobWithPathMap(ctx, path, os.Getenv("EHK_PATH_MAP"), output)
}

func runJobWithPathMap(ctx context.Context, path, mappingPath string, output io.Writer) (int, error) {
	return runJobWithExecutionPaths(ctx, path, mappingPath, "", output)
}

func runJobWithExecutionPaths(ctx context.Context, path, mappingPath, legacyTraceBase string, output io.Writer) (code int, err error) {
	if legacyTraceBase != "" && !filepath.IsAbs(legacyTraceBase) {
		return 2, fmt.Errorf("legacy-trace-base must be an explicit absolute execution anchor")
	}
	var mapping *utils.PathMap
	if mappingPath != "" {
		mapping, err = utils.LoadPathMap(mappingPath)
		if err != nil {
			return 2, err
		}
	}
	job, err := readJobWithMap(path, mapping)
	if err != nil {
		return 2, err
	}
	if legacyTraceBase != "" {
		job.legacyTraceBase = legacyTraceBase
	}
	directory := filepath.Join(job.base, job.Metadata.UniqueName)
	if err := os.MkdirAll(directory, 0755); err != nil {
		return 1, err
	}
	lock, err := os.OpenFile(filepath.Join(directory, "job.lock"), os.O_CREATE|os.O_RDWR, 0644)
	if err != nil {
		return 1, err
	}
	defer lock.Close()
	if err := lockJob(lock); err != nil {
		return 1, fmt.Errorf("persistent run is already active: %w", err)
	}
	defer unlockJob(lock)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// File cancellation works for detached Windows processes as well as POSIX.
	go func() {
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := os.Stat(path + ".cancel"); err == nil {
					cancel()
					return
				}
			}
		}
	}()
	if err := freezeJob(filepath.Join(directory, "job.json"), job); err != nil {
		return 1, err
	}
	portable := job.portable()
	scenario := simulation.NewScenarioWithOptions(job.base, job.Metadata, simulation.ScenarioOptions{
		EnableDumps: true, Quiet: true, OutputJSONProgress: false,
		FixedHorizon:    job.FixedHorizon,
		RelocatePath:    mapping.Resolve,
		LegacyTraceBase: job.legacyTraceBase,
		Research: &simulation.ResearchOptions{ObserveAt: job.ObserveAt, PolicyChange: job.PolicyChange,
			ExposureTrace: portable.ExposureTrace, TracePathBase: "run", TraceStart: job.TraceStart},
	})
	defer func() {
		if closeErr := scenario.Close(); closeErr != nil {
			code, err = 1, errors.Join(err, fmt.Errorf("close persistent run: %w", closeErr))
		}
	}()
	initialized, err := initializeScenario(scenario)
	if err != nil {
		return 1, err
	}
	if initialized {
		if err := scenario.DumpError(); err != nil {
			return 1, err
		}
	}

	run := scenario.StepTillEndResult(ctx)
	if !run.Completed {
		if run.StopReason != "cancelled" {
			return 1, fmt.Errorf("persistent run failed: %s", run.StopReason)
		}
		return 130, nil
	}
	if run.StopReason == "already_finished" {
		run.StopReason = "horizon"
		if scenario.NaturalStopReached() {
			run.StopReason = "halt"
		}
	}
	if run.Step > job.Metadata.MaxSimulationStep ||
		(run.Step != job.Metadata.MaxSimulationStep && (job.FixedHorizon || run.StopReason != "halt")) {
		return 1, fmt.Errorf("research run ended before its fixed horizon")
	}
	return publishResearchResult(output, job, scenario, run)
}

func publishResearchResult(output io.Writer, job *persistentJob, scenario *simulation.Scenario, run simulation.RunResult) (int, error) {
	result, err := scenario.ResearchResult(run)
	if err != nil {
		return 1, err
	}
	if _, err := scenario.FinalizeStorage(context.Background(), run); err != nil {
		return 1, err
	}
	if err := json.NewEncoder(output).Encode(researchResultFrame{
		Type: "research_result", Protocol: job.ResultProtocol, Result: result,
	}); err != nil {
		return 1, errors.Join(err, scenario.InvalidateStorageReady())
	}
	return 0, nil
}

func freezeJob(path string, job *persistentJob) error {
	portable := job.portable()
	data, err := json.Marshal(&portable)
	if err != nil {
		return err
	}
	saved, err := os.ReadFile(path)
	if err == nil {
		var frozen persistentJob
		decoder := json.NewDecoder(bytes.NewReader(saved))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&frozen); err != nil {
			return fmt.Errorf("frozen job uses an unsupported protocol; migrate explicitly: %w", err)
		}
		if err := decoder.Decode(new(any)); err != io.EOF {
			return fmt.Errorf("frozen job must contain exactly one object")
		}
		if err := frozen.resolvePaths(path, job.pathMap); err != nil {
			return err
		}
		if frozen.base != job.base || frozen.trace != job.trace {
			return fmt.Errorf("persistent job location differs; supply an explicit path map for legacy data")
		}
		value := frozen.portable()
		canonical, err := json.Marshal(&value)
		if err != nil || !bytes.Equal(canonical, data) {
			return fmt.Errorf("persistent job differs from the existing run")
		}
		return nil
	}
	if !os.IsNotExist(err) {
		return err
	}
	return utils.AtomicWriteFile(path, data, 0644)
}

func initializeScenario(scenario *simulation.Scenario) (bool, error) {
	if scenario.Load() {
		return false, nil
	}
	if _, err := os.Stat(filepath.Join(scenario.BaseDir, scenario.Metadata.UniqueName, "events.db")); err == nil {
		return false, fmt.Errorf("existing run could not be restored; refusing to overwrite its history")
	} else if !os.IsNotExist(err) {
		return false, err
	}
	if err := scenario.InitError(); err != nil {
		return false, err
	}
	return true, nil
}
