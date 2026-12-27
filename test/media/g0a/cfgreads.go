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

package g0a

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// ReadableCfg are the settings of g2.cfg that Kamailio 6.1.6 lets cfg.get
// read, as TestCfgGet in test/media/kamailiocfg finds.
var ReadableCfg = []string{"core.debug", "core.max_while_loops", "rtpengine.rtpengine_disable_tout", "rtpengine.rtpengine_retr",
	"rtpengine.rtpengine_tout_ms", "tm.restart_fr_on_each_reply"}

// cfgSetting is a line of a Kamailio config that sets a core parameter or
// a modparam. under says which #!ifdef it stands in.
type cfgSetting struct{ group, name, value, under string }

var (
	coreLine     = regexp.MustCompile(`^([a-z_]+)[ \t]*=[ \t]*(.+)$`)
	modparamLine = regexp.MustCompile(`^modparam\("([a-z_]+)",[ \t]*"([a-z_0-9]+)",[ \t]*(.+)\)$`)
	condLine     = regexp.MustCompile(`^#!(ifdef|ifndef|else|endif)\b[ \t]*(\w*)`)
)

func cfgSettings(cfg string) []cfgSetting {
	var out []cfgSetting
	var conds []string
	for l := range strings.Lines(cfg) {
		l = strings.TrimRight(l, " \t\r\n")
		if m := condLine.FindStringSubmatch(l); m != nil {
			last := len(conds) - 1
			switch {
			case m[1] == "ifdef" || m[1] == "ifndef":
				conds = append(conds, "#!"+m[1]+" "+m[2])
			case last < 0:
			case m[1] == "else":
				conds[last] = "the #!else of " + conds[last]
			default:
				conds = conds[:last]
			}
			continue
		}
		s := cfgSetting{under: strings.Join(conds, " and ")}
		if m := modparamLine.FindStringSubmatch(l); m != nil {
			s.group, s.name, s.value = m[1], m[2], m[3]
		} else if m := coreLine.FindStringSubmatch(l); m != nil {
			s.group, s.name, s.value = "core", m[1], m[2]
		} else {
			continue
		}
		s.value = strings.Trim(s.value, `"`)
		out = append(out, s)
	}
	return out
}

// CfgReads returns the value at at of each setting of cfg, a Kamailio
// config. answers has a line for each: its group and name joined by a dot,
// a tab, and what kamcmd cfg.get printed. A setting that Kamailio does not
// let cfg.get read has cfg's value, and the reason. One of ReadableCfg
// without a number is an error, and so is any other answer that is
// neither a number nor a refusal.
func CfgReads(cfg, answers string, at runjson.CfgReadAt) ([]runjson.CfgRead, error) {
	got := map[string]string{}
	for l := range strings.Lines(answers) {
		k, v, _ := strings.Cut(l, "\t")
		got[k] = strings.TrimSpace(v)
	}
	var out []runjson.CfgRead
	var bad []string
	for _, s := range cfgSettings(cfg) {
		key := s.group + "." + s.name
		answer := got[key]
		read := runjson.CfgRead{At: at, Group: s.group, Name: s.name, Value: answer, Source: "rpc"}
		refused := strings.Contains(answer, "Failed to get the variable") || strings.Contains(answer, "not readable via RPC")
		switch {
		case number.MatchString(answer):
		case refused && !slices.Contains(ReadableCfg, key):
			read.Value, read.Source, read.Reason = s.value, "config", "cfg.get: "+answer
			if s.under != "" {
				read.Reason += "; g2.cfg sets it under " + s.under
			}
		default:
			if err := fmt.Sprintf("cfg.get %s at the %s answered %q", key, at, answer); !slices.Contains(bad, err) {
				bad = append(bad, err)
			}
			continue
		}
		// Kamailio has one value of a setting, however often cfg sets it.
		if !slices.Contains(out, read) {
			out = append(out, read)
		}
	}
	if bad != nil {
		return out, errors.New(strings.Join(bad, "; "))
	}
	return out, nil
}

// G2CfgReads returns the value of each setting of Kamailio's g2.cfg at the
// start and at the end, by what lib.sh's g2_config kept of both in dir's
// record/g2-start and record/g2.
func G2CfgReads(dir string) ([]runjson.CfgRead, error) {
	var reads []runjson.CfgRead
	var errs []error
	for _, at := range []struct {
		at  runjson.CfgReadAt
		dir string
	}{{"start", "g2-start"}, {"end", "g2"}} {
		kam := filepath.Join(dir, "record", at.dir, "kamailio")
		cfg, err := os.ReadFile(filepath.Join(kam, "g2.cfg"))
		answers, aerr := os.ReadFile(filepath.Join(kam, "cfg-get.txt"))
		if err := errors.Join(err, aerr); err != nil {
			errs = append(errs, err)
			continue
		}
		c, err := CfgReads(string(cfg), string(answers), at.at)
		reads, errs = append(reads, c...), append(errs, err)
	}
	return reads, errors.Join(errs...)
}

// CfgSettingNames returns the settings of cfg, a Kamailio config, as group
// and name joined by a dot, each once.
func CfgSettingNames(cfg string) []string {
	var out []string
	for _, s := range cfgSettings(cfg) {
		if n := s.group + "." + s.name; !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}
