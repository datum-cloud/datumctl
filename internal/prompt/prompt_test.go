package prompt

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestReadLine(t *testing.T) {
	for _, tt := range []struct {
		in, want string
		err      error
	}{
		{"yes\nmore\n", "yes\n", nil},
		{"y", "y", io.EOF},
		{"", "", io.EOF},
	} {
		if got, err := ReadLine(t.Context(), strings.NewReader(tt.in)); got != tt.want || err != tt.err {
			t.Errorf("ReadLine(%q) = %q, %v", tt.in, got, err)
		}
	}
}

// TestReadLineInterrupted uses a pipe nobody writes to, like a terminal where
// the person pressed ^C instead of answering.
func TestReadLineInterrupted(t *testing.T) {
	in, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(10*time.Millisecond, cancel)

	done := make(chan error, 1)
	go func() {
		_, err := ReadLine(ctx, in)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still waiting for an answer after the interrupt")
	}
}

func TestReadLineInterruptWinsOverAnswer(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if line, err := ReadLine(ctx, strings.NewReader("y\n")); line != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %q, %v", line, err)
	}
}
