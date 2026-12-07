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

package clock

import (
	"bytes"
	"fmt"
	"io"
	"strings"
)

// StepHappened reports whether rec shows a clock set on either side, or
// cannot rule one out, and why. The step counts are flags: any change counts,
// and so does a missing final count, a changed VM program or a gap. The
// host's count starts at 0, since probe arms its timer; the VM's need not,
// since chronyd can step the VM's clock at boot.
func StepHappened(rec Record) (bool, string) {
	var host, vm first[int64]
	var id first[Identity]
	host.see(0)
	for _, p := range rec.Probes {
		host.see(p.StepsHost)
		if !p.Lost {
			vm.see(p.StepsVM)
			id.see(p.VM)
		}
	}
	var why []string
	switch f := rec.Final; {
	case f == nil:
		why = append(why, "no final line")
	case f.Missing:
		host.see(f.StepsHost)
		why = append(why, "no final count from the vm")
	default:
		host.see(f.StepsHost)
		vm.see(f.StepsVM)
		id.see(f.VM)
	}
	if host.differs {
		why = append(why, fmt.Sprintf("host steps %d to %d", host.v, host.changed))
	}
	if vm.differs {
		why = append(why, fmt.Sprintf("vm steps %d to %d", vm.v, vm.changed))
	}
	if id.differs {
		why = append(why, fmt.Sprintf("vm program %s to %s", id.v, id.changed))
	}
	if rec.Gaps > 0 {
		why = append(why, fmt.Sprintf("missing probe sequence numbers: %d", rec.Gaps))
	}
	return len(why) > 0, strings.Join(why, "; ")
}

func (id Identity) String() string {
	return fmt.Sprintf("boot %s pid %d start %d", id.BootID, id.PID, id.Start)
}

// first keeps the first value it sees and the first one that differs.
type first[T comparable] struct {
	v, changed    T
	seen, differs bool
}

func (f *first[T]) see(v T) {
	switch {
	case !f.seen:
		f.v, f.seen = v, true
	case !f.differs && v != f.v:
		f.changed, f.differs = v, true
	}
}

// Stepped reports whether a line of a chronyd log says that chronyd stepped
// the system clock or saw it jump, in the messages of chrony 4.6.
func Stepped(chronydLog io.Reader) (bool, error) {
	b, err := io.ReadAll(chronydLog)
	if err != nil {
		return false, err
	}
	for l := range bytes.Lines(b) {
		has := func(s string) bool { return bytes.Contains(l, []byte(s)) }
		if has("System clock was stepped") || has("System time set from RTC") || has(" time jump detected!") ||
			// initstepslew and chronyd -q say step or slew in one message.
			((has("System's initial offset") || has("System clock wrong by")) && has("(step)")) {
			return true, nil
		}
	}
	return false, nil
}
