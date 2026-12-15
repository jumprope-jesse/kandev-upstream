package service

import (
	"context"
	"testing"
	"time"

	"github.com/kandev/kandev/internal/task/models"
	v1 "github.com/kandev/kandev/pkg/api/v1"
)

// staleSubagentActivityProvider reports a sub-agent count that outlived its
// turn: the session is durably idle but the in-memory estimate is non-zero.
type staleSubagentActivityProvider struct{}

func (staleSubagentActivityProvider) ForegroundActivity(string) v1.ForegroundActivity {
	return v1.ForegroundActivityBackground
}

func (staleSubagentActivityProvider) ActiveSubagentCount(string) int { return 2 }

func TestGuardedMoveIgnoresStaleSubagentCount(t *testing.T) {
	svc, _, repo := createTestService(t)
	svc.SetForegroundActivityProvider(staleSubagentActivityProvider{})
	ctx := context.Background()
	_ = repo.CreateWorkspace(ctx, &models.Workspace{ID: "ws-1", Name: "Workspace"})
	_ = repo.CreateWorkflow(ctx, &models.Workflow{ID: "wf-123", WorkspaceID: "ws-1", Name: "Workflow"})
	task := &models.Task{ID: "task-stale-subagent", WorkspaceID: "ws-1", WorkflowID: "wf-123", WorkflowStepID: "step-todo", Title: "Idle", State: v1.TaskStateTODO, Priority: "medium"}
	if err := repo.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	session := &models.TaskSession{ID: "session-stale-subagent", TaskID: task.ID, State: models.TaskSessionStateWaitingForInput, IsPrimary: true, StartedAt: now, UpdatedAt: now}
	if err := repo.CreateTaskSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetSessionPrimary(ctx, session.ID); err != nil {
		t.Fatal(err)
	}

	_, err := svc.MoveTaskWithOptions(ctx, task.ID, "wf-123", "step-done", 0, MoveTaskOptions{
		ExpectedIdle: &models.TaskMoveIdlePrecondition{SessionID: session.ID, SourceStepID: "step-todo"},
	})
	if err != nil {
		t.Fatalf("guarded move with stale sub-agent count: %v", err)
	}
	stored, err := repo.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.WorkflowStepID != "step-done" {
		t.Fatalf("task step = %q, want step-done", stored.WorkflowStepID)
	}
}
