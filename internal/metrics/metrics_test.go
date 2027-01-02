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

package metrics

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// A metrics address is one IP address and a port, never all addresses.
func TestParseAddress(t *testing.T) {
	for _, tc := range []struct {
		in, want, err string
	}{
		{in: "10.78.0.11:9400", want: "10.78.0.11:9400"},
		{in: "[fd00::11]:9400", want: "[fd00::11]:9400"},
		{in: "0.0.0.0:9400", err: "not one address and port"},
		{in: "[::]:9400", err: "not one address and port"},
		{in: "[::ffff:0.0.0.0]:9400", err: "not one address and port"},
		{in: "[fe80::1%eth0]:9400", err: "not one address and port"},
		{in: "10.78.0.11:0", err: "not one address and port"},
		{in: ":9400", err: "no IP"},
		{in: "10.78.0.11", err: "not an ip:port"},
	} {
		got, err := ParseAddress(tc.in)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) || got.IsValid() {
				t.Errorf("ParseAddress(%q) = %v, %v; want error %q", tc.in, got, err, tc.err)
			}
			continue
		}
		if err != nil || got != netip.MustParseAddrPort(tc.want) {
			t.Errorf("ParseAddress(%q) = %v, %v; want %s", tc.in, got, err, tc.want)
		}
	}
}

// Serve serves the registry at /metrics, with the process metrics, until
// its context ends; then the listener is closed.
func TestServe(t *testing.T) {
	c := prometheus.NewCounter(prometheus.CounterOpts{Name: "test_total", Help: "A test counter."})
	c.Add(3)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- Serve(ctx, l, NewRegistry(c)) }()

	url := "http://" + l.Addr().String() + "/metrics"
	want := "# HELP test_total A test counter.\n# TYPE test_total counter\ntest_total 3\n"
	if err := testutil.ScrapeAndCompare(url, strings.NewReader(want), "test_total"); err != nil {
		t.Error(err)
	}
	if n, err := testutil.GatherAndCount(NewRegistry(), "process_start_time_seconds", "go_goroutines"); err != nil || n != 2 {
		t.Errorf("process and Go metrics: %d, %v; want 2", n, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Serve = %v, want nil after the context ends", err)
	}
	if _, err := net.Dial("tcp", l.Addr().String()); err == nil {
		t.Error("listener still open after Serve returned")
	}
}

// A listener that fails ends Serve with its error.
func TestServeListenerFails(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	if err := Serve(t.Context(), l, NewRegistry()); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Serve on a closed listener = %v, want net.ErrClosed", err)
	}
}

// Only GET /metrics is served.
func TestServeOnlyMetrics(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = Serve(t.Context(), l, NewRegistry()) }()
	base := "http://" + l.Addr().String()
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/metrics", http.StatusOK},
		{http.MethodPost, "/metrics", http.StatusMethodNotAllowed},
		{http.MethodGet, "/debug/pprof/", http.StatusNotFound},
	} {
		req, _ := http.NewRequestWithContext(t.Context(), tc.method, base+tc.path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, resp.StatusCode, tc.want)
		}
	}
}

// ServeHandler, unlike Serve, answers next to conns open connections.
func TestServeHandlerTakesMoreConnections(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = ServeHandler(t.Context(), l, http.NotFoundHandler()) }()
	for range conns {
		c, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		if _, err := c.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n")); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	client := &http.Client{Timeout: time.Second}
	resp, err := client.Get("http://" + l.Addr().String() + "/")
	if err != nil {
		t.Fatalf("GET next to %d open connections: %v", conns, err)
	}
	_ = resp.Body.Close()
}
