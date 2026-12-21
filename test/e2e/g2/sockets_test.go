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

package g2

import (
	"reflect"
	"testing"
)

func TestParseSockets(t *testing.T) {
	text := `udp   UNCONN 0 0 10.77.0.31:25003 0.0.0.0:* users:(("voip-relay",pid=41,fd=7))
udp   ESTAB  0 0 10.77.0.31:30002 192.0.2.1:30000 users:(("rtpengine",pid=42,fd=20))
tcp   LISTEN 0 5 127.0.0.1:26003 0.0.0.0:* users:(("rtpengine",pid=42,fd=9),("rtpengine",pid=43,fd=9))
tcp   ESTAB  0 0 127.0.0.1:40122 127.0.0.1:26003 users:(("voip-relay",pid=41,fd=8))
tcp   UNCONN 0 0 127.0.0.1:26005 0.0.0.0:* users:(("perl",pid=9,fd=3))
raw   UNCONN 0 0 *:58 *:*
u_str LISTEN 0 4096 /run/voip-relay/ready.sock 5501 * 0 users:(("voip-relay",pid=41,fd=6))
u_dgr UNCONN 0 0 * 5502 * 0
`
	got, err := parseSockets(text)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		s       Socket
		host    string
		port    int
		listens bool
	}{
		{Socket{"udp", "UNCONN", "10.77.0.31:25003", "0.0.0.0:*", []Process{{PID: 41, Comm: "voip-relay"}}}, "10.77.0.31", 25003, true},
		{Socket{"udp", "ESTAB", "10.77.0.31:30002", "192.0.2.1:30000", []Process{{PID: 42, Comm: "rtpengine"}}}, "10.77.0.31", 30002, false},
		{Socket{"tcp", "LISTEN", "127.0.0.1:26003", "0.0.0.0:*", []Process{{PID: 42, Comm: "rtpengine"}, {PID: 43, Comm: "rtpengine"}}}, "127.0.0.1", 26003, true},
		{Socket{"tcp", "ESTAB", "127.0.0.1:40122", "127.0.0.1:26003", []Process{{PID: 41, Comm: "voip-relay"}}}, "127.0.0.1", 40122, false},
		{Socket{"tcp", "UNCONN", "127.0.0.1:26005", "0.0.0.0:*", []Process{{PID: 9, Comm: "perl"}}}, "127.0.0.1", 26005, false},
		{Socket{"raw", "UNCONN", "*:58", "*:*", nil}, "*", 58, true},
		{Socket{"u_str", "LISTEN", "/run/voip-relay/ready.sock", "*", []Process{{PID: 41, Comm: "voip-relay"}}}, "/run/voip-relay/ready.sock", -1, true},
		{Socket{"u_dgr", "UNCONN", "*", "*", nil}, "*", -1, false},
	}
	if len(got) != len(want) {
		t.Fatalf("parsed %d sockets, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if !reflect.DeepEqual(got[i], w.s) {
			t.Errorf("line %d: got %+v, want %+v", i+1, got[i], w.s)
		}
		if host, port := got[i].hostPort(got[i].Local); host != w.host || port != w.port {
			t.Errorf("line %d: hostPort %q %d, want %q %d", i+1, host, port, w.host, w.port)
		}
		if l := got[i].listens(); l != w.listens {
			t.Errorf("line %d: listens %v, want %v", i+1, l, w.listens)
		}
	}
}

func TestParseSocketsShortLine(t *testing.T) {
	for _, l := range []string{"udp UNCONN 0 0 10.77.0.31:25003\n", "u_str LISTEN 0 4096 /run/a.sock 5501 *\n"} {
		if _, err := parseSockets(l); err == nil {
			t.Errorf("parseSockets(%q) has no error", l)
		}
	}
}
