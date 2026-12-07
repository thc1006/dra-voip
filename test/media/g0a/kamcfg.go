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
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/thc1006/dra-voip/test/media/runjson"
)

// ctlSocket is where g0.cfg has Kamailio's ctl module listen.
const ctlSocket = "unix:/tmp/kamailio_ctl"

// kamailioCfg are the settings that may change at run time and are read
// back at the start and end of a call, as group and name.
var kamailioCfg = [][2]string{{"core", "use_dns_failover"}, {"tm", "cancel_b_method"}}

var number = regexp.MustCompile(`^-?[0-9]+$`)

// readKamailioCfg reads kamailioCfg back from the running Kamailio. A read
// that fails is a problem of the run, which goes on.
func (r *runner) readKamailioCfg(ctx context.Context, at runjson.CfgReadAt) {
	name := containerName(r.t, "kamailio")
	for _, k := range kamailioCfg {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := r.rt.ExecOutput(ctx, name, "kamcmd", "-s", ctlSocket, "cfg.get", k[0], k[1])
		cancel()
		v := strings.TrimSpace(string(out))
		if err == nil && !number.MatchString(v) {
			err = fmt.Errorf("not a number: %q", v)
		}
		if err != nil {
			r.problem(fmt.Sprintf("kamcmd cfg.get %s %s at the %s: %v", k[0], k[1], at, err))
			continue
		}
		r.rec.Setup.CfgReads = append(r.rec.Setup.CfgReads, runjson.CfgRead{At: at, Group: k[0], Name: k[1], Value: v})
	}
}

// pingDefaults are the rtpengine module's ping parameters in Kamailio
// 6.1.6 when the config sets none (src/modules/rtpengine/rtpengine.c
// L426 to L427). G0 has no controller to take pings over, so g0.cfg sets
// none.
var pingDefaults = map[string]string{"ping_interval": "60", "ping_mode": "1"}

var pingParam = regexp.MustCompile(`(?m)^[ \t]*modparam\("rtpengine",[ \t]*"(ping_interval|ping_mode)",[ \t]*(-?[0-9]+)\)`)

// modparams returns the effective rtpengine ping parameters of the Kamailio
// config file cfg; the last setting of one counts.
func modparams(cfg string) (map[string]string, error) {
	b, err := os.ReadFile(cfg)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for k, v := range pingDefaults {
		m["rtpengine."+k] = v
	}
	for _, s := range pingParam.FindAllSubmatch(b, -1) {
		m["rtpengine."+string(s[1])] = string(s[2])
	}
	return m, nil
}
