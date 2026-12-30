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

package g2

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/events"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

func TestNodeDrain(t *testing.T) {
	const dir, other = "node-drain", "node-drain/other"
	epoch := func(name string, change func(*v1alpha1.RelayEpoch)) func(*controlRun) {
		return func(r *controlRun) {
			re := r.files[name+"/relayepoch.json"].(v1alpha1.RelayEpoch)
			change(&re)
			r.files[name+"/relayepoch.json"] = re
		}
	}
	drains := func(targets ...v1alpha1.DrainTarget) func(*controlRun) {
		return func(r *controlRun) {
			var l v1alpha1.RelayDrainList
			for _, target := range targets {
				l.Items = append(l.Items, v1alpha1.RelayDrain{Spec: v1alpha1.RelayDrainSpec{Target: target}})
			}
			r.files["relaydrains.json"] = l
		}
	}
	hangUp := func(d time.Duration) func(*controlRun) {
		return func(r *controlRun) { r.files[other+"/hang-up.txt"] = fmt.Append(nil, drainAt.Add(d).UnixNano()) }
	}
	// ended has ua-c hang up at hms.
	ended := func(r *controlRun, hms string) {
		r.change(other+"/call", func(c *placedCall) {
			c.caller, c.callee = request("TX", "BYE", "c2", hms), request("RX", "BYE", "c2", hms)
		})
	}
	node := v1alpha1.DrainTarget{Node: "w1"}
	relay := func(uid string) v1alpha1.DrainTarget { return v1alpha1.DrainTarget{Relay: v1alpha1.RelayRef{UID: uid}} }
	// The other relay runs on w1 too, so w1's record has both.
	moves := func(moves ...events.Event) func(*controlRun) {
		return func(r *controlRun) {
			r.record = append(slices.Clip(r.record), append([]events.Event{readyOf("u2", "e2", "b2")}, moves...)...)
		}
	}
	drained := []events.Event{at(moved("b2", "Serving", "Draining"), time.Second), at(moved("b2", "Draining", "Cleaning"), 65*time.Second),
		at(moved("b2", "Cleaning", "Cooling"), 66*time.Second), at(moved("b2", "Cooling", "Available"), 96*time.Second)}
	undrained := func() controlRun {
		r := noneLeftRun(dir)
		epoch(dir, func(re *v1alpha1.RelayEpoch) { re.Spec.PodUID = "p1" })(&r)
		epoch(other, func(re *v1alpha1.RelayEpoch) { re.Spec.Node, re.Spec.PodUID = "w1", "p2" })(&r)
		r.journals[other], r.journals[other+"/ng-before.journal"] = offers("c0", "c2"), offers("c0", "c2")
		r.drained[other] = "12:01:12"
		hangUp(61 * time.Second)(&r)
		r.calls[other+"/call"] = placedCall{Call: HeldCall, id: "c2", ip: "10.89.0.4", port: 2100, seconds: 73, gap: -1, invite: "12:00:00"}
		ended(&r, "12:01:12")
		drains(node, relay("p0"))(&r)
		return r
	}
	passing := func() controlRun {
		r := undrained()
		moves(drained...)(&r)
		return r
	}
	judgeRuns(t, NodeDrain, passing, []controlCase{
		{"passes", func(*controlRun) {}, nil},
		{"the first call lost its media", func(r *controlRun) { r.change(dir+"/call", func(c *placedCall) { c.gap = 11 }) }, []string{"ua-b does not hear ua-a throughout"}},
		{"the held call lost its media", func(r *controlRun) { r.change(other+"/call", func(c *placedCall) { c.gap = 40 }) }, []string{"ua-d does not hear ua-c until 12:01:11"}},
		{"the held call ended before the hang-up", func(r *controlRun) {
			r.change(other+"/call", func(c *placedCall) { c.caller = request("TX", "BYE", "c2", "12:01:05") })
		}, []string{"ua-c sent its BYE at 12:01:05"}},
		{"the hang-up before the drain", func(r *controlRun) {
			hangUp(-2 * time.Second)(r)
			ended(r, "12:00:09")
		}, []string{"setup: block b2 went to Draining at 12:00:11, not 5s before the hang-up at 12:00:08"}},
		{"the hang-up right after the drain began", hangUp(5 * time.Second), []string{"setup: block b2 went to Draining at 12:00:11, not 5s before the hang-up at 12:00:15"}},
		{"the hang-up before the first relay ended", func(r *controlRun) {
			hangUp(20 * time.Second)(r)
			ended(r, "12:00:31")
		}, []string{"setup: block b0 went to Cleaning at 12:01:10, not before the hang-up at 12:00:30"}},
		{"the held call placed right before the drain", func(r *controlRun) {
			r.record[len(r.record)-len(drained)] = at(moved("b2", "Serving", "Draining"), -6*time.Second)
		}, []string{"the recording starts at 12:00:00, not 5s before the drain at 12:00:04"}},
		{"the held call on the first relay", func(r *controlRun) { r.journals[other] = offers("c0") }, []string{"no request of call c2"}},
		{"a new call on the held relay", func(r *controlRun) { r.journals[other] = offers("c0", "c2", "p1") }, []string{`a draining relay: the journal has calls ["p1"] besides c0 c2`}},
		{"the drain asked for each relay", drains(relay("p1"), relay("p2")),
			[]string{"setup: no RelayDrain names node w1", "names the relay of RelayEpoch re-1", "names the relay of RelayEpoch re-2"}},
		{"the drain asked for a relay too", drains(node, relay("p2")), []string{"setup: a RelayDrain names the relay of RelayEpoch re-2"}},
		{"the drain of another node", drains(v1alpha1.DrainTarget{Node: "w2"}), []string{"setup: no RelayDrain names node w1"}},
		{"the relays on two nodes", func(r *controlRun) {
			epoch(other, func(re *v1alpha1.RelayEpoch) { re.Spec.Node = "w2" })(r)
			otherDrained(time.Second, drained[1:]...)(r)
		}, []string{"setup: RelayEpoch re-2 is of node w2, not w1"}},
		{"one relay twice", func(r *controlRun) { r.files[other+"/relayepoch.json"] = r.files[dir+"/relayepoch.json"] },
			[]string{`setup: node-drain and node-drain/other have the relay of one Pod, of UID "p1"`}},
		{"no hang-up", func(r *controlRun) { delete(r.files, other+"/hang-up.txt") }, []string{"setup: "}},
		{"no RelayDrains", func(r *controlRun) { delete(r.files, "relaydrains.json") }, []string{"setup: "}},
	})
	missed := func() controlRun {
		r := undrained()
		moves()(&r)
		epoch(other, func(re *v1alpha1.RelayEpoch) { re.Status.Node = v1alpha1.RelayNodeStatus{Phase: "Registrable"} })(&r)
		r.files["relayepochs-watch.json"] = watchOf("Registrable", "Draining", "DrainComplete", "Ended")
		r.files[other+"/relay.log"] = []byte("x\n")
		delete(r.drained, other)
		return r
	}
	judgeRuns(t, NodeDrain, missed, []controlCase{
		{"the drain missed the held relay", func(*controlRun) {}, []string{"a relay never went to Draining", `RelayEpoch re-2 is "Registrable" for ""`, "want Ended last"}},
		{"and it took a new call", func(r *controlRun) { r.journals[other] = offers("c0", "c2", "p1") },
			[]string{`the journal has calls ["p1"] besides c0 c2`}},
	})
}
