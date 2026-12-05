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

package g0a

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
)

func TestWaitLog(t *testing.T) {
	n := 0
	f := newFake(t).on("logs dravoip-x", func([]string) (string, string, error) {
		n++
		if n < 3 {
			return "", "starting\n", nil
		}
		return "", "starting\nStartup complete\n", nil
	})
	if err := waitLog(t.Context(), f.runtime(), "dravoip-x", "Startup complete", 5*time.Second); err != nil || n != 3 {
		t.Errorf("waitLog = %v after %d reads", err, n)
	}

	var log strings.Builder
	for i := range 30 {
		fmt.Fprintf(&log, "line %d\n", i)
	}
	f = newFake(t).on("logs dravoip-x", fixed(log.String(), nil))
	err := waitLog(t.Context(), f.runtime(), "dravoip-x", "Startup complete", 500*time.Millisecond)
	wantErr(t, err, "Startup complete", "line 10\n", "line 29")
	if strings.Contains(err.Error(), "line 9\n") {
		t.Errorf("error has more than the last 20 lines:\n%v", err)
	}
}

func TestWaitUA(t *testing.T) {
	grep := "exec dravoip-g0a-ua-a grep -qF >>>  /run/pjsua/stdout.log"
	alive := `exec dravoip-g0a-ua-a sh -c kill -0 "$(cat /run/pjsua/pjsua.pid)"`
	f := newFake(t).on(grep, fixed("", nil)).on(alive, fixed("", exit(1)))
	wantErr(t, waitUA(t.Context(), f.runtime(), "dravoip-g0a-ua-a", time.Second), "pjsua is not running")

	f = newFake(t).on(grep, fixed("", nil)).on(alive, fixed("", nil))
	if err := waitUA(t.Context(), f.runtime(), "dravoip-g0a-ua-a", time.Second); err != nil {
		t.Error(err)
	}

	// The last podman error says why, here a UA that died at startup.
	f = newFake(t).on(grep, fixed("", &containers.ExitError{Code: 125, Stderr: "container state improper"}))
	wantErr(t, waitUA(t.Context(), f.runtime(), "dravoip-g0a-ua-a", 500*time.Millisecond), "menu prompt", "container state improper")
}

func TestQuitUA(t *testing.T) {
	q := `exec dravoip-g0a-ua-a sh -c printf "q\n" > /run/pjsua/stdin`
	f := newFake(t).on(q, fixed("", errors.New("no fifo")))
	if _, err := quitUA(t.Context(), f.runtime(), "dravoip-g0a-ua-a"); err == nil {
		t.Error("quitUA ignored a failed q")
	}
	if len(f.calls()) != 1 {
		t.Errorf("calls %q, want only the q", f.calls())
	}

	f = newFake(t).on(q, fixed("", nil)).on("wait dravoip-g0a-ua-a", fixed("0\n", nil))
	if code, err := quitUA(t.Context(), f.runtime(), "dravoip-g0a-ua-a"); err != nil || code != 0 {
		t.Errorf("quitUA = %d, %v", code, err)
	}

	// A UA that does not exit: podman wait is killed and says only that.
	quitWait = 100 * time.Millisecond
	t.Cleanup(func() { quitWait = 60 * time.Second })
	rt := &containers.Runtime{Name: "podman", Cmd: func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		if args[0] == "wait" {
			<-ctx.Done()
			return nil, nil, errors.New("signal: killed")
		}
		return nil, nil, nil
	}}
	_, err := quitUA(t.Context(), rt, "dravoip-g0a-ua-a")
	wantErr(t, err, "dravoip-g0a-ua-a did not exit within 100ms of q", "signal: killed")
}
