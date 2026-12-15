package models

import (
	"context"
	"errors"
	"fmt"
)

// Reasons reported when an expected-idle move precondition no longer holds.
const (
	TaskMovePreconditionStepChanged       = "step_changed"
	TaskMovePreconditionSessionNotPrimary = "session_not_primary"
	TaskMovePreconditionTurnActive        = "turn_active"
	TaskMovePreconditionQueueNonEmpty     = "queue_nonempty"
)

// TaskMoveIdlePrecondition is the idle snapshot a caller observed before
// asking to move a task. The repository re-checks it inside the move
// transaction, under the same session turn and queue locks used by turn start
// and queue claims, so a turn or queue claim that wins the race refuses the
// move instead of being stranded on a step the task has already left.
type TaskMoveIdlePrecondition struct {
	SessionID        string `json:"session_id"`
	SourceStepID     string `json:"source_step_id"`
	QueueIncarnation string `json:"queue_incarnation"`
}

// Validate reports whether the precondition carries the required identities.
func (p TaskMoveIdlePrecondition) Validate() error {
	if p.SessionID == "" {
		return errors.New("expected_idle.session_id is required")
	}
	if p.SourceStepID == "" {
		return errors.New("expected_idle.source_step_id is required")
	}
	return nil
}

// TaskMovePreconditionError reports that an expected-idle precondition failed.
// The task was not moved.
type TaskMovePreconditionError struct {
	Reason string
}

func (e *TaskMovePreconditionError) Error() string {
	return fmt.Sprintf("task move precondition failed: %s", e.Reason)
}

// NewTaskMovePreconditionError returns a precondition failure with reason.
func NewTaskMovePreconditionError(reason string) error {
	return &TaskMovePreconditionError{Reason: reason}
}

// TaskMovePreconditionReason extracts the reason from err when it is a
// precondition failure.
func TaskMovePreconditionReason(err error) (string, bool) {
	var preconditionErr *TaskMovePreconditionError
	if errors.As(err, &preconditionErr) && preconditionErr != nil {
		return preconditionErr.Reason, true
	}
	return "", false
}

type moveIdlePreconditionContextKey struct{}

// WithTaskMoveIdlePrecondition passes an expected-idle precondition to the
// final task move write.
func WithTaskMoveIdlePrecondition(ctx context.Context, p TaskMoveIdlePrecondition) context.Context {
	return context.WithValue(ctx, moveIdlePreconditionContextKey{}, p)
}

// TaskMoveIdlePreconditionFromContext reads the expected-idle precondition, if any.
func TaskMoveIdlePreconditionFromContext(ctx context.Context) (TaskMoveIdlePrecondition, bool) {
	value, ok := ctx.Value(moveIdlePreconditionContextKey{}).(TaskMoveIdlePrecondition)
	return value, ok
}

// WithoutTaskMoveIdlePrecondition hides any expected-idle precondition from
// nested writes that run after the precondition was already enforced.
func WithoutTaskMoveIdlePrecondition(ctx context.Context) context.Context {
	if _, ok := TaskMoveIdlePreconditionFromContext(ctx); !ok {
		return ctx
	}
	return context.WithValue(ctx, moveIdlePreconditionContextKey{}, nil)
}
