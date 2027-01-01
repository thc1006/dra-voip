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
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestMain is a worker when it is run like one. It fails if it has any
// variable but GOMAXPROCS=1.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "-probe" {
		if env := os.Environ(); !slices.Equal(env, []string{"GOMAXPROCS=1"}) {
			fmt.Fprintf(os.Stderr, "%d variables\n", len(env))
			os.Exit(1)
		}
		fmt.Print(probeOutput)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestLocalProbe(t *testing.T) {
	l, err := newLocal(config{Worker: os.Args[0]})
	if err != nil {
		t.Fatal(err)
	}
	var s sample
	if err := l.probe(t.Context(), &s); err != nil || s.ElapsedNS <= 0 {
		t.Errorf("probe() = %v after %d ns", err, s.ElapsedNS)
	}
}

func TestLocalCheck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker")
	if err := os.WriteFile(path, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := newLocal(config{Worker: path})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.check(t.Context()); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(path, []byte("b"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.check(t.Context()); err == nil {
		t.Error("check() missed a new worker binary")
	}
}

func TestCheckProbe(t *testing.T) {
	if err := checkProbe([]byte(probeOutput)); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"", "{}", probeOutput + probeOutput, strings.Replace(probeOutput, "16000", "16001", 1)} {
		if checkProbe([]byte(bad)) == nil {
			t.Errorf("checkProbe(%q) = nil", bad)
		}
	}
}
