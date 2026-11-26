package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/Tencent/WeKnora/internal/common"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/chat"
)

// SetFailoverChatModel names the chat model that takes over this turn when the
// primary fails for good. Nil disables failover. The caller keeps the two
// models distinct; the engine does not compare them.
func (e *AgentEngine) SetFailoverChatModel(model chat.Chat) {
	e.failoverChatModel = model
}

// switchToFailoverModel hands the rest of the turn to the failover model once
// the primary has failed for good. It fires at most once per turn, and never
// for a stopped turn: a cancelled context fails the same way on any model.
// The conversation so far — tool calls and their results included — stays as
// it is, so the failover model continues the round instead of redoing it.
func (e *AgentEngine) switchToFailoverModel(ctx context.Context, round int, cause error) bool {
	if e.failoverChatModel == nil || cause == nil || ctx.Err() != nil {
		return false
	}
	failed := e.chatModel
	e.chatModel = e.failoverChatModel
	e.failoverChatModel = nil
	if e.compactor != nil {
		e.compactor.UseChatModel(e.chatModel)
	}
	// The primary may have spent the turn's one overflow compaction, or had the
	// forced first-round tool call switched off because its provider rejected
	// it. Neither says anything about the new provider.
	e.overflowRecovered = false
	e.forcedToolChoiceOff = false
	logger.Warnf(ctx, "[Agent][Round-%d] Chat model %s failed, continuing the turn on failover model %s: %v",
		round, chatModelLabel(failed), chatModelLabel(e.chatModel), cause)
	common.PipelineWarn(ctx, "Agent", "model_failover", map[string]interface{}{
		"round": round,
		"from":  chatModelLabel(failed),
		"to":    chatModelLabel(e.chatModel),
		"error": cause.Error(),
	})
	return true
}

func chatModelLabel(model chat.Chat) string {
	if model == nil {
		return "<none>"
	}
	return fmt.Sprintf("%s (%s)", model.GetModelName(), model.GetModelID())
}

// primaryRetriesBeforeFailover is how often a transient failure is retried on
// the primary model while a failover model is waiting. A stall has already
// cost a whole stall timeout, and a rate limit or exhausted quota rarely
// clears within one turn, so both switch at once; any other transient error
// gets one quick second try first.
func primaryRetriesBeforeFailover(err error) int {
	if isStallError(err) || isRateLimitError(err) {
		return 0
	}
	return 1
}

func isStallError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "stalled")
}

var rateLimitStatusPattern = regexp.MustCompile(`\b429\b`)

func isRateLimitError(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *api.HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode == http.StatusTooManyRequests
	}
	msg := strings.ToLower(err.Error())
	return rateLimitStatusPattern.MatchString(msg) ||
		strings.Contains(msg, "rate limit") || strings.Contains(msg, "rate_limit") ||
		strings.Contains(msg, "usage limit") || strings.Contains(msg, "usage_limit") ||
		strings.Contains(msg, "quota")
}
