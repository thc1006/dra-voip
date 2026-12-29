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

package gatefault

import (
	"maps"
	"slices"
	"testing"
)

func TestFaultsJSON(t *testing.T) {
	for _, tc := range []struct{ caseID, want string }{
		{"M05", `[{"point":"gate/request-read","command":"offer","call":"m05c3-","action":"pause","file":"/var/lib/dra-voip/journal/release-gate-request-read","count":1},` +
			`{"point":"gate/offer-reply-held","call":"m05c4-","action":"delay","delay":"1s","count":1},` +
			`{"point":"gate/own-delete-held","call":"m05c4-","action":"hold","file":"/var/lib/dra-voip/journal/release-gate-own-delete-held","count":1}]`},
		{"M10", `[{"point":"gate/request-read","command":"offer","action":"pause","file":"/var/lib/dra-voip/journal/release-gate-request-read","count":1}]`},
		{"M11", `[{"point":"drain/before-close","action":"pause","file":"/var/lib/dra-voip/journal/release-drain-before-close","count":1},` +
			`{"point":"gate/offer-admitted","action":"pause","file":"/var/lib/dra-voip/journal/release-gate-offer-admitted","count":1}]`},
		{"M14", `[{"point":"gate/request-read","command":"offer","call":"m14h-","action":"delay","delay":"750ms","count":1}]`},
		{"M16", `[{"point":"gate/offer-reply-lost","action":"drop","count":1}]`},
		{"M17", `[{"point":"gate/offer-before-exchange","action":"pause","file":"/var/lib/dra-voip/journal/release-gate-offer-before-exchange","count":1}]`},
		{"M17/before-child", `[{"point":"relay/before-child","action":"pause","file":"/var/lib/dra-voip/journal/release-relay-before-child","count":1}]`},
		{"NG05", `[{"point":"gate/offer-admitted","action":"pause","file":"/var/lib/dra-voip/journal/release-gate-offer-admitted","count":1}]`},
		{"NG11/tombstone", `[{"point":"gate/offer-reply-held","action":"delay","delay":"1s","count":1},` +
			`{"point":"drain/before-close","action":"pause","file":"/var/lib/dra-voip/journal/release-drain-before-close","count":1},` +
			`{"point":"gate/own-delete-held","action":"hold","file":"/var/lib/dra-voip/journal/release-gate-own-delete-held","count":1},` +
			`{"point":"gate/request-read","command":"delete","action":"pause","file":"/var/lib/dra-voip/journal/release-gate-request-read","count":1}]`},
		{"NG15/late", `[{"point":"gate/rollback-reply-held","call":"ng15h-","action":"delay","delay":"1s","count":1}]`},
		{"NG15/race", `[{"point":"gate/rollback-reply-held","call":"ng15h-","action":"delay","delay":"300ms","count":1}]`},
		{"NG15/past-drain", `[{"point":"gate/rollback-reply-held","call":"ng15h-","action":"delay","delay":"3s","count":1}]`},
	} {
		got, err := Faults(tc.caseID)
		if err != nil || string(got) != tc.want {
			t.Errorf("Faults(%s) = %s, %v\nwant %s", tc.caseID, got, err, tc.want)
		}
	}
	if got, err := Faults("M13"); err == nil {
		t.Errorf("Faults(M13) = %s, want an error", got)
	}
	if keys := slices.Sorted(maps.Keys(faults)); !slices.Equal(keys, []string{"M05", "M10", "M11", "M14", "M16", "M17", "M17/before-child", "NG05", "NG11/tombstone", "NG15/late", "NG15/past-drain", "NG15/race"}) {
		t.Errorf("cases %q", keys)
	}
}
