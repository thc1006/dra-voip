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
	"os"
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

// fakeNFT reads lines until EOF. ok echoes each line and prints a new
// generation; silent prints nothing.
func fakeNFT(mode string) {
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		switch mode {
		case "ok":
			fmt.Printf("%s\n# new generation 3 by process 1 (nft)\n", in.Text())
		}
	}
}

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
