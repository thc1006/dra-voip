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
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
)

// b02Given is how long relay-3 had to come up before the lack of it fails
// a run: a little less than the 60 s that g2_relay gives a relay's Pod,
// the shortest of its waits.
const b02Given = 55 * time.Second

// Kamailio picks a call's relay by its Call-ID, so a run fails for want of
// a probe call through relay-3 only after b02Probes of them, or after
// b02Probing when they are slow. By chance, 30 calls all miss one relay of
// three once in 190000 runs.
const (
	b02Probes  = 30
	b02Probing = 10 * time.Minute
)

// B01 judges a run of B01 on the lab as B02 does one of its DRA arm, with
// observations named b01-*. Its arm is in plan.json; the directory's name
// and the options of the install must say the same.
func B01(dir string) ([]g1.Observation, error) {
	var plan struct{ Arm string }
	if err := readJSON(filepath.Join(dir, "plan.json"), &plan); err != nil {
		return nil, err
	}
	install, err := os.ReadFile(filepath.Join(dir, "install.txt"))
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(string(install), "\n") {
		return nil, fmt.Errorf("install.txt is empty or cut: %q", install)
	}
	baseline := slices.Contains(strings.Fields(string(install)), "baseline")
	if plan.Arm != filepath.Base(dir) || baseline != (plan.Arm == "baseline") {
		return nil, fmt.Errorf("plan.json has arm %q in %s, installed with %q", plan.Arm, dir, install)
	}
	switch plan.Arm {
	case "dra":
		return relayAdded(dir, "b01", ReadExpansion), nil
	case "baseline":
		return relayAdded(dir, "b01", ReadBaselineExpansion), nil
	}
	return nil, fmt.Errorf("plan.json: B01 has no arm %q", plan.Arm)
}

// B02 judges the DRA arm of B02 on the lab, which adds relay-3 while a
// call runs. b02-added holds when relay-3 got a block and was Ready,
// b02-first-call when a probe call then went through it, and
// b02-call-kept when the call that ran had no gap over sip.MaxGap from
// the request on. The times themselves are not judged.
func B02(dir string) ([]g1.Observation, error) { return relayAdded(dir, "b02", ReadExpansion), nil }

// relayAdded judges for case id a run that adds relay-3, whose steps read
// gives.
func relayAdded(dir, id string, read func(dir, name string) (Expansion, error)) []g1.Observation {
	e, err := read(dir, "relay-3")
	_, werr := os.Stat(filepath.Join(dir, "watch-whole"))
	var fails, voids []string
	switch err := errors.Join(err, werr); {
	case err != nil && (e.Allocated.IsZero() || e.Ready.IsZero()):
		voids = append(voids, fmt.Sprintf("the watches do not show all that came of relay-3: %v", err))
	case e.Accepted.IsZero():
		voids = append(voids, "the watches do not show the request for relay-3")
	case e.Allocated.IsZero() || e.Ready.IsZero():
		what := "relay-3 was not Ready"
		if e.Allocated.IsZero() {
			what = "relay-3 got no block"
		}
		if err := gaveUp(dir, e); err != nil {
			voids = append(voids, fmt.Sprintf("%s: %v", what, err))
		} else {
			fails = append(fails, what)
		}
	}
	return []g1.Observation{g1.NewObservation(id+"-added", fails, voids), firstCall(dir, id+"-first-call", e), callKept(dir, id+"-call-kept", e.Accepted)}
}

// gaveUp fails unless relay-3 was Ready or had b02Given to become so, by
// the time in dir/gave-up at which the driver stopped waiting for it.
func gaveUp(dir string, e Expansion) error {
	if !e.Ready.IsZero() {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(dir, "gave-up"))
	if err != nil {
		return fmt.Errorf("the driver did not wait for it to the end: %w", err)
	}
	at, err := time.Parse(time.RFC3339Nano+"\n", string(b))
	if d := at.Sub(e.Accepted); err == nil && d < b02Given {
		err = fmt.Errorf("the driver gave up after %v", d)
	}
	return err
}

// firstCall judges whether a probe call went through relay-3.
func firstCall(dir, kind string, e Expansion) g1.Observation {
	if e.Accepted.IsZero() || e.Ready.IsZero() {
		return g1.NewObservation(kind, nil, []string{"the request for relay-3 or relay-3 Ready was not seen, so no call can be expected through it"})
	}
	b, err := os.ReadFile(filepath.Join(dir, "added-media"))
	var m Media
	if err == nil {
		m, err = ParseMedia(strings.TrimSpace(string(b)))
	}
	if err != nil {
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("where relay-3 takes media: %v", err)})
	}
	ps, err := ReadProbes(dir)
	after, last, unread := 0, e.Ready, errors.Is(err, errList)
	for _, p := range ps {
		if p.Start.After(e.Accepted) && !p.Passed.IsZero() && m.has(p.To[0]) && m.has(p.To[1]) {
			return g1.NewObservation(kind, nil, nil)
		}
		if p.Start.After(e.Ready) {
			after, last = after+1, p.Start
		}
		// One placed before the request did not go through relay-3.
		unread = unread || p.Unread && p.Start.After(e.Accepted)
	}
	switch {
	case unread:
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("no probe call that could be read went through relay-3: %v", err)})
	case after < b02Probes && last.Sub(e.Ready) < b02Probing:
		return g1.NewObservation(kind, nil, []string{fmt.Sprintf("the %d probe calls after relay-3 was Ready ended after %v", after, last.Sub(e.Ready))})
	}
	return g1.NewObservation(kind, []string{fmt.Sprintf("none of %d probe calls after relay-3 was Ready went through it", after)}, nil)
}

// callKept judges the call that ran while relay-3 was added. Its UA ends
// with 1 when the call ended before its BYE, and also when the driver
// stopped it.
func callKept(dir, kind string, since time.Time) g1.Observation {
	if since.IsZero() {
		return g1.NewObservation(kind, nil, []string{"the request is not known, from which the call's gaps count"})
	}
	ways, err := callGaps(filepath.Join(dir, "call"), since)
	_, uerr := os.Stat(filepath.Join(dir, "call", "until"))
	var fails, voids []string
	for _, ua := range []string{"ua-a", "ua-b"} {
		b, err := os.ReadFile(filepath.Join(dir, "call", ua, "out", "exit-status"))
		switch s := string(b); {
		case s == "1\n" && uerr == nil && len(ways) > 0:
			fails = append(fails, ua+" did not end the call as its script says")
		case s == "1\n":
			voids = append(voids, ua+" did not end the call as its script says, but the run did not end it either, or it was over at the request")
		case s != "0\n":
			voids = append(voids, fmt.Sprintf("%s's exit status is %q: %v", ua, s, err))
		}
	}
	for _, g := range slices.Concat(ways...) {
		d := g.End.Sub(g.Start)
		if d <= sip.MaxGap {
			continue
		}
		s := fmt.Sprintf("nothing from %s arrived for %v from %s", g.From, d, g.Start.Format(time.RFC3339Nano))
		if d-g.idle <= sip.MaxGap {
			voids = append(voids, fmt.Sprintf("%s, but %s did not run for %v of it", s, g.by, g.idle))
		} else {
			fails = append(fails, s)
		}
	}
	if err != nil {
		voids = append(voids, err.Error())
	}
	return g1.NewObservation(kind, fails, voids)
}
