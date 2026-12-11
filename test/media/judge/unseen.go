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

package judge

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/evidence"
)

// Interval is a stretch of the main time line, both ends included.
type Interval struct{ From, To time.Time }

// ArrivalInterval is what the arrival column needs of the receiving capture
// point: from the injection's start plus the transit bound to the first
// BYE there.
func ArrivalInterval(eMin time.Time, dDir time.Duration, bye time.Time) Interval {
	return Interval{eMin.Add(dDir), bye}
}

// DeliveryInterval is what the delivery column needs of the receiving
// capture point and the sender's toward the relay: a leak counts whenever
// it arrives, so from the injection's start to the first BYE.
func DeliveryInterval(eMin, bye time.Time) Interval { return Interval{eMin, bye} }

// Upto is the interval from from to to, empty at from when to is earlier.
func Upto(from, to time.Time) Interval { return Interval{from, latest(from, to)} }

// CallInterval is what a variant without an injection, such as a call to a
// wrong advertised address, needs: from the connect to the first BYE.
func CallInterval(connect, bye time.Time) Interval { return Interval{connect, bye} }

// Markers are when a capture point saw the markers sent before and after
// an interval, zero if it did not.
type Markers struct{ Before, After time.Time }

// Point is a capture point a judgment rests on and the interval it needs,
// which lies within the connect and the first BYE that Health covers. A
// point without control traffic has Markers, which stand in for it.
type Point struct {
	ID      string
	Health  evidence.Health
	Need    Interval
	Markers *Markers
	Parse   Parse
}

// Check returns whether p is whole over its interval and, if not, why.
// With markers, it must be ready, have stopped normally and know its
// drops, and have seen a marker before the interval and one after it; the
// note says so. An interval that ends before it starts is never whole: the
// BYE came before what the judgment needs.
func (p Point) Check() (ok bool, why []string, note string) {
	if p.Need.To.Before(p.Need.From) {
		return false, []string{ObservationCaptureContinuity.Reason("the interval needed ends before it starts")}, ""
	}
	if p.Markers == nil {
		ok, why = p.Health.Complete(p.Need.From, p.Need.To)
		return ok, why, ""
	}
	h, m := p.Health, p.Markers
	ok, why = h.ReadyOK && h.StopOK && h.DropsOK, slices.Clone(h.Reasons)
	var miss []string
	if m.Before.IsZero() || !m.Before.Before(p.Need.From) {
		miss = append(miss, "no marker before the interval")
	}
	if m.After.IsZero() || !m.After.After(p.Need.To) {
		miss = append(miss, "no marker after the interval")
	}
	if miss != nil {
		ok, why = false, append(why, ObservationCaptureMarkers.Reason(strings.Join(miss, "; ")))
	}
	return ok, why, "markers before and after the interval stand in for control traffic"
}

// Seen counts the packets a check of nothing seen found that surely break
// its rule, and those it cannot place on either side.
type Seen struct{ Definite, Uncertain int }

// NotSeen judges a check of kind k on direction d that holds if points,
// every capture point it needs, saw no packet breaking it. A definite
// violation fails whatever the captures, under acceptance-limit/d-dir for
// the arrival column and content/<k> otherwise. Each point not whole over
// its interval adds a void capture-completeness judgment, and so does a
// check with no point at all. Without a violation, uncertain packets void
// the check; with neither, it holds if every point is whole, and otherwise
// has no judgment of its own. Every judgment carries the points' notes and
// parse counts. RTCP's missing legs fail when nothing is seen, so k is
// never RTCP.
func NotSeen(k Kind, d Direction, s Seen, points []Point) []Judgment {
	base := Judgment{Direction: d, Kind: k}
	var voids []Judgment
	for _, p := range points {
		base.Evidence = append(base.Evidence, p.ID)
		base.Parse = append(base.Parse, p.Parse)
		// A need that ends before it starts, as when the injection came after
		// the BYE, voids the point; its evidence still runs forward.
		from, to := p.Need.From, latest(p.Need.From, p.Need.To)
		if p.Need.To.Before(p.Need.From) {
			from = p.Need.To
		}
		if base.EvidenceFrom.IsZero() || from.Before(base.EvidenceFrom) {
			base.EvidenceFrom = from
		}
		base.EvidenceTo = latest(base.EvidenceTo, to)
		ok, why, note := p.Check()
		if note != "" {
			base.Notes = append(base.Notes, p.ID+": "+note)
		}
		if !ok {
			voids = append(voids, Judgment{Direction: d, Kind: CaptureCompleteness, Result: Void, Reasons: why,
				Evidence: []string{p.ID}, EvidenceFrom: from, EvidenceTo: to})
		}
	}
	if len(points) == 0 {
		voids = append(voids, Judgment{Direction: d, Kind: CaptureCompleteness, Result: Void,
			Reasons: []string{ObservationCaptureReady.Reason("no capture point")}})
	}
	for i := range voids {
		voids[i].Notes, voids[i].Parse = slices.Clone(base.Notes), slices.Clone(base.Parse)
	}
	switch {
	case s.Definite > 0:
		key := Content(k)
		if k == NegativeArrival {
			key = AcceptanceDDir
		}
		base.Result, base.Reasons = Fail, []string{key.Reason(fmt.Sprintf("packets that break the rule: %d", s.Definite))}
	case s.Uncertain > 0:
		base.Result, base.Reasons = Void, []string{ObservationUncertainPackets.Reason(fmt.Sprintf("packets the rule cannot place: %d", s.Uncertain))}
	case voids == nil:
		base.Result = Holds
	default:
		return voids
	}
	return append([]Judgment{base}, voids...)
}

func latest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
