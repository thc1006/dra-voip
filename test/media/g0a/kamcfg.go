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
	"errors"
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

// KamailioCheckLog holds what kamailio -c printed of the run's config.
const KamailioCheckLog = "logs/kamailio-check.log"

// configReason is why a value comes from the config with SHA-256 sum.
func configReason(sum string) string {
	return "Kamailio 6.1.6 cfg.get refuses a variable with a fixup; value of the config files, kamailio/g0.cfg sha256 " +
		sum + ", which kamailio -c accepted (" + KamailioCheckLog + ")"
}

// configEvidence returns the SHA-256 of the run's kamailio/g0.cfg if it is
// the config the run wrote and kamailio -c accepted it. It reads the file
// again each time; only g0run writes the run directory while it runs.
func configEvidence(dir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "kamailio/g0.cfg"))
	if err == nil && !bytes.Equal(b, kamailio.G0) {
		err = errors.New("kamailio/g0.cfg is not the config the run wrote")
	}
	if err != nil {
		return "", err
	}
	check, err := os.ReadFile(filepath.Join(dir, KamailioCheckLog))
	if err == nil && !bytes.Contains(check, []byte("config file ok")) {
		err = fmt.Errorf("%s has no \"config file ok\"", KamailioCheckLog)
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}

var number = regexp.MustCompile(`^-?[0-9]+$`)

// readKamailioCfg reads kamailioCfg from the running Kamailio, or for one
// with a fixup from kamailio/g0.cfg, which the container ran after
// kamailio -c accepted it. A read that fails is a problem of the run,
// which goes on.
func (r *runner) readKamailioCfg(ctx context.Context, at runjson.CfgReadAt) {
	name := containerName(r.t, "kamailio")
	for _, k := range kamailioCfg {
		if k.fixup {
			c, err := configRead(r.dir, at, k)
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

// configRead is the read of k at at from the config files in run
// directory dir.
func configRead(dir string, at runjson.CfgReadAt, k kamailioVar) (runjson.CfgRead, error) {
	sum, err := configEvidence(dir)
	var v string
	if err == nil {
		v, err = configValue(dir, k)
	}
	return runjson.CfgRead{At: at, Group: k.group, Name: k.name, Value: v, Source: "config", Reason: configReason(sum)}, err
}

// KamailioConfigReads are the reads at at of the Kamailio settings
// run.json records, from the config files in run directory dir, as for
// a Kamailio that cannot read them over RPC.
func KamailioConfigReads(dir string, at runjson.CfgReadAt) ([]runjson.CfgRead, error) {
	var out []runjson.CfgRead
	for _, k := range kamailioCfg {
		if !k.fixup {
			return nil, fmt.Errorf("%s.%s is read over RPC", k.group, k.name)
		}
		c, err := configRead(dir, at, k)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", k.group, k.name, err)
		}
		out = append(out, c)
	}
	return out, nil
}

// configValue returns the value kamailio/g0.cfg in run directory dir sets
// for k, a core parameter or a modparam of its module, the last one
// counting, or k's default. Any other mention of k, one under #!ifdef or
// #!ifndef, another preprocessor directive (#! or !!), or a mention in
// g0-sets.cfg is an error: the value could be other than the one read.
func configValue(dir string, k kamailioVar) (string, error) {
	q := regexp.QuoteMeta(k.name)
	re := regexp.MustCompile(`^` + q + `[ \t]*=[ \t]*(-?[0-9]+)$`)
	if k.group != "core" {
		re = regexp.MustCompile(`^modparam\("` + regexp.QuoteMeta(k.group) + `",[ \t]*"` + q + `",[ \t]*(-?[0-9]+)\)$`)
	}
	v := k.def
	for _, name := range []string{"kamailio/g0.cfg", "kamailio/g0-sets.cfg"} {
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
			case m == nil || name != "kamailio/g0.cfg":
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
