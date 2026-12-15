package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/kandev/kandev/internal/orchestrator/messagequeue"
	"github.com/kandev/kandev/internal/task/models"
)

const (
	idleMoveSourceStep = "step-idle-source"
	idleMoveTargetStep = "step-idle-target"
)

type idleMoveFixture struct {
	repo    *Repository
	task    *models.Task
	session *models.TaskSession
}

func newIdleMoveFixture(t *testing.T) idleMoveFixture {
	t.Helper()
	repo := newRepoForEntityTests(t)
	ctx := context.Background()
	seedWorkspace(t, repo, "workspace-idle-move")
	if err := repo.CreateWorkflow(ctx, &models.Workflow{ID: "workflow-idle-move", WorkspaceID: "workspace-idle-move", Name: "Workflow"}); err != nil {
		t.Fatal(err)
	}
	seedCASWorkflowStep(t, repo, "workflow-idle-move", idleMoveSourceStep, 0)
	seedCASWorkflowStep(t, repo, "workflow-idle-move", idleMoveTargetStep, 1)
	task := &models.Task{
		ID: "task-idle-move", WorkspaceID: "workspace-idle-move", WorkflowID: "workflow-idle-move",
		WorkflowStepID: idleMoveSourceStep, Title: "Idle move", WIPAdmitted: true,
	}
	if err := repo.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	session := &models.TaskSession{
		ID: "session-idle-move", TaskID: task.ID, QueueIncarnationID: "incarnation-idle-move",
		State: models.TaskSessionStateWaitingForInput, IsPrimary: true, StartedAt: now, UpdatedAt: now,
	}
	if err := repo.CreateTaskSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetSessionPrimary(ctx, session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := messagequeue.NewSQLiteRepository(repo.db, repo.ro); err != nil {
		t.Fatal(err)
	}
	return idleMoveFixture{repo: repo, task: task, session: session}
}

func (f idleMoveFixture) snapshot() models.TaskMoveIdlePrecondition {
	return models.TaskMoveIdlePrecondition{
		SessionID: f.session.ID, SourceStepID: idleMoveSourceStep, QueueIncarnation: f.session.QueueIncarnationID,
	}
}

func (f idleMoveFixture) move(t *testing.T, expected *models.TaskMoveIdlePrecondition) error {
	t.Helper()
	ctx := context.Background()
	if expected != nil {
		ctx = models.WithTaskMoveIdlePrecondition(ctx, *expected)
	}
	moved := *f.task
	moved.WorkflowStepID = idleMoveTargetStep
	_, err := f.repo.UpdateTaskWithWorkflowStepAdmission(ctx, &moved, idleMoveSourceStep, idleMoveTargetStep, 0)
	return err
}

func (f idleMoveFixture) requireStep(t *testing.T, want string) {
	t.Helper()
	stored, err := f.repo.GetTask(context.Background(), f.task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.WorkflowStepID != want {
		t.Fatalf("task step = %q, want %q", stored.WorkflowStepID, want)
	}
}

func (f idleMoveFixture) openTurn(t *testing.T) {
	t.Helper()
	now := time.Now().UTC()
	if err := f.repo.CreateTurn(context.Background(), &models.Turn{
		ID: "turn-idle-move", TaskSessionID: f.session.ID, TaskID: f.task.ID, StartedAt: now, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func requireMoveRefused(t *testing.T, err error, want string) {
	t.Helper()
	reason, ok := models.TaskMovePreconditionReason(err)
	if !ok {
		t.Fatalf("move error = %v, want precondition failure %q", err, want)
	}
	if reason != want {
		t.Fatalf("precondition reason = %q, want %q", reason, want)
	}
}

func TestGuardedMoveSucceedsWhenTaskIsIdle(t *testing.T) {
	f := newIdleMoveFixture(t)
	expected := f.snapshot()
	if err := f.move(t, &expected); err != nil {
		t.Fatalf("idle guarded move: %v", err)
	}
	f.requireStep(t, idleMoveTargetStep)
}

func TestGuardedMoveRefusedWhenTurnStartsAfterIdleSnapshot(t *testing.T) {
	f := newIdleMoveFixture(t)
	expected := f.snapshot()
	f.openTurn(t)
	requireMoveRefused(t, f.move(t, &expected), models.TaskMovePreconditionTurnActive)
	f.requireStep(t, idleMoveSourceStep)
}

func TestGuardedMoveRefusedWhenSessionRunning(t *testing.T) {
	f := newIdleMoveFixture(t)
	expected := f.snapshot()
	if err := f.repo.UpdateTaskSessionState(context.Background(), f.session.ID, models.TaskSessionStateRunning, ""); err != nil {
		t.Fatal(err)
	}
	requireMoveRefused(t, f.move(t, &expected), models.TaskMovePreconditionTurnActive)
	f.requireStep(t, idleMoveSourceStep)
}

func TestGuardedMoveRefusedWhenQueueClaimedAfterIdleSnapshot(t *testing.T) {
	f := newIdleMoveFixture(t)
	expected := f.snapshot()
	if _, err := f.repo.db.Exec(f.repo.db.Rebind(`
		INSERT INTO queue_dispatch_claims (entry_id, session_id, attempt_id, message_json, created_at)
		VALUES (?, ?, ?, ?, ?)
	`), "entry-idle-move", f.session.ID, "attempt-idle-move", "{}", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	requireMoveRefused(t, f.move(t, &expected), models.TaskMovePreconditionQueueNonEmpty)
	f.requireStep(t, idleMoveSourceStep)
}

func TestGuardedMoveRefusedWhenQueueHasPendingMessage(t *testing.T) {
	f := newIdleMoveFixture(t)
	expected := f.snapshot()
	queueRepo, err := messagequeue.NewSQLiteRepository(f.repo.db, f.repo.ro)
	if err != nil {
		t.Fatal(err)
	}
	if err := queueRepo.Insert(context.Background(), &messagequeue.QueuedMessage{
		ID: "queued-idle-move", SessionID: f.session.ID, TaskID: f.task.ID, Content: "next", QueuedAt: time.Now().UTC(),
	}, 10); err != nil {
		t.Fatal(err)
	}
	requireMoveRefused(t, f.move(t, &expected), models.TaskMovePreconditionQueueNonEmpty)
	f.requireStep(t, idleMoveSourceStep)
}

func TestGuardedMoveRefusedWhenQueueIncarnationChanged(t *testing.T) {
	f := newIdleMoveFixture(t)
	expected := f.snapshot()
	expected.QueueIncarnation = "incarnation-before-relaunch"
	requireMoveRefused(t, f.move(t, &expected), models.TaskMovePreconditionQueueNonEmpty)
	f.requireStep(t, idleMoveSourceStep)
}

func TestGuardedMoveRefusedWhenStepChanged(t *testing.T) {
	f := newIdleMoveFixture(t)
	expected := f.snapshot()
	expected.SourceStepID = idleMoveTargetStep
	requireMoveRefused(t, f.move(t, &expected), models.TaskMovePreconditionStepChanged)
	f.requireStep(t, idleMoveSourceStep)
}

func TestGuardedMoveRefusedWhenSessionNotPrimary(t *testing.T) {
	f := newIdleMoveFixture(t)
	expected := f.snapshot()
	expected.SessionID = "session-unknown"
	requireMoveRefused(t, f.move(t, &expected), models.TaskMovePreconditionSessionNotPrimary)
	f.requireStep(t, idleMoveSourceStep)
}

func TestUnguardedMoveIgnoresActiveTurn(t *testing.T) {
	f := newIdleMoveFixture(t)
	f.openTurn(t)
	if err := f.repo.UpdateTaskSessionState(context.Background(), f.session.ID, models.TaskSessionStateRunning, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.move(t, nil); err != nil {
		t.Fatalf("unguarded move: %v", err)
	}
	f.requireStep(t, idleMoveTargetStep)
}

func TestGuardedSameStepUpdateChecksPrecondition(t *testing.T) {
	f := newIdleMoveFixture(t)
	expected := f.snapshot()
	f.openTurn(t)
	ctx := models.WithTaskMoveIdlePrecondition(context.Background(), expected)
	updated := *f.task
	updated.Title = "Renamed while busy"
	requireMoveRefused(t, f.repo.UpdateTask(ctx, &updated), models.TaskMovePreconditionTurnActive)
}
