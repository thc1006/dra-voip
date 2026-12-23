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

package g0b

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// ChronySource is the source of the chrony samples, a diagnostic that no
// judgment reads.
const ChronySource = "chrony"

// chronyScript writes chronyc -c tracking, sources and sourcestats every
// second, each line after the CLOCK_REALTIME ns of the round, and a line
// of "error" when chronyc fails.
const chronyScript = `mkdir -p "$1" && cd "$1" && while :; do
  t=$(date +%s%N)
  for k in tracking sources sourcestats; do
    if o=$(chronyc -c "$k" 2>/dev/null); then printf '%s\n' "$o" | sed "s/^/$t /"; else echo "$t error"; fi >> "chrony-$k.txt"
  done
  sleep 1
done`

// maskSource hides the reference ID and name of a tracking line: the
// lab host's are its upstream server, which evidence must not name.
func maskSource(line string) string {
	if f := strings.Split(line, ","); len(f) == 14 {
		f[0], f[1] = "<refid>", "<source>"
		return strings.Join(f, ",")
	}
	// A line of another shape may name the server anywhere.
	return "<unparsed>"
}

// chronyMonitors sample chrony every second while a run goes on: tracking
// on the lab host in g0run, its source masked, and tracking, sources and sourcestats on each
// VM the run probes, in a unit.
func chronyMonitors(d Deps, rc RunContext) []watch {
	ws := []watch{&hostSampler{d: d, file: filepath.Join(rc.Dir, "lab", "chrony-tracking-"+lab.HostRole+".txt"),
		rec: MonitorRecord{Source: ChronySource, Host: lab.HostRole, File: "lab/chrony-tracking-" + lab.HostRole + ".txt"},
		read: func(ctx context.Context) (string, error) {
			out, err := d.host(ctx, "chronyc", "-c", "tracking")
			return maskSource(strings.TrimSpace(string(out))), err
		}}}
	for _, vm := range rc.Sets.Probe {
		ws = append(ws, newVMUnit(d, rc, vm, "chrony", chronyScript, []string{ChronySource, ChronySource, ChronySource},
			[]string{"chrony-tracking.txt", "chrony-sources.txt", "chrony-sourcestats.txt"}))
	}
	return ws
}
