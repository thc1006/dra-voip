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

package events

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
)

const (
	testBootID = "0b5c2f9e-4d1a-4c3b-9e8f-7a6b5c4d3e2f"
	testStart  = 4242
)

// line is the wire format, kept apart from Event so that a renamed field
// fails here.
type line struct {
	Seq      uint64          `json:"seq"`
	Process  string          `json:"process"`
	Start    uint64          `json:"start"`
	BootID   string          `json:"bootID"`
	Boottime int64           `json:"boottime"`
	Realtime int64           `json:"realtime"`
	Kind     string          `json:"kind"`
	Data     json.RawMessage `json:"data"`
}

func fixedClock() (int64, int64) { return 5_000_000_123, 1_796_000_000_000_000_456 }

func decode(t *testing.T, l string) line {
	t.Helper()
	rest, ok := strings.CutPrefix(l, Prefix)
	if !ok {
		t.Fatalf("line %q does not start with %q", l, Prefix)
	}
	dec := json.NewDecoder(strings.NewReader(rest))
	dec.DisallowUnknownFields()
	var e line
	if err := dec.Decode(&e); err != nil {
		t.Fatalf("decode %q: %v", l, err)
	}
	if dec.Decode(&struct{}{}) != io.EOF {
		t.Fatalf("line %q has more than one value", l)
	}
	return e
}

func lines(t *testing.T, s string) []string {
	t.Helper()
	if !strings.HasSuffix(s, "\n") {
		t.Fatalf("output %q does not end a line", s)
	}
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n")
}

func TestEventLineFormat(t *testing.T) {
	var buf bytes.Buffer
	r := New(&buf, testBootID, testStart, fixedClock)
	if err := r.Record("prepare-entry", map[string]string{"uid": "u1"}); err != nil {
		t.Fatal(err)
	}
	ls := lines(t, buf.String())
	if len(ls) != 1 {
		t.Fatalf("got %d lines, want 1: %q", len(ls), buf.String())
	}
	got := decode(t, ls[0])
	want := line{Seq: 1, Start: testStart, BootID: testBootID, Boottime: 5_000_000_123, Realtime: 1_796_000_000_000_000_456, Kind: "prepare-entry", Data: json.RawMessage(`{"uid":"u1"}`)}
	if got.Seq != want.Seq || got.Start != want.Start || got.BootID != want.BootID || got.Boottime != want.Boottime ||
		got.Realtime != want.Realtime || got.Kind != want.Kind || !bytes.Equal(got.Data, want.Data) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestEventSequenceContiguous(t *testing.T) {
	var buf bytes.Buffer
	r := New(&buf, testBootID, testStart, fixedClock)
	const n = 50
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			if err := r.Record("k", nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	// Lines are written in the order of their numbers.
	for i, l := range lines(t, buf.String()) {
		if e := decode(t, l); e.Seq != uint64(i+1) {
			t.Fatalf("line %d has seq %d", i+1, e.Seq)
		}
	}
}

// A restarted process numbers its events from 1 again, under a process
// ID of its own.
func TestEventProcess(t *testing.T) {
	var buf bytes.Buffer
	for range 2 {
		r := New(&buf, testBootID, testStart, fixedClock)
		for range 2 {
			if err := r.Record("k", nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	var got []line
	for _, l := range lines(t, buf.String()) {
		got = append(got, decode(t, l))
	}
	if p := got[0].Process; p == "" || got[1].Process != p || got[2].Process == p || got[3].Process != got[2].Process {
		t.Errorf("events %+v: want one process ID on the first two and another on the last two", got)
	}
}

// failOnce writes half of its second line and fails.
type failOnce struct {
	bytes.Buffer
	n int
}

func (w *failOnce) Write(p []byte) (int, error) {
	w.n++
	if w.n == 2 {
		w.Buffer.Write(p[:len(p)/2])
		return len(p) / 2, errors.New("disk full")
	}
	return w.Buffer.Write(p)
}

func TestEventGapVisible(t *testing.T) {
	w := &failOnce{}
	r := New(w, testBootID, testStart, fixedClock)
	if err := r.Record("a", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Record("b", nil); err == nil {
		t.Fatal("failed write returned nil")
	}
	if err := r.Record("c", func() {}); err == nil {
		t.Fatal("unencodable data returned nil")
	}
	if err := r.Record("d", nil); err != nil {
		t.Fatal(err)
	}
	var seqs []uint64
	for _, l := range lines(t, w.String()) {
		if strings.HasPrefix(l, Prefix) {
			if e, err := tryDecode(l); err == nil {
				seqs = append(seqs, e.Seq)
			}
		}
	}
	// 2 was cut short and 3 never written; 4 starts its own line.
	if want := []uint64{1, 4}; !slices.Equal(seqs, want) {
		t.Errorf("readable seqs %v, want %v", seqs, want)
	}
}

func tryDecode(l string) (line, error) {
	var e line
	dec := json.NewDecoder(strings.NewReader(strings.TrimPrefix(l, Prefix)))
	dec.DisallowUnknownFields()
	return e, dec.Decode(&e)
}
