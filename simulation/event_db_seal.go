package simulation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// EventDBCloseTimeout bounds reader/SQLite lock waits, not data-size-dependent I/O.
const EventDBCloseTimeout = 5 * time.Second

var ErrEventDBClosed = errors.New("event database is closed")

// EventCounts describe the committed event log, independently of its WAL.
type EventCounts struct {
	Events   int64 `json:"events"`
	Rewiring int64 `json:"rewiring_events"`
	Posts    int64 `json:"post_events"`
	Views    int64 `json:"view_posts_events"`
}

// WALCheckpoint records a checked RESTART checkpoint. RESTART keeps WAL mode
// and does not deliberately truncate or delete the WAL file.
type WALCheckpoint struct {
	Mode         string      `json:"mode"`
	Busy         int         `json:"busy"`
	Log          int         `json:"log_frames"`
	Checkpointed int         `json:"checkpointed_frames"`
	SQLite       string      `json:"sqlite_version"`
	Counts       EventCounts `json:"event_counts"`
}

func readEventCounts(ctx context.Context, query interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (EventCounts, error) {
	var counts EventCounts
	err := query.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM events), (SELECT count(*) FROM rewiring_events),
		(SELECT count(*) FROM post_events), (SELECT count(*) FROM view_posts_events)`).Scan(
		&counts.Events, &counts.Rewiring, &counts.Posts, &counts.Views)
	return counts, err
}

func boundedCloseContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	// Checkpoint I/O, full-table counts and integrity verification scale with
	// database size. Only the caller may put a deadline on that work. Reader
	// draining and SQLite lock contention have separate finite wait budgets.
	// Do not turn Background into a cancellable context: go-sqlite3 executes
	// every statement asynchronously when Done is non-nil. The caller already
	// owns any explicit cancellation; this scope needs no additional cancel.
	return ctx, func() {}
}

func checkpointBusyTimeout(ctx context.Context, previousTimeout int) int64 {
	remaining := EventDBCloseTimeout.Milliseconds()
	if deadline, ok := ctx.Deadline(); ok {
		if callerRemaining := time.Until(deadline).Milliseconds() - 25; callerRemaining < remaining {
			remaining = callerRemaining
		}
	}
	if remaining < 1 {
		remaining = 1
	}
	if remaining > int64(previousTimeout) {
		remaining = int64(previousTimeout)
	}
	return remaining
}

func (edb *EventDB) sealingConnection(ctx context.Context) (*sql.Conn, func() error, error) {
	conn, err := edb.db.Conn(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("open event sealing connection: %w", err)
	}
	var previousTimeout int
	if err := conn.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&previousTimeout); err != nil {
		return nil, nil, errors.Join(err, conn.Close())
	}
	release := func() error {
		// Restore this connection-local setting even when the operation expired.
		restoreCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_, restoreErr := conn.ExecContext(restoreCtx, fmt.Sprintf("PRAGMA busy_timeout=%d", previousTimeout))
		return errors.Join(restoreErr, conn.Close())
	}
	remaining := checkpointBusyTimeout(ctx, previousTimeout)
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout=%d", remaining)); err != nil {
		return nil, nil, errors.Join(err, release())
	}
	return conn, release, nil
}

func (edb *EventDB) flushForCloseLocked(ctx context.Context) (err error) {
	if len(edb.cache) == 0 {
		return nil
	}
	conn, release, err := edb.sealingConnection(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, release()) }()
	return edb.flushLockedWithContext(ctx, conn)
}

func (edb *EventDB) checkpointLocked(ctx context.Context) (result WALCheckpoint, err error) {
	result.Mode = "RESTART"
	ctx, cancel := boundedCloseContext(ctx)
	defer cancel()
	conn, release, err := edb.sealingConnection(ctx)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, release()) }()
	if err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(RESTART)").Scan(
		&result.Busy, &result.Log, &result.Checkpointed); err != nil {
		return result, fmt.Errorf("checkpoint event WAL: %w", err)
	}
	if result.Busy != 0 || result.Log < 0 || result.Log != result.Checkpointed {
		return result, fmt.Errorf("event WAL is not sealed: busy=%d log=%d checkpointed=%d",
			result.Busy, result.Log, result.Checkpointed)
	}
	if err := conn.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&result.SQLite); err != nil {
		return result, err
	}
	result.Counts, err = readEventCounts(ctx, conn)
	if err != nil {
		return result, fmt.Errorf("read sealed event counts: %w", err)
	}
	return result, ctx.Err()
}

// CloseContext drains owned readers/writers and proves every committed WAL
// frame reached the main database before releasing the writer. External readers
// can prevent the proof; their WAL is retained and the error is propagated.
// The result, including any failure, is stable across repeated closes.
func (edb *EventDB) CloseContext(ctx context.Context) error {
	ctx, cancel := boundedCloseContext(ctx)
	defer cancel()
	edb.mu.Lock()
	defer edb.mu.Unlock()
	if edb.closed {
		return edb.closeErr
	}
	edb.closed = true
	flushErr := edb.flushForCloseLocked(ctx)
	readersDone := make(chan struct{})
	go func() { edb.readers.Wait(); close(readersDone) }()
	readerContext, stopWaiting := context.WithTimeout(ctx, EventDBCloseTimeout)
	var readerErr error
	select {
	case <-readersDone:
	case <-readerContext.Done():
		readerErr = fmt.Errorf("drain event readers: %w", readerContext.Err())
	}
	stopWaiting()
	statementErr := errors.Join(edb.eventStmt.Close(), edb.rewiringStmt.Close(),
		edb.postStmt.Close(), edb.viewPostsStmt.Close())
	var checkpointErr error
	if flushErr == nil && readerErr == nil && statementErr == nil {
		edb.checkpoint, checkpointErr = edb.checkpointLocked(ctx)
	}
	edb.closeErr = errors.Join(flushErr, readerErr, statementErr, checkpointErr, edb.db.Close())
	return edb.closeErr
}

func (edb *EventDB) Close() error { return edb.CloseContext(context.Background()) }

func (edb *EventDB) SealedCheckpoint() (WALCheckpoint, error) {
	edb.mu.Lock()
	defer edb.mu.Unlock()
	if !edb.closed {
		return WALCheckpoint{}, errors.New("event database has not been closed")
	}
	return edb.checkpoint, edb.closeErr
}
