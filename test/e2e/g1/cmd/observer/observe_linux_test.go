//go:build linux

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

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
)

// lines is a record that a test reads while observe writes it.
type lines struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// events decodes the record so far.
func (l *lines) events(t *testing.T) []events.Event {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []events.Event
	for line := range strings.Lines(l.b.String()) {
		var e events.Event
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, events.Prefix)), &e); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		out = append(out, e)
	}
	return out
}

// start runs observe on dirs until the test ends, once it is ready.
func start(t *testing.T, dirs ...string) *lines {
	t.Helper()
	l := new(lines)
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan struct{}), make(chan struct{})
	var err error
	go func() {
		err = observe(ctx, events.New(l, "", 0, func() (int64, int64) { return 0, 0 }), dirs, func() error { close(ready); return nil })
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		if err != nil {
			t.Error(err)
		}
	})
	select {
	case <-ready:
	case <-done:
		t.Fatalf("observe = %v before ready", err)
	}
	return l
}

// wait returns the record once some line's data contains want.
func wait(t *testing.T, l *lines, want string) []events.Event {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) { //nolint:forbidigo // poll interval
		r := l.events(t)
		if slices.ContainsFunc(r, func(e events.Event) bool { return strings.Contains(string(e.Data), want) }) {
			return r
		}
	}
	t.Fatalf("no line with %s in %s", want, l.b.String())
	return nil
}

func kinds(r []events.Event) []string {
	var out []string
	for _, e := range r {
		out = append(out, e.Kind)
	}
	return out
}

// A directory that is not there at boot is made and recorded before the
// watches, and ready comes after both.
func TestObserveMakesMissingDir(t *testing.T) {
	root := t.TempDir()
	cdi, reg := filepath.Join(root, "run", "cdi"), filepath.Join(root, "plugins_registry")
	if err := os.Mkdir(reg, 0o700); err != nil {
		t.Fatal(err)
	}
	r := start(t, cdi, reg).events(t)
	if got, want := kinds(r), []string{"made-dir", "watch", "watch", "ready"}; !slices.Equal(got, want) {
		t.Fatalf("kinds %q, want %q", got, want)
	}
	if !strings.Contains(string(r[0].Data), cdi) {
		t.Errorf("made-dir %s, want %s", r[0].Data, cdi)
	}
	if st, err := os.Stat(cdi); err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("%s: %v, err %v; want mode 0755", cdi, st.Mode(), err)
	}
}

// Events of both directories come in the kernel's order: a spec renamed
// into one before a socket is bound in the other.
func TestObserveOrder(t *testing.T) {
	cdi, reg := t.TempDir(), t.TempDir()
	l := start(t, cdi, reg)
	spec := filepath.Join(cdi, "spec.json")
	if err := os.WriteFile(spec+".tmp", []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(spec+".tmp", spec); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(reg, "reg.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	r := wait(t, l, "reg.sock")
	var got []string
	for _, e := range r[3:] {
		var d entry
		if err := json.Unmarshal(e.Data, &d); err != nil {
			t.Fatal(err)
		}
		// The temporary file may be gone by the time lstat looks.
		if d.Name == "spec.json.tmp" {
			d.Type = ""
		}
		got = append(got, d.Name+" "+strings.Join(d.Mask, "|")+" "+d.Type)
	}
	want := []string{"spec.json.tmp IN_CREATE ", "spec.json.tmp IN_MOVED_FROM ", "spec.json IN_MOVED_TO file", "reg.sock IN_CREATE socket"}
	if !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
}

// A watched directory that goes away ends its watch, which the record
// shows.
func TestObserveLostWatch(t *testing.T) {
	cdi := filepath.Join(t.TempDir(), "cdi")
	if err := os.Mkdir(cdi, 0o755); err != nil {
		t.Fatal(err)
	}
	l := start(t, cdi)
	if err := os.Remove(cdi); err != nil {
		t.Fatal(err)
	}
	r := wait(t, l, "IN_IGNORED")
	if !strings.Contains(string(r[len(r)-2].Data), "IN_DELETE_SELF") {
		t.Errorf("record %s, want IN_DELETE_SELF before IN_IGNORED", l.b.String())
	}
}

// systemd's Type=notify gets READY=1.
func TestNotify(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notify")
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	t.Setenv("NOTIFY_SOCKET", path)
	if err := notify(); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 64)
	n, err := c.Read(b)
	if err != nil || string(b[:n]) != "READY=1" {
		t.Errorf("got %q, %v; want READY=1", b[:n], err)
	}
}
