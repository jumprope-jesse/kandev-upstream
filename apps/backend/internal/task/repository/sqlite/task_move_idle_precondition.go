package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kandev/kandev/internal/db/dialect"
	"github.com/kandev/kandev/internal/task/models"
)

// lockTaskMoveIdlePreconditionTx takes, inside the move transaction, the locks
// that turn creation and queue mutation take for the expected session: the
// session turn lock, then the queue session lock, then the session row. It
// must run before the task row is locked so the order matches turn creation
// (session turn lock before task row). On SQLite the database-level single
// writer already serializes these transactions.
func (r *Repository) lockTaskMoveIdlePreconditionTx(ctx context.Context, tx *sql.Tx, p models.TaskMoveIdlePrecondition) error {
	if err := lockSessionTurnWrites(ctx, tx, r.db.DriverName(), p.SessionID); err != nil {
		return err
	}
	if !dialect.IsPostgres(r.db.DriverName()) {
		return nil
	}
	present, err := moveIdleTableExistsTx(ctx, tx, r.db.DriverName(), "queue_session_locks")
	if err != nil {
		return err
	}
	if present {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO queue_session_locks (session_id) VALUES ($1)
			ON CONFLICT(session_id) DO NOTHING
		`, p.SessionID); err != nil {
			return fmt.Errorf("ensure queue session lock row: %w", err)
		}
		var one int
		if err := tx.QueryRowContext(ctx,
			`SELECT 1 FROM queue_session_locks WHERE session_id = $1 FOR UPDATE`, p.SessionID,
		).Scan(&one); err != nil {
			return fmt.Errorf("acquire queue session lock: %w", err)
		}
	}
	var sessionID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM task_sessions WHERE id = $1 FOR UPDATE`, p.SessionID).Scan(&sessionID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("lock expected idle session: %w", err)
	}
	return nil
}

// checkTaskMoveIdlePreconditionTx re-evaluates the caller's idle snapshot
// after the task row is locked. Turn activity is decided from open turn rows
// and the session lifecycle state only; transient sub-agent activity is not
// durable and does not count.
func (r *Repository) checkTaskMoveIdlePreconditionTx(
	ctx context.Context,
	tx *sql.Tx,
	taskID, currentStepID string,
	p models.TaskMoveIdlePrecondition,
) error {
	if currentStepID != p.SourceStepID {
		return models.NewTaskMovePreconditionError(models.TaskMovePreconditionStepChanged)
	}
	var (
		sessionTaskID string
		isPrimary     int
		state         string
		incarnation   string
	)
	err := tx.QueryRowContext(ctx, r.db.Rebind(`
		SELECT task_id, COALESCE(is_primary, 0), state, COALESCE(NULLIF(queue_incarnation_id, ''), id)
		FROM task_sessions WHERE id = ?
	`), p.SessionID).Scan(&sessionTaskID, &isPrimary, &state, &incarnation)
	if errors.Is(err, sql.ErrNoRows) {
		return models.NewTaskMovePreconditionError(models.TaskMovePreconditionSessionNotPrimary)
	}
	if err != nil {
		return fmt.Errorf("read expected idle session: %w", err)
	}
	if sessionTaskID != taskID || isPrimary == 0 {
		return models.NewTaskMovePreconditionError(models.TaskMovePreconditionSessionNotPrimary)
	}
	if active, err := r.moveIdleTurnActiveTx(ctx, tx, p.SessionID, state); err != nil {
		return err
	} else if active {
		return models.NewTaskMovePreconditionError(models.TaskMovePreconditionTurnActive)
	}
	if p.QueueIncarnation != "" && p.QueueIncarnation != incarnation {
		return models.NewTaskMovePreconditionError(models.TaskMovePreconditionQueueNonEmpty)
	}
	if busy, err := r.moveIdleQueueBusyTx(ctx, tx, p.SessionID); err != nil {
		return err
	} else if busy {
		return models.NewTaskMovePreconditionError(models.TaskMovePreconditionQueueNonEmpty)
	}
	return nil
}

func (r *Repository) moveIdleTurnActiveTx(ctx context.Context, tx *sql.Tx, sessionID, state string) (bool, error) {
	switch models.TaskSessionState(state) {
	case models.TaskSessionStateStarting, models.TaskSessionStateRunning:
		return true, nil
	}
	var open bool
	if err := tx.QueryRowContext(ctx, r.db.Rebind(`
		SELECT EXISTS (SELECT 1 FROM task_session_turns WHERE task_session_id = ? AND completed_at IS NULL)
	`), sessionID).Scan(&open); err != nil {
		return false, fmt.Errorf("read open turns for expected idle session: %w", err)
	}
	return open, nil
}

// moveIdleQueueTables are the queue tables whose rows mean the session has
// pending or claimed input. Some repository unit tests omit the queue schema.
var moveIdleQueueTables = []string{"queued_messages", "queue_dispatch_claims", "queue_send_now_claims"}

func (r *Repository) moveIdleQueueBusyTx(ctx context.Context, tx *sql.Tx, sessionID string) (bool, error) {
	for _, table := range moveIdleQueueTables {
		present, err := moveIdleTableExistsTx(ctx, tx, r.db.DriverName(), table)
		if err != nil {
			return false, err
		}
		if !present {
			continue
		}
		var busy bool
		// #nosec G201 -- table comes from the fixed moveIdleQueueTables list.
		query := fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE session_id = ?)`, table)
		if err := tx.QueryRowContext(ctx, r.db.Rebind(query), sessionID).Scan(&busy); err != nil {
			return false, fmt.Errorf("read %s for expected idle session: %w", table, err)
		}
		if busy {
			return true, nil
		}
	}
	return false, nil
}

func moveIdleTableExistsTx(ctx context.Context, tx *sql.Tx, driverName, table string) (bool, error) {
	query := `SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)`
	if dialect.IsPostgres(driverName) {
		query = `SELECT EXISTS (
			SELECT 1 FROM information_schema.tables
			WHERE table_schema = current_schema() AND table_name = $1
		)`
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, query, table).Scan(&exists); err != nil {
		return false, fmt.Errorf("check %s table: %w", table, err)
	}
	return exists, nil
}

// lockTaskMoveIdleFromContextTx validates and locks the expected-idle
// precondition carried by ctx, if any. Callers must invoke it before locking
// the task row and then call checkTaskMoveIdlePreconditionTx with the step
// read under that lock.
func (r *Repository) lockTaskMoveIdleFromContextTx(ctx context.Context, tx *sql.Tx) (models.TaskMoveIdlePrecondition, bool, error) {
	p, ok := models.TaskMoveIdlePreconditionFromContext(ctx)
	if !ok {
		return p, false, nil
	}
	if err := p.Validate(); err != nil {
		return p, true, err
	}
	return p, true, r.lockTaskMoveIdlePreconditionTx(ctx, tx, p)
}
