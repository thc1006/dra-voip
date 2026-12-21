//go:build dravoip_faults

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

package fault

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const defaultDir = "/var/lib/dra-voip"

// Dir holds faults.json, which the test writes, and fault-hits.log, with
// a line per fault that fired. A unit test must point it elsewhere.
var Dir = defaultDir

type entry struct {
	Point  string `json:"point"`
	Action string `json:"action"`
	Count  int    `json:"count"`
	File   string `json:"file"`  // pause until it exists
	Delay  string `json:"delay"` // time.ParseDuration
	Errno  int    `json:"errno"`
	// Filters: the entry fires only for an NG request of this command
	// whose Call-ID has this prefix.
	Command string `json:"command"`
	Call    string `json:"call"`
}

var mu sync.Mutex

// SetDir sets Dir while no point reads it.
func SetDir(dir string) {
	mu.Lock()
	defer mu.Unlock()
	Dir = dir
}

// Point fires the fault faults.json has for name, if any is left.
func Point(name string) error { return PointData(name, nil) }

// PointCall is Point for an NG request of command with Call-ID callID.
// Only it fires an entry with a filter.
func PointCall(name, command, callID string) error { return point(name, command, callID, nil) }

// PointData is Point after a step that read data, which must be the
// caller's own copy. The corrupt action inverts its first byte.
func PointData(name string, data []byte) error { return point(name, "", "", data) }

func point(name, command, callID string, data []byte) error {
	e, err := hit(name, command, callID, len(data) > 0)
	if e == nil || err != nil {
		return err
	}
	switch e.Action {
	case "kill":
		if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
			return err
		}
		select {}
	case "pause":
		for {
			if _, err := os.Stat(e.File); err == nil {
				return nil
			}
			time.Sleep(10 * time.Millisecond)
		}
	case "corrupt":
		data[0] ^= 0xff
	case "delay":
		d, _ := time.ParseDuration(e.Delay)
		time.Sleep(d)
	case "error":
		return fmt.Errorf("fault at %s: %w", name, syscall.Errno(e.Errno))
	case "reorder":
		return ErrReorder
	case "drop":
		return ErrDrop
	case "hold":
		return ErrHold
	}
	return nil
}

// Released reports whether a hold at name has ended: faults.json has no
// entry for name, or the entry's file exists. A faults.json that cannot be
// read counts as none, so that nothing stays held.
func Released(name string) bool {
	mu.Lock()
	defer mu.Unlock()
	b, err := os.ReadFile(filepath.Join(Dir, "faults.json"))
	if err != nil {
		return true
	}
	e, err := find(b, name)
	if e == nil || err != nil {
		return true
	}
	_, err = os.Stat(e.File)
	return err == nil
}

// hit returns the entry for name and logs the hit, unless the entry's
// filters do not match or the log already has count hits for it. The log
// keeps the count across restarts.
func hit(name, command, callID string, data bool) (*entry, error) {
	mu.Lock()
	defer mu.Unlock()
	if testing.Testing() && Dir == defaultDir {
		return nil, errors.New("fault: a test must set Dir")
	}
	b, err := os.ReadFile(filepath.Join(Dir, "faults.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	e, err := find(b, name)
	if e == nil || err != nil {
		return nil, err
	}
	if e.Command != "" && e.Command != command || !strings.HasPrefix(callID, e.Call) {
		return nil, nil
	}
	if e.Action == "corrupt" && !data {
		return nil, fmt.Errorf("fault at %s: nothing read to corrupt", name)
	}
	path := filepath.Join(Dir, "fault-hits.log")
	log, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	line, n := name+" "+e.Action+"\n", 0
	for l := range strings.Lines(string(log)) {
		if l == line {
			n++
		}
	}
	if n >= e.Count {
		return nil, nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = f.WriteString(line)
	return e, errors.Join(err, f.Close())
}

// find checks every entry, so that a bad file fails at any point.
func find(b []byte, name string) (*entry, error) {
	var entries []entry
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&entries); err != nil {
		return nil, fmt.Errorf("faults.json: %w", err)
	}
	if entries == nil || dec.Decode(&struct{}{}) != io.EOF {
		return nil, errors.New("faults.json: not one JSON array")
	}
	var found *entry
	seen := map[string]bool{}
	for i, e := range entries {
		if seen[e.Point] || !slices.Contains(all, e.Point) || e.Count < 1 || !e.valid() {
			return nil, fmt.Errorf("faults.json: bad or repeated entry for %q", e.Point)
		}
		seen[e.Point] = true
		if e.Point == name {
			found = &entries[i]
		}
	}
	return found, nil
}

// valid checks that the action has the parameters it needs and no others.
func (e entry) valid() bool {
	file, delay, errno := e.File != "", e.Delay != "", e.Errno != 0
	// A hold there delays every datagram to the relay.
	if e.Point == GateRequestRead && e.Command == "" {
		return false
	}
	// A delay there holds the gate's lock: one call's rollback only.
	if e.Point == GateRollbackReplyHeld && (e.Action != "delay" || e.Call == "") {
		return false
	}
	switch e.Action {
	case "kill", "corrupt":
		return !file && !delay && !errno
	case "reorder":
		return e.Point == StartRegisterEarly && !file && !delay && !errno
	case "drop":
		return e.Point == GateOfferReplyLost && !file && !delay && !errno
	case "hold":
		return e.Point == GateOwnDeleteHeld && file && !delay && !errno
	case "pause":
		return file && !delay && !errno
	case "delay":
		d, err := time.ParseDuration(e.Delay)
		return err == nil && d >= 0 && !file && !errno
	case "error":
		return e.Errno > 0 && !file && !delay
	}
	return false
}
