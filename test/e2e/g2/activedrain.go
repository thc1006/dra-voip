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

package g2

import (
	"time"

	"github.com/thc1006/dra-voip/test/media/g0a"
)

// ActiveCall is call A of the active-drain case, which runs while its
// relay drains; NewCall is call B, placed during that drain.
var (
	ActiveCall = g0a.Call{Caller: "ua-a", Callee: "ua-b", Duration: 120 * time.Second}
	NewCall    = g0a.Call{Caller: "ua-c", Callee: "ua-d", Duration: 10 * time.Second}
)
