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
	if rows, err := e.show(t.Context()); err != nil || !slices.Equal(rows, ctl.nodes) {
		t.Errorf("show: %+v, %v; want every node %+v", rows, err, ctl.nodes)
	}
}
