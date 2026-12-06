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

package lab

import (
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

const bootID = "0f1e2d3c-4b5a-4968-8776-655443322110"

func kernelFS() fstest.MapFS {
	return fstest.MapFS{
		"proc/sys/kernel/tainted":        {Data: []byte("0\n")},
		"proc/sys/kernel/osrelease":      {Data: []byte("6.12.88+deb13-amd64\n")},
		"proc/sys/kernel/random/boot_id": {Data: []byte(bootID + "\n")},
	}
}

func TestReadKernelState(t *testing.T) {
	got, err := ReadKernelState(kernelFS())
	if want := (KernelState{Release: "6.12.88+deb13-amd64", BootID: bootID}); err != nil || got != want {
		t.Errorf("ReadKernelState = %+v, %v; want %+v", got, err, want)
	}
	fsys := kernelFS()
	fsys["proc/sys/kernel/tainted"].Data = []byte("4608\n")
	if got, err := ReadKernelState(fsys); err != nil || got.Tainted != 4608 {
		t.Errorf("tainted 4608: %+v, %v", got, err)
	}
	for name, change := range map[string]func(fstest.MapFS){
		"tainted not a number": func(f fstest.MapFS) { f["proc/sys/kernel/tainted"].Data = []byte("P\n") },
		"no tainted":           func(f fstest.MapFS) { delete(f, "proc/sys/kernel/tainted") },
		"no osrelease":         func(f fstest.MapFS) { delete(f, "proc/sys/kernel/osrelease") },
		"no boot_id":           func(f fstest.MapFS) { delete(f, "proc/sys/kernel/random/boot_id") },
		"empty osrelease":      func(f fstest.MapFS) { f["proc/sys/kernel/osrelease"].Data = []byte("\n") },
		"empty boot_id":        func(f fstest.MapFS) { f["proc/sys/kernel/random/boot_id"].Data = nil },
	} {
		fsys := kernelFS()
		change(fsys)
		if got, err := ReadKernelState(fsys); err == nil {
			t.Errorf("%s: ReadKernelState = %+v, nil; want an error", name, got)
		}
	}
}

func TestCheckKernel(t *testing.T) {
	ok := KernelState{Release: "6.12.88+deb13-amd64", BootID: bootID}
	if got := CheckKernel(ok, 0, "6.12.88+deb13-amd64"); len(got) != 0 {
		t.Errorf("as declared: %q; want none", got)
	}
	tainted := ok
	tainted.Tainted = 4096
	if got := CheckKernel(tainted, 0, "6.12.88+deb13-amd64"); len(got) != 1 || !strings.HasPrefix(got[0], "precondition/kernel-taint: ") {
		t.Errorf("tainted 4096: %q; want precondition/kernel-taint", got)
	}
	if got := CheckKernel(ok, 512, "6.12.88+deb13-amd64"); len(got) != 1 || !strings.HasPrefix(got[0], "precondition/kernel-taint: ") {
		t.Errorf("declared 512, tainted 0: %q; want precondition/kernel-taint", got)
	}
	if got := CheckKernel(ok, 0, "6.12.118+deb13-amd64"); len(got) != 1 || !strings.HasPrefix(got[0], "precondition/kernel-release: ") {
		t.Errorf("other release: %q; want precondition/kernel-release", got)
	}
	got := CheckKernel(tainted, 512, "6.12.118+deb13-amd64")
	if len(got) != 2 || !slices.ContainsFunc(got, func(r string) bool { return strings.Contains(r, "4096") && strings.Contains(r, "512") }) {
		t.Errorf("both differ: %q; want two reasons with both taint values", got)
	}
}

func TestTaintAdded(t *testing.T) {
	for _, tc := range []struct{ before, after, want uint64 }{
		{0, 512, 512},
		{512, 512, 0},
		{640, 512, 0},
		{512, 640, 128},
		{1, 512, 512},
	} {
		if got := TaintAdded(KernelState{Tainted: tc.before}, KernelState{Tainted: tc.after}); got != tc.want {
			t.Errorf("TaintAdded(%d, %d) = %d; want %d", tc.before, tc.after, got, tc.want)
		}
	}
}

func TestLocalKernelState(t *testing.T) {
	got, err := ReadKernelState(os.DirFS("/"))
	if err != nil || got.Release == "" || got.BootID == "" {
		t.Errorf("ReadKernelState(/) = %+v, %v; want a release and a boot ID", got, err)
	}
}
