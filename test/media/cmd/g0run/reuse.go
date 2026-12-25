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
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	mediacapture "github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/faults"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/g0a/cli"
	"github.com/thc1006/dra-voip/test/media/lab"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

// reuseRun is a seam for tests.
var reuseRun = g0a.RunReuse

// heardLevel is the level of the old sender's tone in a later UA's
// recording from which the later call heard it.
const heardLevel = 0.1

// reuseOut is what g0run reuse writes: the reuse of the old sender's
// relay port, and the level of its tone in each later UA's recording.
type reuseOut struct {
	faults.PortReuseRun
	OfferFlags  []string           `json:"offerFlags"`
	AnswerFlags []string           `json:"answerFlags"`
	Levels      map[string]float64 `json:"levels"`
	Heard       bool               `json:"heard"`
}

const reuseUsage = `usage: g0run reuse -out-root DIR [-offer FLAGS] [-answer FLAGS] [-max 80] [-nftclock PATH]
       g0run reuse -dir DIR -g2 G2DIR

reuse calls ua-b from ua-a through relay-1 for 10 s, while nftclock at
PATH, _output/bin/nftclock by default, in ua-b's network namespace drops
every BYE to ua-b, so that ua-b keeps sending to its relay port. Then
ua-c calls ua-d through relay-1 for 5 s, every 8 s, until a later call
gets ua-b's relay port or after -max calls. FLAGS, a list split at
spaces, are added to rtpengine_offer's or rtpengine_answer's. In a new
directory named by the run ID under DIR, printed first on stdout, it
writes reuse.json, also to stdout: the reuse, how many of ua-b's packets
reached the port and were sent on to ua-c or ua-d while that call
lasted, and the level of ua-b's tone in their recordings, but none when
its capture is not whole, as send-gaps checks it. It holds the run lock
as vad does. With -dir it runs nothing and writes to stdout only, from
the finished g0run lab-pair -later run in DIR, whose relay-1 G2DIR
describes as for send-gaps, without FLAGS. Exit status as for vad.`

// readReuse reads the run in dir on t, whose later calls are of ua-c and
// ua-d while ua-b goes on sending to relay. Its Levels are nil when the
// capture is not whole.
func readReuse(dir string, t topology.Topology, relay topology.Relay) (reuseOut, error) {
	udps, err := g0a.ReadBridgeCapture(dir)
	if err != nil {
		return reuseOut{}, err
	}
	b, _ := t.UA("ua-b")
	c, _ := t.UA("ua-c")
	d, _ := t.UA("ua-d")
	out := reuseOut{PortReuseRun: faults.PortReuse(udps, relay, netip.AddrPortFrom(b.IP, b.RTPPort), []netip.Addr{c.IP, d.IP}), Levels: map[string]float64{}}
	for _, ua := range []string{c.Name, d.Name} {
		_, rec, rerr := wav.Read(filepath.Join(dir, ua, "out/rec.wav"))
		_, out.Levels[ua] = faults.Loudest(rec, tone.Frequencies[b.Tone], g0a.ToneAmplitude)
		out.Heard = out.Heard || out.Levels[ua] >= heardLevel
		err = errors.Join(err, rerr)
	}
	return out, err
}

func reuseMain(args []string, stdout, stderr io.Writer) int {
	f := flag.NewFlagSet("reuse", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("out-root", "", "")
	offerFlags := f.String("offer", "", "")
	answerFlags := f.String("answer", "", "")
	calls := f.Int("max", 80, "")
	nftclock := f.String("nftclock", "_output/bin/nftclock", "")
	finished, g2dir := f.String("dir", "", ""), f.String("g2", "", "")
	err := f.Parse(args)
	switch {
	case err != nil:
	case (*finished == "") == (*root == "") || (*finished == "") != (*g2dir == ""):
		err = errors.New("needs -out-root, or -dir and -g2")
	case f.NArg() > 0:
		err = fmt.Errorf("unexpected %q", f.Args())
	case *finished != "" && f.NFlag() > 2:
		err = errors.New("-dir takes only -g2")
	case *calls < 1:
		err = fmt.Errorf("-max %d is under 1", *calls)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "g0run reuse: %v\n%s\n", err, reuseUsage)
		return 2
	}
	warn := func(err error) { _, _ = fmt.Fprintf(stderr, "g0run reuse: %v\n", err) }
	if *finished != "" {
		relay, err := relay1(*g2dir)
		var out reuseOut
		if err == nil {
			out, err = readReuse(*finished, topology.G0b(), relay)
		}
		if err == nil {
			err = json.NewEncoder(stdout).Encode(out)
		}
		if err != nil {
			warn(err)
			return 1
		}
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	bin, err := filepath.Abs(*nftclock)
	if err != nil {
		warn(err)
		return 1
	}
	rt, err := containers.New()
	if err != nil {
		warn(err)
		return 1
	}
	lock, err := cli.LockRuns(ctx, "reuse", cli.LockWait, warn)
	if err != nil {
		warn(err)
		return 1
	}
	runID := lab.NewRunID()
	dir := filepath.Join(*root, runID)
	if _, err := fmt.Fprintln(stdout, dir); err != nil {
		_ = lock.Close()
		warn(err)
		return 1
	}
	t := topology.G0a()
	relay := t.Relays[0]
	b, _ := t.UA("ua-b")
	old := netip.AddrPortFrom(b.IP, b.RTPPort)
	offer, answer := strings.Fields(*offerFlags), strings.Fields(*answerFlags)
	first, later := g0a.Call{Caller: "ua-a", Callee: b.Name, Duration: 10 * time.Second}, g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: 5 * time.Second}
	_, runErr := reuseRun(ctx, rt, g0a.TcpdumpFor(rt), dir, runID, first, later, offer, answer, *calls, bin, func(udps []mediacapture.UDP) bool {
		return faults.PortReuse(udps, relay, old, nil).Reuse != nil
	})
	_ = lock.Close()
	if !g0a.Claimed(dir, runID) {
		warn(errors.Join(runErr, errors.New("the run did not start")))
		return 1
	}
	out, err := readReuse(dir, t, relay)
	if out.Levels == nil {
		warn(errors.Join(runErr, err))
		return 1
	}
	out.OfferFlags, out.AnswerFlags = offer, answer
	js, jerr := json.Marshal(out)
	js = append(js, '\n')
	err = errors.Join(runErr, err, jerr, os.WriteFile(filepath.Join(dir, "reuse.json"), js, 0o644))
	if _, werr := stdout.Write(js); werr != nil {
		err = errors.Join(err, werr)
	}
	if err != nil {
		warn(err)
		return 1
	}
	return 0
}
