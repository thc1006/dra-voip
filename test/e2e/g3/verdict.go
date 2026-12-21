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

package g3

import (
	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
)

// Judges judge a G3 case, by its ID, from the files its run left in a
// directory.
var Judges = map[string]func(dir string) ([]g1.Observation, error){
	"D03":     D03,
	"D08":     D08,
	"D12":     D12,
	"D13":     D13,
	"D14":     D14,
	"F01":     F01,
	"F02":     F02,
	"F03":     F03,
	"F04":     F04,
	"F06":     g2.F06,
	"K05":     g2.K05,
	"K06":     g2.K06,
	"M17":     g2.M17,
	"M18":     g2.M18,
	"NG03":    g2.NG03,
	"NG04":    g2.NG04,
	"NG06":    g2.NG06,
	"NG07":    g2.NG07,
	"NG08":    g2.NG08,
	"T01":     T01,
	"UPGRADE": JudgeUpgrade,
	"X03":     X03,
}
