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

package proc

import (
	"slices"
	"strings"
	"testing"
)

// Full-length container IDs; the first two start as on a kind cluster.
const (
	cidKind    = "a5fdd72b9048e6d74a95797443ca493919d1d587be9733b6f2a4e3eedb6da812"
	cidJournal = "742b3592a48fa3c691d3738604261ac10c0b1df0b979e7bd68c68cb4d522f92c"
	cidOther   = "f06eff461bfda3eb2016b7f7d7a0481153b8a0811f2349666305c54b8a2599e4"

	uidKind    = "2903d95c-ebb0-4598-b226-8969f22312ce"
	uidJournal = "4ea2d046-671b-4882-9035-d634c680a06f"
	uidOther   = "32296237-e15f-429d-8a46-3bffbe039a89"
)

func systemd(uid string) string { return strings.ReplaceAll(uid, "-", "_") }

// kindCgroup is a Pod's cgroup line on kind, with the systemd driver and
// cgroupRoot /kubelet, read from inside the driver's cgroup namespace.
func kindCgroup(uid string) string {
	return "0::/../../kubelet-kubepods-besteffort-pod" + systemd(uid) + ".slice/cri-containerd-" + cidKind + ".scope\n"
}

// cgroupForms are the lines PodUIDsInCgroup must read, with their Pod UID.
var cgroupForms = []struct{ line, uid string }{
	{kindCgroup(uidKind), uidKind},
	// The host's view of the same kind layout.
	{"0::/kubelet.slice/kubelet-kubepods.slice/kubelet-kubepods-besteffort.slice/kubelet-kubepods-besteffort-pod" + systemd(uidJournal) + ".slice/cri-containerd-" + cidJournal + ".scope\n", uidJournal},
	{"0::/kubepods.slice/kubepods-besteffort.slice/kubepods-besteffort-pod" + systemd(uidOther) + ".slice/cri-containerd-" + cidOther + ".scope\n", uidOther},
	{"0::/kubepods/besteffort/pod" + uidOther + "/" + cidOther + "\n", uidOther},
	{"0::/kubepods/pod" + uidOther + "/" + cidOther + "\n", uidOther},
}

func TestPodCgroupForms(t *testing.T) {
	for _, tc := range cgroupForms {
		if got := PodUIDsInCgroup(tc.line); !slices.Equal(got, []string{tc.uid}) {
			t.Errorf("%q: got %q, want %s", tc.line, got, tc.uid)
		}
		last := "0"
		if tc.uid[35] == '0' {
			last = "1"
		}
		oneOff := tc.uid[:35] + last
		if slices.Contains(PodUIDsInCgroup(tc.line), oneOff) {
			t.Errorf("%q matched %s", tc.line, oneOff)
		}
	}
	nested := "0::/kubepods/pod" + uidOther + "/pod" + uidKind + "/" + cidOther + "\n"
	if got := PodUIDsInCgroup(nested); !slices.Equal(got, []string{uidOther, uidKind}) {
		t.Errorf("%q: got %q", nested, got)
	}
	// cgroup v1 has a line for each controller.
	if got := PodUIDsInCgroup("5:cpu:/kubepods/pod" + uidOther + "\n4:pids:/kubepods/pod" + uidKind + "\n"); !slices.Equal(got, []string{uidOther, uidKind}) {
		t.Errorf("two lines: got %q", got)
	}
	for _, line := range []string{
		"pod" + uidOther,
		"0::/kubepods/pod" + uidOther + "0/" + cidOther,
		"0::/kubepods/pod" + uidOther[:35] + "g/" + cidOther,
		"0::/kubepods/pod" + uidOther[:35] + "./" + cidOther,
		"0::/kubepods.slice/kubepods-besteffort-pod" + systemd(uidOther) + "/cri-containerd-" + cidOther + ".scope",
		"0::/kubepods.slice/abc" + systemd(uidOther) + ".slice/cri-containerd-" + cidOther + ".scope",
		"0::/kubepods/pod" + uidOther + "-extra/" + cidOther,
		"0::/kubepods/" + uidOther + "/" + cidOther,
		"0::/kubepods/xpod" + uidOther + "/" + cidOther,
		"0::/kubepods/pod" + systemd(uidOther) + "/" + cidOther,
		"0::/kubepods/pod" + strings.ToUpper(uidOther) + "/" + cidOther,
		"0::/kubepods.slice/kubepods-besteffort-pod" + uidOther + ".slice/cri-containerd-" + cidOther + ".scope",
		"0::/kubepods.slice/kubepods-besteffort-pod" + systemd(uidOther) + ".slicex/cri-containerd-" + cidOther + ".scope",
		"0::/kubepods.slice/kubepods-besteffort-pod" + systemd(uidOther) + "x.slice/cri-containerd-" + cidOther + ".scope",
		"0::/user.slice/user-1000.slice/session-3.scope",
		"",
	} {
		if got := PodUIDsInCgroup(line); len(got) != 0 {
			t.Errorf("%q: got %q", line, got)
		}
	}
}
