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

package controller

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
)

type answer struct {
	name, rv string
	w        Witness
}

type fakeClient struct {
	updates chan Ownership
	watched bool
	answers []answer
	fail    int // Answer fails this many times first
	warns   []string
}

func (f *fakeClient) Watch(context.Context) (<-chan Ownership, error) {
	f.watched = true
	return f.updates, nil
}

func (f *fakeClient) Answer(_ context.Context, name, rv string, w Witness) error {
	f.answers = append(f.answers, answer{name, rv, w})
	if len(f.answers) <= f.fail {
		return errors.New("conflict")
	}
	return nil
}

func (f *fakeClient) Warn(_ context.Context, reason, message string) error {
	f.warns = append(f.warns, reason+": "+message)
	return nil
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

const (
	nonce1 = "0123456789abcdef0123456789abcdef"
	nonce2 = "fedcba9876543210fedcba9876543210"
	nonce3 = "00112233445566778899aabbccddeeff"
)

// localNotUTC sets time.Local to a zone other than UTC, so that a time
// written in local time cannot pass for UTC.
func localNotUTC(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("UTC+8", 8*3600)
	t.Cleanup(func() { time.Local = old })
}

func TestWitnessNoneFields(t *testing.T) {
	localNotUTC(t)
	c := &fakeClient{updates: make(chan Ownership, 6), fail: 1}
	for _, o := range []Ownership{
		{Name: "lab.10.77.0.11", ResourceVersion: "7", RequestNonce: nonce1},
		{Name: "lab.10.77.0.12", ResourceVersion: "8", RequestNonce: nonce2, WitnessNonce: nonce2},
		{Name: "lab.10.77.0.13", ResourceVersion: "9"},
		{Name: "lab.10.77.0.15", ResourceVersion: "11", WitnessNonce: nonce2},
		{Name: "lab.10.77.0.14", ResourceVersion: "10", RequestNonce: nonce3, WitnessNonce: nonce1},
	} {
		c.updates <- o
	}
	close(c.updates)
	before := time.Now()
	err := Run(t.Context(), Config{WitnessSource: "none", Client: c, Log: quiet})
	after := time.Now()
	if err == nil {
		t.Error("Run returned nil when the watch ended")
	}
	if len(c.warns) != 1 || !strings.HasPrefix(c.warns[0], "WitnessSourceNone: ") {
		t.Errorf("events %q", c.warns)
	}
	want := []answer{{"lab.10.77.0.11", "7", Witness{Nonce: nonce1, Source: "none"}}, {"lab.10.77.0.14", "10", Witness{Nonce: nonce3, Source: "none"}}}
	if len(c.answers) != len(want) {
		t.Fatalf("answers %+v", c.answers)
	}
	for i, a := range c.answers {
		at, err := time.Parse(time.RFC3339Nano, a.w.ReadTime)
		if err != nil || at.Before(before) || at.After(after) || !strings.HasSuffix(a.w.ReadTime, "Z") {
			t.Errorf("readTime %q not taken from this clock in UTC", a.w.ReadTime)
		}
		a.w.ReadTime = ""
		if a != want[i] {
			t.Errorf("answer %+v, want %+v", a, want[i])
		}
	}
}

func TestWitnessStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := &fakeClient{updates: make(chan Ownership)}
	if err := Run(ctx, Config{WitnessSource: "none", Client: c, Log: quiet}); !errors.Is(err, context.Canceled) {
		t.Errorf("Run: %v", err)
	}
}

func TestWitnessSourceRequired(t *testing.T) {
	for _, s := range []string{"", "None", "none ", "bogus", "kamailio"} {
		c := &fakeClient{updates: make(chan Ownership)}
		close(c.updates)
		if err := Run(t.Context(), Config{WitnessSource: s, Client: c, Log: quiet}); err == nil || c.watched || len(c.warns) > 0 {
			t.Errorf("source %q: err %v, watched %t, events %q", s, err, c.watched, c.warns)
		}
	}
	for _, s := range []string{"none", "kamailio"} {
		if got, err := ParseWitnessSource(s); got != s || err != nil {
			t.Errorf("ParseWitnessSource(%q) = %q, %v", s, got, err)
		}
	}
	if _, err := ParseWitnessSource(""); err == nil || !strings.Contains(err.Error(), "required") {
		t.Errorf("empty source: %v", err)
	}
}
