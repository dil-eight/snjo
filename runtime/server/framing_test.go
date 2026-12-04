package server

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func newChan(in string, max int) (ch interface {
	Send([]byte) error
	Recv() ([]byte, error)
}, out *bytes.Buffer) {
	out = &bytes.Buffer{}
	return CappedLine(max)(strings.NewReader(in), nopWriteCloser{out}), out
}

func TestRecvReadsOneLinePerMessage(t *testing.T) {
	ch, _ := newChan("{\"a\":1}\n{\"b\":2}\n", 1024)
	for _, want := range []string{`{"a":1}`, `{"b":2}`} {
		got, err := ch.Recv()
		if err != nil || string(got) != want {
			t.Fatalf("Recv = %q, %v; want %q", got, err, want)
		}
	}
	if _, err := ch.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected EOF, got %v", err)
	}
}

func TestRecvAcceptsFinalLineWithoutNewline(t *testing.T) {
	ch, _ := newChan("{\"a\":1}", 1024)
	got, err := ch.Recv()
	if err != nil || string(got) != `{"a":1}` {
		t.Fatalf("Recv = %q, %v", got, err)
	}
}

func TestRecvRejectsOversizedLine(t *testing.T) {
	ch, _ := newChan(strings.Repeat("x", 200)+"\n", 100)
	_, err := ch.Recv()
	if !errors.Is(err, ErrLineTooLong) {
		t.Fatalf("err = %v, want ErrLineTooLong", err)
	}
}

func TestRecvAcceptsLineExactlyAtLimit(t *testing.T) {
	ch, _ := newChan(strings.Repeat("x", 100)+"\n", 100)
	got, err := ch.Recv()
	if err != nil || len(got) != 100 {
		t.Fatalf("Recv len=%d err=%v", len(got), err)
	}
}

func TestSendAppendsNewlineAndRejectsEmbeddedNewline(t *testing.T) {
	ch, out := newChan("", 1024)
	if err := ch.Send([]byte(`{"ok":true}`)); err != nil {
		t.Fatal(err)
	}
	if out.String() != "{\"ok\":true}\n" {
		t.Fatalf("wrote %q", out.String())
	}
	if err := ch.Send([]byte("a\nb")); err == nil {
		t.Fatal("embedded newline must be rejected")
	}
}
