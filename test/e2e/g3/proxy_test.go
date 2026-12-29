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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/e2e/g3/labfake"
	"github.com/thc1006/dra-voip/test/media/runjson"
)

// proxyMoved is dra-voip-node's event of block b1's move to a state.
func proxyMoved(from, to string) string {
	return `dravoip-event {"seq":1,"kind":"block-state","data":{"block":"b1","from":"` + from + `","to":"` + to + `"}}` + "\n"
}

// proxyFiles are the files of a run of PROXY whose node log is log.
func proxyFiles(log string) map[string]string {
	files := map[string]string{"block": "b1\n", "node-worker-a.log": log,
		"proxy.log": " 9(9) NOTICE: <script>: PROXY-RELAY method=INVITE ci=c1\n 9(9) NOTICE: <script>: PROXY-RELAY method=BYE ci=c1\n" +
			" 9(9) NOTICE: <script>: PROXY-RELAY method=INVITE ci=c2\n 9(9) NOTICE: <script>: PROXY-RELAY method=BYE ci=c2\n",
		"kamailio.log": " 2(3) WARNING: <script>: G4-UNDECLARED-INTERMEDIARY side=c src=udp:10.77.0.21:5060 ci=c1\n" +
			" 2(3) WARNING: <script>: G4-UNDECLARED-INTERMEDIARY side=c src=udp:10.77.0.21:5060 ci=c2\n",
		"blockquarantines.json": `{"items": [{"spec": {"node": "worker-a", "block": "b1", "reason": "CleaningDeadline"}}]}`}
	for call, id := range map[string]string{"caller-bye": "c1", "callee-bye": "c2"} {
		files[call+"/ua-a/steps.jsonl"] = `{"id": "call", "callID": "` + id + `"}` + "\n"
		files[call+"/ua-a/exit-status"], files[call+"/ua-b/exit-status"] = "0\n", "0\n"
	}
	return files
}

func TestProxy(t *testing.T) {
	taken := proxyMoved("", "Available") + proxyMoved("Available", "Allocated") + proxyMoved("Draining", "Cleaning")
	available := taken + proxyMoved("Cleaning", "Cooling") + proxyMoved("Cooling", "Available")
	quarantined := taken + proxyMoved("Cleaning", "Quarantined")
	for _, tc := range []struct {
		name, variant, log string
		file, old, text    string // a file with old replaced by text, or "" gone
		want               runjson.JudgmentResult
		reasons            int
	}{
		{name: "declared", variant: "declared", log: available, want: "holds"},
		{name: "declared, quarantined", variant: "declared", log: quarantined, want: "fail", reasons: 1},
		{name: "declared, quarantined, a UA failed", variant: "declared", log: quarantined, file: "callee-bye/ua-b/exit-status", old: "0", text: "1", want: "void", reasons: 1},
		{name: "declared, quarantined for another cause", variant: "declared", log: quarantined, file: "blockquarantines.json", old: "CleaningDeadline", text: "ForeignSocket", want: "void", reasons: 1},
		{name: "declared, no proxy log", variant: "declared", log: available, file: "proxy.log", want: "void", reasons: 3},
		{name: "undeclared", variant: "undeclared", log: quarantined, want: "holds"},
		{name: "undeclared, available", variant: "undeclared", log: available, want: "fail", reasons: 1},
		{name: "undeclared, available, one call beside the proxy", variant: "undeclared", log: available, file: "proxy.log", old: "BYE ci=c2", text: "ACK ci=c2", want: "fail", reasons: 2},
		{name: "undeclared, available, no proxy log", variant: "undeclared", log: available, file: "proxy.log", want: "void", reasons: 3},
		{name: "undeclared, a UA's steps gone", variant: "undeclared", log: quarantined, file: "caller-bye/ua-a/steps.jsonl", want: "void", reasons: 1},
		{name: "undeclared, quarantines gone", variant: "undeclared", log: quarantined, file: "blockquarantines.json", want: "void", reasons: 1},
		{name: "undeclared, another block's quarantine", variant: "undeclared", log: quarantined, file: "blockquarantines.json", old: "b1", text: "b2", want: "void", reasons: 1},
		{name: "undeclared, a quarantine on worker-b", variant: "undeclared", log: quarantined, file: "blockquarantines.json", old: "worker-a", text: "worker-b", want: "void", reasons: 1},
		{name: "undeclared, one call not marked", variant: "undeclared", log: quarantined, file: "kamailio.log", old: "side=c src=udp:10.77.0.21:5060 ci=c2", text: "side=e src=udp:10.77.0.21:5060 ci=c2", want: "void", reasons: 1},
		{name: "undeclared, no Kamailio log", variant: "undeclared", log: quarantined, file: "kamailio.log", want: "void", reasons: 1},
		{name: "still Cleaning", variant: "undeclared", log: taken, want: "fail", reasons: 1},
		{name: "declared, still Cleaning", variant: "declared", log: taken, want: "fail", reasons: 1},
		{name: "still Cleaning, a UA failed", variant: "undeclared", log: taken, file: "caller-bye/ua-b/exit-status", old: "0", text: "1", want: "void", reasons: 1},
		{name: "still Cleaning, no proxy log", variant: "declared", log: taken, file: "proxy.log", want: "void", reasons: 3},
		{name: "undeclared, available in a log that is cut later", variant: "undeclared", log: available + "x", want: "fail", reasons: 1},
		{name: "an empty log", variant: "declared", log: "", want: "void", reasons: 1},
		{name: "still Cleaning in a cut log", variant: "undeclared", log: taken + "x", want: "void", reasons: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, files := filepath.Join(t.TempDir(), tc.variant), map[string]string{}
			for name, text := range proxyFiles(tc.log) {
				if name == tc.file {
					if text = strings.Replace(text, tc.old, tc.text, 1); tc.text == "" {
						continue
					}
				}
				files[filepath.Join(dir, name)] = text
			}
			labfake.WriteFiles(t, files)
			obs, err := Proxy(dir)
			if err != nil || len(obs) != 1 || obs[0].Kind != "proxy-block-end" || obs[0].Result != tc.want || len(obs[0].Reasons) != tc.reasons {
				t.Errorf("Proxy() = %+v, %v; want proxy-block-end %s with %d reasons", obs, err, tc.want, tc.reasons)
			}
		})
	}
	for _, name := range []string{"block", "node-worker-a.log"} {
		dir, files := t.TempDir(), map[string]string{}
		for f, text := range proxyFiles(available) {
			files[filepath.Join(dir, f)] = text
		}
		labfake.WriteFiles(t, files)
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		if _, err := Proxy(dir); err == nil {
			t.Errorf("Proxy() without %s = nil error, want one", name)
		}
	}
}

// proxylab.sh puts ua-a behind the NAT, starts proxy.cfg on ua-1 in the
// image of cp's Kamailio, has ua-a and then ua-b end a call, and deletes
// relay-1's Pod after both. What it keeps is what Proxy reads.
func TestProxyLab(t *testing.T) {
	fake := t.TempDir()
	files := proxyFiles("")
	tree := map[string]string{}
	for name, text := range files {
		if dir, base := filepath.Split(name); dir != "" {
			tree[filepath.Join(fake, strings.Replace(filepath.Clean(dir), "/", "-", 1), base)] = text
		}
	}
	taken := proxyMoved("Draining", "Cleaning")
	env, calls := labfake.Lab(t, `case "$*" in
*"create -f -"*) cat >/dev/null ;;
*"pod relay-1 -o jsonpath"*) echo claim-1 ;;
*"resourceclaim -o json claim-1"*) echo '{"metadata": {"uid": "u1"}, "status": {"allocation": {"devices": {"results": [{"device": "b1"}]}}}}' ;;
*"get setauthorities"*) echo '{"items": [{"spec": {"claimUID": "u1", "candidate": true, "revision": 1}, "status": {"revision": 1, "readBack": "Matched"}}]}' ;;
*"get -n kamailio pod"*) echo '{"items": [{"spec": {"containers": [{"name": "executor", "image": "x"}, {"name": "kamailio", "image": "localhost/dra-voip/kamailio:6.1@sha256:1"}]}}]}' ;;
*"delete -n voip-ns1 pod/relay-1"*) touch `+fake+`/deleted ;;
*"get pod -n dra-voip-system"*) echo pod/node-a ;;
*"logs -n dra-voip-system pod/node-a"*) [ ! -e `+fake+`/deleted ] || printf '%s' '`+taken+proxyMoved("Cleaning", "Quarantined")+`' ;;
*"logs -n kamailio deploy/kamailio -c kamailio"*) cat `+fake+`/kamailio.log ;;
*"get blockquarantines"*) echo '`+files["blockquarantines.json"]+`' ;;
*) echo '{}' ;;
esac
`)
	bin := strings.TrimPrefix(strings.SplitN(env[0], string(os.PathListSeparator), 2)[0], "PATH=")
	state := strings.TrimPrefix(env[1], "LAB_STATE=")
	tree[filepath.Join(fake, "proxy.log")], tree[filepath.Join(fake, "kamailio.log")] = files["proxy.log"], files["kamailio.log"]
	tree[filepath.Join(bin, "sudo")] = "#!/bin/sh\nexec \"$@\"\n"
	// containerd keeps no name with both a tag and a digest.
	tree[filepath.Join(bin, "ctr")] = `#!/bin/sh
case "$*" in *:*@sha256:*) echo "ctr: image not found" >&2; exit 1 ;; esac
`
	tree[filepath.Join(bin, "ssh")] = `#!/bin/sh
for x; do [ "$x" = -- ] && break; h=$x; done
shift $(($# - 1))
echo "ssh $h $1" >>` + calls + `
case "$1" in
"sudo ctr "*) sh -c "$1" ;;
*" && cat >/tmp/"*) echo "script ${1#*>} $(cat)" >>` + calls + ` ;;
*"podman logs"*) cat ` + fake + `/proxy.log ;;
*"tar -C /tmp/"*) d=${1#*"tar -C /tmp/"}; tar -C "` + fake + `/${d%% *}" -c . ;;
*) cat >/dev/null ;;
esac
`
	tree[filepath.Join(bin, "scp")] = "#!/bin/sh\nshift $(($# - 2))\necho \"scp $*\" >>" + calls + "\n"
	tree[filepath.Join(state, "bin", "current", "labctl")] = "#!/bin/sh\necho \"labctl $*\" >>" + calls + "\n"
	labfake.WriteFiles(t, tree)
	out := filepath.Join(t.TempDir(), "undeclared")
	if err := os.Mkdir(out, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(filepath.Join("..", "..", "..", "test", "e2e", "g3", "proxylab.sh"), out)
	cmd.Env = append(os.Environ(), env...)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("proxylab.sh: %v\n%s", err, b)
	}
	b, _ := os.ReadFile(calls)
	const inside = "ssh dravoip@10.78.0.21 sudo ip netns exec dravoip-lab-uanat timeout 120 /tmp/sipua -ua ua-a -out /tmp/"
	if want := []string{"resourceclaim -o json claim-1", "labctl ua-nat-up", "ssh dravoip@10.78.0.10 sudo ctr -n k8s.io images tag --force localhost/dra-voip/kamailio@sha256:1 ",
		"proxy.cfg dravoip@10.78.0.21:/tmp/proxy.cfg", "ssh dravoip@10.78.0.21 sudo podman run -d --name dravoip-proxy",
		"bin/sipua dravoip@10.78.0.21:/tmp/sipua", inside + "caller-bye-ua-a",
		inside + "callee-bye-ua-a", "podman logs dravoip-proxy", "logs -n kamailio deploy/kamailio", "delete -n voip-ns1 pod/relay-1"}; !labfake.InOrder(string(b), want) {
		t.Errorf("proxylab.sh made calls\n%s\nwant %q in order", b, want)
	}
	const invite, bye = `{"id": "call", "action": "invite", "to": "sip:ua-b@10.77.0.22"}`, `{"id": "end", "action": "bye", "delay": "5s"}`
	for _, want := range []string{"script /tmp/caller-bye-ua-a.json [" + invite + ", " + bye + "]\n", "script /tmp/caller-bye-ua-b.json \n",
		"script /tmp/callee-bye-ua-a.json [" + invite + "]\n", `script /tmp/callee-bye-ua-b.json [{"id": "answer", "action": "answer"}, ` + bye + "]\n",
		"sudo  timeout 120 /tmp/sipua -ua ua-b -out /tmp/caller-bye-ua-b  -addr 10.77.0.22:5060",
		"-script /tmp/caller-bye-ua-a.json -addr 10.77.1.21:5060 -proxy 10.77.1.2:5060"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("proxylab.sh made calls\n%s\nwithout %q", b, want)
		}
	}
	if obs, err := Proxy(out); err != nil || len(obs) != 1 || obs[0].Result != "holds" {
		t.Errorf("Proxy() of proxylab.sh's run = %+v, %v; want holds", obs, err)
	}
}
