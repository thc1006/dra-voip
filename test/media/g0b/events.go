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
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// Marks: one every markEvery, up to markTries and markWait.
const (
	markEvery = 250 * time.Millisecond
	markTries = 20
	markWait  = 5 * time.Second
)

// eventWatch is virsh event on one lab domain, or on every one if domain
// is "", proven subscribed by marks set on the live metadata of domain
// witness: start marks in MonitorURI until one shows, as virsh prints
// nothing on subscribing and misses earlier marks, and one end mark in
// MonitorURI/end before the interrupt.
type eventWatch struct {
	d                      Deps
	runID, domain, witness string
	file                   string
	rec                    MonitorRecord
	proc                   lab.Proc
	out                    *os.File
	exited                 chan struct{}
	waitErr                error
	sent                   int
	log                    EventLog
}

func newEventWatch(d Deps, rc RunContext, vm string) *eventWatch {
	return &eventWatch{d: d, runID: rc.RunID, domain: lab.DomainName(vm), witness: lab.DomainName(vm),
		file: filepath.Join(rc.Dir, "lab", "domain-events-"+vm+".txt"),
		rec:  MonitorRecord{Source: "domain-events", Host: vm, File: "lab/domain-events-" + vm + ".txt"}}
}

// DomainsWatch is virsh event on every lab domain, for a fence: a record
// of one domain cannot be proven after the domain stops, as a mark on it
// would write its persistent XML, so the marks go on a witness VM that
// keeps running.
type DomainsWatch struct{ w *eventWatch }

// WatchDomains starts a DomainsWatch of run runID, with marks on lab VM
// witness, recorded in dir/lab/domain-events.txt.
func WatchDomains(ctx context.Context, d Deps, runID, dir, witness string) (*DomainsWatch, error) {
	w := &eventWatch{d: d, runID: runID, witness: lab.DomainName(witness),
		file: filepath.Join(dir, "lab", "domain-events.txt"),
		rec:  MonitorRecord{Source: "domain-events", Host: lab.HostRole, File: "lab/domain-events.txt"}}
	if err := os.MkdirAll(filepath.Join(dir, "lab"), 0o700); err != nil {
		return nil, err
	}
	return &DomainsWatch{w}, w.start(ctx)
}

// Stop ends the watch as a run's monitors end, and returns its parsed
// record and how the watch ended.
func (w *DomainsWatch) Stop(ctx context.Context) (EventLog, MonitorRecord) {
	rec := w.w.stop(ctx)[0] // parses the record into w.w.log
	return w.w.log, rec
}

func (w *eventWatch) virsh(args ...string) []string { // in the C locale
	return append([]string{"env", "LC_ALL=C", "virsh", "-c", "qemu:///system"}, args...)
}

// shows reports whether the record has the event of a mark in uri.
func (w *eventWatch) shows(uri string) bool {
	b, _ := os.ReadFile(w.file)
	return bytes.Contains(b, []byte("event 'metadata-change' for domain '"+w.witness+"': type element, uri "+uri+"\n"))
}

// await sets a mark in uri and waits, by the monotonic clock, until one
// shows; with resend it sets another every markEvery, up to markTries.
func (w *eventWatch) await(ctx context.Context, uri, key string, resend bool) error {
	deadline := w.d.Mono() + markWait
	for n := 0; ; {
		if n == 0 || resend && n < markTries {
			n++
			w.sent++
			// --live writes no file under /etc.
			mark := fmt.Sprintf(`<%s run="%s" seq="%d"/>`, key, w.runID, w.sent)
			if _, err := w.d.host(ctx, w.virsh("metadata", w.witness, "--live", "--uri", uri, "--key", key, "--set", mark)...); err != nil {
				return err
			}
		}
		if err := w.d.Sleep(ctx, markEvery); err != nil {
			return err
		}
		if w.shows(uri) {
			return nil
		}
		if w.d.Mono() >= deadline || resend && n >= markTries {
			return fmt.Errorf("no mark in %s showed after %d sent", uri, n)
		}
	}
}

func (w *eventWatch) start(ctx context.Context) error {
	out, err := os.Create(w.file)
	if err == nil {
		w.out = out
		args := []string{"event", "--all", "--loop", "--timestamp"}
		if w.domain != "" {
			args = append([]string{"event", "--domain", w.domain}, args[1:]...)
		}
		w.proc, err = w.d.Start(ctx, w.virsh(args...), out, out)
	}
	if err == nil {
		w.exited = make(chan struct{})
		go func() { _, w.waitErr = w.proc.Wait(); close(w.exited) }()
		err = w.await(ctx, MonitorURI, "mon", true)
	}
	if err != nil {
		w.rec.End = EndFailedToStart
		return errors.Join(fmt.Errorf("domain events of %s: %w", cmp.Or(w.domain, "every domain"), err), w.halt())
	}
	w.rec.Ready, w.rec.From = true, w.d.Now()
	return nil
}

// halt interrupts virsh and waits up to markWait for it.
func (w *eventWatch) halt() error {
	var err error
	if w.proc != nil {
		err = w.proc.Interrupt()
		select {
		case <-w.exited:
		case <-time.After(markWait):
			err = errors.Join(err, errors.New("virsh event did not exit on SIGINT"))
		}
	}
	if w.out != nil {
		err, w.out = errors.Join(err, w.out.Close()), nil
	}
	return err
}

// stop sets the end mark, interrupts virsh once it shows and reads the
// record: closed by an interrupt, a start mark first, the end mark last
// and between 2 and sent marks in all, or the watch did not hold.
func (w *eventWatch) stop(ctx context.Context) []MonitorRecord {
	if !w.rec.Ready {
		return []MonitorRecord{w.rec}
	}
	select {
	case <-w.exited:
		w.rec.End = EndExitedEarly
	default:
	}
	markErr := w.await(ctx, MonitorURI+"/end", "monend", false)
	err := w.halt()
	w.rec.To = w.d.Now()
	b, rerr := os.ReadFile(w.file)
	if rerr == nil {
		w.log, rerr = ParseDomainEvents(bytes.NewReader(b), w.domain, MonitorURI)
	}
	if w.rec.Samples = w.log.Markers + len(w.log.Events); len(w.log.Events) > 0 {
		w.rec.LastSample = w.log.Events[len(w.log.Events)-1].At
	}
	switch {
	case w.rec.End != "":
	case markErr != nil || err != nil || rerr != nil || w.waitErr != nil:
		w.rec.End = EndLost
	case w.log.Covered() != nil || w.log.Markers < 2 || w.log.Markers > w.sent:
		w.rec.End = EndLost
	default:
		w.rec.End = EndStopped
	}
	return []MonitorRecord{w.rec}
}

// clockEvents counts the events that void the domain's clock.
func (w *eventWatch) clockEvents() int { return ClockRelevant(w.log.Events) }
