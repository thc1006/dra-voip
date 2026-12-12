/*
Copyright The DRA VoIP Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package relay

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/authority"
	"github.com/thc1006/dra-voip/internal/files"
)

const confirmLine = `{"v":2,"op":"ConfirmStart","epoch":"` + epoch + `"}` + "\n"

// authorized returns a client of protocol 2 that holds an epoch from the
// node the test plays, which wrote pushes before its OK.
func authorized(t *testing.T, pushes ...authority.Push) (*Client, *net.UnixListener, *net.UnixConn, *bufio.Reader) {
	t.Helper()
	c, l := rawNode(t, 2)
	done := call(c, authority.Request{Op: authority.OpAuthorizeStart})
	conn, r := accept(t, l)
	answer(t, conn, r, authority.OK, pushes...)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return c, l, conn, r
}

// serve runs Serve for e on c with the test binary as RTPengine, and
// returns the file of RTPengine's starts.
func serve(t *testing.T, ctx context.Context, c *Client, e files.Endpoint, log io.Writer) (string, <-chan error) {
	t.Helper()
	starts := useFakeRTPengine(t)
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, e, c, epoch, slog.New(slog.NewTextHandler(log, nil))) }()
	return starts, done
}

func waitStarted(t *testing.T, starts string) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); len(started(t, starts)) == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("RTPengine did not start")
		}
	}
}

func TestConfirmStartBeforeRTPengine(t *testing.T) {
	// The relay's side of the ConfirmStart vectors of decision 4. A result
	// "" loses the reply with its connection.
	for _, tc := range []struct {
		name    string
		results []string
		err     string
	}{
		{"OK", []string{authority.OK}, ""},
		{"reply lost", []string{"", authority.OK}, ""},
		{"Unavailable", []string{authority.Unavailable, authority.OK}, ""},
		{"Revoked", []string{authority.Revoked}, "ConfirmStart: Revoked: why"},
		{"CallerRejected", []string{authority.CallerRejected}, "ConfirmStart: CallerRejected: why"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, l, conn, r := authorized(t)
			e := demoEndpoint(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			starts, done := serve(t, ctx, c, e, io.Discard)
			for _, result := range tc.results {
				if result != "" {
					if line := answer(t, conn, r, result); line != confirmLine {
						t.Errorf("request %q", line)
					}
					continue
				}
				if line, err := r.ReadString('\n'); line != confirmLine {
					t.Errorf("request %q, %v", line, err)
				}
				_ = conn.Close()
				conn, r = accept(t, l)
			}
			if tc.err != "" {
				if err := <-done; err == nil || err.Error() != tc.err {
					t.Errorf("Serve: %v", err)
				}
				if n := len(started(t, starts)); n != 0 {
					t.Errorf("RTPengine started %d times", n)
				}
				return
			}
			waitStarted(t, starts)
			cancel()
			if err := <-done; err != nil {
				t.Errorf("Serve: %v", err)
			}
			argv := " " + strings.Join(rtpengineArgs(e), " ") + "\n"
			if lines := started(t, starts); len(lines) != 1 || !strings.HasSuffix(lines[0], argv) {
				t.Errorf("starts %q, want one with argv %q", lines, rtpengineArgs(e))
			}
			if !gone(t, starts) {
				t.Error("RTPengine still runs")
			}
		})
	}
}
