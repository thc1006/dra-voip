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

// Command ngsend sends NG requests with their keys as written to a relay's
// NG port and records each reply.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
)

const usage = `usage: ngsend -ng IP:PORT -requests FILE -claim UID -epoch EPOCH [-known CALL-ID,...] [-timeout 1s]

ngsend sends, in order, the NG requests of FILE, each a JSON object
{"name": N, "at": "200ms", "entries": [[KEY, VALUE], ...]}, a value a
string or a list of values, the entries in the order given and repeated
keys kept, each request no earlier than its "at" from the start. Each goes
under a cookie of its own up to three times, waiting the timeout for a
reply with that cookie. It writes a JSON line per request to stdout. Exit
status: 0 when every request was sent, 1 when one could not be, 2 for a
usage error.

Before it sends anything, ngsend refuses a requests file with a request
that could end the gate of Claim UID and epoch: one that is not an offer,
names a call-id not in -known, and passes the gate's checks of repeated
keys, dra-proto "2", the Claim UID and epoch, and a dra-request-id,
call-id and from-tag. The gate checks more, such as the keys, flags and
command it allows, so ngsend also refuses some requests the gate would
refuse.`

// tries is how often a request is sent when no reply comes.
const tries = 3

// A record is the line ngsend writes for one request.
type record struct {
	Name    string      `json:"name"`
	Sent    []byte      `json:"sent"`
	SentAt  []time.Time `json:"sentAt"`
	Reply   []byte      `json:"reply,omitempty"`
	ReplyAt time.Time   `json:"replyAt,omitzero"`
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("ngsend", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	ng := f.String("ng", "", "")
	file := f.String("requests", "", "")
	timeout := f.Duration("timeout", time.Second, "")
	claim := f.String("claim", "", "")
	epoch := f.String("epoch", "", "")
	known := f.String("known", "", "")
	err := f.Parse(args)
	var addr netip.AddrPort
	var ep ids.EpochID
	var reqs []request
	switch {
	case err != nil:
	case *claim == "":
		err = errors.New("no -claim")
	case *timeout <= 0:
		err = fmt.Errorf("timeout %v", *timeout)
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	default:
		var b []byte
		if ep, err = ids.ParseEpochID(*epoch); err == nil {
			b, err = os.ReadFile(*file)
		}
		if err == nil {
			addr, err = netip.ParseAddrPort(*ng)
		}
		if err == nil {
			reqs, err = readRequests(bytes.NewReader(b))
		}
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ngsend: %v\n%s\n", err, usage)
		return 2
	}
	g := guard{claim: *claim, epoch: ep.String(), known: strings.Split(*known, ",")}
	for _, r := range reqs {
		err = errors.Join(err, g.check(r))
	}
	if err == nil {
		err = send(ctx, addr, reqs, *timeout, time.Now(), stdout)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ngsend: %v\n", err)
		return 1
	}
	return 0
}

// send sends each of reqs no earlier than its at after start, and writes a
// record of each to w.
func send(ctx context.Context, addr netip.AddrPort, reqs []request, timeout time.Duration, start time.Time, w io.Writer) error {
	c, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(addr))
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = c.SetReadDeadline(time.Now()) })
	defer stop()
	enc := json.NewEncoder(w)
	for _, r := range reqs {
		select {
		case <-time.After(time.Until(start.Add(r.at))):
		case <-ctx.Done():
			return ctx.Err()
		}
		rec, err := exchange(ctx, c, r, timeout)
		if err := enc.Encode(rec); err != nil {
			return err
		}
		if err != nil {
			return fmt.Errorf("request %s: %w", r.name, err)
		}
	}
	return nil
}

// exchange sends r under a new cookie and returns its record.
func exchange(ctx context.Context, c *net.UDPConn, r request, timeout time.Duration) (record, error) {
	b := make([]byte, 6)
	_, _ = rand.Read(b) // never fails
	cookie := hex.EncodeToString(b)
	msg := encode(cookie, r.entries)
	rec := record{Name: r.name, Sent: msg}
	buf := make([]byte, 65536)
	for range tries {
		rec.SentAt = append(rec.SentAt, time.Now())
		if _, err := c.Write(msg); err != nil {
			return rec, err
		}
		if err := c.SetReadDeadline(time.Now().Add(timeout)); err != nil {
			return rec, err
		}
		for {
			n, err := c.Read(buf)
			if ctx.Err() != nil {
				return rec, ctx.Err()
			}
			if errors.Is(err, os.ErrDeadlineExceeded) {
				break
			}
			if err != nil {
				return rec, err
			}
			if bytes.HasPrefix(buf[:n], []byte(cookie+" ")) {
				rec.Reply, rec.ReplyAt = bytes.Clone(buf[:n]), time.Now()
				return rec, nil
			}
		}
	}
	return rec, nil
}
