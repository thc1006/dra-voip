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
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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

// stealMonitors sample steal time on the lab host, in g0run.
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
	}
	return ws
}

// watch is one monitor of a run: ready when start returns nil, and its
// records once stopped.
type watch interface {
	start(ctx context.Context) error
	stop(ctx context.Context) []MonitorRecord
}
