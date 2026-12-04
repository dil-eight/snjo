package server

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/creachadair/jrpc2/channel"
)

// ErrLineTooLong is returned when an incoming message exceeds the configured limit.
// The connection cannot be resynchronised after it, so the caller should close it.
var ErrLineTooLong = errors.New("message exceeds the maximum line length")

// DefaultMaxLine is the default cap on one incoming message: 1 MiB.
const DefaultMaxLine = 1 << 20

// CappedLine returns a newline-delimited framing (one JSON object per line)
// that refuses incoming messages longer than max bytes. jrpc2's own
// channel.Line has no such limit.
func CappedLine(max int) channel.Framing {
	return func(r io.Reader, wc io.WriteCloser) channel.Channel {
		return &capped{max: max, wc: wc, r: bufio.NewReaderSize(r, 64<<10)}
	}
}

type capped struct {
	max int
	wc  io.WriteCloser
	r   *bufio.Reader

	sendMu sync.Mutex
}

// Send writes msg followed by a newline. A message containing a newline is rejected.
func (c *capped) Send(msg []byte) error {
	if bytes.IndexByte(msg, '\n') >= 0 {
		return errors.New("message contains a newline")
	}
	out := make([]byte, 0, len(msg)+1)
	out = append(append(out, msg...), '\n')
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	_, err := c.wc.Write(out)
	return err
}

// Recv reads one line, without its newline.
func (c *capped) Recv() ([]byte, error) {
	var buf bytes.Buffer
	for {
		chunk, err := c.r.ReadSlice('\n')
		if buf.Len()+len(chunk) > c.max+1 { // +1 allows the terminating newline
			return nil, fmt.Errorf("%w (limit %d bytes)", ErrLineTooLong, c.max)
		}
		buf.Write(chunk)
		switch {
		case err == nil:
			line := buf.Bytes()
			return line[:len(line)-1], nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue // the line continues in the next chunk
		case errors.Is(err, io.EOF) && buf.Len() > 0:
			return buf.Bytes(), nil // final message without a trailing newline
		default:
			return nil, err
		}
	}
}

// Close closes the write side.
func (c *capped) Close() error { return c.wc.Close() }
