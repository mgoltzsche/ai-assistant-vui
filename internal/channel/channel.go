package channel

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-audio/wav"
	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"github.com/mgoltzsche/ai-assistant-vui/internal/pubsub"
	"github.com/mgoltzsche/ai-assistant-vui/internal/tools/mcp"
	"github.com/mgoltzsche/ai-assistant-vui/internal/vui"
	"github.com/mgoltzsche/ai-assistant-vui/pkg/config"
)

type Event = model.Event
type AudioMessage = model.AudioMessage
type Subscriber = pubsub.Subscriber[Event]
type Publisher = pubsub.Publisher[AudioMessage]

type Channel struct {
	input  chan<- AudioMessage
	output *pubsub.PubSub[Event]
	cancel context.CancelFunc
}

func newChannel(ctx context.Context, cfg config.Configuration, mcpServers mcp.Servers, client *http.Client) (*Channel, error) {
	ctx, cancel := context.WithCancel(ctx)
	input := make(chan AudioMessage, 5)
	c := &Channel{
		input:  input,
		output: pubsub.New[Event](),
		cancel: cancel,
	}

	output, conversation, err := vui.AudioPipeline(ctx, cfg, mcpServers, input)
	if err != nil {
		return nil, fmt.Errorf("start conversation: %w", err)
	}

	go func() {
		defer cancel()
		defer c.output.Stop()

		publishPaced(output, c.publishEvent, func(m Event) bool {
			return m.RequestNum >= conversation.RequestCounter()
		})
	}()

	return c, nil
}

// publishEvent forwards an event to the subscribers, logging assistant
// notifications such as the interrupt acknowledgement.
func (c *Channel) publishEvent(m Event) {
	if m.UserOnly && m.Role == model.RoleAssistant && m.Text != "" {
		slog.Info(fmt.Sprintf("assistant: %s", m.Text))
	}
	c.output.Publish(m)
}

// publishPaced forwards the events of output to publish, pacing the publishing
// of audio events 1:1 against real playback time so downstream clients only
// buffer what is about to be played and outdated audio can be dropped early
// via isCurrent.
//
// Priority events (resume signals, user echoes and notifications such as the
// interrupt acknowledgement) are never held back by that pacing: while waiting
// for the playback time of the current sentence to elapse the output keeps
// being drained and priority events are published immediately. Regular events
// read during that wait are queued and processed in order when their pacing
// slots come due, so the pacing of regular speech stays intact while priority
// events never queue behind already-arrived speech.
func publishPaced(output <-chan Event, publish func(Event), isCurrent func(Event) bool) {
	var queue []Event
	next := func() (Event, bool) {
		if len(queue) > 0 {
			m := queue[0]
			queue = queue[1:]
			return m, true
		}
		m, ok := <-output
		return m, ok
	}

	for {
		m, ok := next()
		if !ok {
			return
		}

		if m.Signal == model.SignalResumed {
			// Publish unpaced so resuming isn't delayed by the current
			// sentence's pacing.
			publish(m)
			continue
		}

		if !isCurrent(m) {
			continue
		}

		var duration time.Duration
		if len(m.WaveData) > 0 {
			var err error
			duration, err = audioDuration(m.WaveData)
			if err != nil {
				slog.Error(fmt.Sprintf("read audio output duration: %s", err))
				continue
			}
		}

		if m.UserOnly || m.Role != model.RoleAssistant || len(m.Text) > 0 {
			publish(m)
			if !pace(output, &queue, duration, publish) {
				return
			}
		}
	}
}

// pace waits until d has elapsed, keeping output drained: priority events are
// published immediately, cutting in ahead of the in-flight speech, while
// regular events read while waiting are appended to queue so the caller
// processes them in order once their pacing slots are due. Reports whether
// output is still open.
func pace(output <-chan Event, queue *[]Event, d time.Duration, publish func(Event)) bool {
	deadline := time.Now().Add(d)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return true
		}

		timer := time.NewTimer(remaining)
		select {
		case <-timer.C:
			return true
		case m, ok := <-output:
			timer.Stop()
			if !ok {
				return false
			}
			if isPriority(m) {
				publish(m)
			} else {
				*queue = append(*queue, m)
			}
		}
	}
}

// isPriority reports whether an event must not be held back by the pacing of
// in-flight assistant speech: control signals, user echoes and notifications
// such as the interrupt acknowledgement are delivered as soon as they arrive.
func isPriority(m Event) bool {
	return m.Signal != "" || m.UserOnly || m.Role != model.RoleAssistant
}

func (c *Channel) Stop() {
	c.cancel()
	c.output.Stop()
	close(c.input)
}

func (c *Channel) Publish(msg AudioMessage) {
	c.input <- msg
}

func (c *Channel) Subscribe(ctx context.Context) pubsub.Subscription[Event] {
	return c.output.Subscribe(ctx)
}

func audioDuration(wave []byte) (time.Duration, error) {
	decoder := wav.NewDecoder(bytes.NewReader(wave))
	decoder.ReadInfo()
	if err := decoder.Err(); err != nil {
		return 0, fmt.Errorf("read wave file headers: %w", err)
	}

	audioDuration, err := decoder.Duration()
	if err != nil {
		return 0, fmt.Errorf("get audio duration from wave headers: %w", err)
	}

	return audioDuration, err
}
