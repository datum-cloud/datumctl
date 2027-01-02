// Package prompt reads answers typed at a terminal prompt.
package prompt

import (
	"bufio"
	"context"
	"io"
)

// ReadLine reads one line from in, including its newline. It returns ctx's
// error as soon as ctx is canceled: ^C only cancels the command's context, and
// a plain read would keep waiting for Enter. Otherwise the results are
// bufio.Reader.ReadString's, so input that ends without a newline comes back
// with io.EOF.
//
// A canceled read is left behind holding in, so stop using in and return.
func ReadLine(ctx context.Context, in io.Reader) (string, error) {
	type result struct {
		line string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		line, err := bufio.NewReader(in).ReadString('\n')
		done <- result{line, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-done:
		// Both can be ready at once. An interrupt wins over an answer.
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return r.line, r.err
	}
}
