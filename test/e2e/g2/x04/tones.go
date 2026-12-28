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

package x04

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/wav"
)

const (
	// oracleG0b is the approved oracle whose g0b batch is the lab's.
	oracleG0b = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"
	// playSeconds is the length of sipua's play file.
	playSeconds = 1800
	// packetSamples is how much audio a packet of sipua carries.
	packetSamples = 160
)

// side is what one UA of a call heard: to its name, from its peer's.
// holes says why a part of it may be missing, outCut whether the peer's
// rtp-out.tsv has lines that cannot be read, and unplaced whether that is
// the first line of either file, from which the recording is placed.
type side struct {
	to, from string
	sip.Heard
	holes            []string
	outCut, unplaced bool
}

// readSides reads what each UA of c heard, from ua/NAME-caller and
// ua/NAME-callee in dir.
func readSides(dir string, c placed) [2]side {
	var out [2]side
	for i, name := range []string{"caller", "callee"} {
		ua, peer := c.uas[i], c.uas[1-i]
		s, d := &out[i], filepath.Join(dir, "ua", c.name+"-"+name)
		s.to, s.from = ua.Name, peer.Name
		s.Play = playfile.Spec{UA: peer.Name, Freq: tone.Frequencies[peer.Tone], Amplitude: g0a.ToneAmplitude, Seconds: playSeconds}
		var errs [3]error
		s.In, errs[0] = sip.ReadPackets(filepath.Join(d, "rtp-in.tsv"))
		s.Out, errs[1] = sip.ReadPackets(filepath.Join(dir, "ua", c.name+"-"+[]string{"callee", "caller"}[i], "rtp-out.tsv"))
		_, s.WAV, errs[2] = wav.Read(filepath.Join(d, "recv.wav"))
		who := fmt.Sprintf("%s in call %s", s.to, c.name)
		s.outCut = errs[1] != nil
		s.unplaced = slices.ContainsFunc(errs[:2], func(err error) bool { return err != nil && strings.Contains(err.Error(), ".tsv line 1: ") })
		if err := errors.Join(errs[:]...); err != nil {
			s.holes = append(s.holes, fmt.Sprintf("%s: %v", who, g0a.MaskText(dir, err.Error())))
			continue
		}
		if len(s.In) == 0 || len(s.Out) == 0 {
			s.holes = append(s.holes, who+" got no RTP, or its peer sent none")
			continue
		}
		// sipua lays the PCMU of the first SSRC out by its timestamps.
		want := 0
		for _, p := range s.In {
			if off := int(int32(p.TS - s.In[0].TS)); p.SSRC == s.In[0].SSRC && p.PT == 0 && off >= 0 {
				want = max(want, off+packetSamples)
			}
		}
		if len(s.WAV) != want {
			s.holes = append(s.holes, fmt.Sprintf("%s has a recording of %d samples, and packets of %d", who, len(s.WAV), want))
		}
		if slices.ContainsFunc(s.In, s.unsent) {
			s.holes = append(s.holes, fmt.Sprintf("%s got packets from after the end of %s's rtp-out.tsv", who, s.from))
		}
	}
	return out
}

// unsent reports whether s's peer may have sent p in a part of its
// rtp-out.tsv that is missing: the file ends before p, or lacks both p
// and other lines.
func (s side) unsent(p sip.Packet) bool {
	last := s.Out[len(s.Out)-1]
	return p.SSRC == last.SSRC && int32(p.TS-last.TS) > 0 ||
		s.outCut && !slices.ContainsFunc(s.Out, func(o sip.Packet) bool { return o.SSRC == p.SSRC && o.Seq == p.Seq && o.TS == p.TS })
}

// callExit says why the run of call name's UAs may not be whole: their
// exit status is not 0.
func callExit(dir, name string) []string {
	b, err := os.ReadFile(filepath.Join(dir, "calls", name, "exit"))
	if s := strings.TrimSpace(string(b)); err != nil || s != "0" {
		return []string{fmt.Sprintf("the exit status of call %s is %q, not 0", name, s)}
	}
	return nil
}

// labOracle returns the approved oracle and its batch of the lab.
func labOracle() (oracle.Params, oracle.Batch, error) {
	p, err := oracle.LoadByHash(oracleG0b)
	if err != nil {
		return p, oracle.Batch{}, err
	}
	b, err := p.Batch("g0b")
	return p, b, err
}

// hears judges that s's recording has its peer's tone from from to to;
// when names that time in each reason.
func (s side) hears(when string, from, to time.Time, p oracle.Params, b oracle.Batch) (fails, voids []string) {
	res, err := s.Pass(from, to, p, b)
	if err != nil {
		return nil, []string{fmt.Sprintf("%s %s: %v", s.to, when, err)}
	}
	for _, why := range res.Reasons {
		why = fmt.Sprintf("%s %s: %s", s.to, when, why)
		if res.Result == "fail" {
			fails = append(fails, why)
		} else {
			voids = append(voids, why)
		}
	}
	return fails, voids
}

// strayTones judges that no UA of calls recorded its own tone or one of
// another call, or got a packet that its peer did not send, over the
// whole recording. It is void when a file may lack a part or the oracle
// calls a recording too short to tell.
func strayTones(dir string, calls []placed) (fails, voids []string, err error) {
	p, b, err := labOracle()
	if err != nil {
		return nil, nil, err
	}
	for _, c := range calls {
		voids = append(voids, callExit(dir, c.name)...)
		for _, s := range readSides(dir, c) {
			who := fmt.Sprintf("%s in call %s", s.to, c.name)
			voids = append(voids, s.holes...)
			if len(s.In) == 0 || len(s.Out) == 0 {
				continue
			}
			if err := sip.Payloads(s.Out, slices.DeleteFunc(slices.Clone(s.In), s.unsent)); err != nil {
				fails = append(fails, fmt.Sprintf("%s got what %s did not send: %v", who, s.from, err))
			}
			if s.unplaced {
				continue
			}
			// An rtp-out.tsv cut short does not end what is judged.
			if end, last := s.In[0].TS+uint32(len(s.WAV))-packetSamples, s.Out[len(s.Out)-1]; int32(end-last.TS) > 0 {
				last.TS = end
				s.Out = append(s.Out, last)
			}
			res, err := s.Pass(s.Out[0].At, s.Out[len(s.Out)-1].At.Add(time.Nanosecond), p, b)
			if err != nil {
				voids = append(voids, fmt.Sprintf("%s: %v", who, err))
				continue
			}
			if n := len(res.Hits); n > 0 {
				h := res.Hits[0]
				fails = append(fails, fmt.Sprintf("%s heard a tone of %g Hz, which is not %s's, %d times, first in cell %d", who, p.Tone.Frequencies[h.Tone], s.from, n, h.Cell))
			}
			for _, why := range res.Reasons {
				// How much of the peer's tone is there says nothing of
				// another tone.
				if why != "content/pass" && why != "acceptance-limit/p-percent" {
					voids = append(voids, who+": "+why)
				}
			}
		}
	}
	return fails, voids, nil
}
