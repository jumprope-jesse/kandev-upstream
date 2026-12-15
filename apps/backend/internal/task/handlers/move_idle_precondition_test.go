package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/kandev/kandev/internal/task/models"
	"github.com/kandev/kandev/internal/task/repository/completion"
	"github.com/kandev/kandev/internal/task/service"
	wfmodels "github.com/kandev/kandev/internal/workflow/models"
	v1 "github.com/kandev/kandev/pkg/api/v1"
	ws "github.com/kandev/kandev/pkg/websocket"
)

func TestHandleSelectedMoveError_PreconditionFailed409(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	err := fmt.Errorf("move: %w", models.NewTaskMovePreconditionError(models.TaskMovePreconditionTurnActive))

	handleSelectedMoveError(c, newTestLogger(t), err)

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	var body struct {
		Error  string `json:"error"`
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	if decodeErr := json.Unmarshal(rec.Body.Bytes(), &body); decodeErr != nil {
		t.Fatalf("decode: %v", decodeErr)
	}
	if body.Code != moveConflictCodePreconditionFailed || body.Reason != models.TaskMovePreconditionTurnActive || body.Error == "" {
		t.Fatalf("body = %+v, want precondition conflict with turn_active", body)
	}
}

type preconditionMoveRepo struct{ *refusalMoveRepo }

func (r *preconditionMoveRepo) refuse(ctx context.Context) error {
	if _, ok := models.TaskMoveIdlePreconditionFromContext(ctx); !ok {
		return fmt.Errorf("expected_idle precondition did not reach the repository")
	}
	return models.NewTaskMovePreconditionError(models.TaskMovePreconditionQueueNonEmpty)
}

func (r *preconditionMoveRepo) UpdateTaskWithWorkflowStepAdmission(
	ctx context.Context, _ *models.Task, _, _ string, _ int,
) (bool, error) {
	return false, r.refuse(ctx)
}

func (r *preconditionMoveRepo) UpdateTaskWithWorkflowStepAdmissionAndState(
	ctx context.Context, _ *models.Task, _, _ string, _ int, _ *v1.TaskState, _ bool, _ string,
) (bool, error) {
	return false, r.refuse(ctx)
}

func (r *preconditionMoveRepo) UpdateTaskWithWorkflowStepAdmissionAndStateWithCompletionAdmission(
	ctx context.Context, _ *models.Task, _, _ string, _ int, _ *v1.TaskState, _ bool, _ string, _ *completion.Admission,
) (bool, error) {
	return false, r.refuse(ctx)
}

func newPreconditionMoveHandlers(t *testing.T, task *models.Task) *TaskHandlers {
	t.Helper()
	log := newTestLogger(t)
	repo := &moveTaskConflictRepo{task: task}
	refuser := &preconditionMoveRepo{refusalMoveRepo: &refusalMoveRepo{moveTaskConflictRepo: repo}}
	svc := service.NewService(service.Repos{Workspaces: repo, Tasks: refuser, TaskRepos: repo, Workflows: repo, Messages: repo, Turns: repo, Sessions: repo, GitSnapshots: repo, RepoEntities: repo, Executors: repo, Environments: repo, TaskEnvironments: repo, Reviews: repo}, nil, log, service.RepositoryDiscoveryConfig{})
	svc.SetWorkflowStepGetter(&reorderHandlerStepGetter{steps: map[string]*wfmodels.WorkflowStep{
		"review": {ID: "review", WorkflowID: "wf-1", Name: "Review"},
	}})
	return &TaskHandlers{service: svc, logger: log}
}

func TestWSMoveTask_ExpectedIdleRefusalReturnsConflictDetails(t *testing.T) {
	task := &models.Task{ID: "ws-idle-move", WorkspaceID: "ws-1", WorkflowID: "wf-1", WorkflowStepID: "work", State: v1.TaskStateTODO}
	h := newPreconditionMoveHandlers(t, task)
	request, err := ws.NewRequest("move-idle", ws.ActionTaskMove, map[string]any{
		"id": task.ID, "workflow_id": "wf-1", "workflow_step_id": "review",
		"expected_idle": map[string]any{"session_id": "session-1", "source_step_id": "work", "queue_incarnation": "inc-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	response, err := h.wsMoveTask(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	payload := wsWorkflowError(t, response)
	if payload.Code != ws.ErrorCodeConflict {
		t.Fatalf("code=%s, want conflict: %+v", payload.Code, payload)
	}
	if payload.Details["error_code"] != moveConflictCodePreconditionFailed ||
		payload.Details["reason"] != models.TaskMovePreconditionQueueNonEmpty {
		t.Fatalf("details=%+v, want move_precondition_failed/queue_nonempty", payload.Details)
	}
}

func TestWSMoveTask_ExpectedIdleStaleStepRefusedBeforeWrite(t *testing.T) {
	task := &models.Task{ID: "ws-idle-stale", WorkspaceID: "ws-1", WorkflowID: "wf-1", WorkflowStepID: "work", State: v1.TaskStateTODO}
	h := newPreconditionMoveHandlers(t, task)
	request, err := ws.NewRequest("move-idle-stale", ws.ActionTaskMove, map[string]any{
		"id": task.ID, "workflow_id": "wf-1", "workflow_step_id": "review",
		"expected_idle": map[string]any{"session_id": "session-1", "source_step_id": "backlog"},
	})
	if err != nil {
		t.Fatal(err)
	}
	response, err := h.wsMoveTask(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	payload := wsWorkflowError(t, response)
	if payload.Code != ws.ErrorCodeConflict || payload.Details["reason"] != models.TaskMovePreconditionStepChanged {
		t.Fatalf("payload=%+v, want step_changed conflict", payload)
	}
}

func TestWSMoveTask_ExpectedIdleRequiresSessionAndStep(t *testing.T) {
	task := &models.Task{ID: "ws-idle-invalid", WorkspaceID: "ws-1", WorkflowID: "wf-1", WorkflowStepID: "work", State: v1.TaskStateTODO}
	h := newPreconditionMoveHandlers(t, task)
	request, err := ws.NewRequest("move-idle-invalid", ws.ActionTaskMove, map[string]any{
		"id": task.ID, "workflow_id": "wf-1", "workflow_step_id": "review",
		"expected_idle": map[string]any{"source_step_id": "work"},
	})
	if err != nil {
		t.Fatal(err)
	}
	response, err := h.wsMoveTask(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if payload := wsWorkflowError(t, response); payload.Code != ws.ErrorCodeValidation {
		t.Fatalf("code=%s, want validation: %+v", payload.Code, payload)
	}
}
