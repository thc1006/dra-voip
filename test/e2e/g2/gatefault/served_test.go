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

package gatefault

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/thc1006/dra-voip/internal/journal"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// labCall is a lab run of one call, c1: R, relay 0, has set 11 and failed
// its offer, and relay 1, with set 12, took the call.
type labCall struct {
	epochs       []v1alpha1.RelayEpoch
	blocks       []v1alpha1.BlockEntry
	journals     [][]journal.Record
	caller, sent int // the ports of the SDP the caller and the callee got, or 0 for no audio
	hit          string
}

func passed() labCall {
	c := labCall{caller: 1200, sent: 1202, hit: "c1"}
	for i := range 2 {
		set := int32(11 + i)
		c.epochs = append(c.epochs, v1alpha1.RelayEpoch{Spec: v1alpha1.RelayEpochSpec{Node: "worker-a", Block: fmt.Sprintf("b%d", i),
			ClaimUID: fmt.Sprintf("u%d", i), Epoch: fmt.Sprintf("e%d", i), SetID: set}})
		c.blocks = append(c.blocks, v1alpha1.BlockEntry{Name: fmt.Sprintf("b%d", i), AdvertisedIP: "10.89.0.3", KamailioSetID: set,
			MediaFirst: int64(1100 + 100*i), MediaLast: int64(1199 + 100*i)})
	}
	c.journals = [][]journal.Record{
		{{Kind: journal.Request, ID: "h-2-11-o", CallID: "c1"}, {Kind: journal.Unknown, ID: "h-2-11-o", CallID: "c1"}},
		answered("12", "c1"),
	}
	return c
}

// answered are the records of an offer of call that the relay of set
// answered ok.
func answered(set, call string) []journal.Record {
	id := "h-2-" + set + "-o"
	return []journal.Record{{Kind: journal.Request, ID: id, CallID: call}, {Kind: journal.Reply, ID: id, CallID: call, Result: "ok"}}
}

func init() { journalSize = 1 << 14 }

// write leaves c in dir as gatefault-lab.sh and g2_record do.
func (c labCall) write(t *testing.T, dir string) {
	t.Helper()
	file := func(name string, b []byte) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, v := range map[string]any{
		"record/g2/relayepochs.json": v1alpha1.RelayEpochList{Items: c.epochs},
		"endpointownerships.json":    v1alpha1.EndpointOwnershipList{Items: []v1alpha1.EndpointOwnership{{Spec: v1alpha1.EndpointOwnershipSpec{Blocks: c.blocks}}}},
	} {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		file(name, b)
	}
	file("x-call-id", []byte(c.hit+"\n"))
	file("r-epoch", []byte("e0\n"))
	quit := fmt.Sprintf("12:00:09.000 %22s  .PJSUA destroyed...\n", "pjsua_core.c")
	sip := func(dir, start string, port int) string {
		body := "v=0\r\no=- 1 1 IN IP4 10.89.0.3\r\ns=-\r\nt=0 0\r\n"
		if port > 0 {
			body += fmt.Sprintf("m=audio %d RTP/AVP 0\r\nc=IN IP4 10.89.0.3\r\n", port)
		}
		return fmt.Sprintf("12:00:01.000 %22s  %s 400 bytes msg:\n%s\r\nCall-ID: c1\r\nCSeq: 2 INVITE\r\nContent-Length: %d\r\n\r\n%s\n--end msg--\n",
			"pjsua_core.c", dir, start, len(body), body)
	}
	invite := "INVITE sip:ua-b@10.89.0.222 SIP/2.0"
	file("x-1/ua-a/out/pjsua.log", []byte(sip("TX", invite, 4000)+sip("RX", "SIP/2.0 200 OK", c.caller)+quit))
	file("x-1/ua-b/out/pjsua.log", []byte(sip("RX", invite, c.sent)+quit))
	for i, rs := range c.journals {
		writeJournal(t, filepath.Join(dir, "record", "g2", fmt.Sprintf("journal-worker-a-u%d.ng.journal", i)), journalSize, rs...)
	}
}

// Without the whole of a journal, the relays that could be read are left.
func TestReadServed(t *testing.T) {
	dir := t.TempDir()
	passed().write(t, dir)
	relays, blocks, err := readServed(dir)
	if err != nil || len(relays) != 2 || len(blocks) != 2 || !relays[0].whole || !relays[1].whole {
		t.Fatalf("readServed() = %+v, %+v, %v; want 2 whole relays and 2 blocks", relays, blocks, err)
	}
	if err := os.Truncate(filepath.Join(dir, "record/g2/journal-worker-a-u0.ng.journal"), journalSize-1); err != nil {
		t.Fatal(err)
	}
	if relays, _, err = readServed(dir); err == nil || len(relays) != 2 || relays[0].whole || !relays[1].whole {
		t.Errorf("readServed() with a cut journal = %+v, %v; want an error and the other relay whole", relays, err)
	}
}
