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

package gatefault

import (
	"debug/buildinfo"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/ngstream"
)

// ReadLine returns the first line of the file, which a driver wrote.
func ReadLine(file string) (string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(b), "\n")
	if line == "" {
		return "", fmt.Errorf("%s is empty", file)
	}
	return line, nil
}

// readPort returns RTPengine's port, from dir's backend-port.
func readPort(dir string) (uint16, error) {
	port, err := ReadLine(filepath.Join(dir, "backend-port"))
	if err != nil {
		return 0, err
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("backend-port: %w", err)
	}
	return uint16(p), nil
}

// CountedBackend returns the NG messages of the gate's connection to
// RTPengine in dir's backend.pcap. A capture cut or that lost packets is
// an error, without dir's path, beside the messages it does have. In M05,
// M10 and M11 all are of one epoch: R's Pod never restarts, and no relay
// starts on its node after it.
func CountedBackend(dir string) ([]ngstream.Direction, error) {
	segs, err := readSegments(dir)
	dirs, serr := ngstream.Split(segs, ngstream.GateCookie)
	if err = errors.Join(err, serr); err != nil {
		err = errors.New(g0a.MaskText(dir, err.Error()))
	}
	return dirs, err
}

// readSegments returns the TCP segments of backend.pcap in dir, and an
// error when g2.ReadCapture gives one.
func readSegments(dir string) ([]capture.TCP, error) {
	_, err := g2.ReadCapture(dir, "backend.pcap", "backend.pcap.stderr")
	segs, _, terr := capture.ReadTCP(filepath.Join(dir, "backend.pcap"))
	return segs, errors.Join(err, terr)
}

// reply returns the first offer of call that the gate sent in backend
// and RTPengine's reply to its cookie, or false.
func reply(backend []ngstream.Direction, call string) (offer, answer ngstream.Message, ok bool) {
	var all []ngstream.Message
	for _, d := range backend {
		all = append(all, d.Messages...)
	}
	i := slices.IndexFunc(all, func(m ngstream.Message) bool { return m.Value["command"] == "offer" && m.Value["call-id"] == call })
	if i < 0 {
		return ngstream.Message{}, ngstream.Message{}, false
	}
	j := slices.IndexFunc(all, func(m ngstream.Message) bool { return m.Cookie == all[i].Cookie && m.Value["command"] == nil })
	if j < 0 {
		return all[i], ngstream.Message{}, false
	}
	return all[i], all[j], true
}

// Precondition judges gatefault-precondition: fault-hits.log has exactly
// the case's lines, in order. Without them the fault did not fire as the
// case needs, and nothing else counts.
func Precondition(hits []string, want ...string) g1.Observation {
	return g1.NewObservation("gatefault-precondition", nil, misfired(hits, want))
}

// Hits judges gatefault-hits: dir's fault-hits.log has exactly the case's
// lines, in order. It voids a run, but not one that another row fails.
func Hits(dir string, want ...string) g1.Observation {
	hits, err := ReadHits(filepath.Join(dir, "fault-hits.log"))
	voids := misfired(hits, want)
	if err != nil {
		voids = []string{g0a.MaskText(dir, err.Error())}
	}
	return g1.NewObservation("gatefault-hits", nil, voids)
}

// misfired says how hits differ from want, or nothing.
func misfired(hits, want []string) []string {
	if slices.Equal(hits, want) {
		return nil
	}
	return []string{fmt.Sprintf("fault-hits.log has %q, want %q", hits, want)}
}

// hitFirst is o, gatefault-hits, of a fault that must hit the first offer
// of call. It is void when the fault hit a later one, or may have.
func hitFirst(o g1.Observation, records []journal.Record, cut error, call string) g1.Observation {
	if why := answeredFirst(records, cut, call); o.Result == "holds" && why != "" {
		return g1.NewObservation(o.Kind, nil, []string{why})
	}
	return o
}

// answeredFirst says why the fault did not hit the first offer of call, or
// may not have: R answered that offer, ok or not, and then a later one is
// Unknown, or records, whole if cut is nil, are cut before the journal's end
// and have no Unknown of the first. Else it returns "". The journal has the
// order; its records have no time.
func answeredFirst(records []journal.Record, cut error, call string) string {
	first := firstOfferID(records, call)
	i := slices.IndexFunc(records, func(r journal.Record) bool {
		return (r.Kind == journal.Reply || r.Kind == journal.Unknown) && r.ID == first
	})
	if first == "" || i < 0 || records[i].Kind == journal.Unknown {
		return ""
	}
	var own, later bool
	for _, r := range records[i:] {
		if r.Kind == journal.Unknown {
			own = own || r.ID == first
			later = later || r.ID != first && strings.HasSuffix(r.ID, "-o")
		}
	}
	switch {
	case later:
		return fmt.Sprintf("the fault did not hit the first offer of call %s, which R had answered with %q", call, records[i].Result)
	case !own && !g2.ReadToEnd(records, cut):
		return fmt.Sprintf("the fault may have hit an offer after the first of call %s, which R had answered with %q: %v", call, records[i].Result, cut)
	}
	return ""
}

// firstOfferID returns the ID of the first request of call in records, or "".
func firstOfferID(records []journal.Record, call string) string {
	i := slices.IndexFunc(records, func(r journal.Record) bool { return r.Kind == journal.Request && r.CallID == call })
	if i < 0 {
		return ""
	}
	return records[i].ID
}

// unanswered returns the IDs of the requests in records, whole if cut is
// nil, with an unknown outcome and no reply. The gate ends after one,
// unless the reply was over 64 KiB. A reply that only came after the gate's
// deadline is recorded after the Unknown, and the gate goes on.
func unanswered(records []journal.Record, cut error) []string {
	if !g2.ReadToEnd(records, cut) {
		return nil
	}
	var ids []string
	for _, u := range records {
		if u.Kind == journal.Unknown && !slices.ContainsFunc(records, func(r journal.Record) bool { return r.Kind == journal.Reply && r.ID == u.ID }) {
			ids = append(ids, u.ID)
		}
	}
	return ids
}

// hasKind reports whether records has one of kind.
func hasKind(records []journal.Record, kind journal.Kind) bool {
	return slices.ContainsFunc(records, func(r journal.Record) bool { return r.Kind == kind })
}

// Common returns the observations every case has: gatefault-image, from
// the files the driver took out of the image whose ID is ran, and
// gatefault-leak, void when the driver found a faults.json it did not
// write before the run.
func Common(dir, ran string) ([]g1.Observation, error) {
	bi, err := buildinfo.ReadFile(filepath.Join(dir, "image", "voip-relay"))
	if err != nil {
		return nil, err
	}
	sbom, err := os.ReadFile(filepath.Join(dir, "image", "sbom.txt"))
	if err != nil {
		return nil, err
	}
	loaded, err := ReadLine(filepath.Join(dir, "image", "digest"))
	if err != nil {
		return nil, err
	}
	commit, err := ReadLine(filepath.Join(dir, "commit"))
	if err != nil {
		return nil, err
	}
	leaked, err := os.ReadFile(filepath.Join(dir, "leaked-faults"))
	if err != nil {
		return nil, err
	}
	var voids []string
	for l := range strings.Lines(string(leaked)) {
		voids = append(voids, "a faults.json was left before the run: "+strings.TrimSpace(l))
	}
	return []g1.Observation{imageChecked(bi, sbom, loaded, ran, commit), g1.NewObservation("gatefault-leak", nil, voids)}, nil
}
