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

package g0a

import (
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// Session is what a G0a run did, for its evidence: the setup its calls
// share and what the call added. Times are in UTC with no monotonic
// reading, so that they read back from run.json unchanged.
type Session struct {
	// Start is before the first container starts, End after the network
	// is removed.
	Start, End time.Time
	Setup      Setup
	Call       CallRecord
	// Beside is the second call, if the run had one; Call's UAs are both
	// calls'.
	Beside *Call
	// Problems are what went wrong without stopping the run, such as an
	// image built after its build record.
	Problems []string
	// NotStarted are the reasons the run stopped before its network, if
	// a precondition failed.
	NotStarted []runjson.Reason
}

// Setup is the images, network, relays, Kamailio and capture of a run.
type Setup struct {
	Images          []Image
	Network, Bridge string
	// Containers are the relays and Kamailio, in start order.
	Containers []Container
	Capture    CaptureRecord
	// NATBridge and NATCapture are the bridge of the caller's private
	// network and its capture, in a run behind a NAT.
	NATBridge  string
	NATCapture CaptureRecord
	// CfgReads are the Kamailio settings read back.
	CfgReads []runjson.CfgRead
}

// CallRecord is what a call added: its UAs, when it connected and ended,
// and its injections.
type CallRecord struct {
	UAs []Container
	// Connect is the capture time of the callee's ACK, if the run waited
	// for it; End, that of the 200 for the caller's BYE. Zero if none.
	Connect, End time.Time
	Injections   []runjson.Injection
	// Markers are the markers sent before and after the call, if it has
	// no traffic of its own; SeenAt is left to the capture's health.
	Markers []runjson.Marker
}

// Image is an image a run used: its ID with the sha256: prefix, and for
// one we build, its labels.
type Image struct {
	Name, Ref, ID string
	Labels        map[string]string
}

// Container is a container a run started: its image ID with the sha256:
// prefix and its argv, a UA's without pjsua-wrapper.
type Container struct {
	Name, Image string
	Argv        []string
}

// CaptureRecord is when tcpdump listened, was signaled and ended, and how,
// the versions of tcpdump and libpcap, and the capture's argv.
type CaptureRecord struct {
	Start, SignalAt, End time.Time
	Stop                 StopResult
	Tcpdump, Libpcap     string
	Argv                 []string
	// Filter, Interface and LastWriteAt are set for a capture on a lab
	// VM: its filter, the interface it captures, and when the last bytes
	// of its pcap reached the lab host.
	Filter      string    `json:",omitempty"`
	Interface   string    `json:",omitempty"`
	LastWriteAt time.Time `json:",omitzero"`
}

// utc drops t's zone and monotonic reading.
func utc(t time.Time) time.Time { return t.UTC().Round(0) }

func (s Session) utc() Session {
	s.Start, s.End, s.Call.Connect, s.Call.End = utc(s.Start), utc(s.End), utc(s.Call.Connect), utc(s.Call.End)
	for _, c := range []*CaptureRecord{&s.Setup.Capture, &s.Setup.NATCapture} {
		c.Start, c.SignalAt, c.End = utc(c.Start), utc(c.SignalAt), utc(c.End)
	}
	return s
}
