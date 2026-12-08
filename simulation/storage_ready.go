package simulation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"smp/utils"
)

const StorageReadySchema = "smp-storage-ready-v1"

// StorageReadyReceipt separates logical simulation completion from a closed,
// independently readable main database. References belong to this receipt;
// the receipt lives outside the run whose raw identity callers may hash.
type StorageReadyReceipt struct {
	Schema             string        `json:"schema"`
	PathBase           string        `json:"path_base"`
	RunDirectory       string        `json:"run_directory"`
	Database           string        `json:"database"`
	MainSHA256         string        `json:"main_sha256"`
	MainBytes          int64         `json:"main_bytes"`
	WALSHA256          string        `json:"wal_sha256"`
	WALBytes           int64         `json:"wal_bytes"`
	ProducerSHA256     string        `json:"producer_sha256"`
	DataVersion        int           `json:"data_version"`
	Step               int           `json:"step"`
	StopReason         string        `json:"stop_reason"`
	SimulationComplete bool          `json:"simulation_complete"`
	StorageReady       bool          `json:"storage_ready"`
	Checkpoint         WALCheckpoint `json:"checkpoint"`
}

func (s *Scenario) StorageReadyPath() (string, error) {
	if s.Metadata == nil || !uniqueNamePattern.MatchString(s.Metadata.UniqueName) ||
		s.Metadata.UniqueName == "." || s.Metadata.UniqueName == ".." || s.Metadata.UniqueName == ".smp-storage" {
		return "", errors.New("invalid run name for storage receipt")
	}
	return filepath.Join(s.BaseDir, ".smp-storage", s.Metadata.UniqueName, "storage-ready.json"), nil
}

func sameStoragePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func (s *Scenario) ownedStorageReceipt(path string, data []byte) error {
	var receipt StorageReadyReceipt
	if err := json.Unmarshal(data, &receipt); err != nil {
		return fmt.Errorf("refuse unrelated storage receipt: %w", err)
	}
	if receipt.Schema != StorageReadySchema || receipt.PathBase != "receipt" ||
		receipt.RunDirectory == "" || receipt.Database == "" ||
		utils.AbsolutePath(receipt.RunDirectory) || utils.AbsolutePath(receipt.Database) ||
		strings.Contains(receipt.RunDirectory+receipt.Database, "\\") ||
		!sameStoragePath(filepath.Join(filepath.Dir(path), filepath.FromSlash(receipt.RunDirectory)), filepath.Join(s.BaseDir, s.Metadata.UniqueName)) ||
		!sameStoragePath(filepath.Join(filepath.Dir(path), filepath.FromSlash(receipt.Database)), filepath.Join(s.BaseDir, s.Metadata.UniqueName, "events.db")) {
		return errors.New("refuse storage receipt belonging to another run")
	}
	return nil
}

// InvalidateStorageReady removes only this run's owned completion receipt before
// reopening a writer. It never removes event database or WAL files.
func (s *Scenario) InvalidateStorageReady() error {
	path, err := s.StorageReadyPath()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := s.ownedStorageReceipt(path, data); err != nil {
		return err
	}
	return os.Remove(path)
}

func (s *Scenario) beginStorageWrite() error {
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if s.closed {
		return errors.New("scenario is closed; open a new scenario to retry")
	}
	if s.storageStarted {
		return nil
	}
	if err := s.InvalidateStorageReady(); err != nil {
		return err
	}
	s.storageStarted = true
	return nil
}

// CloseContext attempts every owned close and retains their combined outcome.
// A failed close can be retried by loading a new scenario, without advancing the
// already-finished simulation or its RNG.
func (s *Scenario) CloseContext(ctx context.Context) error {
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if s.closed {
		return s.closeErr
	}
	s.closed = true
	var traceErr, dbErr error
	if s.research != nil && s.research.trace != nil {
		traceErr = s.research.trace.Close()
	}
	if s.DB != nil {
		dbErr = s.DB.CloseContext(ctx)
	}
	s.closeErr = errors.Join(traceErr, dbErr)
	return s.closeErr
}

func (s *Scenario) Close() error { return s.CloseContext(context.Background()) }

func hashStorageFile(path string) (digest string, size int64, err error) {
	return hashStorageFileContext(context.Background(), path)
}

type storageHashReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r storageHashReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(data)
}

func hashStorageFileContext(ctx context.Context, path string) (digest string, size int64, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	before, err := file.Stat()
	if err != nil {
		return "", 0, err
	}
	hash := sha256.New()
	size, err = io.Copy(hash, storageHashReader{ctx: ctx, reader: file})
	if err != nil {
		return "", 0, err
	}
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	after, err := file.Stat()
	if err != nil {
		return "", 0, err
	}
	if size != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return "", 0, errors.New("storage file changed during hashing")
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

func standaloneEventCounts(ctx context.Context, path string) (counts EventCounts, err error) {
	uri := utils.FileURI(path)
	uri.RawQuery = url.Values{"mode": {"ro"}, "immutable": {"1"}, "_query_only": {"1"}}.Encode()
	db, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		return counts, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity); err != nil {
		return counts, err
	}
	if integrity != "ok" {
		return counts, fmt.Errorf("standalone event database quick_check: %s", integrity)
	}
	return readEventCounts(ctx, db)
}

// FinalizeStorage publishes readiness only after logical completion, checked
// checkpoint and close, and main-only integrity/count validation. Callers must
// hold their run lock through publication; active writers revoke this guarantee.
func (s *Scenario) FinalizeStorage(ctx context.Context, run RunResult) (*StorageReadyReceipt, error) {
	if !run.Completed || run.StopReason == "cancelled" || !s.EnableDumps || s.DB == nil || s.Model == nil || s.Serializer == nil {
		return nil, errors.New("storage readiness requires a completed persistent simulation")
	}
	finished, err := s.Serializer.IsFinished()
	if err != nil {
		return nil, fmt.Errorf("inspect logical completion mark: %w", err)
	}
	if !finished || run.Step != s.Model.GetCurStep()-1 ||
		(run.Step != s.Metadata.MaxSimulationStep && !s.NaturalStopReached()) ||
		(run.StopReason != "horizon" && run.StopReason != "halt" && run.StopReason != "already_finished") {
		return nil, errors.New("run result does not match the persisted completed simulation")
	}
	if err := s.CloseContext(ctx); err != nil {
		return nil, fmt.Errorf("close completed simulation: %w", err)
	}
	checkpoint, err := s.DB.SealedCheckpoint()
	if err != nil {
		return nil, err
	}
	ctx, cancel := boundedCloseContext(ctx)
	defer cancel()
	path, err := s.StorageReadyPath()
	if err != nil {
		return nil, err
	}
	database := filepath.Join(s.BaseDir, s.Metadata.UniqueName, "events.db")
	counts, err := standaloneEventCounts(ctx, database)
	if err != nil {
		return nil, fmt.Errorf("validate standalone event database: %w", err)
	}
	if counts != checkpoint.Counts {
		return nil, fmt.Errorf("standalone event counts differ: main=%+v checkpoint=%+v", counts, checkpoint.Counts)
	}
	digest, size, err := hashStorageFileContext(ctx, database)
	if err != nil {
		return nil, err
	}
	var walDigest string
	var walSize int64
	if info, err := os.Stat(database + "-wal"); err == nil {
		if info.Size() > 0 {
			walDigest, walSize, err = hashStorageFileContext(ctx, database+"-wal")
			if err != nil {
				return nil, err
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	producerDigest, _, err := hashStorageFileContext(ctx, executable)
	if err != nil {
		return nil, err
	}
	runDirectory, err := filepath.Rel(filepath.Dir(path), filepath.Dir(database))
	if err != nil {
		return nil, err
	}
	databaseRef, err := filepath.Rel(filepath.Dir(path), database)
	if err != nil {
		return nil, err
	}
	receipt := &StorageReadyReceipt{Schema: StorageReadySchema, PathBase: "receipt",
		RunDirectory: filepath.ToSlash(runDirectory), Database: filepath.ToSlash(databaseRef),
		MainSHA256: digest, MainBytes: size, WALSHA256: walDigest, WALBytes: walSize, ProducerSHA256: producerDigest,
		DataVersion: s.Metadata.DataVersion, Step: run.Step, StopReason: run.StopReason,
		SimulationComplete: true, StorageReady: true, Checkpoint: checkpoint}
	data, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	previous, err := os.ReadFile(path)
	if err == nil {
		if err := s.ownedStorageReceipt(path, previous); err != nil {
			return nil, err
		}
		if bytes.Equal(previous, data) {
			return receipt, nil
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	if err := utils.AtomicWriteFile(path, data, 0644); err != nil {
		return nil, err
	}
	return receipt, nil
}
