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

package main

import (
	"testing"

	"github.com/thc1006/dra-voip/test/media/baseline"
)

func TestItemTopology(t *testing.T) {
	for _, tc := range []struct {
		item        baseline.Item
		relay1, uaC string
	}{
		{baseline.Item{CaseID: "M01"}, "10.77.10.11", "relay-2"},
		{baseline.Item{CaseID: "crosstalk", Variant: "same-relay"}, "10.77.10.11", "relay-1"},
		{baseline.Item{CaseID: "M20", Variant: "wrong-advertised-ip"}, "192.0.2.1", "relay-2"},
		{baseline.Item{CaseID: "T6", Variant: "wrong-ip-no-auto-rec"}, "192.0.2.1", "relay-2"},
	} {
		top := itemTopology(tc.item)
		r1, _ := top.Relay(top.Sets["ua-a"])
		rc, _ := top.Relay(top.Sets["ua-c"])
		if r1.IP.String() != tc.relay1 || rc.Name != tc.uaC {
			t.Errorf("%+v: relay-1 at %s, ua-c through %s; want %s, %s", tc.item, r1.IP, rc.Name, tc.relay1, tc.uaC)
		}
	}
}
