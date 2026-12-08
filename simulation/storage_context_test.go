package simulation

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"smp/utils"
)

func TestStorageContextPreservesCallerBudgetWithoutDefaultWorkDeadline(t *testing.T) {
	ctx, cancel := boundedCloseContext(context.Background())
	defer cancel()
	if _, ok := ctx.Deadline(); ok {
		t.Fatal("default storage verification must not acquire a size-dependent time limit")
	}
	if ctx.Done() != nil {
		t.Fatal("default storage work acquired needless per-statement cancellation overhead")
	}
	caller, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	operation, release := boundedCloseContext(caller)
	defer release()
	expected, _ := caller.Deadline()
	if got, ok := operation.Deadline(); !ok || !got.Equal(expected) {
		t.Fatal("storage verification shortened the caller's explicit deadline")
	}
	stop()
	if !errors.Is(operation.Err(), context.Canceled) {
		t.Fatal("storage verification lost caller cancellation")
	}
}

func TestCheckpointTimeoutCapsBusyWaitWithoutTimingOutLinearIO(t *testing.T) {
	if got := checkpointBusyTimeout(context.Background(), 30000); got != 5000 {
		t.Fatalf("unbounded SQLite lock wait: %d", got)
	}
	if got := checkpointBusyTimeout(context.Background(), 10); got != 10 {
		t.Fatalf("overrode a stricter connection lock wait: %d", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if got := checkpointBusyTimeout(ctx, 5000); got < 1 || got > 75 {
		t.Fatalf("SQLite lock wait exceeds caller budget: %d", got)
	}
}

type cancelStorageReader struct {
	cancel context.CancelFunc
}

func (r cancelStorageReader) Read(data []byte) (int, error) {
	r.cancel()
	data[0] = 1
	return 1, nil
}

func TestStorageHashHonorsExplicitCancellationDuringStreaming(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := io.Copy(io.Discard, storageHashReader{ctx: ctx, reader: cancelStorageReader{cancel}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("streaming storage verification ignored cancellation: %v", err)
	}
	file := filepath.Join(t.TempDir(), "payload")
	if err := os.WriteFile(file, []byte("payload"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := hashStorageFileContext(ctx, file); !errors.Is(err, context.Canceled) {
		t.Fatalf("hash operation ignored explicit cancellation: %v", err)
	}
}

func TestFinalizeStorageDeadlineDuringBufferedFlushDoesNotPublishOrPartiallyCommit(t *testing.T) {
	directory := t.TempDir()
	options := ScenarioOptions{EnableDumps: true, Quiet: true, FixedHorizon: true}
	scenario := NewScenarioWithOptions(directory, sealTestMetadata(), options)
	if err := scenario.InitError(); err != nil {
		t.Fatal(err)
	}
	run := scenario.StepTillEndResult(context.Background())
	before, err := readEventCounts(context.Background(), scenario.DB.db)
	if err != nil {
		t.Fatal(err)
	}
	rngBefore, err := scenario.RNG.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if err := scenario.DB.StoreEvent(sealTestEvent(run.Step)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "run", "events.db")
	uri := utils.FileURI(path)
	locker, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	connection, err := locker.Conn(context.Background())
	if err != nil {
		locker.Close()
		t.Fatal(err)
	}
	defer func() {
		connection.ExecContext(context.Background(), "ROLLBACK")
		connection.Close()
		locker.Close()
	}()
	if _, err := connection.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := scenario.FinalizeStorage(ctx, run); err == nil || time.Since(started) > time.Second {
		t.Fatalf("flush ignored caller's lock-wait budget: %s error=%v", time.Since(started), err)
	}
	if len(scenario.DB.cache) != 1 {
		t.Fatal("failed flush discarded its pending cache")
	}
	receiptPath, _ := scenario.StorageReadyPath()
	if _, err := os.Stat(receiptPath); !os.IsNotExist(err) {
		t.Fatal("failed flush published storage readiness")
	}
	if _, err := connection.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	reader := readOnlyEventDB(t, path)
	after, err := readEventCounts(context.Background(), reader)
	reader.Close()
	if err != nil || after != before {
		t.Fatalf("failed transaction partially committed: before=%+v after=%+v error=%v", before, after, err)
	}
	recovered := NewScenarioWithOptions(directory, sealTestMetadata(), options)
	if !recovered.Load() {
		t.Fatal("completed storage could not be reopened for retry")
	}
	retry := recovered.StepTillEndResult(context.Background())
	if !retry.Completed || retry.StopReason != "already_finished" {
		t.Fatalf("storage retry changed simulation completion: %+v", retry)
	}
	if _, err := recovered.FinalizeStorage(context.Background(), retry); err != nil {
		t.Fatal(err)
	}
	rngAfter, err := recovered.RNG.Snapshot()
	if err != nil || !reflect.DeepEqual(rngBefore, rngAfter) {
		t.Fatal("storage retry advanced RNG")
	}
}
