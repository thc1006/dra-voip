//go:build linux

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

package g1

import (
	"testing"
	"time"

	"github.com/thc1006/dra-voip/internal/node"
)

func TestReturnTime(t *testing.T) {
	if want := node.CoolingTime + 30*time.Second; returnTime != want {
		t.Errorf("returnTime = %s, want %s", returnTime, want)
	}
}
