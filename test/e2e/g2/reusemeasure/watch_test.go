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
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeLab is a watcher of testSamples' run, whose commands it answers. The
// command number fail, from 0, fails.
func fakeLab(t *testing.T, fail int) watcher {
	t.Helper()
	var samples []sample
	dec := json.NewDecoder(strings.NewReader(testSamples(t)))
	for range 3 {
		var s sample
		if err := dec.Decode(&s); err != nil {
			t.Fatal(err)
		}
		samples = append(samples, s)
	}
	commands, stamps, at := 0, 0, 0
	return watcher{
		target: target{"n", "b"}, clock: []string{"clock"}, kubeconfig: "k",
		exec: func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
			if commands++; commands-1 == fail {
				stamps, at = 0, min(at+1, 2)
				return nil, nil, errors.New("refused")
			}
			s := samples[at]
			var v any
			switch {
			case argv[0] == "clock":
				up := s.Start.Boottime
				if stamps++; stamps == 2 {
					up, stamps, at = s.End.Boottime-uptimeTick, 0, min(at+1, 2)
				}
				return fmt.Appendf(nil, "boot\n%d.%02d 1.00\n", up/sec, up%sec/uptimeTick), nil, nil
			case slices.Contains(argv, "relayepochs"):
				v = s.Epochs
			case slices.Contains(argv, "setauthorities"):
				v = s.Sets
			}
			b, err := json.Marshal(v)
			return b, nil, err
		},
	}
}

func TestWatch(t *testing.T) {
	for _, c := range []struct {
		name string
		fail int
		from int64 // the last read without the next candidate
	}{
		{"all samples", -1, 60 * sec},
		{"second sample fails", 5, 2 * sec},
	} {
		dir := filepath.Join(t.TempDir(), "run")
		var out, log bytes.Buffer
		if err := fakeLab(t, c.fail).watch(t.Context(), dir, &out, &log); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if out.String() != "ready\n" {
			t.Errorf("%s: printed %q, want ready", c.name, out.String())
		}
		if got := strings.Contains(log.String(), "refused"); got != (c.fail >= 0) {
			t.Errorf("%s: logged %q", c.name, log.String())
		}
		samples, err := readSamples(filepath.Join(dir, "samples.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		s, err := target{"n", "b"}.swap(samples)
		if err != nil || s.From.Boottime != c.from || s.To.Boottime != 71*sec {
			t.Errorf("%s: %+v, %v, want a candidate between %d and 71 s", c.name, s, err, c.from)
		}
		if err := fakeLab(t, -1).watch(t.Context(), dir, io.Discard, io.Discard); err == nil {
			t.Errorf("%s: a second run wrote to the same directory", c.name)
		}
	}
}

// A watch that cannot start, or sees no next candidate, ends at the timeout.
func TestWatchTimeout(t *testing.T) {
	late := fakeLab(t, -1)
	late.Block = "other"
	never := fakeLab(t, -1)
	answer := never.exec
	never.exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		b, _, err := answer(ctx, argv, stdin)
		return bytes.ReplaceAll(b, []byte(`"claimUID":"next","epoch"`), []byte(`"claimUID":"x","epoch"`)), nil, err
	}
	for _, c := range []struct {
		name  string
		w     watcher
		ready string
	}{{"no relay", late, ""}, {"next relay no candidate", never, "ready\n"}} {
		c.w.pause = time.Millisecond
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		var out bytes.Buffer
		err := c.w.watch(ctx, filepath.Join(t.TempDir(), "run"), &out, io.Discard)
		if !errors.Is(err, context.DeadlineExceeded) || out.String() != c.ready {
			t.Errorf("%s: %v, printed %q, want the deadline and %q", c.name, err, out.String(), c.ready)
		}
	}
}
