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

// b02Given is how long the added relay had to come up before the lack of
// it fails a run: a little less than the 60 s that g2_relay gives a
// relay's Pod, the shortest of its waits.
const b02Given = 55 * time.Second

// Kamailio picks a call's relay by its Call-ID, so a run fails for want of
// a probe call through the added relay only after b02Probes of them, or
// after b02Probing when they are slow. By chance, 30 calls all miss one
// relay of three once in 190000 runs.
const (
	b02Probes  = 30
	b02Probing = 10 * time.Minute
)

// B01 judges a run of B01 on the lab as B02 does one of its DRA arm, with
// observations named b01-*.
func B01(dir string) ([]g1.Observation, error) {
	arm, err := readArm(dir, "baseline")
	if err != nil {
		return nil, err
	}
	switch arm {
	case "dra":
		return relayAdded(dir, addition{"b01", "relay-3", ReadExpansion, false}), nil
	case "baseline":
		return relayAdded(dir, addition{"b01", "relay-3", ReadBaselineExpansion, false}), nil
	}
	return nil, fmt.Errorf("plan.json: B01 has no arm %q", arm)
}

// B02 judges a run of B02 on the lab, which adds a relay while a call
// runs. In the DRA arm b02-added holds when relay-3 got a block and was
// Ready, b02-first-call when a probe call then went through it, and
// b02-call-kept when the call that ran had no gap over sip.MaxGap from
// the request on. The times themselves are not judged. The arms with
// KubeVoIP measure it: there each of the three holds once the run shows
// what came of it, and its reasons say what KubeVoIP did not do. The call's
// media has to have gone to KubeVoIP's relays.
func B02(dir string) ([]g1.Observation, error) {
	arm, err := readArm(dir, "kubevoip")
	if err != nil {
		return nil, err
	}
	switch arm {
	case "dra":
		return relayAdded(dir, addition{"b02", "relay-3", ReadExpansion, false}), nil
	case "kubevoip-widen", "kubevoip-replicas":
		read := func(dir, _ string) (Expansion, error) { return ReadKubeVoIPExpansion(dir, "relay", 2) }
		return relayAdded(dir, addition{"b02", "replica 2", read, true}, offRelays(filepath.Join(dir, "call"), kubevoipPool)...), nil
	}
	return nil, fmt.Errorf("plan.json: B02 has no arm %q", arm)
}

// readArm returns the arm that plan.json in dir names. The directory's
// name must be the arm's, and the install must have had option when the
// arm is not dra, and only then.
func readArm(dir, option string) (string, error) {
	var plan struct{ Arm string }
	if err := readJSON(filepath.Join(dir, "plan.json"), &plan); err != nil {
		return "", err
	}
	install, err := installed(dir)
	if err != nil {
		return "", err
	}
	if plan.Arm != filepath.Base(dir) || slices.Contains(install, option) != (plan.Arm != "dra") {
		return "", fmt.Errorf("plan.json has arm %q in %s, installed with %q", plan.Arm, dir, install)
	}
	return plan.Arm, nil
}

// installed returns the options of dir's install, as install.txt has them.
func installed(dir string) ([]string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "install.txt"))
	if err == nil && !strings.HasSuffix(string(b), "\n") {
		err = fmt.Errorf("install.txt is empty or cut: %q", b)
	}
	return strings.Fields(string(b)), err
}

// addition is how a run of case id adds relay, whose steps read gives.
// With measures, what was not done fails no observation.
type addition struct {
	id, relay string
	read      func(dir, name string) (Expansion, error)
	measures  bool
}

// observe is g1.NewObservation, or with a.measures an observation that has
// voids and fails as its reasons, and is void if there are any voids.
func (a addition) observe(kind string, fails, voids []string) g1.Observation {
	if !a.measures {
		return g1.NewObservation(kind, fails, voids)
	}
	if len(voids) > 0 {
		return g1.NewObservation(kind, nil, append(voids, fails...))
	}
	o := g1.NewObservation(kind, fails, nil)
	o.Result = "holds"
	return o
}

// relayAdded judges a run that adds a relay as a says. call is what voids
// the call that ran, as voids do in callKept.
func relayAdded(dir string, a addition, call ...string) []g1.Observation {
	e, err := a.read(dir, a.relay)
	_, werr := os.Stat(filepath.Join(dir, "watch-whole"))
	var fails, voids []string
	switch err := errors.Join(err, werr); {
	case err != nil && (e.Allocated.IsZero() || e.Ready.IsZero()):
		voids = append(voids, fmt.Sprintf("the watches do not show all that came of %s: %v", a.relay, err))
	case e.Accepted.IsZero():
		voids = append(voids, "the watches do not show the request for "+a.relay)
	case e.Allocated.IsZero() || e.Ready.IsZero():
		what := a.relay + " was not Ready"
		if e.Allocated.IsZero() {
			what = a.relay + " got no media ports"
		}
		if err := gaveUp(dir, e); err != nil {
			voids = append(voids, fmt.Sprintf("%s: %v", what, err))
		} else {
			fails = append(fails, what)
		}
	}
	first := a.firstCall(dir, e)
	if a.measures && len(fails) > 0 && e.Ready.IsZero() {
		first = a.observe(first.Kind, []string{a.relay + " was not Ready, so no call went through it"}, nil)
	}
	return []g1.Observation{a.observe(a.id+"-added", fails, voids), first, a.callKept(dir, a.id+"-call-kept", e.Accepted, call...)}
}

// gaveUp fails unless the relay was Ready or had b02Given to become so, by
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

// firstCall judges whether a probe call went through the relay.
func (a addition) firstCall(dir string, e Expansion) g1.Observation {
	kind := a.id + "-first-call"
	if e.Accepted.IsZero() || e.Ready.IsZero() {
		return a.observe(kind, nil, []string{fmt.Sprintf("the request for %[1]s or %[1]s Ready was not seen, so no call can be expected through it", a.relay)})
	}
	b, err := os.ReadFile(filepath.Join(dir, "added-media"))
	var m Media
	if err == nil {
		m, err = ParseMedia(strings.TrimSpace(string(b)))
	}
	if err != nil {
		return a.observe(kind, nil, []string{fmt.Sprintf("where %s takes media: %v", a.relay, err)})
	}
	ps, err := ReadProbes(dir)
	after, last, unread, passed := 0, e.Ready, errors.Is(err, errList), false
	for _, p := range ps {
		passed = passed || !p.Passed.IsZero()
		if p.Start.After(e.Accepted) && !p.Passed.IsZero() && m.has(p.To[0]) && m.has(p.To[1]) {
			return a.observe(kind, nil, nil)
		}
		if p.Start.After(e.Ready) {
			after, last = after+1, p.Start
		}
		// One placed before the request did not go through the relay.
		unread = unread || p.Unread && p.Start.After(e.Accepted)
	}
	switch {
	case unread:
		return a.observe(kind, nil, []string{fmt.Sprintf("no probe call that could be read went through %s: %v", a.relay, err)})
	case after < b02Probes && last.Sub(e.Ready) < b02Probing:
		return a.observe(kind, nil, []string{fmt.Sprintf("the %d probe calls after %s was Ready ended after %v", after, a.relay, last.Sub(e.Ready))})
	case a.measures && !passed:
		return a.observe(kind, nil, []string{"no probe call of the run passed, through any relay, so this says nothing of " + a.relay})
	}
	return a.observe(kind, []string{fmt.Sprintf("none of %d probe calls after %s was Ready went through it", after, a.relay)}, nil)
}

// callKept judges the call that ran while the relay was added. Its UA ends
// with 1 when the call ended before its BYE, and also when the driver
// stopped it. voids are what else is missing: they void it unless the
// evidence shows that the call was not kept.
func (a addition) callKept(dir, kind string, since time.Time, voids ...string) g1.Observation {
	if since.IsZero() {
		return a.observe(kind, nil, []string{"the request is not known, from which the call's gaps count"})
	}
	ways, err := callGaps(filepath.Join(dir, "call"), since)
	_, uerr := os.Stat(filepath.Join(dir, "call", "until"))
	var fails, stops []string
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
		// The network lost that much, whoever stopped meanwhile.
		if g.lost <= sip.MaxGap && d-g.idle <= sip.MaxGap {
			stops = append(stops, fmt.Sprintf("%s, but %s did not run for %v of it", s, g.by, g.idle))
		} else {
			fails = append(fails, s)
		}
	}
	if err != nil {
		voids = append(voids, err.Error())
	}
	// With a.measures a void would hide what is in fails.
	if a.measures && len(fails) > 0 {
		fails = append(fails, stops...)
	} else {
		voids = append(voids, stops...)
	}
	return a.observe(kind, fails, voids)
}
