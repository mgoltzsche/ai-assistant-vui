package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/mgoltzsche/ai-assistant-vui/internal/generated/api/chat"
	"google.golang.org/protobuf/proto"
)

const (
	reconnectDelayMin = time.Second
	reconnectDelayMax = 10 * time.Second
	writeTimeout      = 10 * time.Second
)

// wsClient maintains a reconnecting websocket connection that exchanges binary
// protobuf messages, mirroring ui/src/pbwebsocket.js.
type wsClient struct {
	url       string
	insecure  bool
	onMessage func(*chat.ServerMessage)

	mu      sync.Mutex
	conn    *websocket.Conn
	writeMu sync.Mutex
}

func newWSClient(url string, insecure bool, onMessage func(*chat.ServerMessage)) *wsClient {
	return &wsClient{url: url, insecure: insecure, onMessage: onMessage}
}

// run keeps the connection open, reconnecting with exponential backoff until
// the context is canceled.
func (c *wsClient) run(ctx context.Context) {
	delay := reconnectDelayMin
	for {
		err := c.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}

		slog.Warn("websocket connection closed, reconnecting", "err", err, "delay", delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if delay *= 2; delay > reconnectDelayMax {
			delay = reconnectDelayMax
		}
	}
}

func (c *wsClient) runOnce(ctx context.Context) error {
	dialOpts := &websocket.DialOptions{}
	if c.insecure {
		dialOpts.HTTPClient = &http.Client{Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // opt-in via --insecure for self-signed server certificates
		}}
	}

	slog.Info("connecting websocket", "url", c.url)
	conn, _, err := websocket.Dial(ctx, c.url, dialOpts)
	if err != nil {
		return fmt.Errorf("dial websocket: %w", err)
	}
	defer conn.CloseNow()

	c.setConn(conn)
	defer c.setConn(nil)
	slog.Info("websocket connected")

	conn.SetReadLimit(-1)
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return fmt.Errorf("read websocket message: %w", err)
		}

		msg := &chat.ServerMessage{}
		if err := proto.Unmarshal(data, msg); err != nil {
			// Log and keep reading instead of killing the connection on garbage.
			slog.Warn("failed to unmarshal websocket message", "err", err)
			continue
		}

		c.onMessage(msg)
	}
}

func (c *wsClient) setConn(conn *websocket.Conn) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.conn = conn
}

// Send marshals and writes a client message, dropping it with a warning when
// the connection is down, like the web UI does.
func (c *wsClient) Send(msg *chat.ClientMessage) {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()

	if conn == nil {
		slog.Warn("websocket is not connected, dropping message", "kind", msg.WhichKind().String())
		return
	}

	b, err := proto.Marshal(msg)
	if err != nil {
		slog.Error("failed to marshal websocket message", "err", err)
		return
	}

	// coder/websocket supports only one writer at a time.
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()

	if err := conn.Write(ctx, websocket.MessageBinary, b); err != nil {
		slog.Warn("failed to send websocket message", "err", err, "kind", msg.WhichKind().String())
	}
}

func interruptMessage() *chat.ClientMessage {
	msg := &chat.ClientMessage{}
	msg.SetInterrupt(&chat.Interrupt{})

	return msg
}

func resumeMessage() *chat.ClientMessage {
	msg := &chat.ClientMessage{}
	msg.SetResume(&chat.Resume{})

	return msg
}

// utteranceAudioMessage wraps a riff wave utterance and marks it as wake-word
// confirmed, so the server can skip its STT wake-word transcript match.
func utteranceAudioMessage(wav []byte) *chat.ClientMessage {
	u := &chat.Utterance{}
	u.SetAudio(wav)
	u.SetWakeWord(true)
	msg := &chat.ClientMessage{}
	msg.SetUtterance(u)

	return msg
}

func utteranceTextMessage(text string) *chat.ClientMessage {
	u := &chat.Utterance{}
	u.SetText(text)
	msg := &chat.ClientMessage{}
	msg.SetUtterance(u)

	return msg
}
