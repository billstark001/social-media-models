// repro-audit runs the March HK implementation from a certified shared fixture.
// Its JSONL transport is experiment output, not a modern checkpoint format.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"time"

	"smp/dynamics"
	"smp/model"
	"smp/reproseed"
	"smp/simulation"

	"gonum.org/v1/gonum/graph/simple"
)

type fixture struct {
	Nodes    []int64    `json:"nodes"`
	Edges    [][2]int64 `json:"edges"`
	Opinions []float64  `json:"opinions"`
}
type request struct {
	Schema   int     `json:"schema"`
	Fixture  fixture `json:"fixture"`
	Seed1    string  `json:"seed1"`
	Seed2    string  `json:"seed2"`
	Alpha    float64 `json:"alpha"`
	Q        float64 `json:"q"`
	P        float64 `json:"p"`
	Epsilon  float64 `json:"epsilon"`
	Policy   string  `json:"policy"`
	History  int     `json:"history"`
	MaxSteps int     `json:"max_steps"`
	Cadence  int     `json:"cadence"`
}
type post struct {
	Holder  int64   `json:"holder"`
	Author  int64   `json:"author"`
	Opinion float64 `json:"opinion"`
	Step    int     `json:"step"`
}
type initial struct {
	Step     int                           `json:"step"`
	Nodes    []int64                       `json:"nodes"`
	Edges    [][2]int64                    `json:"edges"`
	Opinions []float64                     `json:"opinions"`
	Posts    []post                        `json:"posts"`
	Counters []model.AgentNumberRecord     `json:"counters"`
	Sums     []model.AgentOpinionSumRecord `json:"sums"`
}
type rewire struct {
	Agent    int64 `json:"agent"`
	Unfollow int64 `json:"unfollow"`
	Follow   int64 `json:"follow"`
}

func validate(r request) error {
	if r.Schema != 1 || r.MaxSteps < 1 || r.Cadence != 1 || r.History < 0 {
		return errors.New("require schema=1, positive max_steps, cadence=1 and nonnegative history")
	}
	n := len(r.Fixture.Nodes)
	if n < 2 || len(r.Fixture.Opinions) != n {
		return errors.New("invalid fixture dimensions")
	}
	for i, id := range r.Fixture.Nodes {
		if id != int64(i) {
			return errors.New("fixture nodes must contain every ID in canonical 0..N-1 order")
		}
		x := r.Fixture.Opinions[i]
		if math.IsNaN(x) || math.IsInf(x, 0) || x < -1 || x > 1 {
			return errors.New("invalid initial opinion")
		}
	}
	seen := map[[2]int64]bool{}
	for _, e := range r.Fixture.Edges {
		if e[0] < 0 || e[1] < 0 || e[0] >= int64(n) || e[1] >= int64(n) || e[0] == e[1] || seen[e] {
			return errors.New("invalid or duplicate fixture edge")
		}
		seen[e] = true
	}
	for _, p := range []float64{r.Alpha, r.Q, r.P} {
		if math.IsNaN(p) || math.IsInf(p, 0) || p < 0 || p > 1 {
			return errors.New("alpha/q/p must be probabilities")
		}
	}
	if math.IsNaN(r.Epsilon) || math.IsInf(r.Epsilon, 0) || r.Epsilon < 0 {
		return errors.New("invalid epsilon")
	}
	if r.Policy != "OpinionM9" && r.Policy != "StructureM9" {
		return errors.New("audit supports OpinionM9 and StructureM9")
	}
	return nil
}

func edges(m *model.SMPModel[float64, dynamics.HKParams]) [][2]int64 {
	result := make([][2]int64, 0, m.Graph.Edges().Len())
	iter := m.Graph.Edges()
	for iter.Next() {
		e := iter.Edge()
		result = append(result, [2]int64{e.From().ID(), e.To().ID()})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i][0] != result[j][0] {
			return result[i][0] < result[j][0]
		}
		return result[i][1] < result[j][1]
	})
	return result
}

func nodes(m *model.SMPModel[float64, dynamics.HKParams]) []int64 {
	iter := m.Graph.Nodes()
	result := make([]int64, 0, iter.Len())
	for iter.Next() {
		result = append(result, iter.Node().ID())
	}
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result
}

func run(input io.Reader, output io.Writer) error {
	started := time.Now()
	decoder := json.NewDecoder(input)
	decoder.DisallowUnknownFields()
	var r request
	if err := decoder.Decode(&r); err != nil {
		return err
	}
	if err := validate(r); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("exactly one request required")
	}
	seed1, err := strconv.ParseUint(r.Seed1, 0, 64)
	if err != nil {
		return fmt.Errorf("seed1: %w", err)
	}
	seed2, err := strconv.ParseUint(r.Seed2, 0, 64)
	if err != nil {
		return fmt.Errorf("seed2: %w", err)
	}
	reproseed.Seed(seed1, seed2)
	g := simple.NewDirectedGraph()
	for _, id := range r.Fixture.Nodes {
		g.AddNode(simple.Node(id))
	}
	for _, e := range r.Fixture.Edges {
		g.SetEdge(g.NewEdge(g.Node(e[0]), g.Node(e[1])))
	}
	factories := simulation.GetFloat64RecsysFactoriesWithParams[dynamics.HKParams](map[string]any{"NoiseStd": 0.1, "MixRate": 0.1, "UseCache": true, "LogRecommendations": false})
	params := &model.SMPModelParams[float64, dynamics.HKParams]{SMPModelPureParams: model.SMPModelPureParams{RecsysCount: 10, PostRetainCount: r.History}, RecsysFactory: factories[r.Policy]}
	hk := &dynamics.HKParams{Tolerance: r.Epsilon, Influence: r.Alpha, RewiringRate: r.Q, RepostRate: r.P}
	proposals := []rewire{}
	logger := func(event *model.EventRecord) {
		if event.Type == "Rewiring" {
			e := event.Body.(model.RewiringEventBody)
			proposals = append(proposals, rewire{e.AgentID, e.Unfollow, e.Follow})
		}
	}
	m := model.NewSMPModelFloat64(g, &r.Fixture.Opinions, params, hk, &dynamics.HK{}, &model.CollectItemOptions{AgentNumber: true, OpinionSum: true, RewiringEvent: true}, logger)
	m.SetAgentCurPosts()
	m.Recsys.PostInit(nil)
	m.CurStep = 1
	actualNodes := nodes(m)
	posts := make([]post, 0, len(actualNodes))
	for _, id := range actualNodes {
		for _, p := range m.Grid.PostMap[id] {
			posts = append(posts, post{id, p.AgentID, p.Opinion, p.Step})
		}
	}
	buffer := bufio.NewWriterSize(output, 1<<20)
	encoder := json.NewEncoder(buffer)
	emit := func(value any) error { return encoder.Encode(value) }
	if err := emit(map[string]any{"type": "initial", "initial": initial{0, actualNodes, edges(m), m.CollectOpinions(), posts, m.CollectAgentNumbers(), m.CollectAgentOpinions()}, "initial_rng": reproseed.Snapshot()}); err != nil {
		return err
	}
	stable, stop := 0, 0
	reason := "max_steps"
	var modelDuration time.Duration
	for step := 1; step <= r.MaxSteps; step++ {
		proposals = proposals[:0]
		t0 := time.Now()
		changed, maxChange := m.Step(true)
		modelDuration += time.Since(t0)
		actual := make([]rewire, 0, len(proposals))
		for _, e := range proposals {
			if m.Graph.HasEdgeFromTo(e.Agent, e.Follow) && !m.Graph.HasEdgeFromTo(e.Agent, e.Unfollow) {
				actual = append(actual, e)
			}
		}
		if len(actual) != changed {
			return fmt.Errorf("successful rewiring count mismatch at step %d", step)
		}
		if err := emit(map[string]any{"type": "step", "step": step, "opinions": m.CollectOpinions(), "rewires": actual, "max_opinion_change": maxChange}); err != nil {
			return err
		}
		stop = step
		if changed < 1 && maxChange < 1e-7 {
			stable++
		} else {
			stable = 0
		}
		if stable > 60 {
			reason = "natural_stop"
			break
		}
	}
	if err := buffer.Flush(); err != nil {
		return err
	}
	if err := emit(map[string]any{"type": "done", "stop_step": stop, "stop_reason": reason, "native_seconds": time.Since(started).Seconds(), "model_seconds": modelDuration.Seconds()}); err != nil {
		return err
	}
	return buffer.Flush()
}

func main() {
	if err := run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
