package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

func example(policy string, history, maxSteps int) request {
	f := fixture{Nodes: make([]int64, 32), Opinions: make([]float64, 32), Edges: make([][2]int64, 0)}
	for i := range f.Nodes {
		f.Nodes[i] = int64(i)
		f.Opinions[i] = float64(i%5)/2 - 1
		for offset := 1; offset <= 3; offset++ {
			f.Edges = append(f.Edges, [2]int64{int64(i), int64((i + offset) % 32)})
		}
	}
	// The explicit final isolated node must survive actual initialization.
	f.Nodes = append(f.Nodes, 32)
	f.Opinions = append(f.Opinions, 0.125)
	return request{Schema: 1, Fixture: f, Seed1: "0x123", Seed2: "0x456", Alpha: .1, Q: .5, P: .25, Epsilon: .45, Policy: policy, History: history, MaxSteps: maxSteps, Cadence: 1}
}

func TestReproAuditProcessHelper(t *testing.T) {
	if os.Getenv("SMP_REPRO_AUDIT_HELPER") != "1" {
		return
	}
	if err := run(os.Stdin, os.Stdout); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func records(t *testing.T, data []byte) []map[string]any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	var result []map[string]any
	for {
		var row map[string]any
		err := decoder.Decode(&row)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		delete(row, "native_seconds")
		delete(row, "model_seconds")
		result = append(result, row)
	}
	return result
}

func TestAuditReplaysAcrossProcesses(t *testing.T) {
	for _, setting := range []struct {
		policy  string
		history int
	}{{"StructureM9", 0}, {"OpinionM9", 0}, {"OpinionM9", 2}, {"OpinionM9", 6}} {
		t.Run(setting.policy+string(rune('0'+setting.history)), func(t *testing.T) {
			r := example(setting.policy, setting.history, 32)
			input, _ := json.Marshal(r)
			var first []map[string]any
			for repeat := 0; repeat < 2; repeat++ {
				command := exec.Command(os.Args[0], "-test.run=^TestReproAuditProcessHelper$")
				command.Env = append(os.Environ(), "SMP_REPRO_AUDIT_HELPER=1")
				command.Stdin = bytes.NewReader(input)
				output, err := command.CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %s", err, output)
				}
				rows := records(t, output)
				if len(rows) != 34 {
					t.Fatalf("got %d records", len(rows))
				}
				if repeat == 0 {
					first = rows
				} else if !reflect.DeepEqual(first, rows) {
					t.Fatal("cross-process replay differs")
				}
			}
			initial := first[0]["initial"].(map[string]any)
			if len(initial["nodes"].([]any)) != 33 || len(initial["posts"].([]any)) != 33 {
				t.Fatal("lost initial node/post")
			}
			if len(first[0]["initial_rng"].(map[string]any)) < 2 {
				t.Fatal("missing actual RNG states")
			}
		})
	}
}

func TestNaturalStopAndInvalidRequest(t *testing.T) {
	r := example("OpinionM9", 0, 100)
	r.Alpha = 0
	r.Q = 0
	input, _ := json.Marshal(r)
	var output bytes.Buffer
	if err := run(bytes.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	rows := records(t, output.Bytes())
	last := rows[len(rows)-1]
	if last["stop_step"] != float64(61) || last["stop_reason"] != "natural_stop" {
		t.Fatal(last)
	}
	for _, input := range []string{`{}`, `{"schema":1,"unknown":1}`, string(input) + `{}`} {
		if err := run(strings.NewReader(input), io.Discard); err == nil {
			t.Fatal("accepted invalid request")
		}
	}
}
