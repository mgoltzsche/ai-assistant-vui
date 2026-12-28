package chat

import (
	"context"
	"testing"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/soundgen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTextRequestIsAcknowledgedWithNotification(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan Message, 1)
	requester := &Requester{}

	completions, feedback := requester.AddUserRequestsToConversation(context.Background(), requests, conv)

	requests <- Message{Text: "hello"}
	close(requests)

	events := drainEvents(feedback)
	require.Len(t, events, 2, "the user echo followed by the notification")
	assert.Equal(t, model.RoleUser, string(events[0].Role))
	assert.Equal(t, "hello", events[0].Text)
	assert.Equal(t, model.RoleAssistant, string(events[1].Role))
	assert.Equal(t, "(acknowledged)", events[1].Text)
	assert.True(t, events[1].UserOnly)
	assert.NotEmpty(t, events[1].WaveData, "the notification sound should be attached")

	reqs := drainRequests(completions)
	require.Len(t, reqs, 1)
	assert.Equal(t, int64(2), reqs[0].RequestNum)
}

func TestAudioRequestIsAcknowledgedWithNotification(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan Message, 1)
	requester := &Requester{}

	completions, feedback := requester.AddUserRequestsToConversation(context.Background(), requests, conv)

	// The notification acknowledges a recognized command, i.e. an utterance
	// that made it through the wake-word filter - not the speech start.
	requests <- Message{WaveData: []byte("fake-wav")}
	close(requests)

	events := drainEvents(feedback)
	require.Len(t, events, 2, "the user echo followed by the notification")
	assert.Equal(t, model.RoleUser, string(events[0].Role))
	assert.Equal(t, []byte("fake-wav"), events[0].WaveData)
	assert.Equal(t, model.RoleAssistant, string(events[1].Role))
	assert.Equal(t, "(acknowledged)", events[1].Text)
	assert.NotEmpty(t, events[1].WaveData)

	reqs := drainRequests(completions)
	require.Len(t, reqs, 1)
	assert.Equal(t, int64(2), reqs[0].RequestNum)
}

func TestNotificationSoundIsSelectedByName(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan Message, 1)
	requester := &Requester{Notification: soundgen.Notification{Name: soundgen.SoundWoodTick}}

	completions, feedback := requester.AddUserRequestsToConversation(context.Background(), requests, conv)

	requests <- Message{Text: "hello"}
	close(requests)

	events := drainEvents(feedback)
	require.Len(t, events, 2)

	expected, err := soundgen.Notification{Name: soundgen.SoundWoodTick}.Generate()
	require.NoError(t, err)
	assert.Equal(t, expected, events[1].WaveData, "the configured sound should be generated")

	drainRequests(completions)
}

func TestNotificationVolumeIsApplied(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan Message, 1)
	requester := &Requester{Notification: soundgen.Notification{Name: soundgen.SoundSoftBlip, Volume: 0.5}}

	completions, feedback := requester.AddUserRequestsToConversation(context.Background(), requests, conv)

	requests <- Message{Text: "hello"}
	close(requests)

	events := drainEvents(feedback)
	require.Len(t, events, 2)

	full, err := soundgen.Notification{Name: soundgen.SoundSoftBlip}.Generate()
	require.NoError(t, err)
	assert.NotEmpty(t, events[1].WaveData)
	assert.NotEqual(t, full, events[1].WaveData, "the volume setting should change the generated sound")

	drainRequests(completions)
}

func TestNotificationSoundCanBeDisabled(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan Message, 1)
	requester := &Requester{Notification: soundgen.Notification{Name: soundgen.SoundNone}}

	completions, feedback := requester.AddUserRequestsToConversation(context.Background(), requests, conv)

	requests <- Message{Text: "hello"}
	close(requests)

	events := drainEvents(feedback)
	require.Len(t, events, 2, "the request is still acknowledged")
	assert.Equal(t, "(acknowledged)", events[1].Text)
	assert.Empty(t, events[1].WaveData, "a disabled notification sound doesn't play audio")

	drainRequests(completions)
}

func TestInterruptResumesWhenUtteranceIsNotACommand(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan Message, 2)
	requester := &Requester{}

	completions, feedback := requester.AddUserRequestsToConversation(context.Background(), requests, conv)

	requests <- Message{Message: model.Message{Signal: model.SignalInterrupt}}
	requests <- Message{Message: model.Message{Signal: model.SignalResumed}}
	close(requests)

	events := drainEvents(feedback)
	require.Len(t, events, 1, "the interrupted speech should be resumed")
	assert.Equal(t, model.SignalResumed, events[0].Signal)
	assert.Empty(t, drainRequests(completions))
	assert.Equal(t, int64(1), conv.RequestCounter())
}

func TestInterruptResumesOnMisfire(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan Message, 2)
	requester := &Requester{}

	completions, feedback := requester.AddUserRequestsToConversation(context.Background(), requests, conv)

	requests <- Message{Message: model.Message{Signal: model.SignalInterrupt}}
	requests <- Message{Message: model.Message{Signal: model.SignalMisfire}}
	close(requests)

	events := drainEvents(feedback)
	require.Len(t, events, 1, "a VAD misfire must resolve the interruption with a resume")
	assert.Equal(t, model.SignalResumed, events[0].Signal)
	assert.Empty(t, drainRequests(completions))
}

func TestResumedWithoutInterruptIsIgnored(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan Message, 1)
	requester := &Requester{}

	completions, feedback := requester.AddUserRequestsToConversation(context.Background(), requests, conv)

	requests <- Message{Message: model.Message{Signal: model.SignalResumed}}
	close(requests)

	assert.Empty(t, drainEvents(feedback), "nothing was interrupted, so no resume should be emitted")
	assert.Empty(t, drainRequests(completions))
}

func TestCommitCancelsPendingInterrupt(t *testing.T) {
	conv := model.NewConversation(1, 0, model.ToolResultLimits{})
	requests := make(chan Message, 3)
	requester := &Requester{}

	completions, feedback := requester.AddUserRequestsToConversation(context.Background(), requests, conv)

	requests <- Message{Message: model.Message{Signal: model.SignalInterrupt}}
	requests <- Message{Text: "hello"}
	// A late resume marker for the committed interruption must not resume.
	requests <- Message{Message: model.Message{Signal: model.SignalResumed}}
	close(requests)

	events := drainEvents(feedback)
	require.Len(t, events, 2, "the user echo followed by the notification, without a resume")
	assert.Equal(t, model.RoleUser, string(events[0].Role))
	assert.Equal(t, "(acknowledged)", events[1].Text)
	reqs := drainRequests(completions)
	require.Len(t, reqs, 1, "the committed request should still be passed on")
	assert.Equal(t, int64(2), reqs[0].RequestNum)
}

func drainEvents(ch <-chan Event) []Event {
	var events []Event
	for ev := range ch {
		events = append(events, ev)
	}
	return events
}

func drainRequests(ch <-chan ChatCompletionRequest) []ChatCompletionRequest {
	var reqs []ChatCompletionRequest
	for req := range ch {
		reqs = append(reqs, req)
	}
	return reqs
}
