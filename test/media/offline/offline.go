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

// Package offline judges a finished G0 run from its run directory alone:
// its captures, recordings, polls and readings.
package offline

import (
	"time"

	"github.com/thc1006/dra-voip/test/media/analysis"
	"github.com/thc1006/dra-voip/test/media/baseline"
	"github.com/thc1006/dra-voip/test/media/capture"
	"github.com/thc1006/dra-voip/test/media/g0a"
	"github.com/thc1006/dra-voip/test/media/nat"
	"github.com/thc1006/dra-voip/test/media/oracle"
	"github.com/thc1006/dra-voip/test/media/runjson"
	"github.com/thc1006/dra-voip/test/media/srtp"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// Input is a run to judge: its directory, which holds its run.json, the
// baseline item it ran as, the oracle it is judged by, the topology of
// its variant and its capture points. The first point's SIP gives the
// calls. HostPoints names the point that sees the traffic of a host of
// the topology, such as its VM's tap; the first point for a host not
// listed. NoHost are the points of VMs with no host of the topology, such
// as a worker without a relay.
type Input struct {
	Dir      string
	Item     baseline.Item
	Oracle   oracle.Params
	Topology topology.Topology
	// NoPick are the callers of the calls whose relay Kamailio chose
	// without the run knowing it: that of their set in Topology may be
	// another, or there may be none.
	NoPick     []string
	Points     []Point
	HostPoints map[string]string
	NoHost     []string
	// Netem is the delay netem may add on the way to each UA, by name.
	Netem map[string]time.Duration
	// NAT, if set, is the NAT of a run whose caller is behind one: every
	// point but NATPoints[1] is read through nat.Align and nat.Unmap
	// against it, with the caller at its inside address.
	NAT *nat.NAT
	// Fork, if set, is the UA whose branch of the call only rang.
	Fork string
	// Keys, if set, returns the keys of the call's SRTP from what the first
	// point saw. Without it the media are RTP.
	Keys func([]capture.UDP) (srtp.Keys, error)
}

// Point is a capture point: its ID, as run.json's captures name it, and
// its pcap, relative to the run directory.
type Point struct {
	ID   string
	Path string
}

// G0aPoints are the capture points of a G0a run: the bridge.
var G0aPoints = []Point{{ID: "bridge", Path: "capture/bridge.pcap"}}

// NATHost is the caller's NAT in Input.HostPoints: its point sees what
// reaches the NAT from outside.
const NATHost = "nat"

// NATPoints are the capture points of a G0a run behind a NAT: the bridge
// and the caller's private network, as run.json names them.
var NATPoints = []Point{G0aPoints[0], {ID: g0a.NATInsideID, Path: "capture/nat-inside.pcap"}}

// NoPickReason is why a judgment that needs the relay Kamailio chose is void.
var NoPickReason = noPick

// Result is what the run showed and what it comes to: the analysis
// written to its directory, what baseline.Outcome was given, and the
// outcome with why it holds or not.
type Result struct {
	Analysis analysis.Analysis
	Seen     baseline.Seen
	Outcome  runjson.Outcome
	Why      string
}
