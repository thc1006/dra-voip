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
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeVar makes the test binary a fake nft that answers each line as the
// mode it holds says.
const fakeVar = "NFTCLOCK_FAKE_NFT"

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeVar); mode != "" {
		fakeNFT(mode)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeNFT reads lines until EOF. ok answers list with a table, and any
// other line with its echo, with a handle under -a, and a new generation; error prints nft's three
// error lines to stderr; silent prints nothing; late prints the generation
// 300 ms after the line; twice prints it twice.
func fakeNFT(mode string) {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		switch {
		case mode == "ok" && strings.HasPrefix(in.Text(), "list "):
			fmt.Print(listing)
		case mode == "ok" && slices.Contains(os.Args[1:], "-a"):
			fmt.Printf("%s # handle 7\n# new generation 3 by process 1 (nft)\n", in.Text())
		case mode == "ok":
			fmt.Printf("%s\n# new generation 3 by process 1 (nft)\n", in.Text())
		case mode == "error":
			fmt.Fprintf(os.Stderr, "Error: Could not process rule: No such file or directory\n%s\n%s\n",
				in.Text(), strings.Repeat("^", 6))
		case mode == "twice":
			fmt.Print("# new generation 3 by process 1 (nft)\n# new generation 4 by process 1 (nft)\n")
		case mode == "late":
			time.Sleep(300 * time.Millisecond) //nolint:forbidigo // the fake nft answers late
			fmt.Println("# new generation 4 by process 1 (nft)")
		}
	}
}

// listing is nft's answer to list, which has no end line.
const listing = `table inet dravoip {
	chain in {
		type filter hook input priority filter; policy accept;
		ip saddr 10.77.10.21 udp dport 20000-20255 counter packets 7 bytes 1400 drop comment "dravoip:block"
	}
}
`

// nftclock runs run against a fake nft in mode with stdin in, and returns
// its exit status and stdout lines.
func nftclock(t *testing.T, mode, in string, args ...string) (int, []string) {
	t.Helper()
	t.Setenv(fakeVar, mode)
	// A race build sleeps a second before it exits, past nftclock's wait.
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	var out, errOut bytes.Buffer
	code := run(append([]string{"-nft", os.Args[0]}, args...), strings.NewReader(in), &out, &errOut)
	if errOut.Len() > 0 {
		t.Logf("stderr: %s", errOut.String())
	}
	return code, strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
}

func TestNftclockInject(t *testing.T) {
	rule := `add rule inet dravoip in ip saddr 10.77.10.21 counter drop comment "dravoip:block"`
	before := time.Now()
	code, lines := nftclock(t, "ok", "prep add table inet dravoip\ninject block "+rule+"\n")
	after := time.Now()
	if code != 0 || len(lines) != 4 {
		t.Fatalf("exit %d, lines %q; want 0 and 4 lines", code, lines)
	}
	if lines[0] != "echo prep add table inet dravoip" || lines[1] != "ok" || lines[2] != "echo block "+rule {
		t.Errorf("lines %q", lines[:3])
	}
	f := strings.Fields(lines[3])
	if len(f) != 4 || f[0] != "inject" || f[1] != "block" {
		t.Fatalf("reply %q, want inject block E_MIN E_MAX", lines[3])
	}
	eMin, err1 := strconv.ParseInt(f[2], 10, 64)
	eMax, err2 := strconv.ParseInt(f[3], 10, 64)
	if err1 != nil || err2 != nil {
		t.Fatalf("reply %q: %v %v", lines[3], err1, err2)
	}
	if eMin > eMax || eMin < before.UnixNano() || eMax > after.UnixNano() {
		t.Errorf("E_min %d, E_max %d; want in order within [%d, %d]", eMin, eMax, before.UnixNano(), after.UnixNano())
	}
}

func TestNftclockError(t *testing.T) {
	code, lines := nftclock(t, "error", "inject block add rule inet dravoip nosuch drop\n")
	want := []string{
		"detail block Error: Could not process rule: No such file or directory",
		"detail block add rule inet dravoip nosuch drop",
		"detail block ^^^^^^",
		"error block Error: Could not process rule: No such file or directory",
	}
	if code != 0 || strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("exit %d, lines:\n%s\nwant 0 and:\n%s", code, strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

func TestNftclockTimeout(t *testing.T) {
	code, lines := nftclock(t, "silent", "inject a add table inet x\ninject b add table inet y\n", "-timeout", "100ms")
	want := []string{"error a timeout", "error b session broken"}
	if code != 1 || strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("exit %d, lines %q; want 1 and %q", code, lines, want)
	}
}

func TestNftclockLateGeneration(t *testing.T) {
	// The second inject comes after the first one's late generation line,
	// which must not answer it.
	code, lines := nftclock(t, "late", "inject a add table inet x\ninject b add table inet y\n", "-timeout", "100ms")
	if code != 1 || len(lines) != 2 || lines[0] != "error a timeout" || lines[1] != "error b session broken" {
		t.Errorf("exit %d, lines %q; want 1, a timed out and b refused", code, lines)
	}
}

func TestNftclockEOF(t *testing.T) {
	// nft exits only once its stdin is closed; a hang fails the test.
	done := make(chan int)
	go func() {
		code, _ := nftclock(t, "silent", "")
		done <- code
	}()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d, want 0", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("nftclock did not exit after its stdin closed")
	}
}

func TestNftclockStray(t *testing.T) {
	// The second generation line comes while no command waits.
	t.Setenv(fakeVar, "twice")
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	r, w := io.Pipe()
	go func() {
		_, _ = io.WriteString(w, "inject a add table inet x\n")
		time.Sleep(200 * time.Millisecond) //nolint:forbidigo // spaces the two commands
		_, _ = io.WriteString(w, "inject b add table inet y\n")
		_ = w.Close()
	}()
	var out bytes.Buffer
	code := run([]string{"-nft", os.Args[0]}, r, &out, io.Discard)
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if code != 1 || len(lines) != 2 || !strings.HasPrefix(lines[0], "inject a ") || lines[1] != "error b session broken" {
		t.Errorf("exit %d, lines %q; want 1, a injected and b refused", code, lines)
	}
}

func TestNftclockList(t *testing.T) {
	// Not on the deadline: the reply ends with the table's last brace.
	start := time.Now()
	code, lines := nftclock(t, "ok", "list list chain inet dravoip in\n", "-timeout", "10s")
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %v, as if it waited for the deadline", d)
	}
	if want := listing + "end"; code != 0 || strings.Join(lines, "\n") != want {
		t.Errorf("exit %d, lines:\n%s\nwant 0 and:\n%s", code, strings.Join(lines, "\n"), want)
	}
}

func TestNftclockHandle(t *testing.T) {
	// nft -e -i echoes a rule's handle only with -a (nftables 1.1.3).
	for _, tc := range []struct {
		args []string
		want string
	}{{nil, "echo prep add table inet dravoip"}, {[]string{"-a"}, "echo prep add table inet dravoip # handle 7"}} {
		if code, lines := nftclock(t, "ok", "prep add table inet dravoip\n", tc.args...); code != 0 || lines[0] != tc.want {
			t.Errorf("args %q: exit %d, lines %q; want %q first", tc.args, code, lines, tc.want)
		}
	}
}

func TestNftclockUsage(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"extra"}, strings.NewReader(""), io.Discard, &stderr); code != 2 || !strings.Contains(stderr.String(), "inject ID CMD") {
		t.Errorf("exit %d, stderr %q; want 2 and the commands", code, stderr.String())
	}
}
