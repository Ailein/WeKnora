package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func failedStream(message string) mockResponse {
	return mockResponse{chunks: []types.StreamResponse{
		{ResponseType: types.ResponseTypeError, Content: message, Done: true},
	}}
}

func answerStream(content string) mockResponse {
	return mockResponse{chunks: []types.StreamResponse{
		{ResponseType: types.ResponseTypeAnswer, Content: content},
		{ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "stop"},
	}}
}

func TestFailoverModelTakesOverWhenPrimaryFails(t *testing.T) {
	for _, tc := range []struct {
		name         string
		primary      []mockResponse
		primaryCalls int
	}{
		// Not worth retrying: the primary gets no second request.
		{"non-transient error", []mockResponse{failedStream("401 Unauthorized: token expired")}, 1},
		// A limit or exhausted quota rarely clears within a turn.
		{"rate limit", []mockResponse{failedStream("429 Too Many Requests: usage limit reached")}, 1},
		// Anything else transient gets one quick second try first.
		{"server error", []mockResponse{failedStream("upstream 503"), failedStream("upstream 503")}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary := &mockChat{responses: tc.primary}
			failover := &mockChat{responses: []mockResponse{answerStream("answer from the failover model")}}
			engine := newTestEngine(t, primary)
			engine.SetFailoverChatModel(failover)

			messages := emptyMessages()
			resp, err := engine.callLLMWithRetry(
				context.Background(), &messages, emptyTools(), &types.AgentState{}, "question", 0, "session",
			)
			require.NoError(t, err)
			require.Equal(t, "answer from the failover model", resp.Content)
			require.Equal(t, tc.primaryCalls, primary.callCount)
			require.Equal(t, 1, failover.callCount)
			require.Same(t, failover, engine.chatModel, "the rest of the turn stays on the failover model")
		})
	}
}

func TestFailoverReplacesThePrimarysDraft(t *testing.T) {
	primary := &mockChat{responses: []mockResponse{{chunks: []types.StreamResponse{
		{ResponseType: types.ResponseTypeAnswer, Content: "a partial dra"},
		{ResponseType: types.ResponseTypeError, Content: "401 Unauthorized", Done: true},
	}}}}
	failover := &mockChat{responses: []mockResponse{answerStream("the full answer")}}
	engine := newTestEngine(t, primary)
	engine.SetFailoverChatModel(failover)
	recorder := &truncationRecorder{}
	recorder.attach(engine.eventBus)

	messages := emptyMessages()
	_, err := engine.callLLMWithRetry(
		context.Background(), &messages, emptyTools(), &types.AgentState{}, "question", 0, "session",
	)
	require.NoError(t, err)
	rendered := ""
	for _, data := range recorder.snapshot() {
		if data.Replace {
			rendered = ""
		}
		rendered += data.Content
	}
	require.Equal(t, "the full answer", rendered)
}

func TestFailoverIsUsedOnce(t *testing.T) {
	primary := &mockChat{responses: []mockResponse{failedStream("401 Unauthorized")}}
	failover := &mockChat{responses: []mockResponse{failedStream("403 Forbidden")}}
	engine := newTestEngine(t, primary)
	engine.SetFailoverChatModel(failover)

	messages := emptyMessages()
	_, err := engine.callLLMWithRetry(
		context.Background(), &messages, emptyTools(), &types.AgentState{}, "question", 0, "session",
	)
	require.Error(t, err)
	require.Equal(t, 1, primary.callCount)
	require.Equal(t, 1, failover.callCount)
	require.Nil(t, engine.failoverChatModel)
}

func TestNoFailoverForAStoppedTurn(t *testing.T) {
	primary := &mockChat{responses: []mockResponse{failedStream("context canceled")}}
	failover := &mockChat{responses: []mockResponse{answerStream("unused")}}
	engine := newTestEngine(t, primary)
	engine.SetFailoverChatModel(failover)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	messages := emptyMessages()
	_, err := engine.callLLMWithRetry(ctx, &messages, emptyTools(), &types.AgentState{}, "question", 0, "session")
	require.Error(t, err)
	require.Zero(t, failover.callCount, "a stopped turn fails the same way on any model")
}

// A workspace model route that ran out of backups has spent its retries. The
// engine must not read that as the provider refusing the forced tool choice:
// it would send the turn again, and free to answer without looking anything up.
func TestFinishedRouteIsNotRetriedWithoutForcedToolChoice(t *testing.T) {
	routed := func() mockResponse {
		return mockResponse{chunks: []types.StreamResponse{{
			ResponseType: types.ResponseTypeError, Content: types.StreamEndedEarlyError, Done: true, NoReplay: true,
		}}}
	}
	run := func(engine *AgentEngine) (*types.ChatResponse, error) {
		engine.config.ForceToolFirstRound = true
		messages := emptyMessages()
		return engine.callLLMWithRetry(
			context.Background(), &messages, emptyTools(), &types.AgentState{}, "question", 0, "session",
		)
	}

	primary := &mockChat{responses: []mockResponse{routed(), answerStream("from memory")}}
	engine := newTestEngine(t, primary)
	_, err := run(engine)
	require.ErrorIs(t, err, errRoutedStream)
	require.Equal(t, 1, primary.callCount)

	// The agent's own failover model still gets its turn.
	primary = &mockChat{responses: []mockResponse{routed()}}
	failover := &mockChat{responses: []mockResponse{answerStream("answer from the failover model")}}
	engine = newTestEngine(t, primary)
	engine.SetFailoverChatModel(failover)
	resp, err := run(engine)
	require.NoError(t, err)
	require.Equal(t, "answer from the failover model", resp.Content)
	require.Equal(t, 1, primary.callCount)
	require.False(t, engine.forcedToolChoiceOff)
}

func TestPrimaryRetriesBeforeFailover(t *testing.T) {
	require.Zero(t, primaryRetriesBeforeFailover(errors.New("LLM stream stalled: no output for 2m0s")))
	require.Zero(t, primaryRetriesBeforeFailover(errors.New("LLM stream error: 429 Too Many Requests")))
	require.Zero(t, primaryRetriesBeforeFailover(errors.New("You exceeded your current quota")))
	require.Equal(t, 1, primaryRetriesBeforeFailover(errors.New("LLM stream error: upstream 503")))
	require.False(t, isRateLimitError(errors.New("max_tokens 14290 exceeds the limit")))
}
