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

package labctl

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// buildHost is a fake lab host for a whole build, with its tools.
type buildHost struct {
	h    *fakeHost
	tl   *tools
	e    Env
	base string
}

// newBuildHost is a fake lab host with what a build takes from the
// operator: the base image, resp, the image archives and, in the cache,
// the flannel manifest.
func newBuildHost(t *testing.T) *buildHost {
	h := newFakeHost(t)
	newHostReads(t, h)
	pinFlannel(t)
	resp(t)
	l := &buildHost{h: h, tl: newTools(h), e: upEnv(h), base: baseImage(t)}
	l.e.Exec = l.tl.exec
	writeImages(t, l.e.StateDir, "")
	old := tokenRand
	tokenRand = strings.NewReader(strings.Repeat("token source ", 100))
	t.Cleanup(func() { tokenRand = old })
	return l
}

func (l *buildHost) up() error {
	_, err := Up(context.Background(), l.e, UpOptions{BaseImage: l.base, VMUser: "dravoip"})
	return err
}

// writes returns each argv a complete build runs that is not read-only,
// with $STATE and $BASE for the state directory and base image.
func writes(t *testing.T) []string {
	l := newBuildHost(t)
	if err := l.up(); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, k := range l.h.changing() {
		home, _ := os.UserHomeDir()
		k = stableKey(strings.NewReplacer(l.e.StateDir, "$STATE", l.base, "$BASE", home, "$HOME").Replace(k))
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// argv is k of writes for l's host.
func (l *buildHost) argv(k string) string {
	home, _ := os.UserHomeDir()
	return strings.NewReplacer("$STATE", l.e.StateDir, "$BASE", l.base, "$HOME", home).Replace(k)
}

// downAll runs down in a new process and checks the three things: the
// build is gone with its local secrets, nothing of the lab is on the
// host, and the residue check passed.
func downAll(t *testing.T, l *buildHost) {
	t.Helper()
	sum, err := Down(context.Background(), l.e, DownOptions{})
	if err != nil || len(sum.Violations) != 0 {
		t.Fatalf("down: %+v %v", sum, err)
	}
	if s := load(t, l.e.StateDir); s.Current != nil || s.Pending != nil {
		t.Errorf("down left current %s, pending %s", buildOf(s.Current), buildOf(s.Pending))
	}
	f, err := Discover(context.Background(), l.e)
	if err != nil || len(f.Domains)+len(f.Networks)+len(f.Files)+len(f.Unknown) != 0 || f.Table.Present {
		t.Errorf("after down: %+v %v", f, err)
	}
	for _, p := range []string{"ssh", "seed", "kubeadm", "kubeconfig", "work", "push"} {
		if _, err := os.Stat(filepath.Join(l.e.StateDir, "builds", testBuild, p)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is left: %v", p, err)
		}
	}
}

func TestUpFailsAtEveryStep(t *testing.T) {
	needKeygen(t)
	forUp(t)
	all := writes(t)
	if len(all) < 100 {
		t.Fatalf("only %d writes: %q", len(all), all)
	}
	for i, k := range all {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Log(k)
			l := newBuildHost(t)
			l.h.fail[l.argv(k)] = errExit
			if err := l.up(); err == nil {
				t.Fatal("up did not fail")
			}
			s := load(t, l.e.StateDir)
			if buildOf(s.Pending) != testBuild+"/failed" {
				t.Errorf("pending %s", buildOf(s.Pending))
			}
			if err := l.up(); err == nil || !strings.Contains(err.Error(), "not-clean") {
				t.Errorf("up before down: %v", err)
			}
			downAll(t, l)
		})
	}
}

func TestUpEffectAppliedButReplyLost(t *testing.T) {
	needKeygen(t)
	forUp(t)
	for i, k := range writes(t) {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Log(k)
			l := newBuildHost(t)
			l.tl.lost[l.argv(k)] = true
			if err := l.up(); err == nil {
				t.Fatal("up did not fail")
			}
			s := load(t, l.e.StateDir)
			f, err := Discover(context.Background(), l.e)
			if err != nil {
				t.Fatal(err)
			}
			if v, err := Classify(context.Background(), l.e, f, s); err != nil || len(v.Foreign)+len(v.Unknown)+len(v.Consumers) != 0 {
				t.Errorf("classify %+v %v", v, err)
			}
			downAll(t, l)
		})
	}
}

// killed stands for the process ending: it unwinds up from inside an
// argv.
type killed struct{}

func TestUpKilledAfterIntent(t *testing.T) {
	needKeygen(t)
	forUp(t)
	for i, k := range writes(t) {
		if !strings.HasPrefix(k, "sudo") && !strings.HasPrefix(k, virshKey()) {
			continue
		}
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Log(k)
			l := newBuildHost(t)
			l.h.before[l.argv(k)] = func() { panic(killed{}) }
			func() {
				defer func() {
					if r := recover(); r != nil && r != (killed{}) {
						panic(r)
					}
				}()
				_ = l.up()
				t.Fatal("not killed")
			}()
			s := load(t, l.e.StateDir)
			if buildOf(s.Pending) != testBuild+"/pending" {
				t.Errorf("pending %s", buildOf(s.Pending))
			}
			intents := 0
			for _, r := range s.Pending.Inventory.Resources {
				if r.Step == StepIntent {
					intents++
				}
			}
			if intents == 0 {
				t.Error("no intent recorded")
			}
			delete(l.h.before, l.argv(k))
			downAll(t, l)
			var inv Inventory
			if err := readJSON(filepath.Join(l.e.StateDir, "builds", testBuild, "resources.json"), &inv); err != nil {
				t.Fatal(err)
			}
			for _, r := range inv.Resources {
				if r.Step != StepRemoved {
					t.Errorf("after down: %+v", r)
				}
			}
		})
	}
}

func TestUpInterruptedBeforeFirstResource(t *testing.T) {
	needKeygen(t)
	l := newBuildHost(t)
	forUp(t, upPhase{"seeds", seeds})
	// The keys are made and cp's seed files written; the process ends before
	// anything is installed.
	stop := "cloud-localds -N " + filepath.Join(l.e.StateDir, "builds", testBuild, "seed", "cp", "network-config")
	l.e.Exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		if strings.HasPrefix(strings.Join(argv, " "), stop) {
			panic(killed{})
		}
		return l.tl.exec(ctx, argv, stdin)
	}
	func() {
		defer func() {
			if r := recover(); r != nil && r != (killed{}) {
				panic(r)
			}
		}()
		_ = l.up()
	}()
	if _, err := os.Stat(filepath.Join(l.e.StateDir, "builds", testBuild, "ssh", "id_ed25519")); err != nil {
		t.Fatal(err)
	}
	l.e.Exec = l.tl.exec
	n := len(l.h.calls)
	downAll(t, l)
	for _, c := range l.h.calls[n:] {
		if k := strings.Join(c, " "); !slices.ContainsFunc(readOnly, func(p string) bool { return strings.HasPrefix(k, p) }) {
			t.Errorf("down changed the host: %q", k)
		}
	}
}

func TestUpFailsBeforeAnyVMStarts(t *testing.T) {
	needKeygen(t)
	forUp(t, throughDomains...)
	l := newBuildHost(t)
	l.h.fail[virshKey("start", "dravoip-lab-cp")] = errExit
	if err := l.up(); err == nil {
		t.Fatal("up did not fail")
	}
	if len(l.h.appArmor) != 1 {
		t.Errorf("profiles %v", l.h.appArmor)
	}
	downAll(t, l)
}

func TestStableKey(t *testing.T) {
	for _, c := range [][2]string{
		{"scp /s/push/image-4107798426/bcf.tar u@h:/var/lib/dravoip/runs/image-bcf.partial-0a1b/bcf.tar",
			"scp /s/push/image-X/bcf.tar u@h:/var/lib/dravoip/runs/image-bcf.partial-X/bcf.tar"},
		{"rm -r -- /var/lib/dravoip/runs/image-dead", "rm -r -- /var/lib/dravoip/runs/image-dead"},
		{"ls /s/images/.push-12ab", "ls /s/images/.push-X"},
	} {
		if got := stableKey(c[0]); got != c[1] {
			t.Errorf("stableKey(%q) = %q", c[0], got)
		}
	}
}
