package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/kandev/kandev/internal/task/models"
	ws "github.com/kandev/kandev/pkg/websocket"
)

const moveConflictCodePreconditionFailed = "move_precondition_failed"

var movePreconditionMessages = map[string]string{
	models.TaskMovePreconditionStepChanged:       "Task is no longer on the expected step",
	models.TaskMovePreconditionSessionNotPrimary: "Session is not the task's primary session",
	models.TaskMovePreconditionTurnActive:        "A turn is running or starting for this session",
	models.TaskMovePreconditionQueueNonEmpty:     "Session has queued or claimed input",
}

func movePreconditionMessage(reason string) string {
	if message, ok := movePreconditionMessages[reason]; ok {
		return message
	}
	return "Task move precondition failed"
}

// validateMoveExpectedIdle returns a client-facing validation message for an
// incomplete expected_idle object.
func validateMoveExpectedIdle(expected *models.TaskMoveIdlePrecondition) (string, bool) {
	if expected == nil {
		return "", true
	}
	if err := expected.Validate(); err != nil {
		return err.Error(), false
	}
	return "", true
}

func writeMovePreconditionHTTPError(c *gin.Context, err error) bool {
	reason, ok := models.TaskMovePreconditionReason(err)
	if !ok {
		return false
	}
	c.JSON(http.StatusConflict, gin.H{
		"error":  movePreconditionMessage(reason),
		"code":   moveConflictCodePreconditionFailed,
		"reason": reason,
	})
	return true
}

func movePreconditionWSError(msg *ws.Message, reason string) (*ws.Message, error) {
	return ws.NewError(msg.ID, msg.Action, ws.ErrorCodeConflict, movePreconditionMessage(reason), map[string]interface{}{
		errorDetailKeyErrorCode: moveConflictCodePreconditionFailed,
		"reason":                reason,
	})
}
