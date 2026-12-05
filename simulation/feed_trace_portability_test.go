package simulation_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"smp/simulation"
)

func TestTraceCheckpointPrefixAuthentication(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feed.jsonl.gz")
	prefix := []byte("authenticated checkpoint prefix")
	sum := sha256.Sum256(prefix)
	position := simulation.TracePosition{Offset: int64(len(prefix)), Updates: 2, Slots: 4, SHA256: hex.EncodeToString(sum[:])}
	partial := append(append([]byte(nil), prefix...), []byte("uncommitted tail")...)
	if err := os.WriteFile(path+".partial", partial, 0644); err != nil {
		t.Fatal(err)
	}
	trace, err := simulation.OpenFeedTrace(path, position)
	if err != nil {
		t.Fatal(err)
	}
	got, err := trace.Checkpoint()
	if err != nil {
		t.Fatal(err)
	}
	trace.Close()
	if got != position {
		t.Fatal("saved offset, counters or digest changed")
	}
	actual, _ := os.ReadFile(path + ".partial")
	if !bytes.Equal(actual, prefix) {
		t.Fatal("uncommitted trace tail was not discarded")
	}
	partial[0] ^= 1
	if err := os.WriteFile(path+".partial", partial, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := simulation.OpenFeedTrace(path, position); err == nil || !strings.Contains(err.Error(), "SHA256") {
		t.Fatalf("corrupt same-size prefix accepted: %v", err)
	}
	actual, _ = os.ReadFile(path + ".partial")
	if !bytes.Equal(actual, partial) {
		t.Fatal("failed authentication modified the trace")
	}
}

func TestMissingTracePrefixDoesNotCreateReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feed.jsonl.gz")
	if _, err := simulation.OpenFeedTrace(path, simulation.TracePosition{Offset: 10, Updates: 2}); err == nil {
		t.Fatal("missing checkpoint prefix accepted")
	}
	if _, err := os.Stat(path + ".partial"); !os.IsNotExist(err) {
		t.Fatal("missing trace replaced with an empty partial file")
	}
}
