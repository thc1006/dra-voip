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
	"github.com/thc1006/dra-voip/test/e2e/g2/m05"
	"github.com/thc1006/dra-voip/test/e2e/g2/ng11"
	"github.com/thc1006/dra-voip/test/e2e/g2/sip"
	"github.com/thc1006/dra-voip/test/e2e/g2/x04"
	"github.com/thc1006/dra-voip/test/media/oracle"
)

// Judges judge a G3 case, by its ID, from the files its run left in a
// directory.
var Judges = map[string]func(dir string) ([]g1.Observation, error){
	"B01":     B01,
	"B02":     B02,
	"B03":     B03,
	"D03":     D03,
	"D08":     D08,
	"D09-P2":  D09P2,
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
	"M03":     g2.M03,
	"M05":     M05,
	"M06":     M06,
	"M07":     M07,
	"M08":     M08,
	"M09":     M09P2,
	"M09-MVP": M09,
	"M10":     gatefault.M10,
	"M11":     withCalls(gatefault.M11),
	"M12":     x04.JudgeM12,
	"M13":     M13,
	"M14":     M14,
	"M16":     withCalls(gatefault.M16),
	"M17":     M17,
	"M18":     g2.M18,
	"M19":     M19,
	"NG02":    g2.NG02,
	"NG03":    g2.NG03,
	"NG04":    g2.NG04,
	"NG05":    withCalls(gatefault.NG05),
	"NG06":    g2.NG06,
	"NG07":    g2.NG07,
	"NG08":    g2.NG08,
	"NG09":    gatefault.M10,
	"NG10":    withCalls(gatefault.M16),
	"NG11":    NG11,
	"NG12":    M14,
	"NG13":    NG13,
	"NG14":    NG14,
	"NG15":    NG15,
	"O01":     O01,
	"PROXY":   Proxy,
	"Q01":     Q01,
	"Q02":     Q02,
	"Q03":     Q03,
	"Q04":     Q04,
	"T01":     T01,
	"UPGRADE": JudgeUpgrade,
	"X02":     X02,
	"X03":     X03,
	"X04":     X04,

	"D13-CALL":     D13Call,
	"N02-REPAIR":   N02Repair,
	"X03-HANDOVER": X03Handover,
}

// X04 judges a run of X04's variant that dir is named after.
func X04(dir string) ([]g1.Observation, error) {
	return x04.JudgeX04(dir, filepath.Base(dir))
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

// oracleG0b is the approved oracle, whose g0b batch is the lab's.
const oracleG0b = "d2de695de4a5453244f0b9bd6043477b045462daa900ecf7db15f9327bb42fae"

// M05 judges a run of m05lab.sh.
func M05(dir string) ([]g1.Observation, error) {
	p, err := oracle.LoadByHash(oracleG0b)
	if err != nil {
		return nil, err
	}
	b, err := p.Batch("g0b")
	if err != nil {
		return nil, err
	}
	return judgeM05(dir, b)
}

// judgeM05 is m05.Judge; tests replace it.
var judgeM05 = m05.Judge

// M06 judges a run of the variant of M06 that dir is named after.
func M06(dir string) (obs []g1.Observation, err error) {
	switch v := filepath.Base(dir); v {
	case "long":
		obs, _, err = sip.ReadM06Long(dir, oracleG0b, "g0b")
	case "hold":
		obs, _, err = sip.ReadM06Hold(dir, oracleG0b, "g0b")
	default:
		err = fmt.Errorf("M06 has no variant %q", v)
	}
	return obs, err
}

// M08 judges a run of sipcaselab.sh's m08.
func M08(dir string) ([]g1.Observation, error) {
	obs, _, err := sip.ReadM08(dir, oracleG0b, "g0b")
	return obs, err
}

// M09P2 judges a run of sipcaselab.sh's m09-change, m09-refused or
// m09-restart.
func M09P2(dir string) ([]g1.Observation, error) {
	obs, _, err := sip.ReadM09P2(dir, oracleG0b, "g0b", filepath.Base(dir))
	return obs, err
}

// M09 judges a run of sipcaselab.sh's m09.
func M09(dir string) ([]g1.Observation, error) {
	obs, _, err := sip.ReadM09(dir, oracleG0b, "g0b")
	return obs, err
}

// M13 judges a run of sipcaselab.sh's m13-refuse.
func M13(dir string) ([]g1.Observation, error) {
	obs, _, err := sip.ReadM13(dir, oracleG0b, "g0b")
	return obs, err
}

// M14 judges a run of one of sipcaselab.sh's variants of M14.
func M14(dir string) ([]g1.Observation, error) {
	obs, _, err := sip.ReadM14(dir, oracleG0b, "g0b")
	return obs, err
}

// M19 judges a run of sipcaselab.sh's m19-refuse or m19-mixed.
func M19(dir string) ([]g1.Observation, error) {
	if filepath.Base(dir) == "mixed" {
		return m19Mixed(dir)
	}
	obs, _, err := sip.ReadM19(dir, oracleG0b, "g0b")
	return obs, err
}

// NG13 judges a run of sipcaselab.sh's ng13-refused.
func NG13(dir string) ([]g1.Observation, error) {
	obs, _, err := sip.ReadNG13(dir, oracleG0b, "g0b")
	return obs, err
}

// NG14 judges a run of sipcaselab.sh's m13-refuse or ng14-cancel.
func NG14(dir string) ([]g1.Observation, error) {
	if filepath.Base(dir) == "refuse" {
		return M13(dir)
	}
	obs, _, err := sip.ReadNG14(dir, oracleG0b, "g0b")
	return obs, err
}

// NG15 judges a run of sipcaselab.sh's variants of NG15.
func NG15(dir string) ([]g1.Observation, error) {
	read := sip.ReadNG15Restart
	switch filepath.Base(dir) {
	case "untracked":
		read = sip.ReadNG15
	case "pod":
		read = sip.ReadNG15Pod
	case "kamailio":
		read = sip.ReadNG15Kamailio
	case "kamailio-lost":
		read = sip.ReadNG15Lost
	case "resend":
		read = sip.ReadNG15Resend
	case "late":
		read = sip.ReadNG15Late
	case "race":
		read = sip.ReadNG15Race
	case "past-drain":
		read = sip.ReadNG15PastDrain
	case "rtpengine", "gate":
		read = sip.ReadNG15Killed
	}
	obs, _, err := read(dir, oracleG0b, "g0b")
	return obs, err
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
