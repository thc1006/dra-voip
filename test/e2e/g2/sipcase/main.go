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

// Command sipcase places and checks the G2 cases whose calls are placed
// by scripted UAs.
//
// kind places one variant's two UAs on the kind path cluster's network:
// the callee -b-ua with script -b, then the caller -a-ua with script -a,
// two of ua-a to ua-j, ua-b and ua-a unless set, each running the sipua
// binary -sipua in G0a's pjsua container. A script's invite step calls
// the callee at its address on NAME, whatever the script names. A
// UA without a script only answers. OUT gets each UA's in and out
// directories, the topology in topology.json, and triggers, which the
// UAs see as /triggers: the driver creates there the files the scripts
// wait for. An OUT that has triggers is refused. kind stops a UA still
// running after -limit, with the time in OUT's UA/stopped, and exits 1
// unless both UAs exited with 0.
//
// lab places the call as kind does, in containers on the UAs' VMs of the
// lab. With -calls, the caller places many calls at a time, by a JSON file
// of each call's script by its name, and the callee answers them all; then
// OUT/calls/NAME has the UAs' files of call NAME, and the steps.jsonl of a
// UA the steps of all calls. The caller holds the lab lock; SSH_DIR, an
// absolute path, has the key id_ed25519 and known_hosts. ua-e to ua-j have
// the addresses of ua-a to ua-d there, on ports of their own. Both UAs
// take RTP port -rtp if it is set. The run gets the ID -run, or one of its
// own; it does not start beside the containers of any run but those of
// -beside. lab makes OUT's triggers and refuses an OUT that has one. It
// creates the files put there, empty, on the VMs, and keeps each UA's
// steps.jsonl so far in live/UA. triggers.tsv has the times of each file
// by this machine's clock, while steps.jsonl has the VM's. The UAs'
// outputs come at the end. OUT also gets the run ID in run-id, and the
// topology in topology.json, without relays, as Kamailio picks the relay.
// With -kamailio the UAs send their SIP to Kamailio there, not on cp.
// With -registrar, which goes with neither -calls nor -kamailio, both UAs
// register there by their names and send it their calls in Kamailio's
// place, and the caller calls -number.
//
// query sends the RTPengine query of call -call to the relay whose gate
// listens at -relay, with the gate's keys -claim and -epoch, by running
// the ngquery command NGQUERY with its flags added. A query of a call the
// gate's epoch never saw stops the gate, so query refuses, sending
// nothing, unless the pcap file -capture, the NG traffic to the gates as
// written so far, shows an offer of the call to -relay under those keys
// that the gate answered ok. It appends what it did to
// queries/queries.jsonl in -out and exits 1 unless it got a reply.
//
// judge judges the run of a case in DIR, which kind and the driver left
// there, by the batch of environment -env of the approved oracle whose
// SHA-256 is -oracle. It prints each observation and exits 1 unless all
// hold. A run of m08 or m14 has the bystander's call in DIR as the other
// cases have theirs, and each other call, from ua-c to ua-d, in
// DIR/calls/NAME. That of m06-hold has the second call in DIR/second,
// Kamailio's Pods in kamailio-pods.json, and what kamcmd printed for the
// rtpengine module's count of entries before and after the second call in
// total-before.txt and total-after.txt. Of ng15 it judges the variant
// untracked.
//
// Usage:
//
//	sipcase kind -network NAME -subnet CIDR -kamailio IP -sipua BIN -out DIR [-a SCRIPT] [-b SCRIPT] [-a-ua ua-a] [-b-ua ua-b] [-limit 3m]
//	sipcase lab -ssh SSH_DIR -sipua BIN -out DIR [-a SCRIPT] [-b SCRIPT] [-calls FILE] [-a-ua ua-a] [-b-ua ua-b] [-rtp PORT] [-run ID] [-beside ID]... [-limit 3m]
//	            [-kamailio IP] [-registrar IP -realm REALM -password PASSWORD -number NUMBER]
//	sipcase query -capture PCAP -relay IP:PORT -claim UID -epoch EPOCH -call ID -out DIR NGQUERY [ARG]...
//	sipcase judge -oracle SHA256 -env ENV m06-hold|m06-long|m08|m09|m09-change|m09-refused|m09-restart|m13|m14|m19|ng13|ng14|ng15 DIR
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/containers"
)

const usage = `usage: sipcase kind -network NAME -subnet CIDR -kamailio IP -sipua BIN -out DIR [-a SCRIPT] [-b SCRIPT] [-a-ua ua-a] [-b-ua ua-b] [-limit 3m]
       sipcase lab -ssh SSH_DIR -sipua BIN -out DIR [-a SCRIPT] [-b SCRIPT] [-calls FILE] [-a-ua ua-a] [-b-ua ua-b] [-rtp PORT] [-run ID] [-beside ID]... [-limit 3m]
                   [-kamailio IP] [-registrar IP -realm REALM -password PASSWORD -number NUMBER]
       sipcase query -capture PCAP -relay IP:PORT -claim UID -epoch EPOCH -call ID -out DIR NGQUERY [ARG]...
       sipcase judge -oracle SHA256 -env ENV m06-hold|m06-long|m08|m09|m09-change|m09-refused|m09-restart|m13|m14|m19|ng13|ng14|ng15 DIR
SSH_DIR is an absolute path.`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "query" {
		return query(ctx, args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "lab" {
		return labMain(ctx, args[1:], stderr)
	}
	if len(args) > 0 && args[0] == "judge" {
		return judge(args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "kind" {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	network := fs.String("network", "", "")
	subnet := fs.String("subnet", "", "")
	kamailio := fs.String("kamailio", "", "")
	sipua := fs.String("sipua", "", "")
	out := fs.String("out", "", "")
	a := fs.String("a", "", "")
	b := fs.String("b", "", "")
	caller := fs.String("a-ua", "ua-a", "")
	callee := fs.String("b-ua", "ua-b", "")
	limit := fs.Duration("limit", 3*time.Minute, "")
	err := fs.Parse(args[1:])
	if err != nil || fs.NArg() > 0 || *network == "" || *sipua == "" || *out == "" || *caller == *callee || *limit <= 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	p, err := netip.ParsePrefix(*subnet)
	k, kerr := netip.ParseAddr(*kamailio)
	if err != nil || kerr != nil {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	t, err := g2.CallTopology(*network, p, k, 10)
	dir, derr := filepath.Abs(*out)
	rt, rerr := containers.New()
	if err == nil && derr == nil && rerr == nil {
		err = kind(ctx, rt, t, dir, *sipua, *caller, *callee, map[string]string{*caller: *a, *callee: *b}, *limit)
	}
	if err := errors.Join(err, derr, rerr); err != nil {
		_, _ = fmt.Fprintf(stderr, "sipcase: %v\n", err)
		return 1
	}
	return 0
}
