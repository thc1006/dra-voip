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

package sip

import (
	"bytes"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/judge"
)

func TestQueried(t *testing.T) {
	// RTPengine's tags of G0b's m01 call, as its reply to the delete gives them.
	reply, err := os.ReadFile(filepath.Join("testdata", "m13", "query.bencode"))
	if err != nil {
		t.Fatal(err)
	}
	ft, tt := "qcomynDy4VIVhBBRHUZunPjgcxO21G0K", "fzuDQG0L7aLHlL9nb5MLMq.M6tQ5gGha"
	var l judge.Legs
	l.RelayForCaller.RTP, l.RelayForCallee.RTP = netip.MustParseAddrPort("10.77.0.11:20046"), netip.MustParseAddrPort("10.77.0.11:20096")
	edit := func(old, new string) []byte { return bytes.Replace(reply, []byte(old), []byte(new), 1) }
	for _, c := range []struct {
		name  string
		reply []byte
		want  string
	}{
		{"the call", reply, ""},
		{"left sendonly", edit("4:send4:recve", "4:sende"), `a media has flags ["initialized" "send"], want send and recv`},
		{"left recvonly", edit("4:send4:recve", "4:recve"), `a media has flags ["initialized" "recv"], want send and recv`},
		{"another port", edit("i20096e", "i20098e"),
			"tag fzuDQG0L7aLHlL9nb5MLMq.M6tQ5gGha has the relay's addresses [10.77.0.11:20098 10.77.0.11:20097], want 10.77.0.11:20096"},
		{"another address", edit("10:10.77.0.11", "10:10.77.0.12"),
			"tag qcomynDy4VIVhBBRHUZunPjgcxO21G0K has the relay's addresses [10.77.0.12:20046 10.77.0.11:20047], want 10.77.0.11:20046"},
		{"no callee tag", edit("32:fzuDQG0L7aLHlL9nb5MLMq.M6tQ5gGhad", "32:fzuDQG0L7aLHlL9nb5MLMq.M6tQ5gGhXd"),
			"tag fzuDQG0L7aLHlL9nb5MLMq.M6tQ5gGha has the relay's addresses [], want 10.77.0.11:20096"},
		{"no reply", nil, "the query's reply: bencode cut short"},
	} {
		q, fails := queried(c.reply, ft, tt, l)
		if got := strings.Join(fails, "; "); got != c.want || (c.reply != nil && len(q.Medias) != 2) {
			t.Errorf("%s: got %q with %d medias, want %q with 2", c.name, got, len(q.Medias), c.want)
		}
	}
}

func TestAnswered(t *testing.T) {
	dir := t.TempDir()
	const lines = `{"at": "2026-12-19T04:00:12Z", "relay": "r", "callID": "c", "reply": "ZGU="}
{"at": "2026-12-19T04:00:14Z", "relay": "r", "callID": "c", "error": "exit 1"}
`
	if err := errors.Join(os.Mkdir(filepath.Join(dir, "queries"), 0o755), os.WriteFile(filepath.Join(dir, "queries", "queries.jsonl"), []byte(lines), 0o644)); err != nil {
		t.Fatal(err)
	}
	want := []Query{{Relay: "r", CallID: "c", Reply: []byte("de"), At: testTime.Add(12 * time.Second)}}
	if got, err := answered(dir); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("answered = %+v, %v; want %+v", got, err, want)
	}
}
