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
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// The ends of a monitor: stopped as asked, never ready, ended before it
// was stopped, or not known to have stopped or its data lost.
const (
	EndStopped       = "stopped"
	EndFailedToStart = "failed-to-start"
	EndExitedEarly   = "exited-early"
	EndLost          = "lost"
)

// MonitorRecord is one monitor of a run on one machine. From is when it
// was proven ready and To when it was confirmed stopped; File is relative
// to the run directory.
type MonitorRecord struct {
	Source     string    `json:"source"`
	Host       string    `json:"host"`
	File       string    `json:"file"`
	Ready      bool      `json:"ready"`
	From       time.Time `json:"from"`
	To         time.Time `json:"to"`
	LastSample time.Time `json:"lastSample"`
	Samples    int       `json:"samples"`
	End        string    `json:"end"`
}

// sampleEvery spaces the samples of a sampler.
const sampleEvery = time.Second

// hostSampler writes "<CLOCK_REALTIME ns> <line>" to file every second on
// the lab host, a line of "error" when read fails, until stopped.
type hostSampler struct {
	d      Deps
	rec    MonitorRecord
	file   string
	read   func(context.Context) (string, error)
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func (s *hostSampler) start(ctx context.Context) error {
	f, err := os.Create(s.file)
	if err != nil {
		s.rec.End = EndFailedToStart
		return err
	}
	ctx, s.cancel = context.WithCancel(context.WithoutCancel(ctx))
	s.done = make(chan struct{})
	ready := make(chan struct{})
	go func() {
		defer close(s.done)
		defer func() { s.err = errors.Join(s.err, f.Close()) }()
		for {
			now := s.d.Now()
			line, err := s.read(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				line = "error"
			}
			if _, s.err = fmt.Fprintf(f, "%d %s\n", now.UnixNano(), line); s.err != nil {
				return
			}
			if s.rec.Samples++; s.rec.Samples == 1 {
				close(ready)
			}
			s.rec.LastSample = now
			if s.d.Sleep(ctx, sampleEvery) != nil {
				return
			}
		}
	}()
	select {
	case <-ready:
		s.rec.Ready, s.rec.From = true, s.d.Now()
		return nil
	case <-s.done:
		s.rec.End = EndFailedToStart
		return fmt.Errorf("%s on %s: %w", s.rec.Source, s.rec.Host, s.err)
	}
}

func (s *hostSampler) stop(context.Context) []MonitorRecord {
	if s.done == nil {
		return []MonitorRecord{s.rec}
	}
	select {
	case <-s.done:
		s.rec.End = EndExitedEarly
	default:
		s.rec.End = EndStopped
	}
	s.cancel()
	<-s.done
	s.rec.To = s.d.Now()
	if s.err != nil {
		s.rec.End = EndLost
	}
	return []MonitorRecord{s.rec}
}

// monRoot holds the monitor files of each run on a VM. Monitors start
// before a run's inputs are pushed to RunsDir/<runID>, which must not be
// there then, so they keep apart.
const monRoot = "/var/lib/dravoip/mon"

// monMaxSec bounds the life of a monitor unit, should no run stop it.
const monMaxSec = 3600

// vmUnit is a sampler on a VM: a transient systemd unit that writes the
// files in monRoot/<runID>. It has an ID, a state systemctl reports, a
// stop and a lifetime, and goes on when ssh drops.
type vmUnit struct {
	d          Deps
	vm, unit   string
	script     string
	recs       []MonitorRecord
	remoteFile []string
	sent       bool // systemd-run went out: the unit may run
}

func newVMUnit(d Deps, rc RunContext, vm, kind, script string, sources, files []string) *vmUnit {
	u := &vmUnit{d: d, vm: vm, unit: "dravoip-mon-" + rc.RunID + "-" + kind, script: script}
	for i, f := range files {
		u.recs = append(u.recs, MonitorRecord{Source: sources[i], Host: vm, File: path.Join("lab", strings.TrimSuffix(f, ".txt")+"-"+vm+".txt")})
		u.remoteFile = append(u.remoteFile, path.Join(monRoot, rc.RunID, f))
	}
	return u
}

// A unit is ready at its first sample, checked every unitPoll.
const (
	unitPoll  = 250 * time.Millisecond
	unitReady = 10 * time.Second
)

func (u *vmUnit) start(ctx context.Context) error {
	// --collect: a unit that ends failed, by RuntimeMaxSec too, is unloaded
	// instead of listed until reset-failed.
	u.sent = true
	_, err := u.d.vm(ctx, u.vm, "sudo", "-n", "systemd-run", "--unit", u.unit, "--collect", "--property", "RuntimeMaxSec="+strconv.Itoa(monMaxSec),
		"--quiet", "--", "sh", "-c", u.script, "sh", path.Dir(u.remoteFile[0]))
	for deadline := u.d.Mono() + unitReady; err == nil; {
		if _, err = u.d.vm(ctx, u.vm, "test", "-s", u.remoteFile[0]); err == nil {
			break
		}
		if u.d.Mono() >= deadline {
			err = fmt.Errorf("no sample within %v: %w", unitReady, err)
			break
		}
		err = u.d.Sleep(ctx, unitPoll)
	}
	now := u.d.Now()
	for i := range u.recs {
		u.recs[i].Ready, u.recs[i].From = err == nil, now
		if err != nil {
			u.recs[i].End = EndFailedToStart
		}
	}
	if err != nil {
		return fmt.Errorf("unit %s on %s: %w", u.unit, u.vm, err)
	}
	return nil
}

// state is what systemctl is-active prints.
func (u *vmUnit) state(ctx context.Context) (string, error) {
	out, err := u.d.vm(ctx, u.vm, "sh", "-c", `systemctl is-active "$1" || true`, "sh", u.unit)
	return strings.TrimSpace(string(out)), err
}

// stop stops a unit once systemd-run went out, ready or not, and confirms
// it stopped. It does not fetch the files; collect does, for every unit
// of a VM at once.
func (u *vmUnit) stop(ctx context.Context) []MonitorRecord {
	if !u.sent {
		return u.recs
	}
	st, err := u.state(ctx)
	end := EndStopped
	if err == nil && st != "active" {
		end = EndExitedEarly
	}
	// A unit that never got ready may still run: it is stopped too.
	if err == nil {
		_, err = u.d.vm(ctx, u.vm, "sudo", "-n", "systemctl", "stop", u.unit)
	}
	if err == nil {
		if st, err = u.state(ctx); err == nil && st == "active" {
			err = errors.New("still active")
		}
	}
	if err != nil {
		end = EndLost
	}
	if !u.recs[0].Ready {
		return u.recs
	}
	for i := range u.recs {
		u.recs[i].End, u.recs[i].To = end, u.d.Now()
	}
	return u.recs
}

// collect fetches the monitor files of run rc from vm into the run's lab
// directory under their record names and counts their samples. A file it
// cannot fetch or read makes its record lost.
func collect(ctx context.Context, d Deps, rc RunContext, vm string, recs []MonitorRecord) []MonitorRecord {
	v, err := d.Lab.VM(vm)
	tmp := filepath.Join(rc.Dir, "lab", ".mon-"+vm)
	if err == nil {
		err = os.MkdirAll(tmp, 0o700)
	}
	if err == nil {
		_, err = lab.PullFiles(ctx, d.Exec, d.SSH, v.Mgmt, path.Join(monRoot, rc.RunID), tmp)
	}
	for i, r := range recs {
		if !r.Ready {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(r.File), "-"+vm+".txt") + ".txt"
		rerr := err
		if rerr == nil {
			rerr = os.Rename(filepath.Join(tmp, name), filepath.Join(rc.Dir, r.File))
		}
		if rerr == nil {
			recs[i].Samples, recs[i].LastSample, rerr = samples(filepath.Join(rc.Dir, r.File))
		}
		if rerr != nil {
			recs[i].End = EndLost
		}
	}
	_ = os.RemoveAll(tmp)
	return recs
}

// samples counts a sample file's lines and reads the last one's time.
func samples(file string) (int, time.Time, error) {
	f, err := os.Open(file)
	if err != nil {
		return 0, time.Time{}, err
	}
	defer func() { _ = f.Close() }() // read only
	n, last := 0, time.Time{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		ns, _, _ := strings.Cut(sc.Text(), " ")
		t, err := strconv.ParseInt(ns, 10, 64)
		if err != nil {
			return n, last, fmt.Errorf("%s line %d: %w", file, n+1, err)
		}
		n, last = n+1, time.Unix(0, t)
	}
	return n, last, sc.Err()
}

// stealScript samples the first line of /proc/stat every second.
const stealScript = `mkdir -p "$1" && cd "$1" && while :; do
  printf '%s %s\n' "$(date +%s%N)" "$(head -n 1 /proc/stat)" >> steal.txt; sleep 1
done`

// stealMonitors sample steal time on each machine of rc.Sets.Steal: the
// lab host in g0run, each VM in a unit.
func stealMonitors(d Deps, rc RunContext) []watch {
	var ws []watch
	for _, m := range rc.Sets.Steal {
		if m == lab.HostRole {
			ws = append(ws, &hostSampler{d: d, file: filepath.Join(rc.Dir, "lab", "steal-"+m+".txt"),
				rec: MonitorRecord{Source: "steal-time", Host: m, File: "lab/steal-" + m + ".txt"},
				read: func(context.Context) (string, error) {
					b, err := fs.ReadFile(hostRoot, "proc/stat")
					line, _, _ := strings.Cut(string(b), "\n")
					return line, err
				}})
			continue
		}
		ws = append(ws, newVMUnit(d, rc, m, "steal", stealScript, []string{"steal-time"}, []string{"steal.txt"}))
	}
	return ws
}

// watch is one monitor of a run: ready when start returns nil, and its
// records once stopped.
type watch interface {
	start(ctx context.Context) error
	stop(ctx context.Context) []MonitorRecord
}
