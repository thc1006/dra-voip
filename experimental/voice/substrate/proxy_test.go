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

package substrate

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// serveProxy is kubectl-ate proxy. Its server answers with its process ID,
// ends the process for a request of /quit, and first starts a program that
// keeps stderr open for one of /hold. After one of /end it exits, which takes
// some time as it has much memory to give back.
func serveProxy() {
	if !slices.Equal(os.Args[2:], []string{"actor", "demo-a", "0:8080", "-a", "demo", "--address", "127.0.0.1"}) {
		os.Exit(3)
	}
	if os.Getenv("VOICE_TEST_PROXY") == "fail" {
		fmt.Fprintln(os.Stderr, "Error: forbidden")
		os.Exit(4)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(5)
	}
	fmt.Fprintf(os.Stderr, "Proxying %s -> demo/demo-a:8080\n", ln.Addr())
	srv := http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/quit" {
			os.Exit(6)
		}
		if r.URL.Path == "/hold" {
			cmd := exec.Command("sleep", "3")
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				os.Exit(8)
			}
		}
		_, _ = fmt.Fprintln(w, os.Getpid())
		if r.URL.Path == "/end" {
			memory := make([]byte, 256<<20)
			for i := 0; i < len(memory); i += 4096 {
				memory[i] = 1
			}
			_ = http.NewResponseController(w).Flush()
			os.Exit(9)
		}
	})}
	_ = srv.Serve(ln)
	os.Exit(7)
}

// proxied is a Client whose kubectl-ate is this test binary, and its Actor.
func proxied(t *testing.T, current *string) (Client, Actor) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := lab
	c.Binary = exe
	c.output = func(context.Context, ...string) ([]byte, error) { return []byte(*current), nil }
	a, err := c.Get(t.Context(), "demo-a")
	if err != nil {
		t.Fatal(err)
	}
	return c, a
}

func TestProxy(t *testing.T) {
	failed := errors.New("request failed")
	for _, tc := range []struct {
		name  string
		after string // the Actor once fn ran
		err   error  // of fn
		ok    bool
	}{
		{"same Actor", actorJSON(Running, 2), nil, true},
		{"resumed meanwhile", actorJSON(Running, 4), nil, false},
		{"failed request", actorJSON(Running, 2), failed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := actorJSON(Running, 2)
			c, a := proxied(t, &current)
			var pid int
			err := c.Proxy(t.Context(), a, func(url string) error {
				resp, err := http.Get(url)
				if err != nil {
					return err
				}
				defer func() { _ = resp.Body.Close() }()
				current = tc.after
				_, err = fmt.Fscan(resp.Body, &pid)
				return errors.Join(err, tc.err)
			})
			if (err == nil) != tc.ok || (tc.err != nil && !errors.Is(err, tc.err)) {
				t.Errorf("Proxy() = %v, want ok %v", err, tc.ok)
			}
			if err := syscall.Kill(pid, 0); pid == 0 || !errors.Is(err, syscall.ESRCH) {
				t.Errorf("kubectl-ate, process %d, is still there after Proxy: %v", pid, err)
			}
		})
	}
}

func TestProxyEnds(t *testing.T) {
	current := actorJSON(Running, 2)
	c, a := proxied(t, &current)
	if err := c.Proxy(t.Context(), a, func(url string) error {
		if resp, err := http.Get(url + "/quit"); err == nil {
			_ = resp.Body.Close()
			t.Error("kubectl-ate answered /quit")
		}
		return nil
	}); err == nil {
		t.Error("Proxy() = nil after kubectl-ate ended during the request")
	}
}

// TestProxyKilled kills kubectl-ate after it answered.
func TestProxyKilled(t *testing.T) {
	current := actorJSON(Running, 2)
	c, a := proxied(t, &current)
	for _, path := range []string{"/", "/hold"} {
		err := c.Proxy(t.Context(), a, func(url string) error {
			resp, err := http.Get(url + path)
			if err != nil {
				return err
			}
			var pid int
			if _, err := fmt.Fscan(resp.Body, &pid); err != nil {
				t.Error(err)
			}
			_ = resp.Body.Close()
			if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
				t.Error(err)
			}
			for end := time.Now().Add(20 * time.Second); syscall.Kill(pid, 0) == nil; {
				if time.Now().After(end) {
					return errors.New("kubectl-ate is still there")
				}
				time.Sleep(time.Millisecond)
			}
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "ended during the request") {
			t.Errorf("%s: Proxy() = %v after kubectl-ate was killed, want an error that says so", path, err)
		}
	}
}

// TestProxyExits has kubectl-ate exit by itself while Proxy stops it.
func TestProxyExits(t *testing.T) {
	current := actorJSON(Running, 2)
	c, a := proxied(t, &current)
	err := c.Proxy(t.Context(), a, func(url string) error {
		resp, err := http.Get(url + "/end")
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		var pid int
		if _, err := fmt.Fscanln(resp.Body, &pid); pid == 0 {
			return err
		}
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
			if exiting(pid) {
				return nil
			}
		}
		return errors.New("kubectl-ate does not exit")
	})
	if err == nil || !strings.Contains(err.Error(), "ended during the request") {
		t.Errorf("Proxy() = %v after kubectl-ate exited, want an error that says so", err)
	}
}

// exiting reports whether the process has begun to exit, or is gone.
func exiting(pid int) bool {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	_, rest, _ := strings.Cut(string(stat), ") ")
	flags, err := strconv.ParseUint(strings.Fields(rest)[6], 10, 32)
	return err == nil && flags&0x4 != 0 // PF_EXITING
}

func TestProxyNotReady(t *testing.T) {
	t.Setenv("VOICE_TEST_PROXY", "fail")
	current := actorJSON(Running, 2)
	c, a := proxied(t, &current)
	called := func(string) error { t.Error("fn called"); return nil }
	if err := c.Proxy(t.Context(), a, called); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("Proxy() = %v, want the error of kubectl-ate", err)
	}
	current = actorJSON(Running, 4)
	if err := c.Proxy(t.Context(), a, called); err == nil {
		t.Error("Proxy() = nil for an Actor that changed since it was read")
	}
}

func TestAnnouncement(t *testing.T) {
	ready := make(chan string, 1)
	w := announcement{ready: ready}
	write := func(s string) {
		t.Helper()
		if n, err := w.Write([]byte(s)); err != nil || n != len(s) {
			t.Fatalf("Write(%q) = %d, %v", s, n, err)
		}
	}
	write("Proxying 0.0.0.0:3000 -> x:8080\nProxying 127.0.0.1:65536 -> x:8080\nProxying 127.0.0.1:4567 -> x:80\nProx")
	if len(ready) != 0 {
		t.Fatalf("took %s", <-ready)
	}
	write("ying 127.0.0.1:3041 -> demo/demo-a:8080\n")
	write("Proxying 127.0.0.1:3042 -> demo/demo-a:8080\n")
	if len(ready) != 1 {
		t.Fatal("no URL from a line in two writes")
	}
	if got := <-ready; got != "http://127.0.0.1:3041" {
		t.Errorf("URL = %s, want port 3041", got)
	}
}
