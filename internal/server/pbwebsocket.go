package server

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/coder/websocket"
	"github.com/mgoltzsche/ai-assistant-vui/internal/channel"
	"github.com/mgoltzsche/ai-assistant-vui/internal/generated/api/chat"
	"github.com/mgoltzsche/ai-assistant-vui/internal/model"
	"google.golang.org/protobuf/proto"
)

func WebsocketHandler(c *channel.Channel) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		slog.Info("Accepting websocket connection")

		ws, err := websocket.Accept(w, req, nil)
		if err != nil {
			errMsg := fmt.Sprintf("accept websocket connection: %s", err)
			slog.Warn(errMsg)
			http.Error(w, errMsg, http.StatusBadRequest)
			return
		}
		defer ws.CloseNow()

		go func() {
			err := readWebsocketMessages(req.Context(), ws, c)
			if err != nil {
				slog.Error("failed to read websocket message", "err", err)
				return
			}
		}()

		err = streamAgentEvents(req.Context(), c, ws)
		if err != nil {
			slog.Warn("failed to send websocket message", "err", err)
		}
	})
}

func readWebsocketMessages(ctx context.Context, ws *websocket.Conn, out channel.Publisher) error {
	for {
		ws.SetReadLimit(-1)
		msgType, reader, err := ws.Reader(ctx)
		if err != nil {
			return fmt.Errorf("read websocket message: %w", err)
		}

		if msgType != websocket.MessageBinary {
			return fmt.Errorf("invalid message type %q received", msgType)
		}

		b, err := io.ReadAll(reader)
		if err != nil {
			return err
		}

		pbMsg := chat.ClientMessage{}
		if err := proto.Unmarshal(b, &pbMsg); err != nil {
			// Log and keep reading instead of killing the connection on garbage.
			slog.Warn("failed to unmarshal websocket message", "err", err)
			continue
		}

		switch pbMsg.WhichKind() {
		case chat.ClientMessage_Utterance_case:
			u := pbMsg.GetUtterance()
			slog.Debug("received utterance", "audio", len(u.GetAudio()), "text", u.GetText())
			out.Publish(model.AudioMessage{
				WaveData: u.GetAudio(),
				Message: model.Message{
					Text:     u.GetText(),
					WakeWord: u.GetWakeWord(),
				},
			})
		case chat.ClientMessage_Interrupt_case:
			out.Publish(model.AudioMessage{Message: model.Message{Signal: model.SignalInterrupt}})
		case chat.ClientMessage_Resume_case:
			// The VAD segment ended without an utterance: resolve the
			// interruption with a resume.
			out.Publish(model.AudioMessage{Message: model.Message{Signal: model.SignalMisfire}})
		default:
			// Unknown fields (e.g. a client sending a newer/other-direction
			// message) are dropped by protobuf and land here.
			slog.Debug("received empty/unknown message kind")
		}
	}
}

func streamAgentEvents(ctx context.Context, c *channel.Channel, ws *websocket.Conn) error {
	s := c.Subscribe(ctx)
	defer s.Stop()

	sendIntroComplete := func() error {
		return writeServerMessage(ctx, ws, func(m *chat.ServerMessage) { m.SetIntroComplete(&chat.IntroComplete{}) })
	}

	if c.IntroDone() {
		// The intro passed before this client subscribed (e.g. a page reload
		// after startup): tell it right away so it doesn't hold back
		// interruptions for an intro that already went by.
		if err := sendIntroComplete(); err != nil {
			return err
		}
	}

	for msg := range s.ResultChan() {
		if msg.Signal == model.SignalIntroComplete {
			// The intro has been spoken: clients may allow interruptions now.
			if err := sendIntroComplete(); err != nil {
				return err
			}
			continue
		}

		if msg.Signal == model.SignalResumed {
			// The interruption didn't become a command: the client continues
			// with its retained speech.
			if err := writeServerMessage(ctx, ws, func(m *chat.ServerMessage) { m.SetResume(&chat.Resume{}) }); err != nil {
				return err
			}
			continue
		}

		if msg.Role == model.RoleUser {
			// A new request was accepted: the client discards the speech it
			// had retained in case of a resume.
			if err := writeServerMessage(ctx, ws, func(m *chat.ServerMessage) { m.SetInterrupt(&chat.Interrupt{}) }); err != nil {
				return err
			}
		}

		u := &chat.Utterance{}
		switch msg.Role {
		case model.RoleUser:
			u.SetRole(chat.Role_ROLE_USER)
		case model.RoleAssistant:
			u.SetRole(chat.Role_ROLE_ASSISTANT)
		}
		if msg.Text != "" {
			u.SetText(msg.Text)
		}
		if len(msg.WaveData) > 0 {
			u.SetAudio(msg.WaveData)
		}

		if err := writeServerMessage(ctx, ws, func(m *chat.ServerMessage) { m.SetUtterance(u) }); err != nil {
			return err
		}
	}

	if ctx.Err() != nil {
		slog.Debug("request was cancelled")
	}

	return nil
}

func writeServerMessage(ctx context.Context, ws *websocket.Conn, set func(*chat.ServerMessage)) error {
	pbMsg := &chat.ServerMessage{}
	set(pbMsg)

	b, err := proto.Marshal(pbMsg)
	if err != nil {
		return err
	}

	return ws.Write(ctx, websocket.MessageBinary, b)
}

// sendSnapcastClientConfig pushes the snapserver connection details a native
// snapclient should connect to. Native clients use it to configure their local
// snapclient; the browser ignores the message.
//
// Hook for follow-up work: the snapserver URL source/config is not wired up
// yet, so there is no call site yet — only the message type is transported.
func sendSnapcastClientConfig(ctx context.Context, ws *websocket.Conn, serverURL, clientName string) error {
	cfg := &chat.SnapcastClientConfig{}
	cfg.SetServerUrl(serverURL)
	cfg.SetClientName(clientName)
	pbMsg := &chat.ServerMessage{}
	pbMsg.SetSnapcastClientConfig(cfg)

	b, err := proto.Marshal(pbMsg)
	if err != nil {
		return fmt.Errorf("marshal snapcast client config: %w", err)
	}

	return ws.Write(ctx, websocket.MessageBinary, b)
}
