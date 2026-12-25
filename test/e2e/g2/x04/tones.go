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
	"path/filepath"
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
)

// side is what one UA of a call heard: to its name, from its peer's.
type side struct {
	to, from string
	sip.Heard
}

// readSides reads what each UA of c heard, from ua/NAME-caller and
// ua/NAME-callee in dir.
func readSides(dir string, c placed) ([2]side, error) {
	var out [2]side
	var errs []error
	for i, name := range []string{"caller", "callee"} {
		ua, peer := c.uas[i], c.uas[1-i]
		s, d := &out[i], filepath.Join(dir, "ua", c.name+"-"+name)
		s.to, s.from = ua.Name, peer.Name
		s.Play = playfile.Spec{UA: peer.Name, Freq: tone.Frequencies[peer.Tone], Amplitude: g0a.ToneAmplitude, Seconds: playSeconds}
		var errIn, errOut, errWAV error
		s.In, errIn = sip.ReadPackets(filepath.Join(d, "rtp-in.tsv"))
		out[1-i].Out, errOut = sip.ReadPackets(filepath.Join(d, "rtp-out.tsv"))
		_, s.WAV, errWAV = wav.Read(filepath.Join(d, "recv.wav"))
		errs = append(errs, errIn, errOut, errWAV)
	}
	return out, errors.Join(errs...)
}

// strayTones judges that no UA of calls recorded its own tone or one of
// another call, or got a packet that its peer did not send, over the
// whole call. A recording that the oracle calls too short to tell voids.
func strayTones(dir string, calls []placed) (fails, voids []string, err error) {
	p, err := oracle.LoadByHash(oracleG0b)
	if err != nil {
		return nil, nil, err
	}
	b, err := p.Batch("g0b")
	if err != nil {
		return nil, nil, err
	}
	for _, c := range calls {
		sides, err := readSides(dir, c)
		if err != nil {
			voids = append(voids, fmt.Sprintf("call %s's recordings: %v", c.name, g0a.MaskText(dir, err.Error())))
			continue
		}
		for _, s := range sides {
			who := fmt.Sprintf("%s in call %s", s.to, c.name)
			if len(s.In) == 0 || len(s.Out) == 0 {
				voids = append(voids, who+" got no RTP, or its peer sent none")
				continue
			}
			if err := sip.Payloads(s.Out, s.In); err != nil {
				fails = append(fails, fmt.Sprintf("%s got what %s did not send: %v", who, s.from, err))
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
