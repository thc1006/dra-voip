//go:build g0a && linux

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

package kamailiocfg_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/config/kamailio"
	"github.com/thc1006/dra-voip/internal/executor"
	"github.com/thc1006/dra-voip/test/media/g0a"
)

// The executor brings a changed UA list to a running Kamailio: a UA added
// to it can call, a list with a malformed line changes nothing, and a UA
// taken off it gets 403 while the call it has goes on to its end.
func TestG2UAListReload(t *testing.T) {
	m := newNGModel(t)
	caller, callee := newUA(t, "", ""), newRawUA(t)
	k := startCfg(t, kamailio.G2, listLine(callee.addr), m.sock(1))
	sas := authorities{endSet(1, m, "claim-1", testEpoch)}
	sas[0].Spec.Candidate = true
	var events []string
	record := func(_ context.Context, reason, _ string) error {
		events = append(events, reason)
		return nil
	}
	e := k.executor(executor.Kube{SetAuthorities: sas, RelayEpochs: registrable(sas...), EndpointOwnerships: owned("127.0.0.1", sas), Warn: record, Note: record})
	dir := k.spec.Mounts[3].Host
	e.UAList = filepath.Join(dir, "ua.list")
	// reload writes list as a new file, as the kubelet does, and reloads it
	// until the executor creates the Event want.
	reload := func(list, want string) {
		t.Helper()
		next := filepath.Join(dir, "next")
		if err := os.WriteFile(next, []byte(list), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(next, e.UAList); err != nil {
			t.Fatal(err)
		}
		events = nil
		var err error
		if !eventually(func() bool { err = e.ReloadUAs(t.Context()); return len(events) > 0 }) || events[0] != want {
			t.Fatalf("reload of %q: %v, events %q, want %s", list, err, events, want)
		}
	}
	refused := func(id string) {
		t.Helper()
		caller.send(k, inviteRequest(caller.addr, id, "callee@"+callee.addr, offer))
		if err := g0a.WaitLog(t.Context(), k.rt, k.name, "G2-FORBIDDEN src=udp:"+caller.addr+" ci="+id, 10*time.Second); err != nil {
			t.Fatal(err)
		}
		caller.next(t, "SIP/2.0 403")
	}

	refused("not-listed")
	reload(listLine(callee.addr)+listLine(caller.addr), "UAListLoaded")
	answered(t, k, "listed", caller, callee)
	reload("1\n", "UAListNotLoaded")
	answered(t, k, "still-listed", caller, callee)
	reload(listLine(callee.addr), "UAListLoaded")
	refused("removed")
	for _, id := range []string{"listed", "still-listed"} {
		k.kamcmd("dlg.terminate_dlg", "s:"+id, "s:f-"+id, "s:callee")
		callee.reply(callee.next(t, "BYE "), "200 OK", "")
		k.settled(id)
	}
}
