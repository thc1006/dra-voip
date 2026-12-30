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
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// ctlSocket is where g0.cfg has Kamailio's ctl module listen.
const ctlSocket = "unix:/tmp/kamailio_ctl"

// kamailioVar is a setting read back at the start and end of a call.
// Kamailio 6.1.6 cannot read one with a fixup (on_change_cb) over RPC, so
// it comes from the config files, def when they set none.
type kamailioVar struct {
	group, name string
	fixup       bool
	def         string
}

// kamailioCfg are the settings read back; both have a fixup in 6.1.6.
var kamailioCfg = []kamailioVar{{"core", "use_dns_failover", true, "0"}, {"tm", "cancel_b_method", true, "1"}}

// KamailioCheckLog holds what kamailio -c printed of the run's config, and
// KamailioStartCheckLog of G2StartCfg.
const (
	KamailioCheckLog      = "logs/kamailio-check.log"
	KamailioStartCheckLog = "logs/kamailio-check-start.log"
)

// The main Kamailio config of a run directory: G0's, which Prepare
// writes, or the g2.cfg the chart's Kamailio runs on the G2 path, as at the
// end of the run. G2StartCfg is that at the start.
const (
	G0Cfg      = "kamailio/g0.cfg"
	G2Cfg      = "kamailio/g2.cfg"
	G2StartCfg = "kamailio/read-start.cfg"
)

// checkLog is the log of kamailio -c of the config cfg.
func checkLog(cfg string) string {
	if cfg == G2StartCfg {
		return KamailioStartCheckLog
	}
	return KamailioCheckLog
}

// configReason is why a value comes from the config cfg with SHA-256 sum.
func configReason(cfg, sum string) string {
	return "Kamailio 6.1.6 cfg.get refuses a variable with a fixup; value of the config files, " + cfg + " sha256 " +
		sum + ", which kamailio -c accepted (" + checkLog(cfg) + ")"
}

// configEvidence returns the SHA-256 of the run's config cfg if it is the
// config the run wrote, or the chart's, and kamailio -c accepted it. It
// reads the file again each time; only g0run writes the run directory
// while it runs.
func configEvidence(dir, cfg string) (string, error) {
	want := kamailio.G0
	if cfg == G2Cfg {
		// The chart's template drops the last newline.
		want = bytes.TrimSuffix(kamailio.G2, []byte("\n"))
	}
	b, err := os.ReadFile(filepath.Join(dir, cfg))
	if err == nil && !bytes.Equal(b, want) {
		err = fmt.Errorf("%s is not the config the run wrote", cfg)
	}
	if err != nil {
		return "", err
	}
	return acceptedConfig(dir, cfg)
}

// acceptedConfig returns the SHA-256 of the run's config cfg if
// kamailio -c accepted it.
func acceptedConfig(dir, cfg string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, cfg))
	if err != nil {
		return "", err
	}
	check, err := os.ReadFile(filepath.Join(dir, checkLog(cfg)))
	if err == nil && !bytes.Contains(check, []byte("config file ok")) {
		err = fmt.Errorf("%s has no \"config file ok\"", checkLog(cfg))
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

var number = regexp.MustCompile(`^-?[0-9]+$`)

// readKamailioCfg reads kamailioCfg from the running Kamailio, or for one
// with a fixup from G0Cfg, which the container ran after
// kamailio -c accepted it. A read that fails is a problem of the run,
// which goes on.
func (r *runner) readKamailioCfg(ctx context.Context, at runjson.CfgReadAt) {
	name := containerName(r.t, "kamailio")
	for _, k := range kamailioCfg {
		if k.fixup {
			c, err := configRead(r.dir, G0Cfg, at, k, configEvidence)
			if err != nil {
				r.problem(fmt.Sprintf("%s.%s from the config at the %s: %v", k.group, k.name, at, err))
				continue
			}
			r.rec.Setup.CfgReads = append(r.rec.Setup.CfgReads, c)
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := r.rt.ExecOutput(ctx, name, "kamcmd", "-s", ctlSocket, "cfg.get", k.group, k.name)
		cancel()
		v := strings.TrimSpace(string(out))
		if err == nil && !number.MatchString(v) {
			err = fmt.Errorf("not a number: %q", v)
		}
		if err != nil {
			r.problem(fmt.Sprintf("kamcmd cfg.get %s %s at the %s: %v", k.group, k.name, at, err))
			continue
		}
		r.rec.Setup.CfgReads = append(r.rec.Setup.CfgReads, runjson.CfgRead{At: at, Group: k.group, Name: k.name, Value: v, Source: "rpc"})
	}
}

// configRead is the read of k at at from the config files of cfg in run
// directory dir, whose SHA-256 sumOf returns.
func configRead(dir, cfg string, at runjson.CfgReadAt, k kamailioVar, sumOf func(dir, cfg string) (string, error)) (runjson.CfgRead, error) {
	sum, err := sumOf(dir, cfg)
	var v string
	if err == nil {
		v, err = configValue(dir, cfg, k)
	}
	return runjson.CfgRead{At: at, Group: k.group, Name: k.name, Value: v, Source: "config", Reason: configReason(cfg, sum)}, err
}

// KamailioConfigReads are the reads at at of the Kamailio settings
// run.json records, from the config files of cfg in run directory dir,
// as for a Kamailio that cannot read them over RPC.
func KamailioConfigReads(dir, cfg string, at runjson.CfgReadAt) ([]runjson.CfgRead, error) {
	return configReads(dir, cfg, at, configEvidence)
}

// StageConfigReads is KamailioConfigReads for the config of a stage,
// which may be built from another commit than this binary: the caller
// checks that cfg is the stage's.
func StageConfigReads(dir, cfg string, at runjson.CfgReadAt) ([]runjson.CfgRead, error) {
	return configReads(dir, cfg, at, acceptedConfig)
}

func configReads(dir, cfg string, at runjson.CfgReadAt, sumOf func(dir, cfg string) (string, error)) ([]runjson.CfgRead, error) {
	var out []runjson.CfgRead
	for _, k := range kamailioCfg {
		if !k.fixup {
			return nil, fmt.Errorf("%s.%s is read over RPC", k.group, k.name)
		}
		c, err := configRead(dir, cfg, at, k, sumOf)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", k.group, k.name, err)
		}
		out = append(out, c)
	}
	return out, nil
}

// configValue returns the value config cfg in run directory dir sets
// for k, a core parameter or a modparam of its module, the last one
// counting, or k's default. Any other mention of k, one under #!ifdef or
// #!ifndef, another preprocessor directive (#! or !!), or a mention in
// G0's g0-sets.cfg is an error: the value could be other than the one read.
func configValue(dir, cfg string, k kamailioVar) (string, error) {
	q := regexp.QuoteMeta(k.name)
	re := regexp.MustCompile(`^` + q + `[ \t]*=[ \t]*(-?[0-9]+)$`)
	if k.group != "core" {
		re = regexp.MustCompile(`^modparam\("` + regexp.QuoteMeta(k.group) + `",[ \t]*"` + q + `",[ \t]*(-?[0-9]+)\)$`)
	}
	v := k.def
	files := []string{cfg}
	if cfg == G0Cfg {
		files = append(files, "kamailio/g0-sets.cfg")
	}
	for _, name := range files {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "", err
		}
		var conds []string // the open #!ifdef and #!ifndef
		for l := range strings.Lines(string(b)) {
			l = strings.TrimSpace(l)
			// Kamailio takes !! for #! (cfg.lex, PREP_START).
			if rest, ok := strings.CutPrefix(l, "!!"); ok {
				l = "#!" + rest
			}
			switch m := re.FindStringSubmatch(l); {
			case strings.HasPrefix(l, "#!ifdef ") || strings.HasPrefix(l, "#!ifndef "):
				conds = append(conds, l)
			case l == "#!else" && len(conds) > 0:
			case l == "#!endif" && len(conds) > 0:
				conds = conds[:len(conds)-1]
			case strings.HasPrefix(l, "#!"):
				return "", fmt.Errorf("%s: preprocessor directive %q", name, l)
			case strings.HasPrefix(l, "#") || !strings.Contains(l, k.name):
			case len(conds) > 0:
				return "", fmt.Errorf("%s: %q under %q", name, l, conds[len(conds)-1])
			case m == nil || name != cfg:
				return "", fmt.Errorf("%s sets %s in a way not read: %q", name, k.name, l)
			default:
				v = m[1]
			}
		}
	}
	return v, nil
}

// rtpengineDefaults are the rtpengine module's ping and NG timeout
// parameters in Kamailio 6.1.6 when the config sets none
// (src/modules/rtpengine/rtpengine.c L426 to L427, config.c L33 to L38).
// G0 has no controller to take pings over, so g0.cfg sets no ping.
var rtpengineDefaults = map[string]string{"ping_interval": "60", "ping_mode": "1", "rtpengine_tout_ms": "1000", "rtpengine_retr": "5"}

var rtpengineParam = regexp.MustCompile(`(?m)^[ \t]*modparam\("rtpengine",[ \t]*"(ping_interval|ping_mode|rtpengine_tout_ms|rtpengine_retr)",[ \t]*(-?[0-9]+)\)`)

// Modparams returns the effective rtpengine ping and NG timeout parameters
// of the Kamailio config file cfg; the last setting of one counts.
func Modparams(cfg string) (map[string]string, error) {
	b, err := os.ReadFile(cfg)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for k, v := range rtpengineDefaults {
		m["rtpengine."+k] = v
	}
	for _, s := range rtpengineParam.FindAllSubmatch(b, -1) {
		m["rtpengine."+string(s[1])] = string(s[2])
	}
	return m, nil
}
