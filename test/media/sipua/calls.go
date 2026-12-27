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

package sipua

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Calls are the calls that a UA has at the same time on one SIP socket. The
// Call is what they share: each has an RTP port of its own, from RTP on in
// steps of two, and a play file with the markers of USER/NAME.
type Calls struct {
	Call
	// Scripts are the calls that the UA places, by name. Without any it
	// answers each call that comes, which has the caller's name for it.
	Scripts map[string][]Step
}

// callName is what a call may be named: it is a directory, and the
// Call-ID up to its "@".
var callName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ReadCalls reads the scripts of calls, a JSON object of each call's list of
// steps by its name.
func ReadCalls(r io.Reader) (map[string][]Step, error) {
	var in map[string]json.RawMessage
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return nil, err
	}
	calls := map[string][]Step{}
	for name, b := range in {
		steps, err := ReadScript(strings.NewReader(string(b)))
		switch {
		case err != nil:
			return nil, fmt.Errorf("call %s: %w", name, err)
		case !callName.MatchString(name):
			return nil, fmt.Errorf("call name %q", name)
		case len(steps) == 0 || steps[0].Action != "invite" || steps[0].CallID != "":
			return nil, fmt.Errorf("call %s does not start with an invite without a Call-ID", name)
		}
		calls[name] = steps
	}
	return calls, nil
}

// Run runs the calls it places until each has ended, or answers calls until
// ctx ends, which ends the calls that run as it does in Call.Run. Each call
// writes its files into the directory of its name in out, with an exit-status
// as that of a UA that had only this call. Of out's own files,
// steps.jsonl has the steps of all calls, and sip.log, there once the SIP
// socket is bound, the messages of no call.
func (c Calls) Run(ctx context.Context, out string) error {
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(c.SIP))
	if err != nil {
		return err
	}
	return c.run(ctx, conn, out)
}

// run is Run on the SIP socket conn, which it closes.
func (c Calls) run(ctx context.Context, conn *net.UDPConn, out string) error {
	logs := map[string]*logQueue{}
	for _, name := range []string{"steps.jsonl", "sip.log"} {
		f, err := os.Create(filepath.Join(out, name))
		if err != nil {
			return errors.Join(err, closeLogs(logs), conn.Close())
		}
		logs[name] = newLogQueue(f, queueLines)
	}
	c.allSteps = logs["steps.jsonl"]
	r := &callsRunner{Calls: c, ctx: ctx, conn: conn, out: out, lines: map[string]*line{}}
	for _, name := range slices.Sorted(maps.Keys(c.Scripts)) {
		steps := slices.Clone(c.Scripts[name])
		steps[0].CallID = name + "@" + rand.Text()
		r.start(name, steps[0].CallID, steps)
	}
	read := make(chan struct{})
	go func() {
		r.read(logs["sip.log"])
		close(read)
	}()
	if len(c.Scripts) == 0 {
		<-ctx.Done()
	}
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	r.calls.Wait()
	err := conn.Close()
	<-read
	return errors.Join(append(r.errs, err, closeLogs(logs))...)
}

// A callsRunner is the state of Calls that run.
type callsRunner struct {
	Calls
	ctx   context.Context
	conn  *net.UDPConn
	out   string
	calls sync.WaitGroup

	mu     sync.Mutex
	closed bool             // no call starts any more
	lines  map[string]*line // by Call-ID, also of calls that ended
	errs   []error
}

// start runs call name with Call-ID id. The caller holds mu, or no other
// goroutine has r yet.
func (r *callsRunner) start(name, id string, steps []Step) *line {
	c := r.Call
	c.Steps, c.Play.UA = steps, r.User+"/"+name
	if c.RTP != 0 { // the system picks each
		c.RTP += uint16(2 * len(r.lines))
	}
	l := &line{UDPConn: r.conn, in: make(chan packet, 64)}
	r.lines[id] = l
	r.calls.Go(func() {
		dir := filepath.Join(r.out, name)
		err := os.Mkdir(dir, 0o755)
		if err == nil {
			err = c.runOn(r.ctx, l, dir)
			err = errors.Join(err, WriteExit(dir, err))
		}
		if err != nil {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.errs = append(r.errs, fmt.Errorf("call %s: %w", name, err))
		}
	})
	return l
}

// ExitCode is the exit status of a UA that ran with err: 0 without one, 3
// when a log lacks a line, else 1.
func ExitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrLog):
		return 3
	}
	return 1
}

// WriteExit writes the exit-status of a UA that ran with err into dir.
func WriteExit(dir string, err error) error {
	return os.WriteFile(filepath.Join(dir, "exit-status"), fmt.Appendf(nil, "%d\n", ExitCode(err)), 0o644)
}

// read hands each message that comes to its call, and an INVITE of a new
// call to a call of its own if the UA answers calls, until the socket is
// closed. A message of no call goes into log.
func (r *callsRunner) read(log io.Writer) {
	buf := make([]byte, 65535)
	for {
		n, from, err := r.conn.ReadFromUDP(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		m, perr := Parse(buf[:n])
		if err != nil || perr != nil {
			continue
		}
		id := m.Get("call-id")
		name, _, _ := strings.Cut(id, "@")
		r.mu.Lock()
		l := r.lines[id]
		if l == nil && !r.closed && len(r.Scripts) == 0 && strings.HasPrefix(m.Start, "INVITE ") && callName.MatchString(name) {
			l = r.start(name, id, nil)
		}
		r.mu.Unlock()
		if l == nil {
			_, _ = fmt.Fprintf(log, "%s recv %s\n", time.Now().UTC().Format(time.RFC3339Nano), m.Summary())
			continue
		}
		select {
		case l.in <- packet{slices.Clone(buf[:n]), from}:
		default: // a call that ended, or one that does not keep up
		}
	}
}

type packet struct {
	b    []byte
	from *net.UDPAddr
}

// A line is the SIP socket as one call sees it: it sends on the socket
// and gets the call's messages only.
type line struct {
	*net.UDPConn
	in       chan packet
	deadline time.Time
}

func (l *line) SetReadDeadline(t time.Time) error {
	l.deadline = t
	return nil
}

func (l *line) ReadFromUDP(b []byte) (int, *net.UDPAddr, error) {
	select {
	case p := <-l.in:
		return copy(b, p.b), p.from, nil
	case <-time.After(time.Until(l.deadline)):
		return 0, nil, os.ErrDeadlineExceeded
	}
}
