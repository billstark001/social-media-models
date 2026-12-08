package simulation

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	model "smp/model"
	"smp/utils"
	"sync"

	_ "github.com/mattn/go-sqlite3"
	"github.com/vmihailenco/msgpack/v5"
)

type EventDB struct {
	db         *sql.DB
	batchSize  int
	mu         sync.Mutex
	readers    sync.WaitGroup
	cache      []*model.EventRecord
	closed     bool
	closeErr   error
	checkpoint WALCheckpoint

	eventStmt     *sql.Stmt
	rewiringStmt  *sql.Stmt
	postStmt      *sql.Stmt
	viewPostsStmt *sql.Stmt
}

// OpenEventDB uses WAL to keep event writes independent of rollback-journal
// file-identity checks on removable filesystems. SQLite locks and full commit
// synchronization remain enabled, and connection-local settings apply to the
// entire pool, including nested event reads.
func OpenEventDB(filename string, batchSize int) (*EventDB, error) {
	path, err := filepath.Abs(filename)
	if err != nil {
		return nil, fmt.Errorf("resolve event database path: %w", err)
	}
	uri := utils.FileURI(path)
	uri.RawQuery = url.Values{
		"_journal_mode": {"WAL"},
		"_foreign_keys": {"on"},
		"_synchronous":  {"FULL"},
	}.Encode()
	db, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			type TEXT NOT NULL,
			agent_id INTEGER NOT NULL,
			step INTEGER NOT NULL
		)
	`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create events table: %w", err)
	}

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS rewiring_events (
			event_id INTEGER PRIMARY KEY,
			agent_id INTEGER NOT NULL,
			unfollow INTEGER NOT NULL,
			follow INTEGER NOT NULL,
			FOREIGN KEY (event_id) REFERENCES events(id) ON DELETE CASCADE
		)
	`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create rewiring_events table: %w", err)
	}

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS post_events (
			event_id INTEGER PRIMARY KEY,
			agent_id INTEGER NOT NULL,
			step INTEGER NOT NULL,
			opinion REAL NOT NULL,
			is_repost BOOLEAN NOT NULL,
			FOREIGN KEY (event_id) REFERENCES events(id) ON DELETE CASCADE
		)
	`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create post_events table: %w", err)
	}

	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS view_posts_events (
			event_id INTEGER PRIMARY KEY,
			data BLOB NOT NULL,
			FOREIGN KEY (event_id) REFERENCES events(id) ON DELETE CASCADE
		)
	`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to create view_posts_events table: %w", err)
	}

	eventStmt, err := db.Prepare("INSERT INTO events (type, agent_id, step) VALUES (?, ?, ?)")
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("failed to prepare event insert: %w", err)
	}

	rewiringStmt, err := db.Prepare("INSERT INTO rewiring_events (event_id, agent_id, unfollow, follow) VALUES (?, ?, ?, ?)")
	if err != nil {
		eventStmt.Close()
		db.Close()
		return nil, fmt.Errorf("failed to prepare rewiring insert: %w", err)
	}

	postStmt, err := db.Prepare("INSERT INTO post_events (event_id, agent_id, step, opinion, is_repost) VALUES (?, ?, ?, ?, ?)")
	if err != nil {
		eventStmt.Close()
		rewiringStmt.Close()
		db.Close()
		return nil, fmt.Errorf("failed to prepare post insert: %w", err)
	}

	viewPostsStmt, err := db.Prepare("INSERT INTO view_posts_events (event_id, data) VALUES (?, ?)")
	if err != nil {
		eventStmt.Close()
		rewiringStmt.Close()
		postStmt.Close()
		db.Close()
		return nil, fmt.Errorf("failed to prepare view_posts insert: %w", err)
	}

	return &EventDB{
		db:            db,
		batchSize:     batchSize,
		cache:         make([]*model.EventRecord, 0, batchSize),
		eventStmt:     eventStmt,
		rewiringStmt:  rewiringStmt,
		postStmt:      postStmt,
		viewPostsStmt: viewPostsStmt,
	}, nil
}

func (edb *EventDB) StoreEvent(event *model.EventRecord) error {
	edb.mu.Lock()
	defer edb.mu.Unlock()
	if edb.closed {
		return ErrEventDBClosed
	}
	edb.cache = append(edb.cache, event)
	if len(edb.cache) >= edb.batchSize {
		return edb.flushLocked()
	}
	return nil
}

func (edb *EventDB) Flush() error {
	edb.mu.Lock()
	defer edb.mu.Unlock()
	if edb.closed {
		return ErrEventDBClosed
	}
	return edb.flushLocked()
}

func (edb *EventDB) flushLocked() error {
	return edb.flushLockedWithContext(context.Background(), nil)
}

// The normal writer retains its existing background-context/pool behavior.
// Checked close may supply a connection with its own bounded busy timeout.
func (edb *EventDB) flushLockedWithContext(ctx context.Context, conn *sql.Conn) error {
	if len(edb.cache) == 0 {
		return nil
	}
	var tx *sql.Tx
	var err error
	if conn == nil {
		tx, err = edb.db.Begin()
	} else {
		tx, err = conn.BeginTx(ctx, nil)
	}
	if err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	// Bind each prepared statement once per batch. Rebinding for every event
	// retains another transaction-owned sql.Stmt until commit.
	eventStmt := tx.StmtContext(ctx, edb.eventStmt)
	rewiringStmt := tx.StmtContext(ctx, edb.rewiringStmt)
	postStmt := tx.StmtContext(ctx, edb.postStmt)
	viewPostsStmt := tx.StmtContext(ctx, edb.viewPostsStmt)

	eventIDs := make([]int64, len(edb.cache))
	for i, event := range edb.cache {
		res, err := eventStmt.ExecContext(ctx, event.Type, event.AgentID, event.Step)
		if err != nil {
			tx.Rollback()
			return fmt.Errorf("failed to insert event: %w", err)
		}
		eventID, err := res.LastInsertId()
		if err != nil {
			tx.Rollback()
			return fmt.Errorf("failed to get last insert ID: %w", err)
		}
		eventIDs[i] = eventID
	}

	for i, event := range edb.cache {
		switch event.Type {
		case "Rewiring":
			if body, ok := event.Body.(model.RewiringEventBody); ok {
				_, err := rewiringStmt.ExecContext(ctx, eventIDs[i], body.AgentID, body.Unfollow, body.Follow)
				if err != nil {
					tx.Rollback()
					return fmt.Errorf("failed to insert rewiring event: %w", err)
				}
			} else {
				tx.Rollback()
				return fmt.Errorf("invalid RewiringEventBody type")
			}
		case "Post":
			var agentID int64
			var step int
			var opinion float64
			var isRepost bool
			if body, ok := event.Body.(model.PostEventBody[float64]); ok {
				if body.Record == nil {
					tx.Rollback()
					return fmt.Errorf("post record is nil")
				}
				agentID = body.Record.AgentID
				step = body.Record.Step
				opinion = body.Record.Opinion
				isRepost = body.IsRepost
			} else if body, ok := event.Body.(model.PostEventBody[bool]); ok {
				if body.Record == nil {
					tx.Rollback()
					return fmt.Errorf("post record is nil")
				}
				agentID = body.Record.AgentID
				step = body.Record.Step
				if body.Record.Opinion {
					opinion = 1.0
				}
				isRepost = body.IsRepost
			} else {
				tx.Rollback()
				return fmt.Errorf("invalid PostEventBody type")
			}
			_, err := postStmt.ExecContext(ctx, eventIDs[i], agentID, step, opinion, isRepost)
			if err != nil {
				tx.Rollback()
				return fmt.Errorf("failed to insert post event: %w", err)
			}
		case "ViewPosts":
			var body model.ViewPostsEventBody[float64]
			switch value := event.Body.(type) {
			case model.ViewPostsEventBody[float64]:
				body = value
			case model.ViewPostsEventBody[bool]:
				body = float64ViewPosts(value)
			default:
				tx.Rollback()
				return fmt.Errorf("invalid ViewPostsEventBody type")
			}
			data, err := msgpack.Marshal(body)
			if err != nil {
				tx.Rollback()
				return fmt.Errorf("failed to marshal ViewPostsEventBody: %w", err)
			}
			if _, err := viewPostsStmt.ExecContext(ctx, eventIDs[i], data); err != nil {
				tx.Rollback()
				return fmt.Errorf("failed to insert view posts event: %w", err)
			}
		default:
			tx.Rollback()
			return fmt.Errorf("unknown event type: %s", event.Type)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	clear(edb.cache)
	edb.cache = edb.cache[:0]
	return nil
}

func (edb *EventDB) DeleteEventsAfterStep(step int) error {
	edb.mu.Lock()
	defer edb.mu.Unlock()
	if edb.closed {
		return ErrEventDBClosed
	}
	if err := edb.flushLocked(); err != nil {
		return err
	}
	_, err := edb.db.Exec("DELETE FROM events WHERE step >= ?", step)
	if err != nil {
		return fmt.Errorf("failed to delete events: %w", err)
	}
	return nil
}

func (edb *EventDB) GetEvents() ([]*model.EventRecord, error) {
	// Register owned readers before checked close. Nested reads keep the normal
	// pool available; limiting it to one connection deadlocks.
	edb.mu.Lock()
	if edb.closed {
		edb.mu.Unlock()
		return nil, ErrEventDBClosed
	}
	edb.readers.Add(1)
	edb.mu.Unlock()
	defer edb.readers.Done()
	rows, err := edb.db.Query(`
		SELECT e.id, e.type, e.agent_id, e.step FROM events e
		ORDER BY e.step ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to query events: %w", err)
	}
	defer rows.Close()

	var events []*model.EventRecord
	for rows.Next() {
		var id int64
		event := &model.EventRecord{}
		err := rows.Scan(&id, &event.Type, &event.AgentID, &event.Step)
		if err != nil {
			return nil, fmt.Errorf("failed to scan event: %w", err)
		}

		switch event.Type {
		case "Rewiring":
			var body model.RewiringEventBody
			err = edb.db.QueryRow(
				"SELECT agent_id, unfollow, follow FROM rewiring_events WHERE event_id = ?", id,
			).Scan(&body.AgentID, &body.Unfollow, &body.Follow)
			if err != nil {
				return nil, fmt.Errorf("failed to scan rewiring event: %w", err)
			}
			event.Body = body

		case "Post":
			var body model.PostEventBody[float64]
			var agentID, step int64
			var opinion float64
			var isRepost bool

			err = edb.db.QueryRow(
				"SELECT agent_id, step, opinion, is_repost FROM post_events WHERE event_id = ?", id,
			).Scan(&agentID, &step, &opinion, &isRepost)
			if err != nil {
				return nil, fmt.Errorf("failed to scan post event: %w", err)
			}

			body.Record = &model.PostRecord[float64]{
				AgentID: agentID,
				Step:    int(step),
				Opinion: opinion,
			}
			body.IsRepost = isRepost
			event.Body = body

		case "ViewPosts":
			var data []byte
			err = edb.db.QueryRow(
				"SELECT data FROM view_posts_events WHERE event_id = ?", id,
			).Scan(&data)
			if err != nil {
				return nil, fmt.Errorf("failed to scan view posts event: %w", err)
			}

			var body model.ViewPostsEventBody[float64]
			err = msgpack.Unmarshal(data, &body)
			if err != nil {
				return nil, fmt.Errorf("failed to unmarshal view posts event: %w", err)
			}
			event.Body = body
		}

		events = append(events, event)
	}

	if err = rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating events: %w", err)
	}

	return events, nil
}

// Event readers use numeric opinion channels for all dynamics, just as Post
// events do. Convert bool views at this persistence boundary.
func float64ViewPosts(body model.ViewPostsEventBody[bool]) model.ViewPostsEventBody[float64] {
	convertPost := func(post *model.PostRecord[bool]) *model.PostRecord[float64] {
		if post == nil {
			return nil
		}
		opinion := 0.0
		if post.Opinion {
			opinion = 1.0
		}
		return &model.PostRecord[float64]{AgentID: post.AgentID, Step: post.Step, Opinion: opinion}
	}
	convertPosts := func(posts []*model.PostRecord[bool]) []*model.PostRecord[float64] {
		if posts == nil {
			return nil
		}
		out := make([]*model.PostRecord[float64], len(posts))
		for i, post := range posts {
			out[i] = convertPost(post)
		}
		return out
	}
	out := model.ViewPostsEventBody[float64]{
		NeighborConcordant:    convertPosts(body.NeighborConcordant),
		NeighborDiscordant:    convertPosts(body.NeighborDiscordant),
		RecommendedConcordant: convertPosts(body.RecommendedConcordant),
		RecommendedDiscordant: convertPosts(body.RecommendedDiscordant),
	}
	if body.Details != nil {
		convertSlots := func(slots []model.FeedSlot[bool]) []model.FeedSlot[float64] {
			if slots == nil {
				return nil
			}
			values := make([]model.FeedSlot[float64], len(slots))
			for i, slot := range slots {
				values[i] = model.FeedSlot[float64]{
					Post: convertPost(slot.Post), Placement: slot.Placement, Source: slot.Source,
				}
			}
			return values
		}
		opinion := 0.0
		if body.Details.Opinion {
			opinion = 1.0
		}
		out.Details = &model.FeedDetails[float64]{
			Opinion: opinion, Requested: body.Details.Requested,
			Neighbors:       convertSlots(body.Details.Neighbors),
			Recommendations: convertSlots(body.Details.Recommendations),
		}
	}
	return out
}
