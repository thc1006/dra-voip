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

package executor

import (
	"slices"
	"testing"
)

func TestShow(t *testing.T) {
	e, ctl, _ := applier(t)
	ctl.nodes = []Row{{SetID: 7, URL: "udp:10.0.0.1:2223"}, {SetID: 8, URL: "udp:10.0.0.8:2223", Disabled: true},
		{SetID: 7, URL: "udp:10.0.0.9:2223"}}
	ctl.idle["udp:10.0.0.9:2223"] = true
	want := []node{{Row: ctl.nodes[0], Active: true}, {Row: ctl.nodes[1]}, {Row: ctl.nodes[2]}}
	if nodes, err := e.show(t.Context()); err != nil || !slices.Equal(nodes, want) {
		t.Errorf("show: %+v, %v; want every node %+v", nodes, err, want)
	}
}
