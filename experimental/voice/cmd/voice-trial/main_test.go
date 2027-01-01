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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/thc1006/dra-voip/experimental/voice/wire"
)

func TestParseFlags(t *testing.T) {
	if _, err := parseFlags(nil); err == nil {
		t.Error("accepted no -out")
	}
	if _, err := parseFlags([]string{"-out=x", "-worker=http://[::1]:80"}); err != nil {
		t.Error(err)
	}
	if _, err := parseFlags([]string{"-out=x", "-worker=http://10.0.0.1:80"}); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"-capacity=0", "-pressure=17", "-pressure=-1", "-gate=open", "-queue=-1", "-queue=1025", "-max-wait=-1ns", "-budget=0", "-reserve=-1ns", "-reserve=30ms", "-poll=0",
		"-delay-min=1m", "-delay-max=61s", "-burst=1025", "-interval=-1ns", "-interval=61s", "-rounds=1000000", "-worker=https://127.0.0.1:123",
		"-worker=http://127.0.0.1:0", "-worker=http://host:80", "-worker=http://192.0.2.1:80", "-worker=http://0.0.0.0:80",
		"-worker=http://127.0.0.1:12/turn", "-worker=http://user@127.0.0.1:80", "leftover"} {
		if _, err := parseFlags([]string{"-out=x", bad}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestSummarize(t *testing.T) {
	rows := []sample{{Outcome: "error", Late: 9, Decision: 500}, {Outcome: "fallback", Reason: "deadline", Submit: 3, Decision: 400}}
	for i := 100; i > 0; i-- {
		rows = append(rows, sample{Outcome: "success", Late: int64(i), Submit: int64(i), Decision: int64(i * 2)})
	}
	r := summarize("in-process", 5, rows)
	if r.Errors != 1 || r.Cases != 102 || r.Peak != 5 || r.Reasons["deadline"] != 1 ||
		r.Late != (ranks{102, 49, 95, 99}) || r.Success.Decision != (ranks{100, 100, 190, 198}) || r.Fallback.Submit != (ranks{1, 3, 3, 3}) {
		t.Errorf("summarize() = %+v", r)
	}
}

func read(t *testing.T, path string, v any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatal(err)
	}
}

func TestRun(t *testing.T) {
	for name, bad := range map[string]bool{"good worker": false, "worker that answers another turn": true} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked.Add(1)
				turn, err := wire.Decode(r.Body)
				if err != nil {
					t.Error(err)
				}
				if bad {
					turn.Epoch++
				}
				_ = json.NewEncoder(w).Encode(turn)
			}))
			defer srv.Close()
			dir := filepath.Join(t.TempDir(), "out")
			args := []string{"-worker", srv.URL, "-rounds=2", "-burst=8", "-out", dir, "-budget=1m", "-delay-min=0", "-delay-max=0", "-gate=wait"}
			if err := run(t.Context(), args); (err != nil) != bad || asked.Load() != 16 {
				t.Fatalf("run() = %v after %d turns, want 16 and an error %v", err, asked.Load(), bad)
			}
			var p plan
			read(t, filepath.Join(dir, "plan.json"), &p)
			if p.Mode != "http" || p.Worker != srv.URL || len(p.Delays) != 16 || p.Burst != 8 {
				t.Errorf("plan %+v", p)
			}
			b, err := os.ReadFile(filepath.Join(dir, "samples.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var rows []sample
			for line := range bytes.Lines(b) {
				var s sample
				if err := json.Unmarshal(line, &s); err != nil {
					t.Fatal(err)
				}
				rows = append(rows, s)
			}
			var got summary
			read(t, filepath.Join(dir, "summary.json"), &got)
			if want := summarize(p.Mode, got.Peak, rows); len(rows) != 16 || !reflect.DeepEqual(got, want) {
				t.Errorf("summary %+v of %d rows, want %+v of 16", got, len(rows), want)
			}
			if bad && got.Reasons["worker-unavailable"] != 16 || !bad && got.Success.Decision.N != 16 {
				t.Errorf("summary %+v, want all 16 alike", got)
			}
			if err := run(t.Context(), args); !errors.Is(err, os.ErrExist) {
				t.Errorf("second run into the directory = %v, want %v", err, os.ErrExist)
			}
		})
	}
}

func TestRunInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dir := filepath.Join(t.TempDir(), "out")
	if err := run(ctx, []string{"-out", dir}); !errors.Is(err, context.Canceled) {
		t.Errorf("run() = %v, want %v", err, context.Canceled)
	}
	if _, err := os.Stat(filepath.Join(dir, "summary.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("summary of an interrupted run: %v, want none", err)
	}
}
