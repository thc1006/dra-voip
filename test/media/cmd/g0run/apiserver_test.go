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
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/g0b"
)

func TestAPIServer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	old := changeAPIServer
	t.Cleanup(func() { changeAPIServer = old })
	var got []string
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	fake := func(verb string) func(context.Context, g0b.Deps, time.Duration) (g0b.APIServerChange, error) {
		return func(_ context.Context, d g0b.Deps, timeout time.Duration) (g0b.APIServerChange, error) {
			got = append(got, verb+" "+timeout.String())
			return g0b.APIServerChange{MoveStart: at, MoveEnd: at, Seen: at.Add(3 * time.Second)}, nil
		}
	}
	changeAPIServer = map[string]func(context.Context, g0b.Deps, time.Duration) (g0b.APIServerChange, error){"stop": fake("stop"), "start": fake("start")}
	var out bytes.Buffer
	if rc := run([]string{"apiserver", "stop", "-state", t.TempDir(), "-timeout", "90s"}, &out, io.Discard); rc != 0 ||
		!strings.Contains(out.String(), `"seen":"2026-12-14T09:00:03Z"`) || len(got) != 1 || got[0] != "stop 1m30s" {
		t.Errorf("exit %d, printed %s, calls %q", rc, out.String(), got)
	}
	out.Reset()
	// The dry run prints the commands that StartAPIServer runs.
	move, check := g0b.APIServerCommands(true)
	if rc := run([]string{"apiserver", "start", "-dry-run"}, &out, io.Discard); rc != 0 ||
		out.String() != fmt.Sprintf("cp: %q\ncp: %q, until ok, for up to 2m0s\n", move, check) || len(got) != 1 {
		t.Errorf("dry run: exit %d, printed %s, calls %q", rc, out.String(), got)
	}
	for name, args := range map[string][]string{
		"no verb":    {},
		"other verb": {"restart", "-dry-run"},
		"no state":   {"stop"},
		"no timeout": {"stop", "-dry-run", "-timeout", "0s"},
	} {
		var stderr bytes.Buffer
		if rc := run(append([]string{"apiserver"}, args...), io.Discard, &stderr); rc != 2 || !strings.Contains(stderr.String(), "usage: g0run apiserver") {
			t.Errorf("%s: exit %d, %s", name, rc, stderr.String())
		}
	}
}
