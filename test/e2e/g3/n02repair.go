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

package g3

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/playfile"
	"github.com/thc1006/dra-voip/test/media/tone"
	"github.com/thc1006/dra-voip/test/media/topology"
	"github.com/thc1006/dra-voip/test/media/wav"
)

const (
	// repairCall is how much media each UA of n02repair.sh's calls of 15 s
	// sends at least, and callEdge how much at each end is not judged.
	repairCall, callEdge = 10 * time.Second, time.Second
)

// ingressIP is the address that n02repair.sh gives the ingress.
var ingressIP = netip.MustParseAddr("10.77.0.9")

// N02Repair judges a run of test/e2e/g3/n02repair.sh: the steps that move
// a port range of the ingress's address from worker-a to worker-b, and
// a call before and after the move.
func N02Repair(dir string) ([]g1.Observation, error) {
	p, err := oracle.LoadByHash(oracleG0b)
	if err != nil {
		return nil, err
	}
	b, err := p.Batch("g0b")
	if err != nil {
		return nil, err
	}
	return []g1.Observation{
		repairSteps(dir),
		repairCallOf(dir, "first", [2]string{"ua-a", "ua-b"}, p, b),
		repairCallOf(dir, "new", [2]string{"ua-c", "ua-d"}, p, b),
	}, nil
}

// repairSteps judges that each step of the product succeeded, and that the
// AddressPartition then says so: the range of worker-a's record is retired,
// and the same range is worker-b's, with the SHA-256 of revoked.json, what
// the ingress did to revoke it, as its revocationRef. It is void when that
// file is not of a revocation of the range that left no flow.
func repairSteps(dir string) g1.Observation {
	const kind = "n02-repair-steps"
	stopped, err := readLine(filepath.Join(dir, "stopped-at"))
	if err == nil {
		return g1.NewObservation(kind, []string{"the repair stopped at " + stopped}, nil)
	}
	var voids []string
	if !errors.Is(err, fs.ErrNotExist) {
		voids = append(voids, err.Error())
	}
	var parts v1alpha1.AddressPartitionList
	var eos v1alpha1.EndpointOwnershipList
	if err := errors.Join(readList(filepath.Join(dir, "partitions.json"), &parts), readList(filepath.Join(dir, "records-end.json"), &eos)); err != nil {
		return g1.NewObservation(kind, nil, append(voids, err.Error()))
	}
	i := slices.IndexFunc(parts.Items, func(p v1alpha1.AddressPartition) bool { return p.Spec.AdvertisedIP == ingressIP.String() })
	if i < 0 {
		return g1.NewObservation(kind, []string{"no AddressPartition of " + ingressIP.String()}, voids)
	}
	of := func(node string) []v1alpha1.AddressRange {
		return slices.DeleteFunc(slices.Clone(parts.Items[i].Spec.Ranges), func(r v1alpha1.AddressRange) bool {
			return !slices.ContainsFunc(eos.Items, func(eo v1alpha1.EndpointOwnership) bool {
				o := eo.Spec.Owners
				return eo.Name == r.Record && len(o) > 0 && o[len(o)-1].NodeName == node
			})
		})
	}
	a, b := of("worker-a"), of("worker-b")
	if len(a) != 1 || len(b) != 1 || a[0].First != b[0].First || a[0].Last != b[0].Last || !a[0].Retired || b[0].Retired {
		return g1.NewObservation(kind, []string{fmt.Sprintf("the ranges of worker-a's record are %+v and of worker-b's %+v, not one, retired and in effect", a, b)}, voids)
	}
	if b[0].RevocationRef == "" {
		return g1.NewObservation(kind, []string{"worker-b's range has no revocationRef"}, voids)
	}
	file := filepath.Join(dir, "revoked.json")
	var did struct {
		Forward nat.Forward
		Left    []nat.Mapping
	}
	if err := readJSON(file, &did); err != nil {
		return g1.NewObservation(kind, nil, append(voids, err.Error()))
	}
	revoked, err := os.ReadFile(file)
	if err != nil {
		return g1.NewObservation(kind, nil, append(voids, err.Error()))
	}
	if f := did.Forward; f.To.IsValid() || int64(f.First) != b[0].First || int64(f.Last) != b[0].Last || len(did.Left) > 0 {
		voids = append(voids, fmt.Sprintf("revoked.json has %+v, not the range of worker-b's record revoked with no flow left", did))
	}
	var fails []string
	sum := sha256.Sum256(revoked)
	if ref := hex.EncodeToString(sum[:]); b[0].RevocationRef != ref {
		fails = append(fails, fmt.Sprintf("worker-b's range has revocationRef %q, not %s", b[0].RevocationRef, ref))
	}
	return g1.NewObservation(kind, fails, voids)
}

// repairCallOf judges that each of uas heard the other in call name: it
// sent its media to the ingress's address, for repairCall or more, and the
// other got it from there without a gap over sip.MaxGap and with its tone,
// by batch b of p. A log or recording that is not whole voids only the
// direction that it shows, a UA whose exit status does not say that its
// logs are whole both.
func repairCallOf(dir, name string, uas [2]string, p oracle.Params, b oracle.Batch) g1.Observation {
	var fails, voids []string
	var whole error
	for _, ua := range uas {
		d := filepath.Join(dir, name, ua, "out")
		if s, err := readLine(filepath.Join(d, "exit-status")); err == nil && s == "1" {
			voids = append(voids, ua+"'s part of the call did not go by its script")
		}
		whole = errors.Join(whole, wholeLogs(d))
	}
	for i, from := range uas {
		to := uas[1-i]
		who := fmt.Sprintf("%s to %s", from, to)
		file := func(ua, f string) string { return filepath.Join(dir, name, ua, "out", f) }
		u, err := topology.G0b().UA(from)
		if err != nil {
			voids = append(voids, err.Error())
			continue
		}
		h := sip.Heard{Play: playfile.Spec{UA: from, Freq: tone.Frequencies[u.Tone], Amplitude: g0a.ToneAmplitude, Seconds: 1800}}
		var outErr, inErr, wavErr error
		h.Out, outErr = sip.ReadPackets(file(from, "rtp-out.tsv"))
		h.In, inErr = sip.ReadPackets(file(to, "rtp-in.tsv"))
		if j := slices.IndexFunc(h.Out, func(o sip.Packet) bool { return o.To.Addr() != ingressIP }); j >= 0 {
			fails = append(fails, fmt.Sprintf("%s: media went to %s, not to the ingress at %s", who, h.Out[j].To, ingressIP))
		}
		if j := slices.IndexFunc(h.In, func(o sip.Packet) bool { return o.From.Addr() != ingressIP }); j >= 0 {
			fails = append(fails, fmt.Sprintf("%s: media came from %s, not from the ingress at %s", who, h.In[j].From, ingressIP))
		}
		if err := errors.Join(whole, outErr, inErr); err != nil {
			voids = append(voids, fmt.Sprintf("%s: %s", who, g0a.MaskText(dir, strings.ReplaceAll(err.Error(), "\n", "; "))))
			continue
		}
		if len(h.Out) == 0 || h.Out[len(h.Out)-1].At.Sub(h.Out[0].At) < repairCall {
			fails = append(fails, fmt.Sprintf("%s: %d packets were sent, not %s of media", who, len(h.Out), repairCall))
			continue
		}
		start, end := h.Out[0].At.Add(callEdge), h.Out[len(h.Out)-1].At.Add(-callEdge)
		if err := sip.ArrivalGap(h.In, start, end); err != nil {
			fails = append(fails, fmt.Sprintf("%s: %v", who, err))
			continue
		}
		if _, h.WAV, wavErr = wav.Read(file(to, "recv.wav")); wavErr != nil {
			voids = append(voids, fmt.Sprintf("%s: %s's recv.wav: %s", who, to, g0a.MaskText(dir, wavErr.Error())))
			continue
		}
		res, err := h.Pass(start, end, p, b)
		if err != nil {
			fails = append(fails, fmt.Sprintf("%s: %v", who, err))
		}
		for _, why := range res.Reasons {
			if res.Result == "void" {
				voids = append(voids, who+": "+why)
			} else {
				fails = append(fails, who+": "+why)
			}
		}
	}
	return g1.NewObservation("n02-repair-"+name+"-call", fails, voids)
}
