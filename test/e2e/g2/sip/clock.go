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

package sip

import "time"

// anyClock is a Run's Clock when nothing bounds it.
const anyClock = 24 * time.Hour

// clockRecords are the lab driver's probes of the clock of each UA's VM.
var clockRecords = map[string]string{"ua-a": "clock/probe-ua-1.txt", "ua-b": "clock/probe-ua-2.txt"}

// unclocked returns why the times of r's UAs and of its bridge capture
// cannot be compared, or nil.
func (r Run) unclocked() []string {
	return r.unread(clockRecords["ua-a"], clockRecords["ua-b"])
}

// ownBYE returns that ua-b got the BYE too early for a call of length by
// its own clock, if r is unclocked, and why it is.
func (r Run) ownBYE(length time.Duration) (fails, voids []string) {
	voids = r.unclocked()
	// ua-b sent the 200 before ua-a got it. The second is for clocks that do
	// not run alike. A clock set back during the call is not told apart.
	t0, _, ok := established(peerOf(r.B.SIP))
	if voids == nil || !ok || r.Unread["ua-b/out/sip.log"] != "" || byeFirst(r.B.SIP, false, time.Time{}) != nil {
		return nil, voids
	}
	if err := byeFirst(r.B.SIP, false, t0.Add(length-time.Second)); err != nil {
		fails = append(fails, "ua-b, by its own clock: "+err.Error())
	}
	return fails, voids
}
