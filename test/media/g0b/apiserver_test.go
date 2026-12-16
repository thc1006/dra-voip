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

package g0b

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestStopAndStartAPIServer(t *testing.T) {
	running, moved := 2, ""
	f := newLabFake(t)
	f.answer = func(where string, argv []string) (string, error, bool) {
		if where != "cp" {
			return "", nil, false
		}
		switch {
		case strings.Contains(strings.Join(argv, " "), "mv --"):
			moved = argv[len(argv)-1]
			return "", nil, true
		case slices.Equal(argv, []string{"sudo", "-n", "crictl", "ps", "--name", "^kube-apiserver$", "--state", "running", "-q"}):
			if running--; running > 0 {
				return "0123abcd\n", nil, true
			}
			return "", nil, true
		case slices.Equal(argv, slices.Concat(kubectl, []string{"get", "--raw", "/readyz"})):
			return "ok", nil, true
		}
		return "", nil, false
	}
	d := testDeps(t, f)
	c, err := StopAPIServer(context.Background(), d, time.Minute)
	if err != nil || moved != APIServerStopped || !c.Seen.After(c.MoveEnd) {
		t.Errorf("StopAPIServer = %+v, %v; moved to %s", c, err, moved)
	}
	if want := "cp: sudo -n sh -c test -e \"$1\" && ! test -e \"$2\" && mv -- \"$1\" \"$2\" sh " + APIServerManifest + " " + APIServerStopped; !slices.Contains(f.calls, want) {
		t.Errorf("calls %q lack %q", f.calls, want)
	}
	c, err = StartAPIServer(context.Background(), d, time.Minute)
	if err != nil || moved != APIServerManifest || c.Seen.Before(c.MoveEnd) {
		t.Errorf("StartAPIServer = %+v, %v; moved to %s", c, err, moved)
	}
	// APIServerCommands, which g0run apiserver -dry-run prints, are the
	// commands that ran.
	for _, start := range []bool{false, true} {
		move, check := APIServerCommands(start)
		for _, cmd := range [][]string{move, check} {
			if want := "cp: " + strings.Join(cmd, " "); !slices.Contains(f.calls, want) {
				t.Errorf("calls %q lack %q", f.calls, want)
			}
		}
	}

	// A container that never stops times out; a move that fails is an error.
	running = 1 << 30
	if _, err := StopAPIServer(context.Background(), d, 5*time.Second); err == nil || !strings.Contains(err.Error(), "still runs") {
		t.Errorf("a container that keeps running: %v", err)
	}
	f.answer = func(where string, argv []string) (string, error, bool) {
		return "", errors.New("exit status 1"), strings.Contains(strings.Join(argv, " "), "mv --")
	}
	if _, err := StartAPIServer(context.Background(), d, time.Minute); err == nil || !strings.Contains(err.Error(), "move") {
		t.Errorf("a failed move: %v", err)
	}
}
