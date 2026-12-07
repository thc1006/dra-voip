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

package rtp

// Hop is one leg as captured where it leaves (Near) and where it arrives
// (Far). An end without a capture point is nil; one whose capture saw no
// packets is a Leg without packets.
type Hop struct {
	Near, Far *Leg
}

// DirectionLoss is the loss of one direction of a call through a relay.
type DirectionLoss struct {
	SenderToRelay, RelayToReceiver, EndToEnd Result
}

// Direction reports the loss on up, from the sender to the relay, on down,
// from the relay to the receiver, and end to end across the relay, which
// must forward SSRC and sequence numbers unchanged.
//
// End to end is unestimable with reason "most receiver packets conflict with
// or are missing from the sender" when more than half the receiver's slots
// conflict with or are missing from the sender's capture. A slot is one
// per extended number matched, or one per sequence number and timestamp
// that matched nothing; it counts once, and as a conflict if any copy is
// unlike the sender's packet. A sender capture that missed that many
// packets triggers it too.
func Direction(up, down Hop, c Clock) DirectionLoss {
	return DirectionLoss{hopLoss(up, c), hopLoss(down, c), endToEnd(up.Near, down.Far, c)}
}

func hopLoss(h Hop, c Clock) Result {
	switch {
	case h.Far == nil:
		return Result{Unestimable: "no receiver capture"}
	case h.Near == nil:
		return ReceiverOnly(h.Far.Packets, c)
	case samePoint(h.Near.Key, h.Far.Key):
		// A capture compared with itself shows no loss whatever was lost.
		return Result{Unestimable: "one capture point"}
	}
	return Compare(h.Near.Packets, h.Far.Packets, c)
}

func endToEnd(near, far *Leg, c Clock) Result {
	switch {
	case far == nil:
		return Result{Unestimable: "no receiver capture"}
	case near == nil:
		return ReceiverOnly(far.Packets, c)
	case len(near.Packets) == 0 || len(far.Packets) == 0:
		// Nothing to check SSRC or rewriting against.
		return Compare(near.Packets, far.Packets, c)
	case near.Key.SSRC != far.Key.SSRC:
		return Result{Unestimable: "SSRC changes at the relay"}
	}
	r, mismatched, slots := compare(near.Packets, far.Packets, c)
	// Rewritten timestamps, as from a transcoding relay, turn most packets
	// into conflicts or, past half a cycle, extras. A short sender capture
	// looks the same, so the reason states only what was seen.
	if r.Unestimable == "" && 2*mismatched > slots {
		return Result{Unestimable: "most receiver packets conflict with or are missing from the sender"}
	}
	return r
}

func samePoint(a, b Key) bool {
	return a.CapturePoint == b.CapturePoint && a.IfIndex == b.IfIndex && a.CaptureInterface == b.CaptureInterface
}
