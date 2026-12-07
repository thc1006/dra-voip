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
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMark(t *testing.T) {
	relay := listen(t)
	for _, when := range []string{"before", "after"} {
		var out, errOut strings.Builder
		start := time.Now().UnixNano()
		args := []string{"mark", "-to", relay.LocalAddr().String(), "-run", "20261207T085404Z-1450", "-when", when}
		if code := run(context.Background(), args, &out, &errOut); code != 0 {
			t.Fatalf("exit status %d, stderr %q", code, errOut.String())
		}
		buf := make([]byte, 2048)
		_ = relay.SetReadDeadline(time.Now().Add(time.Second))
		n, err := relay.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := string(buf[:n]), "DRAVOIP-MARK v1 20261207T085404Z-1450 "+when; got != want {
			t.Errorf("payload %q, want %q", got, want)
		}
		f := strings.Fields(out.String())
		if len(f) != 4 || f[0] != "mark" || f[1] != when {
			t.Fatalf("stdout %q, want mark %s BEFORE AFTER", out.String(), when)
		}
		before, _ := strconv.ParseInt(f[2], 10, 64)
		after, _ := strconv.ParseInt(f[3], 10, 64)
		if before < start || after < before {
			t.Errorf("mark read %d and %d, want them in order and after %d", before, after, start)
		}
	}
}

func TestMarkUsage(t *testing.T) {
	ok := []string{"mark", "-to", "127.0.0.1:9", "-run", "r1", "-when", "before"}
	for _, bad := range [][]string{{"-when", "during"}, {"-run", "r 1"}, {"-run", ""}, {"-to", "x"}, {"extra"}} {
		args := append(append([]string{}, ok...), bad...)
		if code := run(context.Background(), args, &strings.Builder{}, &strings.Builder{}); code != 2 {
			t.Errorf("injector %q: exit status %d, want 2", args, code)
		}
	}
}
