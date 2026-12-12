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

// Package kamailiocfg writes the G0 Kamailio sets file and pins the Kamailio
// and PostgreSQL images.
package kamailiocfg

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"

	"github.com/thc1006/dra-voip/test/media/topology"
)

// Image is the pinned Kamailio image.
const Image = "ghcr.io/kamailio/kamailio-ci:6.1.6@sha256:232dffbfb979cb74400df0df4c0519470aeb096acb3380388f28627b811084c4"

// PostgresImage is the pinned PostgreSQL image of the G2 Kamailio's sets and
// dialogs.
const PostgresImage = "docker.io/library/postgres:17.12-alpine@sha256:69bacad2d537e24ac7f3e54cf875c3f0c2e8a985a40db3f63d27ab777748cd67"

// userName keeps a name from changing the syntax of the cfg it is written to.
var userName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// WriteSets writes g0-sets.cfg, which g0.cfg includes: the SIP listener, one
// RTPengine set per relay and route[SET_OF_USER], which sets $var(set) from
// the caller's user name, or to 0 for an unknown one. Set 0 is never
// defined, so an unknown caller gets no relay.
func WriteSets(w io.Writer, t topology.Topology) error {
	// The cfg takes host:port; anything but IPv4 or a zero port would misread.
	if !t.Kamailio.IP.Is4() || t.SIPPort == 0 {
		return fmt.Errorf("kamailio listens on %v port %d, want IPv4 and a port", t.Kamailio.IP, t.SIPPort)
	}
	relays := map[int]topology.Relay{}
	for _, r := range t.Relays {
		if r.SetID <= 0 {
			return fmt.Errorf("relay %s has set %d", r.Name, r.SetID)
		}
		if !r.IP.Is4() || r.NGPort == 0 {
			return fmt.Errorf("relay %s has NG address %v port %d, want IPv4 and a port", r.Name, r.IP, r.NGPort)
		}
		if _, dup := relays[r.SetID]; dup {
			return fmt.Errorf("two relays have set %d", r.SetID)
		}
		relays[r.SetID] = r
	}
	var b bytes.Buffer
	b.WriteString("# Generated from the G0 topology; do not edit.\n")
	fmt.Fprintf(&b, "listen=udp:%s:%d\n", t.Kamailio.IP, t.SIPPort)
	for _, id := range slices.Sorted(maps.Keys(relays)) {
		r := relays[id]
		fmt.Fprintf(&b, "modparam(\"rtpengine\", \"rtpengine_sock\", \"%d == udp:%s:%d\")\n", id, r.IP, r.NGPort)
	}
	b.WriteString("\nroute[SET_OF_USER] {\n\t$var(set) = 0;\n")
	for _, user := range slices.Sorted(maps.Keys(t.Sets)) {
		set := t.Sets[user]
		if !userName.MatchString(user) {
			return fmt.Errorf("user name %q is not allowed in the cfg", user)
		}
		if _, ok := relays[set]; !ok {
			return fmt.Errorf("user %s has set %d, which has no relay", user, set)
		}
		fmt.Fprintf(&b, "\tif ($fU == \"%s\") { $var(set) = %d; }\n", user, set)
	}
	b.WriteString("}\n")
	_, err := w.Write(b.Bytes())
	return err
}
