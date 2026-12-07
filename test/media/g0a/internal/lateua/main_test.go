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

package main

import (
	"net"
	"strings"
	"sync"
	"testing"
)

func TestLateAnswer(t *testing.T) {
	listen := func() *net.UDPConn {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	a, b := listen(), listen()
	var log, calleeLog strings.Builder
	var wg sync.WaitGroup
	var calleeErr error
	wg.Go(func() { calleeErr = callee(b, &calleeLog) })
	// With no proxy in between, the callee is the caller's proxy.
	err := caller(a, b.LocalAddr().(*net.UDPAddr), "sip:ua-b@127.0.0.1", "ua-a", &log)
	wg.Wait()
	if err != nil || calleeErr != nil {
		t.Fatalf("caller %v, callee %v\ncaller log:\n%s\ncallee log:\n%s", err, calleeErr, log.String(), calleeLog.String())
	}
	// The callee's 2xx again, after its 200 for the BYE.
	if !strings.Contains(log.String(), "after the BYE: SIP/2.0 200 OK (1 INVITE)") {
		t.Errorf("the caller saw no late 2xx:\n%s", log.String())
	}
	if n := strings.Count(calleeLog.String(), " send SIP/2.0 200 OK (1 INVITE)"); n != 2 {
		t.Errorf("the callee sent its 2xx %d times, want 2:\n%s", n, calleeLog.String())
	}
}
