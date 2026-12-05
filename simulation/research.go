package simulation

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"smp/dynamics"
	"smp/model"
	"smp/observables"
	smprng "smp/rng"
	"smp/terminal"
	"smp/utils"
)

// ResearchOptions configures canonical online observations and optional policy
// interventions. Observation callbacks consume no random values.
type ResearchOptions struct {
	ObserveAt     []int         `json:"observe_at"`
	PolicyChange  *PolicyChange `json:"policy_change,omitempty"`
	ExposureTrace string        `json:"exposure_trace,omitempty"`
	TracePathBase string        `json:"trace_path_base,omitempty"`
	TraceStart    int           `json:"trace_start,omitempty"`
}

type ResearchEndpoint struct {
	Step         int                      `json:"step"`
	RelativeStep int                      `json:"relative_step"`
	Pathway      observables.PathwayState `json:"pathway"`
	Exposure     Exposure                 `json:"exposure"`
}

// ResearchState is saved together with the microscopic snapshot so a resumed
// observation window includes precisely the updates retained by the trajectory.
type ResearchState struct {
	Options        ResearchOptions    `json:"options"`
	Endpoints      []ResearchEndpoint `json:"endpoints"`
	Window         Exposure           `json:"window"`
	SwitchStep     *int               `json:"switch_step,omitempty"`
	SwitchFallback bool               `json:"switch_fallback,omitempty"`
	Policy         string             `json:"policy"`
	PolicyEnded    bool               `json:"policy_ended,omitempty"`
	Trace          TracePosition      `json:"trace"`
	FixedHorizon   bool               `json:"fixed_horizon"`
}

type ResearchResult struct {
	Index          int                `json:"index"`
	RNG            smprng.Spec        `json:"rng"`
	Endpoints      []ResearchEndpoint `json:"endpoints"`
	Terminal       *terminal.Result   `json:"terminal"`
	StopReason     string             `json:"stop_reason"`
	StoppedAt      int                `json:"stopped_at"`
	SwitchStep     *int               `json:"switch_step,omitempty"`
	SwitchFallback bool               `json:"switch_fallback,omitempty"`
	FinalOpinions  []float64          `json:"final_opinions"`
	ExposureTrace  *TraceReceipt      `json:"exposure_trace,omitempty"`
}

type researchObserver struct {
	state    ResearchState
	measure  observables.PathwayMeasurer
	opinions []float64
	trace    *FeedTrace
}

func validateResearch(options *ResearchOptions, metadata *ScenarioMetadata) error {
	if options == nil {
		return nil
	}
	if options.TracePathBase != "" && options.TracePathBase != "run" {
		return fmt.Errorf("unsupported research trace path base")
	}
	if options.TracePathBase == "run" && options.ExposureTrace != "" &&
		(filepath.IsAbs(options.ExposureTrace) || filepath.VolumeName(options.ExposureTrace) != "" || strings.Contains(options.ExposureTrace, "\\") || (len(options.ExposureTrace) > 1 && options.ExposureTrace[1] == ':')) {
		return fmt.Errorf("research trace must be run-relative")
	}
	if metadata.DynamicsType != DynamicsTypeHK {
		return fmt.Errorf("research observations require HK dynamics")
	}
	if len(options.ObserveAt) == 0 || options.ObserveAt[0] < 0 {
		return fmt.Errorf("research observe_at needs a non-negative first step")
	}
	previous := -1
	for _, step := range options.ObserveAt {
		if step <= previous || step > metadata.MaxSimulationStep {
			return fmt.Errorf("research observe_at must increase within the simulation horizon")
		}
		previous = step
	}
	if previous != metadata.MaxSimulationStep {
		return fmt.Errorf("research observe_at must include the simulation horizon")
	}
	if options.ExposureTrace != "" && (!strings.HasSuffix(options.ExposureTrace, ".jsonl.gz") || options.TraceStart < 0 || options.TraceStart >= metadata.MaxSimulationStep) {
		return fmt.Errorf("exposure_trace needs a .jsonl.gz path and trace_start within the horizon")
	}
	return options.PolicyChange.Validate(metadata, metadata.MaxSimulationStep)
}

func (s *Scenario) attachResearch(saved *ResearchState) error {
	if s.ResearchOptions == nil {
		if saved != nil {
			return fmt.Errorf("snapshot research options are missing from this run")
		}
		return nil
	}
	if err := validateResearch(s.ResearchOptions, s.Metadata); err != nil {
		return err
	}
	current, err := s.canonicalResearchOptions(*s.ResearchOptions, false)
	if err != nil {
		return err
	}
	state := ResearchState{Options: current, Policy: s.Metadata.RecsysFactoryType, FixedHorizon: s.FixedHorizon}
	if saved != nil {
		previous, err := s.canonicalResearchOptions(saved.Options, true)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(previous, current) || saved.FixedHorizon != s.FixedHorizon {
			return fmt.Errorf("research options differ from the saved run")
		}
		state = *saved
		// Only the locator representation changes. Physical, RNG, observer,
		// intervention and trace-position state remain exactly the saved state.
		state.Options = current
	}
	// Keep expanded locators out of both the checkpoint and the active options.
	// The caller's options object remains unchanged.
	s.ResearchOptions = &current
	s.research = &researchObserver{state: state, opinions: make([]float64, s.Metadata.NodeCount)}
	m := s.Model.(*Float64ModelWrapper[dynamics.HKParams]).M
	var record func(int, int64, *model.FeedDetails[float64])
	if state.Options.ExposureTrace != "" {
		var err error
		tracePath, err := s.resolveResearchTrace(state.Options, false)
		if err != nil {
			return err
		}
		s.research.trace, err = OpenFeedTrace(tracePath, state.Trace)
		if err != nil {
			return err
		}
		record = func(step int, recipient int64, feed *model.FeedDetails[float64]) {
			if step > state.Options.TraceStart {
				s.research.trace.Record(step, recipient, feed)
			}
		}
	}
	ObserveHKFeed(m, &s.research.state.Window, record)
	if saved != nil && saved.SwitchStep != nil && !saved.PolicyEnded {
		change := s.ResearchOptions.PolicyChange
		if change == nil || saved.Policy != change.Recommender {
			return fmt.Errorf("snapshot has inconsistent active policy")
		}
		return SetHKPolicy(m, s.Metadata, saved.Policy, saved.Policy, change.Bridge, change.HideReposts)
	}
	if saved == nil {
		return s.observeResearch()
	}
	return nil
}

// canonicalResearchOptions compares logical trace identity, never a mount path.
// Legacy absolute references can only move through an explicit resolver.
func (s *Scenario) canonicalResearchOptions(options ResearchOptions, legacy bool) (ResearchOptions, error) {
	if options.TracePathBase != "" && options.TracePathBase != "run" {
		return options, fmt.Errorf("unsupported research trace path base")
	}
	if options.ExposureTrace != "" {
		path, err := s.resolveResearchTrace(options, legacy)
		if err != nil {
			return options, err
		}
		directory, err := filepath.Abs(filepath.Join(s.BaseDir, s.Metadata.UniqueName))
		if err != nil {
			return options, err
		}
		relative, err := filepath.Rel(directory, path)
		if err != nil {
			return options, fmt.Errorf("trace reference must share a filesystem with its run: %w", err)
		}
		options.ExposureTrace = filepath.ToSlash(relative)
	}
	options.TracePathBase = "run"
	return options, nil
}

func (s *Scenario) resolveResearchTrace(options ResearchOptions, legacy bool) (string, error) {
	path := options.ExposureTrace
	if options.TracePathBase == "run" {
		if utils.AbsolutePath(path) || strings.HasPrefix(path, "/") || strings.Contains(path, "\\") {
			return "", fmt.Errorf("research trace must be run-relative")
		}
		path = filepath.Join(s.BaseDir, s.Metadata.UniqueName, filepath.FromSlash(path))
	} else if legacy {
		if !utils.AbsolutePath(path) {
			if !filepath.IsAbs(s.LegacyTraceBase) {
				return "", fmt.Errorf("legacy relative research trace requires an explicit absolute LegacyTraceBase")
			}
			path = filepath.Join(s.LegacyTraceBase, filepath.FromSlash(path))
		}
		if s.RelocatePath != nil {
			var err error
			path, err = s.RelocatePath(path)
			if err != nil {
				return "", err
			}
		}
	} else if !utils.AbsolutePath(path) && !strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "\\") {
		// New API callers may pass ordinary platform-native relative paths. Their
		// base is the run directory, including explicit sibling references.
		path = filepath.Join(s.BaseDir, s.Metadata.UniqueName, filepath.FromSlash(path))
	} else if s.RelocatePath != nil {
		// An API caller may still pass the recorded absolute reference together
		// with an explicit map. Apply that execution mapping before canonicalizing.
		var err error
		path, err = s.RelocatePath(path)
		if err != nil {
			return "", err
		}
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("research trace needs an absolute runtime locator; map foreign or drive-relative legacy paths explicitly")
	}
	return filepath.Clean(path), nil
}

func (s *Scenario) prepareResearchStep() error {
	if s.research == nil {
		return nil
	}
	m := s.Model.(*Float64ModelWrapper[dynamics.HKParams]).M
	m.CaptureFeedDetails = s.research.trace != nil && m.CurStep > s.ResearchOptions.TraceStart
	if s.ResearchOptions.PolicyChange == nil {
		return nil
	}
	r := s.research
	change := s.ResearchOptions.PolicyChange
	step := s.Model.GetCurStep() - 1
	if r.state.SwitchStep == nil {
		trigger := change.At != nil && step == *change.At
		if change.ExcessAtLeast != nil {
			for _, agent := range m.Schedule.Agents {
				r.opinions[agent.ID] = agent.CurOpinion
			}
			hit, err := r.measure.ExcessAtLeast(r.opinions, m.Graph, m.AgentParams.Tolerance, *change.ExcessAtLeast)
			if err != nil {
				return err
			}
			trigger = hit
			if !trigger && step == change.Latest {
				trigger, r.state.SwitchFallback = true, true
			}
		}
		if trigger {
			r.state.SwitchStep = &step
			if err := SetHKPolicy(m, s.Metadata, r.state.Policy, change.Recommender, change.Bridge, change.HideReposts); err != nil {
				return err
			}
			r.state.Policy = change.Recommender
		}
	} else if !r.state.PolicyEnded && change.Duration > 0 && step == *r.state.SwitchStep+change.Duration {
		if err := SetHKPolicy(m, s.Metadata, r.state.Policy, s.Metadata.RecsysFactoryType, false, false); err != nil {
			return err
		}
		r.state.Policy, r.state.PolicyEnded = s.Metadata.RecsysFactoryType, true
	}
	return nil
}

func (s *Scenario) observeResearch() error {
	if s.research == nil {
		return nil
	}
	r := s.research
	step := s.Model.GetCurStep() - 1
	i := sort.SearchInts(r.state.Options.ObserveAt, step)
	if i == len(r.state.Options.ObserveAt) || r.state.Options.ObserveAt[i] != step {
		return nil
	}
	if len(r.state.Endpoints) != i {
		return fmt.Errorf("research observation sequence is incomplete at step %d", step)
	}
	state, err := r.measure.Measure(s.Model.GetOpinions(), s.Model.GetGraph(), s.Metadata.HKParams.Tolerance)
	if err != nil {
		return err
	}
	if i == 0 {
		r.state.Window = Exposure{}
	}
	r.state.Endpoints = append(r.state.Endpoints, ResearchEndpoint{step, step - r.state.Options.ObserveAt[0], state, r.state.Window})
	r.state.Window = Exposure{}
	return nil
}

func (s *Scenario) researchSnapshot() (*ResearchState, error) {
	if s.research == nil {
		return nil, nil
	}
	if s.research.trace != nil {
		var err error
		s.research.state.Trace, err = s.research.trace.Checkpoint()
		if err != nil {
			return nil, err
		}
	}
	// Snapshot cadence is coarse; clone persisted observer state once per dump,
	// rather than making every update own another copy of the observation history.
	data, err := json.Marshal(s.research.state)
	if err != nil {
		return nil, err
	}
	var state ResearchState
	err = json.Unmarshal(data, &state)
	return &state, err
}

func (s *Scenario) ResearchResult(run RunResult) (*ResearchResult, error) {
	if s.research == nil {
		return nil, fmt.Errorf("research observations were not configured")
	}
	opinions := s.Model.GetOpinions()
	var measure observables.StateMeasurer
	state, err := measure.Measure(opinions, nil, observables.StateOptions{Terminal: &terminal.Options{
		Epsilon: s.Metadata.HKParams.Tolerance, MajorMass: 0.02,
	}})
	if err != nil {
		return nil, err
	}
	r := &s.research.state
	// A natural stop can fall between requested observations. Retain its actual
	// endpoint and the remaining exposure window without advancing the model or
	// consuming RNG. Repeated result reads must not append or count it twice.
	if run.Completed && run.Step >= r.Options.ObserveAt[0] &&
		(len(r.Endpoints) == 0 || r.Endpoints[len(r.Endpoints)-1].Step < run.Step) {
		pathway, err := s.research.measure.Measure(opinions, s.Model.GetGraph(), s.Metadata.HKParams.Tolerance)
		if err != nil {
			return nil, err
		}
		r.Endpoints = append(r.Endpoints, ResearchEndpoint{run.Step, run.Step - r.Options.ObserveAt[0], pathway, r.Window})
		r.Window = Exposure{}
	}
	var trace *TraceReceipt
	if s.research.trace != nil && run.Completed {
		trace, err = s.research.trace.Finish()
		if err != nil {
			return nil, err
		}
		if r.Options.TracePathBase == "run" {
			trace.Version, trace.PathBase, trace.Path = 2, "run", r.Options.ExposureTrace
		}
	}
	return &ResearchResult{ExposureTrace: trace, Index: 0, RNG: s.Metadata.RNG, Endpoints: r.Endpoints, Terminal: state.Terminal,
		StopReason: run.StopReason, StoppedAt: run.Step, SwitchStep: r.SwitchStep,
		SwitchFallback: r.SwitchFallback, FinalOpinions: opinions}, nil
}
