package im

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/Tencent/WeKnora/internal/event"
)

// A WhatsApp reply is collected by runQA from the answer events. Text an agent
// round streamed before calling a tool, and a draft the engine withdrew before
// retrying, are not part of the answer and must not open the reply.
func TestIMQADropsPreambleAndWithdrawnDrafts(t *testing.T) {
	answer := func(id, content string, done bool) event.Event {
		return event.Event{
			ID: id, Type: event.EventAgentFinalAnswer,
			Data: event.AgentFinalAnswerData{Content: content, Done: done},
		}
	}
	for _, tc := range []struct {
		name    string
		streams []bool
		events  []event.Event
		want    string
	}{
		{
			name:    "preamble before a tool call",
			streams: []bool{false},
			events: []event.Event{
				answer("answer-1", "Let me check that for you.", false),
				{Type: event.EventAgentToolCall, Data: event.AgentToolCallData{
					ToolCallID: "call-1", ToolName: "search_knowledge",
				}},
				answer("answer-2", "The nearest outlet is Kuchai Lama.", false),
				answer("answer-2", "", true),
				{Type: event.EventAgentComplete, Data: event.AgentCompleteData{
					FinalAnswer: "The nearest outlet is Kuchai Lama.",
				}},
			},
			want: "The nearest outlet is Kuchai Lama.",
		},
		{
			name:    "draft withdrawn before a retry",
			streams: []bool{false, true},
			events: []event.Event{
				answer("answer-1", "a partial dra", false),
				{ID: "answer-1", Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{Replace: true}},
				answer("answer-2", "the full answer", false),
				answer("answer-2", "", true),
				{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "the full answer"}},
			},
			want: "the full answer",
		},
	} {
		for _, stream := range tc.streams {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					result := startQAExitHandler(ctx, stream, true, func(ctx context.Context, bus *event.EventBus) error {
						for _, evt := range tc.events {
							if err := bus.Emit(ctx, evt); err != nil {
								return err
							}
						}
						return nil
					})
					checkQAExitResult(t, result, stream, false, tc.want)
				})
			})
		}
	}
}
