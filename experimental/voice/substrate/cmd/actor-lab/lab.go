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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/thc1006/dra-voip/experimental/voice/substrate"
	"github.com/thc1006/dra-voip/experimental/voice/wire"
)

// actors is the substrate.Client, or a fake.
type actors interface {
	Create(ctx context.Context, name, template string) (substrate.Actor, error)
	Get(ctx context.Context, name string) (substrate.Actor, error)
	Suspend(ctx context.Context, a substrate.Actor) (substrate.Actor, error)
	Resume(ctx context.Context, a substrate.Actor) (substrate.Actor, error)
	Replace(ctx context.Context, old substrate.Actor, name, template string) (substrate.Actor, error)
	Proxy(ctx context.Context, a substrate.Actor, fn func(string) error) error
}

type lab struct {
	actors                                    actors
	prefix, template, runtime, mode, fidelity string
	out                                       *json.Encoder
	every                                     time.Duration // between two looks for an eviction or crash
}

// record writes the row of a step and returns the error of the step or of
// the write.
func (l lab) record(step string, start time.Time, a substrate.Actor, err error) error {
	result := "ok"
	if err != nil {
		result = "error"
	}
	return errors.Join(err, l.out.Encode(map[string]any{
		"stage": step, "started_at": start.UTC(), "duration_ns": time.Since(start).Nanoseconds(), "result": result,
		"run": l.prefix, "mode": l.mode, "runtime": l.runtime, "actor": a.Name, "assignment": a,
	}))
}

// instance is the worker's answer at /instance.
type instance struct {
	Instance string
	Requests int
}

var processName = regexp.MustCompile("^[0-9a-f]{32}$")

// next checks the instance after a start that follows before: the same
// process with one more request if its memory was restored, else a new one.
func (before instance) next(after instance, restored bool) error {
	if !processName.MatchString(after.Instance) {
		return errors.New("the worker gave no name of its process")
	}
	same := after.Instance == before.Instance
	if restored && (!same || after.Requests != before.Requests+1) {
		return errors.New("the process restarted, or something else asked it")
	}
	if !restored && (same || after.Requests != 1) {
		return errors.New("the process is not a fresh one")
	}
	return nil
}

func fetch(ctx context.Context, method, url string, dest any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultTransport.RoundTrip(req) // follows no redirect
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: status %d", method, req.URL.Path, res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 4096))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dest)
}

// evicted sends method to /eviction and fails unless the answer is want.
func evicted(ctx context.Context, method, base string, want bool) error {
	var got struct{ Evicted *bool }
	if err := fetch(ctx, method, base+"/eviction", &got); err != nil {
		return err
	}
	if got.Evicted == nil || *got.Evicted != want {
		return fmt.Errorf("%s /eviction did not answer %v", method, want)
	}
	return nil
}

func clearEviction(ctx context.Context, base string) error {
	if err := evicted(ctx, http.MethodGet, base, true); err != nil {
		return err
	}
	return evicted(ctx, http.MethodPost, base, false)
}

func (l lab) waitEviction(ctx context.Context, base string) error {
	tick := time.NewTicker(l.every)
	defer tick.Stop()
	for {
		var got struct{ Evicted *bool }
		if err := fetch(ctx, http.MethodGet, base+"/eviction", &got); err != nil {
			return err
		}
		if got.Evicted == nil {
			return errors.New("the worker does not report an eviction")
		}
		if *got.Evicted {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

func (l lab) waitCrash(ctx context.Context, a substrate.Actor) (substrate.Actor, error) {
	tick := time.NewTicker(l.every)
	defer tick.Stop()
	for {
		got, err := l.actors.Get(ctx, a.Name)
		if err != nil {
			return substrate.Actor{}, err
		}
		if got.State == substrate.Crashed && got.UID == a.UID && got.Template == a.Template && got.Version > a.Version {
			return got, nil
		}
		if got != a {
			return got, errors.New("the Actor changed but did not crash")
		}
		select {
		case <-ctx.Done():
			return got, ctx.Err()
		case <-tick.C:
		}
	}
}

func (l lab) turn(ctx context.Context, base string, epoch uint64) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	t := wire.Turn{Session: l.prefix, Epoch: epoch, Turn: epoch, Request: fmt.Sprintf("r%d", epoch), Text: "hello"}
	text, err := wire.Ask(ctx, base, t)
	if err == nil && text != t.Text {
		err = errors.New("the worker changed the text")
	}
	return err
}

// ask has the Actor a answer one turn. Its rows end in suffix and leave out
// the name of the process.
func (l lab) ask(ctx context.Context, a substrate.Actor, epoch uint64, suffix string, before instance, restored bool) (instance, error) {
	var got instance
	begin := time.Now()
	err := l.actors.Proxy(ctx, a, func(base string) error {
		start := time.Now()
		err := fetch(ctx, http.MethodGet, base+"/instance", &got)
		if err == nil {
			err = before.next(got, restored)
		}
		if err := l.record("instance"+suffix, start, a, err); err != nil {
			return err
		}
		if restored && l.mode == "eviction" {
			start = time.Now()
			if err := l.record("clear-signal", start, a, clearEviction(ctx, base)); err != nil {
				return err
			}
		}
		start = time.Now()
		if err := l.record("turn"+suffix, start, a, l.turn(ctx, base, epoch)); err != nil {
			return err
		}
		if suffix != "" || l.mode != "eviction" {
			return nil
		}
		start = time.Now()
		return l.record("sigterm", start, a, l.waitEviction(ctx, base))
	})
	return got, l.record("proxy"+suffix, begin, a, err)
}

func (l lab) suspend(ctx context.Context, step string, a substrate.Actor) (substrate.Actor, error) {
	start := time.Now()
	b, err := l.actors.Suspend(ctx, a)
	if err == nil && b.Fidelity != l.fidelity {
		err = fmt.Errorf("the snapshot is %s, want %s", b.Fidelity, l.fidelity)
	}
	return b, l.record(step, start, b, err)
}

// restore resumes the Actor that active became when it was suspended.
func (l lab) restore(ctx context.Context, active, suspended substrate.Actor) (substrate.Actor, error) {
	start := time.Now()
	a, err := l.actors.Resume(ctx, suspended)
	switch {
	case err != nil:
	case a.Activation == active.Activation || a.Generation != suspended.Generation || a.Snapshot != suspended.Snapshot:
		err = errors.New("the Actor has its old activation or another snapshot")
	case l.mode == "eviction" && a.WorkerUID == active.WorkerUID:
		err = errors.New("the Actor is on the evicted worker again")
	}
	return a, l.record("restore", start, a, err)
}

// run creates an Actor, suspends and resumes it or waits for its crash, and
// then replaces it with a second one.
func (l lab) run(ctx context.Context) error {
	start := time.Now()
	a, err := l.actors.Create(ctx, l.prefix+"-a", l.template)
	if err := l.record("create", start, a, err); err != nil {
		return err
	}
	start = time.Now()
	first, err := l.actors.Resume(ctx, a)
	if err := l.record("resume", start, first, err); err != nil {
		return err
	}
	seen, err := l.ask(ctx, first, 1, "", instance{}, false)
	if err != nil {
		return err
	}
	last := first
	var old substrate.Actor
	if l.mode == "crash" {
		start = time.Now()
		old, err = l.waitCrash(ctx, first)
		if err := l.record("observe-crash", start, old, err); err != nil {
			return err
		}
	} else {
		if last, old, seen, err = l.cycle(ctx, first, seen); err != nil {
			return err
		}
	}

	start = time.Now()
	second, err := l.actors.Replace(ctx, old, l.prefix+"-b", l.template)
	if err == nil && (second.Activation == last.Activation || second.Activation == first.Activation) {
		err = errors.New("the new Actor has an old activation")
	}
	if err := l.record("replace", start, second, err); err != nil {
		return err
	}
	if _, err := l.ask(ctx, second, 3, "-replacement", seen, false); err != nil {
		return err
	}
	_, err = l.suspend(ctx, "finish", second)
	return err
}

// cycle suspends the running Actor first, resumes it for one more turn and
// suspends it again. It returns the Actor of both states and its instance.
func (l lab) cycle(ctx context.Context, first substrate.Actor, seen instance) (running, parked substrate.Actor, _ instance, _ error) {
	suspended, err := l.suspend(ctx, "suspend", first)
	if err != nil {
		return running, parked, seen, err
	}
	if running, err = l.restore(ctx, first, suspended); err != nil {
		return running, parked, seen, err
	}
	memory := l.fidelity == substrate.Memory
	suffix := "-restarted"
	if memory {
		suffix = "-restored"
	}
	if seen, err = l.ask(ctx, running, 2, suffix, seen, memory); err != nil {
		return running, parked, seen, err
	}
	parked, err = l.suspend(ctx, "park", running)
	return running, parked, seen, err
}
