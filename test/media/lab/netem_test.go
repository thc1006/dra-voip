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

package lab

import (
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestNetemAdd(t *testing.T) {
	n := Netem{DelayMs: 60, JitterMs: 20}
	src, dst := netip.MustParseAddr("10.77.0.11"), netip.MustParseAddr("10.77.0.22")
	got := strings.Join(NetemAdd("lm-ua-2", src, dst, 4000, n)[2], " ")
	if want := "tc qdisc add dev lm-ua-2 parent 1:2 handle 20: netem limit 1000 delay 60ms 20ms"; got != want {
		t.Errorf("NetemAdd(%+v) adds %q, want %q", n, got, want)
	}
	if got, want := n.Hold(), 80*time.Millisecond; got != want {
		t.Errorf("%+v.Hold() = %v, want %v", n, got, want)
	}
}
