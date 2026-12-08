package simulation

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"smp/dynamics"
	"smp/model"
	smprng "smp/rng"

	"github.com/mattn/go-sqlite3"
)

func sealTestEvent(step int) *model.EventRecord {
	return &model.EventRecord{Type: "Post", AgentID: 0, Step: step,
		Body: model.PostEventBody[float64]{Record: &model.PostRecord[float64]{AgentID: 0, Step: step, Opinion: .25}}}
}

func copyStandaloneEventDB(t *testing.T, path string) EventCounts {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	copyPath := filepath.Join(t.TempDir(), "main-only.db")
	if err := os.WriteFile(copyPath, data, 0644); err != nil {
		t.Fatal(err)
	}
	counts, err := standaloneEventCounts(context.Background(), copyPath)
	if err != nil {
		t.Fatal(err)
	}
	return counts
}

func TestEventDBCheckedCloseRejectsHeldReaderAndAllowsFreshRetry(t *testing.T) {
	sqliteVersion, sqliteVersionNumber, _ := sqlite3.Version()
	if sqliteVersionNumber < 3051003 {
		t.Fatalf("WAL finalization requires patched SQLite >= 3.51.3, got %s", sqliteVersion)
	}
	path := filepath.Join(t.TempDir(), "events.db")
	db, err := OpenEventDB(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	db.db.SetMaxOpenConns(1)
	if _, err := db.db.Exec("PRAGMA busy_timeout=10"); err != nil {
		t.Fatal(err)
	}
	if err := db.StoreEvent(sealTestEvent(1)); err != nil {
		t.Fatal(err)
	}
	if err := db.Flush(); err != nil {
		t.Fatal(err)
	}
	reader := readOnlyEventDB(t, path)
	tx, err := reader.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	defer reader.Close()
	var count int
	if err := tx.QueryRow("SELECT count(*) FROM events").Scan(&count); err != nil || count != 1 {
		t.Fatalf("hold reader snapshot: count=%d err=%v", count, err)
	}
	if err := db.StoreEvent(sealTestEvent(2)); err != nil {
		t.Fatal(err)
	}
	if err := db.Flush(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	started := time.Now()
	firstErr := db.CloseContext(ctx)
	if firstErr == nil || (!strings.Contains(firstErr.Error(), "WAL is not sealed") && !errors.Is(firstErr, context.DeadlineExceeded)) || time.Since(started) > 2*time.Second {
		t.Fatalf("held reader incorrectly sealed or unbounded close: %v (%s)", firstErr, time.Since(started))
	}
	if err := db.Close(); err != firstErr {
		t.Fatalf("repeat close lost original outcome: %v / %v", firstErr, err)
	}
	if checkpoint, err := db.SealedCheckpoint(); err != firstErr || checkpoint.Busy != 1 || checkpoint.Log <= checkpoint.Checkpointed {
		t.Fatalf("failed seal was exposed as success: %+v %v", checkpoint, err)
	}
	if _, err := db.GetEvents(); !errors.Is(err, ErrEventDBClosed) {
		t.Fatalf("closed reader: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := reader.QueryRow("SELECT count(*) FROM events").Scan(&count); err != nil || count != 2 {
		t.Fatalf("failed seal lost WAL contents: count=%d err=%v", count, err)
	}
	reader.Close()
	db, err = OpenEventDB(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	checkpoint, err := db.SealedCheckpoint()
	if err != nil || checkpoint.Mode != "RESTART" || checkpoint.Busy != 0 || checkpoint.Log != checkpoint.Checkpointed || checkpoint.SQLite != sqliteVersion {
		t.Fatalf("checkpoint proof: %+v err=%v", checkpoint, err)
	}
	if counts := copyStandaloneEventDB(t, path); counts.Events != 2 || counts.Posts != 2 {
		t.Fatalf("main-only copy lost committed events: %+v", counts)
	}
}

func TestEventDBRetainedWALCanBeOmittedAfterCheckedClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.db")
	db, err := OpenEventDB(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	db.db.SetMaxOpenConns(1)
	conn, err := db.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(raw any) error {
		return raw.(*sqlite3.SQLiteConn).SetFileControlInt("main", sqlite3.SQLITE_FCNTL_PERSIST_WAL, 1)
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.StoreEvent(sealTestEvent(1)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + "-wal"); err != nil {
		t.Fatalf("test did not retain the WAL: %v", err)
	}
	// Omit every sidecar from the copy. This validates safe WAL removal at
	// the certified, quiescent boundary without removing the original WAL.
	if counts := copyStandaloneEventDB(t, path); counts.Events != 1 || counts.Posts != 1 {
		t.Fatalf("main still depends on retained WAL: %+v", counts)
	}
}

func TestScenarioCloseAggregatesAndRetainsTraceAndFlushErrors(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenEventDB(filepath.Join(dir, "events.db"), 100)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.StoreEvent(&model.EventRecord{Type: "unknown", Step: 1}); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, "trace.partial"))
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	s := &Scenario{DB: db, research: &researchObserver{trace: &FeedTrace{file: file}}}
	first := s.Close()
	if first == nil || !errors.Is(first, os.ErrClosed) || !strings.Contains(first.Error(), "unknown event type") {
		t.Fatalf("close did not retain both errors: %v", first)
	}
	if second := s.Close(); second != first {
		t.Fatalf("repeat scenario close differs: %v", second)
	}
}

func sealTestMetadata() *ScenarioMetadata {
	m := DefaultScenarioMetadata()
	m.UniqueName = "run"
	m.DynamicsType = DynamicsTypeHK
	m.HKParams = dynamics.HKParams{Influence: .05, Tolerance: .45, RewiringRate: .1, RepostRate: .1}
	m.NodeCount, m.NodeFollowCount, m.MaxSimulationStep = 12, 3, 4
	m.RNG = smprng.FixedSpec(101, 203)
	m.RecSysParams = map[string]any{"LogRecommendations": false}
	return m
}

func TestStorageReadyIsPortableMainOnlyAndFinishedRetryDoesNotAdvance(t *testing.T) {
	dir := t.TempDir()
	options := ScenarioOptions{EnableDumps: true, Quiet: true, FixedHorizon: true}
	s := NewScenarioWithOptions(dir, sealTestMetadata(), options)
	if err := s.InitError(); err != nil {
		t.Fatal(err)
	}
	s.DB.db.SetMaxOpenConns(1)
	conn, err := s.DB.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(raw any) error {
		return raw.(*sqlite3.SQLiteConn).SetFileControlInt("main", sqlite3.SQLITE_FCNTL_PERSIST_WAL, 1)
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	run := s.StepTillEndResult(context.Background())
	receipt, err := s.FinalizeStorage(context.Background(), run)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := s.StorageReadyPath()
	if !receipt.StorageReady || !receipt.SimulationComplete || receipt.PathBase != "receipt" || receipt.Database != "../../run/events.db" || receipt.RunDirectory != "../../run" || len(receipt.ProducerSHA256) != 64 {
		t.Fatalf("invalid completion receipt: %+v", receipt)
	}
	walDigest, walSize, err := hashStorageFile(filepath.Join(dir, "run", "events.db-wal"))
	if err != nil {
		t.Fatal(err)
	}
	if walSize == 0 {
		walDigest = ""
	}
	if receipt.WALBytes != walSize || receipt.WALSHA256 != walDigest {
		t.Fatalf("retained WAL descriptor differs: %+v", receipt)
	}
	if counts := copyStandaloneEventDB(t, filepath.Join(dir, "run", "events.db")); counts != receipt.Checkpoint.Counts {
		t.Fatalf("main-only count mismatch: %+v / %+v", counts, receipt.Checkpoint.Counts)
	}
	before, _ := os.ReadFile(path)
	if _, err := s.FinalizeStorage(context.Background(), run); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Fatal("repeat finalize changed receipt bytes")
	}
	resumed := NewScenarioWithOptions(dir, sealTestMetadata(), options)
	if !resumed.Load() {
		t.Fatal("finished run did not load")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("writer kept stale storage receipt: %v", err)
	}
	state := append([]float64(nil), resumed.Model.GetOpinions()...)
	rngBefore, err := resumed.RNG.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	completed := resumed.StepTillEndResult(context.Background())
	rngAfter, err := resumed.RNG.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !completed.Completed || completed.StopReason != "already_finished" || completed.Step != run.Step || !reflect.DeepEqual(state, resumed.Model.GetOpinions()) || !reflect.DeepEqual(rngBefore, rngAfter) {
		t.Fatalf("finished retry advanced model/RNG: %+v", completed)
	}
	if _, err := resumed.FinalizeStorage(context.Background(), completed); err != nil {
		t.Fatal(err)
	}
}

func TestStorageReadyRejectsIncompleteAndUnownedReceipts(t *testing.T) {
	s := NewScenarioWithOptions(t.TempDir(), sealTestMetadata(), ScenarioOptions{EnableDumps: true, Quiet: true})
	if err := s.InitError(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinalizeStorage(context.Background(), RunResult{StopReason: "cancelled"}); err == nil {
		t.Fatal("cancelled run acquired storage-ready receipt")
	}
	if _, err := s.FinalizeStorage(context.Background(), RunResult{StopReason: "horizon", Completed: true}); err == nil {
		t.Fatal("caller-supplied completion bypassed actual persisted state")
	}
	path, _ := s.StorageReadyPath()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("incomplete run published readiness")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	unowned := []byte(`{"schema":"another-owner"}`)
	if err := os.WriteFile(path, unowned, 0644); err != nil {
		t.Fatal(err)
	}
	if err := s.InvalidateStorageReady(); err == nil {
		t.Fatal("removed unrelated receipt")
	}
	if data, _ := os.ReadFile(path); !bytes.Equal(data, unowned) {
		t.Fatal("unowned receipt bytes changed")
	}
}
