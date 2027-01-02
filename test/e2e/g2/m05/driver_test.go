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

package m05

import (
	"bytes"
	"errors"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/e2e/g2"
	"github.com/thc1006/dra-voip/test/e2e/g2/gatefault"
	"github.com/thc1006/dra-voip/test/media/sipua"
)

// driver runs script after sourcing m05.sh with the output directory
// out, and fails the test if it fails.
func driver(t *testing.T, out, script string) {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", `source "$1/test/e2e/g2/m05.sh" "$2"`+"\n"+script, "m05", repo, out)
	cmd.Env = append(os.Environ(), "GATEFAULT_VARIANT=planned")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("driver: %v\n%s", err, b)
	}
}

// The trigger log mark writes is the one steps reads.
func TestDriverMark(t *testing.T) {
	out, start := t.TempDir(), time.Now()
	driver(t, out, `for i in {1..8}; do mark trigger $i; mark action $i; done`)
	log, err := gatefault.ReadHold(filepath.Join(out, "trigger.log"))
	if err != nil {
		t.Fatal(err)
	}
	if s := steps(log); len(s) != scheduleSteps || s[0].trigger.Before(start) || s[0].trigger.After(time.Now()) {
		t.Errorf("steps = %v, want %d from now", s, scheduleSteps)
	}
}

// place gives sipcase the call's scripts and UAs, and each caller a
// Call-ID, c3 and c4 one that Kamailio offers to R first.
func TestDriverPlace(t *testing.T) {
	out := t.TempDir()
	driver(t, out, authorities+`name=net subnet=10.89.0.0/24 cp_ip=10.89.0.2
mkdir "$out/bin"
printf '#!/bin/sh\nfor a; do [ "$p" != -out ] || d=$a; p=$a; done\nprintf "%%s\\n" "$@" >"$d/args"\n' >"$out/bin/sipcase"
chmod +x "$out/bin/sipcase"
place c2 1 ua-c ua-d
place c3 1 ua-g ua-h
place c4 1 ua-i ua-j
[[ $(starts_at "$(call_id c3-1)" 2) == 1 && $(starts_at "$(call_id c4-1)" 2) == 1 ]]
wait`)
	for _, tc := range []struct {
		dir, want string
	}{
		{"c2-1", "-a\n" + out + "/c2-1/scripts/ua-a.json\n-b\n" + out + "/c2-1/scripts/ua-b.json\n-a-ua\nua-c\n-b-ua\nua-d\n"},
		{"c3-1", "-a\n" + out + "/c3-1/scripts/ua-a.json\n-b\n\n-a-ua\nua-g\n-b-ua\nua-h\n"},
	} {
		b, err := os.ReadFile(filepath.Join(out, tc.dir, "args"))
		if err != nil || !strings.Contains(string(b), tc.want) {
			t.Errorf("sipcase args of %s = %q, %v; want them to contain %q", tc.dir, b, err, tc.want)
		}
	}
	for _, tc := range []struct{ script, prefix string }{
		{"c2-1/scripts/ua-a.json", "m05c2-1-"}, {"c3-1/scripts/ua-a.json", "m05c3-1-"}, {"c4-1/scripts/ua-a.json", "m05c4-1-"}, {"c2-1/scripts/ua-b.json", ""},
	} {
		f, err := os.Open(filepath.Join(out, tc.script))
		if err != nil {
			t.Fatal(err)
		}
		s, err := sipua.ReadScript(f)
		_ = f.Close()
		if err != nil {
			t.Fatalf("%s: %v", tc.script, err)
		}
		if id := s[0].CallID; !strings.HasPrefix(id, tc.prefix) || (tc.prefix == "") != (id == "") {
			t.Errorf("%s: Call-ID %q, want one that starts %q", tc.script, id, tc.prefix)
		}
	}
}

// fire may follow place at once: sipcase fails if the triggers directory
// is there before it.
func TestDriverFire(t *testing.T) {
	out := t.TempDir()
	driver(t, out, `name=net subnet=10.89.0.0/24 cp_ip=10.89.0.2
mkdir "$out/bin"
printf '#!/bin/sh\nfor a; do [ "$p" != -out ] || d=$a; p=$a; done\nsleep 0.3\nmkdir "$d/triggers"\n' >"$out/bin/sipcase"
chmod +x "$out/bin/sipcase"
place n1 1 ua-e ua-f
fire n1-1 n1-invite
wait "$!"
[[ -e $out/n1-1/triggers/m05-n1-invite ]]`)
}

// The schedule places and fires the calls in the order of its steps, waits
// for the callers of c3 and c4 before c5's BYE and for the end of c5 before
// n1 takes its UAs, and logs the steps before the end of R.
func TestDriverSchedule(t *testing.T) {
	out := t.TempDir()
	driver(t, out, `log() { echo "$*" >>"$out/calls"; }
logged() { for _ in {1..300}; do grep -q "$1" "$out/calls" && return; command sleep 0.1; done; return 1; }
place() {
  log place "$@"
  mkdir -p "$out/$1-$2/scripts" "$out/$1-$2/$3/out"
  echo '[{"callid": "m05'"$1-$2"'-x"}]' >"$out/$1-$2/scripts/ua-a.json"
  case $1 in
  c3 | c4) (command sleep "0.${1#c}"; log up "$@"; : >"$out/$1-1/$3/out/steps.jsonl"; command sleep 30) & ;;
  n1) command sleep 30 & ;;
  c5) (logged 'after_td 3' || exit; command sleep 0.3; log end "$@") & ;;
  *) command sleep 0.1 & ;;
  esac
  placed[$1-$2]=$!
}
fire() { log fire "$@"; }
await() { [[ $3 != test ]] || until "${@:3}"; do command sleep 0.1; done; }
r2_add() { log r2_add; }
round_at() { echo 7; }
to_round() { log to_round "$@"; }
m10_drain() { log m10_drain; }
on_r() { [[ $1 == m05c3-1-x ]]; }
after_td() { log after_td "$1"; }
calls_up
c3_lands
r_drains
calls_after`)
	b, err := os.ReadFile(filepath.Join(out, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	want := `place c1 1 ua-a ua-b
place c2 1 ua-c ua-d
place c5 1 ua-e ua-f
fire c2-1 c2-invite
fire c5-1 c5-invite
r2_add
place c3 1 ua-g ua-h
place c4 1 ua-i ua-j
up c3 1 ua-g ua-h
up c4 1 ua-i ua-j
fire c5-1 c5-bye
to_round 7
fire c4-1 c4-invite
fire c3-1 c3-invite
m10_drain
after_td 3
end c5 1 ua-e ua-f
place n1 1 ua-e ua-f
fire n1-1 n1-invite
after_td 5
fire c2-1 c2-answer
fire c1-1 c1-hold
after_td 10
fire c1-1 c1-resume
after_td 15
fire c2-1 c2-bye
after_td 40
fire c1-1 c1-bye
`
	if string(b) != want {
		t.Errorf("driver calls:\n%s\nwant:\n%s", b, want)
	}
	log, err := gatefault.ReadHold(filepath.Join(out, "trigger.log"))
	if err != nil {
		t.Fatal(err)
	}
	if s := steps(log); len(s) != scheduleSteps-1 {
		t.Errorf("steps = %v, want %d", s, scheduleSteps-1)
	}
	if b, err := os.ReadFile(filepath.Join(out, "c3-call-id")); err != nil || string(b) != "m05c3-1-x\n" {
		t.Errorf("c3-call-id = %q, %v", b, err)
	}
}

// A run whose R ended late fails and says so in verdict.txt, also when the
// judge passes it. A run that the judge does not pass fails unless it is a
// control.
func TestDriverVerdict(t *testing.T) {
	for _, tc := range []struct{ name, vars, want string }{
		{"passes", "arm=1 late= judge=0", "rc 0\njudged\n"},
		{"R ended late", "arm=1 late=slow judge=0", "rc 1\nthe driver failed: slow\njudged\n"},
		{"not passed", "arm=1 late= judge=1", "rc 1\njudged\n"},
		{"a control not passed", "arm=0 late= judge=1", "rc 0\njudged\n"},
	} {
		out := t.TempDir()
		// "(verdict) || rc=$?" would turn errexit off in verdict.
		driver(t, out, tc.vars+`
go() { echo judged; return "$judge"; }
set +o errexit
(set -o errexit; verdict)
echo "rc $?" >"$out/rc"`)
		rc, rerr := os.ReadFile(filepath.Join(out, "rc"))
		v, verr := os.ReadFile(filepath.Join(out, "verdict.txt"))
		if err := errors.Join(rerr, verr); err != nil || string(rc)+string(v) != tc.want {
			t.Errorf("%s: %q, %v; want %q", tc.name, string(rc)+string(v), err, tc.want)
		}
	}
}

// gates and m05_files leave the files the judge reads in the forms it
// reads them.
func TestDriverFiles(t *testing.T) {
	out := t.TempDir()
	driver(t, out, `uid=u1 kamailio_was=""
kc() {
  case $* in
  "get setauthorities -o json") echo '{"items": [{"spec": {"claimUID": "u1", "member": "udp:10.89.0.3:2223"}},
    {"spec": {"claimUID": "u0", "member": "udp:10.89.0.3:2224"}}, {"spec": {"claimUID": "u2", "member": "udp:10.89.0.5:2223"}}]}' ;;
  "get pods "*) echo '{"items": []}' ;;
  *) echo "kamailio $*" ;;
  esac
}
claim() { echo '{"metadata": {"uid": "u2"}}'; }
relay_epoch() { echo '{"spec": {"claimUID": "u1"}}'; }
capture_stop() { :; }
late=
r_sh() { wc -l <"$out/relay-R.log"; command sleep 0.3; wc -l <"$out/relay-R.log"; echo "$1"; }
# It writes until m05_files stops it, or for over a minute.
(for _ in {1..6000}; do echo line; command sleep 0.01; done) >"$out/relay-R.log" &
log_pid=$!
until [[ -s "$out/relay-R.log" ]]; do command sleep 0.01; done
echo old >"$out/ng.journal"
mkdir "$out/c1-1"
echo '{}' >"$out/c1-1/topology.json"
echo '{"items": []}' >"$out/quarantines.json"
printf '%s\n' 'level=INFO msg=x' 'dravoip-event {"seq": 1}' >"$out/node.log"
gates
m05_files
cp "$out/ng.journal" "$out/ng.journal.read"
r_sh() { echo cut; return 1; }
late="R ended late"
m05_files
echo "$late" >"$out/late"`)
	var gates map[string]netip.AddrPort
	if err := g2.ReadJSON(out, "gates.json", &gates); err != nil || len(gates) != 2 ||
		gates["R"] != netip.MustParseAddrPort("10.89.0.3:2223") || gates["R2"] != netip.MustParseAddrPort("10.89.0.5:2223") {
		t.Errorf("gates.json = %v, %v; want R and R2 by their claims", gates, err)
	}
	b, err := os.ReadFile(filepath.Join(out, "ng.journal"))
	if f := strings.Fields(string(b)); err != nil || len(f) != 4 || f[0] == "0" || f[0] == "6000" || f[0] != f[1] || f[3] != "$d/ng.journal" {
		t.Errorf("ng.journal = %q, %v; want it read once R's log is no longer followed", b, err)
	}
	kept, err := os.ReadFile(filepath.Join(out, "ng.journal.read"))
	if err != nil || !bytes.Equal(b, kept) {
		t.Errorf("ng.journal = %q after a read that failed, %v; want %q kept", b, err, kept)
	}
	for name, want := range map[string]string{"late": "R ended late; ng.journal is an earlier copy, its last read failed\n", "node-events.jsonl": `{"seq": 1}` + "\n", "topology.json": "{}\n", "blockquarantines.json": `{"items": []}` + "\n",
		"relayepoch.json": `{"spec": {"claimUID": "u1"}}` + "\n", "kamailio.log": "kamailio logs -n kamailio deploy/kamailio -c kamailio\n"} {
		if b, err := os.ReadFile(filepath.Join(out, name)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
		}
	}
}

// The round is the one of the last block that went to Draining.
func TestRoundAt(t *testing.T) {
	out := t.TempDir()
	driver(t, out, `worker=w1
node_log() {
  [[ $* == "w1 --all-containers" ]] || return 1
  cat <<'EOF'
I1225 a line of the log
dravoip-event {"kind":"block-state","realtime":100,"data":{"block":"b1","to":"Draining"}}
dravoip-event {"kind":"block-state","realtime":200,"data":{"block":"b1","to":"Draining"}}
dravoip-event {"kind":"block-state","realtime":300,"data":{"block":"b1","to":"Cleaning"}}
dravoip-event {"kind":"epoch-status","realtime":400,"data":{"to":"Draining"}}
EOF
}
[[ $(round_at) == 200 ]]
node_log() { echo 'dravoip-event {"kind":"epoch-status","realtime":400,"data":{"to":"Draining"}}'; }
got=$(round_at 2>&1) && exit 1
[[ $got == *"dra-voip-node on w1 logged no block that went to Draining" ]]`)
}

// to_round sleeps to 0.8 s after a round of every 5 s, and not from 0.8 to
// 1.3 s after one.
func TestToRound(t *testing.T) {
	for _, tc := range []struct{ now, sleep string }{
		{"10000000000", "0.800000000"},
		{"10250000000", "0.550000000"},
		{"10800000000", "0.000000000"},
		{"11200000000", ""},
		{"11400000000", "4.400000000"},
		{"14999999999", "0.800000001"},
		{"70250000000", "0.550000000"},
	} {
		out := t.TempDir()
		driver(t, out, `date() { echo `+tc.now+`; }
sleep() { echo "$1" >"$out/slept"; }
to_round 10000000000`)
		b, err := os.ReadFile(filepath.Join(out, "slept"))
		if got := strings.TrimSpace(string(b)); got != tc.sleep || tc.sleep != "" && err != nil {
			t.Errorf("at %s: slept %q, %v; want %q", tc.now, got, err, tc.sleep)
		}
	}
}

// An end of R that does not come still gets step 8 its two lines, and late
// names it.
func TestDriverREnds(t *testing.T) {
	for _, tc := range []struct{ name, stubs, late string }{
		{"both came", "relay_ended() { :; }; freed() { :; }", ""},
		{"no Ended", "relay_ended() { false; }; freed() { :; }", "no Ended RelayEpoch of relay-3 within 300 s"},
		{"neither came", "relay_ended() { false; }; freed() { false; }", "no Ended RelayEpoch of relay-3 within 300 s"},
		{"no Available", "relay_ended() { :; }; freed() { false; }", "no Available block of relay-3 again within 120 s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			driver(t, out, tc.stubs+`
try_await() { echo "$1 $2 $3" >>"$out/calls"; "${@:2}"; }
uid=u1 r_pod=relay-3 worker=w1 late=
echo b1 >"$out/r-block"
r_ends
echo "$late" >"$out/late"`)
			late, err := os.ReadFile(filepath.Join(out, "late"))
			if err != nil || strings.TrimSpace(string(late)) != tc.late {
				t.Errorf("late = %q, %v; want %q", late, err, tc.late)
			}
			b, err := os.ReadFile(filepath.Join(out, "trigger.log"))
			if f := strings.Fields(string(b)); err != nil || len(f) != 6 || f[1]+f[2] != "trigger8" || f[4]+f[5] != "action8" {
				t.Errorf("trigger.log = %q, %v; want trigger 8 and action 8", b, err)
			}
			want := "300 relay_ended u1\n120 freed w1\n"
			if b, err := os.ReadFile(filepath.Join(out, "calls")); err != nil || string(b) != want {
				t.Errorf("waits = %q, %v; want %q", b, err, want)
			}
		})
	}
}

// A drain by SIGTERM waits for no round.
func TestSigtermNoRound(t *testing.T) {
	driver(t, t.TempDir(), `GATEFAULT_VARIANT=sigterm
await() { :; }
fire() { :; }
call_id() { echo x; }
on_r() { :; }
to_round() { echo "to_round $*"; exit 1; }
c3_lands`)
}

// kamailio.log.whole says when the read of a whole log began. A log of
// another run of the container, or one kubectl did not end, has none.
func TestKamailioLog(t *testing.T) {
	for _, tc := range []struct {
		name, set string
		whole     bool
	}{
		{"the same container", "", true},
		{"kubectl logs fails", "logs=1", false},
		{"the container restarted", "restarts=3", false},
		{"another Pod", "pod=p2", false},
		{"the Pod not read", "get=1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, start := t.TempDir(), time.Now()
			driver(t, out, `pod=p1 restarts=2 logs=0 get=0
kc() {
  [[ $1 != logs ]] || { echo G2-READY; return "$logs"; }
  [[ $get == 0 ]] || return 1
  echo '{"items": [{"metadata": {"uid": "'"$pod"'"}, "status": {"containerStatuses": [
    {"name": "executor", "restartCount": 9}, {"name": "kamailio", "restartCount": '"$restarts"'}]}}]}'
}
kamailio_was=$(kamailio_run) late=
echo old >"$out/kamailio.log.whole"
`+tc.set+`
kamailio_log
echo "$late" >"$out/late"`)
			if b, err := os.ReadFile(filepath.Join(out, "late")); err != nil || (string(b) == "\n") != tc.whole {
				t.Errorf("late = %q, %v", b, err)
			}
			if b, err := os.ReadFile(filepath.Join(out, "kamailio.log")); err != nil || string(b) != "G2-READY\n" {
				t.Errorf("kamailio.log = %q, %v", b, err)
			}
			b, err := os.ReadFile(filepath.Join(out, "kamailio.log.whole"))
			if !tc.whole {
				if !errors.Is(err, os.ErrNotExist) {
					t.Errorf("kamailio.log.whole = %q, %v; want none", b, err)
				}
				return
			}
			if at, perr := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(b))); err != nil || perr != nil || at.Before(start) || at.After(time.Now()) {
				t.Errorf("kamailio.log.whole = %q, %v, %v; want the time of the read", b, err, perr)
			}
		})
	}
}

// A run whose c3 does not land on R skips the rest of the schedule, and
// late says why.
func TestDriverC3NotOnR(t *testing.T) {
	out := t.TempDir()
	driver(t, out, `GATEFAULT_VARIANT=sigterm late=
step() { :; }
sleep() { :; }
await() { :; }
fire() { echo "fire $*" >>"$out/calls"; }
call_id() { echo x; }
on_r() { false; }
r_drains() { echo r_drains >>"$out/calls"; }
calls_after() { echo calls_after >>"$out/calls"; }
r_ends() { echo r_ends >>"$out/calls"; }
steps_5_on
echo "$late" >"$out/late"`)
	if b, err := os.ReadFile(filepath.Join(out, "calls")); err != nil || string(b) != "fire c4-1 c4-invite\nfire c3-1 c3-invite\n" {
		t.Errorf("driver calls = %q, %v; want the INVITEs of c4 and c3 only", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "late")); err != nil || string(b) != "c3 did not land on R\n" {
		t.Errorf("late = %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(out, "c3-call-id")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("c3-call-id is there, %v", err)
	}
}

// authorities is a kc whose Kamailio has relay-2's set 7 and R's 12 as
// candidates, and one more that is none.
const authorities = `uid=r
kc() {
  [[ $* == "get setauthorities -o json" ]] || return 1
  echo '{"items": [{"spec": {"setID": 12, "claimUID": "r", "candidate": true}}, {"spec": {"setID": 3, "claimUID": "old"}},
    {"spec": {"setID": 7, "claimUID": "r2", "candidate": true}}]}'
}
`

// The wanted places are core_hash of Kamailio 6.1.6 with 1024 slots.
func TestDriverStartsAt(t *testing.T) {
	driver(t, t.TempDir(), `while read -r id want; do
  got=$(starts_at "$id" 1024)
  [[ $got == "$want" && $(starts_at "$id" 2) == $((want % 2)) ]] || { echo "$id: $got, want $want"; exit 1; }
done <<'EOF'
a 109
ab 350
abc 834
abcd 24
m05c3-1-1766999999123456789 123
m05c4-1-1766999999123456780 878
m05c3-1-17669999991234567 418
zz(~}|{ 154
EOF`)
}

// R's set is the second of two, so r_first wants a Call-ID that starts
// there. Without R among the candidates it fails.
func TestDriverRFirst(t *testing.T) {
	driver(t, t.TempDir(), authorities+`for _ in {1..5}; do
  id=$(r_first m05c3-1-)
  [[ $id == m05c3-1-[0-9]* && $(starts_at "$id" 2) == 1 ]] || { echo "Call-ID $id"; exit 1; }
done
uid=other
if id=$(r_first m05c3-1-) || [[ -n $id ]]; then echo "Call-ID $id without R"; exit 1; fi`)
}
