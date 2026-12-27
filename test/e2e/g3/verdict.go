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
	"fmt"
	"path/filepath"

	"github.com/thc1006/dra-voip/test/e2e/g1"
	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/e2e/g2/ng11"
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
	"M07":     M07,
	"M10":     gatefault.M10,
	"M16":     withCalls(gatefault.M16),
	"M17":     M17,
	"M18":     g2.M18,
	"NG03":    g2.NG03,
	"NG04":    g2.NG04,
	"NG05":    withCalls(gatefault.NG05),
	"NG06":    g2.NG06,
	"NG07":    g2.NG07,
	"NG08":    g2.NG08,
	"NG09":    gatefault.M10,
	"NG10":    withCalls(gatefault.M16),
	"NG11":    NG11,
	"Q01":     Q01,
	"T01":     T01,
	"UPGRADE": JudgeUpgrade,
	"X03":     X03,
}

// NG11 judges a run of NG11's variant that dir is named after.
func NG11(dir string) ([]g1.Observation, error) {
	switch v := filepath.Base(dir); v {
	case "delete-delay":
		return ng11.DeleteDelay(dir)
	case "early":
		return ng11.Early(dir)
	case "tombstone":
		return ng11.Tombstone(dir)
	default:
		return nil, fmt.Errorf("NG11 has no variant %q", v)
	}
}

// M17 judges a run of M17's replaced or before-child variant as the gate
// fault cases do, and of its other variants as L5's.
func M17(dir string) ([]g1.Observation, error) {
	switch filepath.Base(dir) {
	case "replaced":
		return withCalls(gatefault.M17)(dir)
	case "before-child":
		return gatefault.M17BeforeChild(dir)
	}
	return g2.M17(dir)
}

// withCalls adds gatefault-calls to what judge observes, also beside
// judge's error. It reads files that only the lab's driver keeps.
// M10's X never reaches R's journal, and before-child places no call.
func withCalls(judge func(dir string) ([]g1.Observation, error)) func(dir string) ([]g1.Observation, error) {
	return func(dir string) ([]g1.Observation, error) {
		obs, err := judge(dir)
		return append(obs, gatefault.Calls(dir)), err
	}
}
