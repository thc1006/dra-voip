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
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/internal/ids"
	"github.com/thc1006/dra-voip/test/media/capture"
)

const usage = `usage: ngsend -ng IP:PORT -requests FILE -claim UID -epoch EPOCH [-known CALL-ID,...] [-timeout 1s]
       ngsend -ng IP:PORT -replay PCAP -claim UID -epoch EPOCH [-call CALL-ID] [-timeout 1s]
       ngsend -template ng02 -claim UID -epoch EPOCH -other-claim UID -other-epoch EPOCH

ngsend sends, in order, the NG requests of FILE, each a JSON object
{"name": N, "at": "200ms", "entries": [[KEY, VALUE], ...]}, a value a
string or a list of values, the entries in the order given and repeated
keys kept, each request no earlier than its "at" from the start. Each goes
under a cookie of its own up to three times, waiting the timeout for a
reply with that cookie; a request that the port refuses gets none. It
writes a JSON line per request to stdout. Exit status: 0 when every request
was sent, 1 when one could not be, 2 for a usage error.

Before it sends anything, ngsend refuses a requests file with a request
that could end the gate of Claim UID and epoch: one that is not an offer,
names a call-id not in -known, and passes the gate's checks of repeated
keys, dra-proto "2", the Claim UID and epoch, and a dra-request-id,
call-id and from-tag. The gate checks more, such as the keys, flags and
command it allows, so ngsend also refuses some requests the gate would
refuse.

With -replay, ngsend sends instead each datagram of the capture PCAP
that carries the Claim UID and epoch, and with -call the call-id,
unchanged, in the order captured, one after the other. A request that
repeats an earlier one is not sent again, and stderr says how many do.
The guard passes them, as each has already gone to the gate of those
keys. ngsend refuses, with exit status 2, a capture with frames cut
short, that ends inside a record, or that has two different requests
with one cookie. It cannot tell that whole records are missing at the
end, as a stopped tcpdump -U can leave a capture. It does not send a
request whose fragments could not be put together; stderr says how many
fragments, of requests or not, were left out.

With -template ng02, ngsend writes to stdout, as a requests file, the
offers of the NG02 case that the gate of Claim UID and epoch refuses at its
key check: without a key, with a key twice, dra-proto "3", or with the
other relay's epoch or Claim UID and epoch.`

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
	replay := f.String("replay", "", "")
	timeout := f.Duration("timeout", time.Second, "")
	claim := f.String("claim", "", "")
	epoch := f.String("epoch", "", "")
	known := f.String("known", "", "")
	call := f.String("call", "", "")
	tmpl := f.String("template", "", "")
	otherClaim := f.String("other-claim", "", "")
	otherEpoch := f.String("other-epoch", "", "")
	err := f.Parse(args)
	var addr netip.AddrPort
	var ep ids.EpochID
	var reqs []request
	switch {
	case err != nil:
	case *claim == "":
		err = errors.New("no -claim")
	case *file != "" && *replay != "":
		err = errors.New("both -requests and -replay")
	case *call != "" && *replay == "":
		err = errors.New("-call without -replay")
	case *timeout <= 0:
		err = fmt.Errorf("timeout %v", *timeout)
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	case *tmpl != "" && (*ng != "" || *file != "" || *replay != ""):
		err = errors.New("-template with -ng, -requests or -replay")
	case *tmpl != "":
		var other ids.EpochID
		if *tmpl != "ng02" || *otherClaim == "" {
			err = fmt.Errorf("template %q with -other-claim %q", *tmpl, *otherClaim)
		} else if ep, err = ids.ParseEpochID(*epoch); err == nil {
			other, err = ids.ParseEpochID(*otherEpoch)
		}
		switch {
		case err != nil:
		case *otherClaim == *claim:
			err = errors.New("-other-claim is -claim")
		case other == ep:
			err = errors.New("-other-epoch is -epoch")
		}
		b := make([]byte, 4)
		_, _ = rand.Read(b) // never fails
		reqs = ng02(*claim, ep.String(), [2]string{*otherClaim, other.String()}, hex.EncodeToString(b))
	default:
		if ep, err = ids.ParseEpochID(*epoch); err == nil {
			addr, err = netip.ParseAddrPort(*ng)
		}
		if err == nil && *replay != "" {
			reqs, err = captured(*replay, *claim, ep, *call, stderr)
		} else if err == nil {
			var b []byte
			if b, err = os.ReadFile(*file); err == nil {
				reqs, err = readRequests(bytes.NewReader(b))
			}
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
	if err == nil && *tmpl != "" {
		err = writeRequests(stdout, reqs)
	} else if err == nil {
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

// exchange sends r, under a new cookie unless it was captured, and returns
// its record.
func exchange(ctx context.Context, c *net.UDPConn, r request, timeout time.Duration) (record, error) {
	msg := r.captured
	if msg == nil {
		b := make([]byte, 6)
		_, _ = rand.Read(b) // never fails
		msg = encode(hex.EncodeToString(b), r.entries)
	}
	cookie, _, _ := strings.Cut(string(msg), " ")
	rec := record{Name: r.name, Sent: msg}
	buf := make([]byte, 65536)
	for range tries {
		rec.SentAt = append(rec.SentAt, time.Now())
		_, err := c.Write(msg)
		if errors.Is(err, syscall.ECONNREFUSED) { // of the last one sent
			_, err = c.Write(msg)
		}
		if err != nil {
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
			if errors.Is(err, syscall.ECONNREFUSED) {
				continue // sent, and no one listens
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

// captured returns the requests of the capture at path that carry claim and
// epoch, and call unless it is "", each a datagram as captured, and says on stderr if it has fragments
// that were not put together or requests that repeat an earlier one, as
// retransmissions do. A repeat is left out, and a cookie on two different
// requests is an error, as exchange tells replies apart by the cookie.
func captured(path, claim string, epoch ids.EpochID, call string, stderr io.Writer) ([]request, error) {
	udps, st, err := capture.ReadUDP(path)
	if err != nil {
		return nil, err
	}
	if st.Truncated > 0 || st.IncompleteTail {
		return nil, fmt.Errorf("%s is incomplete: %d frames cut short, ends inside a record: %t", path, st.Truncated, st.IncompleteTail)
	}
	if st.FragmentsDropped > 0 {
		// They may all be a long reply's, so the replay goes on.
		_, _ = fmt.Fprintf(stderr, "ngsend: %s has %d fragments not put together; a request among them is not sent\n", path, st.FragmentsDropped)
	}
	keys := [][]byte{appendValue(appendValue(nil, "dra-claim-uid"), claim), appendValue(appendValue(nil, "dra-relay-epoch"), epoch.String())}
	if call != "" {
		keys = append(keys, appendValue(appendValue(nil, "call-id"), call))
	}
	var reqs []request
	repeats := 0
	seen := map[string][]byte{}
	for _, u := range udps {
		cookie, body, ok := bytes.Cut(u.Payload, []byte(" "))
		if !ok || slices.ContainsFunc(keys, func(k []byte) bool { return !bytes.Contains(body, k) }) {
			continue
		}
		if first, ok := seen[string(cookie)]; ok {
			if !bytes.Equal(first, u.Payload) {
				return nil, fmt.Errorf("%s has two different requests with the cookie %q", path, cookie)
			}
			repeats++
			continue
		}
		seen[string(cookie)] = u.Payload
		reqs = append(reqs, request{name: strconv.Itoa(len(reqs) + 1), captured: u.Payload})
	}
	if repeats > 0 {
		_, _ = fmt.Fprintf(stderr, "ngsend: %s has %d repeated requests; each request is sent once\n", path, repeats)
	}
	if len(reqs) == 0 {
		return nil, fmt.Errorf("no NG request of Claim UID %s, epoch %s and call-id %q in %s", claim, epoch, call, path)
	}
	return reqs, nil
}
