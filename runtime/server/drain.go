package server

import (
	"bytes"
	"encoding/json"
	"io"
	"sync"

	"github.com/creachadair/jrpc2/channel"
)

// drain wraps a framing so that end-of-input does not cancel requests that were
// already accepted: Recv reports io.EOF only after every received request has
// been answered. The JSON-RPC library cancels pending work when its input ends,
// which would drop the replies of a client that sends its requests and closes stdin.
func drain(f channel.Framing) channel.Framing {
	return func(r io.Reader, w io.WriteCloser) channel.Channel {
		d := &drainChannel{Channel: f(r, w)}
		d.cond = sync.NewCond(&d.mu)
		return d
	}
}

type drainChannel struct {
	channel.Channel
	mu      sync.Mutex
	cond    *sync.Cond
	pending int
	closed  bool
}

func (d *drainChannel) Recv() ([]byte, error) {
	msg, err := d.Channel.Recv()
	d.mu.Lock()
	defer d.mu.Unlock()
	if err != nil {
		for d.pending > 0 && !d.closed {
			d.cond.Wait()
		}
		return msg, err
	}
	d.pending += countRequests(msg)
	return msg, nil
}

func (d *drainChannel) Send(msg []byte) error {
	err := d.Channel.Send(msg)
	d.mu.Lock()
	d.pending -= countResponses(msg)
	if d.pending < 0 {
		d.pending = 0
	}
	d.cond.Broadcast()
	d.mu.Unlock()
	return err
}

func (d *drainChannel) Close() error {
	d.mu.Lock()
	d.closed = true
	d.cond.Broadcast()
	d.mu.Unlock()
	return d.Channel.Close()
}

type envelope struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
}

// messages decodes a single message or a batch.
func messages(b []byte) []envelope {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && b[0] == '[' {
		var batch []envelope
		_ = json.Unmarshal(b, &batch)
		return batch
	}
	var one envelope
	if json.Unmarshal(b, &one) != nil {
		return nil
	}
	return []envelope{one}
}

func hasID(e envelope) bool { return len(e.ID) > 0 && string(e.ID) != "null" }

// countRequests counts the calls in a received message (notifications get no reply).
func countRequests(b []byte) (n int) {
	for _, e := range messages(b) {
		if e.Method != "" && hasID(e) {
			n++
		}
	}
	return n
}

// countResponses counts the replies in a sent message.
func countResponses(b []byte) (n int) {
	for _, e := range messages(b) {
		if e.Method == "" && hasID(e) {
			n++
		}
	}
	return n
}
