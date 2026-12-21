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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/offline"
)

// offered returns the from-tag of an offer of call that the capture at
// pcap shows sent to relay with the gate's keys claim and epoch, and
// answered ok by relay.
func offered(pcap string, relay netip.AddrPort, claim, epoch, call string) (string, error) {
	udps, _, err := capture.ReadUDP(pcap)
	if err != nil {
		return "", err
	}
	for _, u := range udps {
		cookie, offer := ngDict(u.Payload)
		if u.Dst != relay || offer["command"] != "offer" || offer["call-id"] != call ||
			offer["dra-claim-uid"] != claim || offer["dra-relay-epoch"] != epoch {
			continue
		}
		if slices.ContainsFunc(udps, func(r capture.UDP) bool {
			c, reply := ngDict(r.Payload)
			return r.Src == relay && r.Dst == u.Src && c == cookie && reply["result"] == "ok"
		}) {
			tag, _ := offer["from-tag"].(string)
			return tag, nil
		}
	}
	return "", fmt.Errorf("no offer of call %s to %v under Claim UID %s and epoch %s was answered ok", call, relay, claim, epoch)
}

// ngDict returns the cookie and dictionary of the NG message b, the
// dictionary nil when b has none.
func ngDict(b []byte) (string, map[string]any) {
	cookie, rest, _ := bytes.Cut(b, []byte(" "))
	v, _, _ := offline.DecodeBencode(rest, 0) // nil on an error
	d, _ := v.(map[string]any)
	return string(cookie), d
}

// A queryRecord is one line of the run directory's queries/queries.jsonl:
// a query sent with its reply or error, or one refused before anything
// was sent.
type queryRecord struct {
	At        time.Time `json:"at"`
	Relay     string    `json:"relay"`
	ClaimUID  string    `json:"claimUID"`
	Epoch     string    `json:"epoch"`
	CallID    string    `json:"callID"`
	Refused   string    `json:"refused,omitempty"`
	RequestID string    `json:"requestID,omitempty"`
	Reply     []byte    `json:"reply,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// query is the query subcommand of the package comment.
func query(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	pcap := fs.String("capture", "", "")
	relay := fs.String("relay", "", "")
	claim := fs.String("claim", "", "")
	epoch := fs.String("epoch", "", "")
	call := fs.String("call", "", "")
	out := fs.String("out", "", "")
	err := fs.Parse(args)
	r, rerr := netip.ParseAddrPort(*relay)
	if err != nil || rerr != nil || fs.NArg() == 0 || slices.Contains([]string{*pcap, *claim, *epoch, *call, *out}, "") {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	rec := queryRecord{At: time.Now().UTC(), Relay: r.String(), ClaimUID: *claim, Epoch: *epoch, CallID: *call}
	tag, err := offered(*pcap, r, *claim, *epoch, *call)
	if err != nil {
		rec.Refused = err.Error()
	} else {
		err = ask(ctx, fs.Args(), &rec, tag)
	}
	if err := errors.Join(err, keep(filepath.Join(*out, "queries"), rec)); err != nil {
		_, _ = fmt.Fprintf(stderr, "sipcase: query: %v\n", err)
		return 1
	}
	return 0
}

// ask runs ngq, the ngquery command, for the query of rec with from-tag
// tag, and keeps in rec the request ID and the reply or error.
func ask(ctx context.Context, ngq []string, rec *queryRecord, tag string) error {
	rec.RequestID = fmt.Sprintf("sipcase-query-%d", rec.At.UnixNano())
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, ngq[0], slices.Concat(ngq[1:], []string{"-ng", rec.Relay, "-call-id", rec.CallID,
		"-key", "from-tag=" + tag, "-key", "dra-proto=2", "-key", "dra-claim-uid=" + rec.ClaimUID,
		"-key", "dra-relay-epoch=" + rec.Epoch, "-key", "dra-request-id=" + rec.RequestID})...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		rec.Error = fmt.Sprintf("ngquery: %v: %s", err, bytes.TrimSpace(stderr.Bytes()))
		return errors.New(rec.Error)
	}
	rec.Reply = stdout.Bytes()
	return nil
}

// keep appends rec to queries.jsonl in dir.
func keep(dir string, rec queryRecord) error {
	b, err := json.Marshal(rec)
	if err == nil {
		err = os.MkdirAll(dir, 0o755)
	}
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, "queries.jsonl"), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}
