package channel

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/soundgen"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testSpeechDur = 400 * time.Millisecond

type stampedEvent struct {
	event Event
	at    time.Time
}

func startPublisher(output <-chan Event, isCurrent func(Event) bool) <-chan stampedEvent {
	published := make(chan stampedEvent, 16)
	go func() {
		defer close(published)
		publishPaced(output, func(m Event) {
			published <- stampedEvent{event: m, at: time.Now()}
		}, isCurrent, func() {})
	}()
	return published
}

func introCompleteEvent(requestNum int64) Event {
	return Event{
		Role: model.RoleAssistant,
		AudioMessage: model.AudioMessage{
			Message: model.Message{Signal: model.SignalIntroComplete, RequestNum: requestNum},
		},
	}
}

func speechEvent(t *testing.T, requestNum int64, text string) Event {
	t.Helper()
	wav, err := soundgen.GenerateSound(16000, 440, testSpeechDur)
	require.NoError(t, err)
	return Event{
		Role: model.RoleAssistant,
		AudioMessage: model.AudioMessage{
			Message:  model.Message{RequestNum: requestNum, Text: text},
			WaveData: wav,
		},
	}
}

func notificationEvent(requestNum int64) Event {
	return Event{
		Role: model.RoleAssistant,
		AudioMessage: model.AudioMessage{
			Message: model.Message{RequestNum: requestNum, Text: "(acknowledged)", UserOnly: true},
		},
	}
}

func resumeSignal(requestNum int64) Event {
	return Event{
		Role: model.RoleAssistant,
		AudioMessage: model.AudioMessage{
			Message: model.Message{Signal: model.SignalResumed, RequestNum: requestNum, UserOnly: true},
		},
	}
}

func TestResumeSignalCutsInAheadOfQueuedSpeech(t *testing.T) {
	output := make(chan Event)
	published := startPublisher(output, func(Event) bool { return true })
	defer close(output)

	// The assistant speaks a long sentence; the next sentence of the
	// response is already queued up behind it (TTS is faster than playback).
	output <- speechEvent(t, 1, "first sentence")
	first := <-published
	output <- speechEvent(t, 1, "second sentence")

	// The user interrupts but the interruption doesn't become a command:
	// the resume signal arrives while the first sentence is still being
	// paced, behind the already-arrived second sentence.
	output <- resumeSignal(1)

	select {
	case e := <-published:
		assert.Equal(t, model.SignalResumed, e.event.Signal, "the resume signal must overtake the queued sentence")
		assert.Less(t, e.at.Sub(first.at), testSpeechDur/2,
			"the resume signal must not wait for the in-flight sentence")
	case <-time.After(testSpeechDur):
		t.Fatal("the resume signal was not published while the sentence was being paced")
	}
}

func TestNotificationIsPublishedAheadOfInFlightSpeech(t *testing.T) {
	output := make(chan Event)
	published := startPublisher(output, func(Event) bool { return true })
	defer close(output)

	output <- speechEvent(t, 1, "a long sentence")
	first := <-published
	require.Equal(t, "a long sentence", first.event.Text)

	// The notification arrives while the sentence is still being paced.
	output <- notificationEvent(2)

	select {
	case n := <-published:
		assert.Equal(t, "(acknowledged)", n.event.Text)
		assert.Less(t, n.at.Sub(first.at), testSpeechDur/2,
			"the notification must not queue behind the in-flight sentence")
	case <-time.After(testSpeechDur):
		t.Fatal("the notification was not published before the sentence's pacing ended")
	}
}

func TestResumeSignalIsPublishedAheadOfInFlightSpeech(t *testing.T) {
	output := make(chan Event)
	published := startPublisher(output, func(Event) bool { return true })
	defer close(output)

	output <- speechEvent(t, 1, "a long sentence")
	first := <-published

	output <- Event{
		Role: model.RoleAssistant,
		AudioMessage: model.AudioMessage{
			Message: model.Message{Signal: model.SignalResumed, RequestNum: 1, UserOnly: true},
		},
	}

	select {
	case r := <-published:
		assert.Equal(t, model.SignalResumed, r.event.Signal)
		assert.Less(t, r.at.Sub(first.at), testSpeechDur/2,
			"the resume signal must not queue behind the in-flight sentence")
	case <-time.After(testSpeechDur):
		t.Fatal("the resume signal was not published before the sentence's pacing ended")
	}
}

func TestSpeechIsNotPublishedAheadOfItsPlaybackSlot(t *testing.T) {
	output := make(chan Event)
	published := startPublisher(output, func(Event) bool { return true })
	defer close(output)

	output <- speechEvent(t, 1, "first sentence")
	first := <-published

	// The next sentence is delivered immediately but must still wait for the
	// playback time of the first one.
	output <- speechEvent(t, 1, "second sentence")

	select {
	case e := <-published:
		t.Fatalf("the next sentence was published early: %s", e.event.Text)
	case <-time.After(testSpeechDur * 3 / 4):
	}

	select {
	case e := <-published:
		assert.Equal(t, "second sentence", e.event.Text)
		assert.GreaterOrEqual(t, e.at.Sub(first.at), testSpeechDur*3/4,
			"publishing must stay paced 1:1 against playback time")
	case <-time.After(testSpeechDur):
		t.Fatal("the second sentence was not published after the first one's pacing ended")
	}
}

func TestEarlySpeechIsDroppedWhenOutdatedBeforeItsSlot(t *testing.T) {
	counter := &atomic.Int64{}
	counter.Store(1)

	output := make(chan Event)
	published := startPublisher(output, func(m Event) bool {
		return m.RequestNum >= counter.Load()
	})
	defer close(output)

	output <- speechEvent(t, 1, "first sentence")
	<-published

	output <- speechEvent(t, 1, "second sentence")
	// The user interrupts: request 1 becomes outdated before the buffered
	// second sentence reaches its playback slot.
	counter.Store(2)

	select {
	case e := <-published:
		t.Fatalf("the outdated sentence must be dropped but was published: %s", e.event.Text)
	case <-time.After(testSpeechDur + 200*time.Millisecond):
	}
}

func TestCloseDuringPacingStopsPublisher(t *testing.T) {
	output := make(chan Event)
	published := startPublisher(output, func(Event) bool { return true })

	output <- speechEvent(t, 1, "a long sentence")
	<-published

	close(output)

	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case _, open := <-published:
		require.False(t, open, "the publisher must stop when the output is closed")
	case <-timer.C:
		t.Fatal("the publisher did not stop when the output was closed")
	}
}

func TestIntroCompleteWaitsForTheIntroPlayback(t *testing.T) {
	output := make(chan Event)
	published := make(chan stampedEvent, 16)
	introDone := make(chan struct{})
	go func() {
		defer close(published)
		publishPaced(output, func(m Event) {
			published <- stampedEvent{event: m, at: time.Now()}
		}, func(Event) bool { return true }, func() { close(introDone) })
	}()
	defer close(output)

	output <- speechEvent(t, 1, "intro sentence")
	first := <-published

	// The intro-complete signal arrives while the intro's last sentence is
	// still being paced: unlike the resume signal it must not cut in, the
	// intro has not been spoken until that sentence's playback time is over.
	output <- introCompleteEvent(1)

	select {
	case e := <-published:
		t.Fatalf("the intro-complete signal was published early: %v", e.event.Signal)
	case <-time.After(testSpeechDur * 3 / 4):
	}

	select {
	case e := <-published:
		assert.Equal(t, model.SignalIntroComplete, e.event.Signal)
		assert.GreaterOrEqual(t, e.at.Sub(first.at), testSpeechDur*3/4,
			"the intro-complete signal must wait for the intro's playback time")
	case <-time.After(testSpeechDur):
		t.Fatal("the intro-complete signal was not published after the sentence's pacing ended")
	}

	select {
	case <-introDone:
	default:
		t.Fatal("the intro-complete callback must fire when the signal reaches its slot")
	}
}

func TestOutdatedIntroCompleteStillMarksIntroDone(t *testing.T) {
	counter := &atomic.Int64{}
	counter.Store(1)

	output := make(chan Event)
	published := make(chan stampedEvent, 16)
	introDone := make(chan struct{})
	go func() {
		defer close(published)
		publishPaced(output, func(m Event) {
			published <- stampedEvent{event: m, at: time.Now()}
		}, func(m Event) bool {
			return m.RequestNum >= counter.Load()
		}, func() { close(introDone) })
	}()
	defer close(output)

	output <- speechEvent(t, 1, "intro sentence")
	<-published

	// A request supersedes the intro before the signal reaches its slot.
	counter.Store(2)
	output <- introCompleteEvent(1)

	select {
	case <-introDone:
	case <-time.After(testSpeechDur + 200*time.Millisecond):
		t.Fatal("the intro must count as done even when the signal is dropped as outdated")
	}

	// The outdated signal must not be published to clients.
	select {
	case e := <-published:
		t.Fatalf("the outdated intro-complete signal must be dropped but was published: %v", e.event.Signal)
	case <-time.After(100 * time.Millisecond):
	}
}
