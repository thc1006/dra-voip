//go:build g0a && linux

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

package kamailiocfg_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/rest"

	"github.com/thc1006/dra-voip/internal/kube"
	"github.com/thc1006/dra-voip/pkg/apis/dravoip/v1alpha1"
)

// seqLab runs the sequences on the lab's Kamailio Pod, as
// test/e2e/g3/x03seqlab.sh prepares it on the VM of its node: the test is
// the leader, and the chart's executor sends its commands through a
// ctlRelay.
type seqLab struct {
	t   *testing.T
	ctx context.Context // of the whole test, t may be of a part
	k   *g2
	// dir has vm, which runs x03seqvm.sh, a kubeconfig, set, the name of the
	// SetAuthority, ctl, with Kamailio's socket, record, the executor's
	// directory, and executor, which its container has as fault.Dir.
	dir, set string
	// The leader writes as voip-controller, and admin as an administrator.
	sets         *kube.SetAuthorities
	terms, admin *kube.ControlTerms
	relay        *ctlRelay

	mu     sync.Mutex
	writes seqWrites
	wrote  int      // how many values of the set's key came
	opened int      // how often the executor opened Kamailio
	bad    []string // those refused by writes
	hold   func()   // what the next reply to one waits for
	// reload is when the last rtpengine.reload came and was answered.
	reload [2]string
	out    map[string]*os.File

	lines   map[string][]string // the run's log lines, by container
	read    map[string]string   // the time of the last line read, by container
	started string              // the time of Kamailio's first line after a kill
	allow   func(errs []string) []string
}

// newSeqLab returns the lab that DRAVOIP_SEQ_LAB names, or skips t.
func newSeqLab(t *testing.T) *seqLab {
	t.Helper()
	dir := os.Getenv("DRAVOIP_SEQ_LAB")
	if dir == "" {
		t.Skip("DRAVOIP_SEQ_LAB is not set: test/e2e/g3/x03seqlab.sh runs this")
	}
	name, err := os.ReadFile(filepath.Join(dir, "set"))
	if err != nil {
		t.Fatal(err)
	}
	s := &seqLab{t: t, ctx: t.Context(), dir: dir, set: strings.TrimSpace(string(name)), k: &g2{t: t, ctl: filepath.Join(dir, "ctl")},
		out: map[string]*os.File{}}
	cfg, err := kube.RESTConfig(filepath.Join(dir, "kubeconfig"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.QPS = -1
	if s.admin, err = kube.NewControlTerms(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:dra-voip-system:voip-controller",
		Groups: []string{"system:serviceaccounts", "system:authenticated"}}
	if s.terms, err = kube.NewControlTerms(cfg); err != nil {
		t.Fatal(err)
	}
	if s.sets, err = kube.NewSetAuthorities(cfg); err != nil {
		t.Fatal(err)
	}
	spec := s.authority().Spec
	seqSet = spec.SetID
	s.writes = seqWrites{newest: spec.Revision, specs: map[int64]v1alpha1.SetAuthoritySpec{spec.Revision: spec}}
	path := filepath.Join(dir, "executor", "ctl")
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	s.relay = &ctlRelay{to: filepath.Join(s.k.ctl, "kamailio_ctl"), before: s.command, after: s.reply}
	s.relay.listen(t, path)
	return s
}

func (s *seqLab) authority() *v1alpha1.SetAuthority {
	s.t.Helper()
	sa, err := s.sets.Get(s.t.Context(), s.set)
	if err != nil {
		s.t.Fatal(err)
	}
	return sa
}

func (s *seqLab) term() *v1alpha1.ControlTerm {
	s.t.Helper()
	ct, err := s.terms.Get(s.t.Context(), "kamailio-0")
	if err != nil {
		s.t.Fatal(err)
	}
	return ct
}

// note adds a line to the run's log name.
func (s *seqLab) note(name, format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.out[name]; f != nil {
		_, _ = fmt.Fprintf(f, "%s %s\n", stamp(), fmt.Sprintf(format, args...))
	}
}

// fact notes one of the facts that x03study wants of the run.
func (s *seqLab) fact(name, format string, args ...any) {
	s.note("observer", "fact "+name+": "+format, args...)
}

// command judges a write of the set's key. The executor waits meanwhile, so
// that the ControlTerm read here has every fenceAck it wrote before.
func (s *seqLab) command(cmd []string) {
	line := strings.Join(cmd, " ")
	s.note("ctl", "> %s", line)
	if line == "pv.shvSet auth_ready int 1" {
		s.mu.Lock()
		s.opened++
		s.mu.Unlock()
	}
	if cmd[0] == "rtpengine.reload" {
		s.mu.Lock()
		s.reload = [2]string{stamp(), ""}
		s.mu.Unlock()
		s.fact("reload-started", "the executor asks for it")
	}
	if !s.writesSet(cmd) {
		return
	}
	ct, err := s.terms.Get(s.ctx, "kamailio-0")
	if err == nil {
		// The executor can be faster than cluster's record of a write, and
		// what the chart's leader writes is only in the API server.
		eventually(func() bool {
			s.mu.Lock()
			err = s.writes.check(cmd[3], ct.Status.FenceAck.Term)
			s.mu.Unlock()
			if err == nil {
				return true
			}
			if sa, err := s.sets.Get(s.ctx, s.set); err == nil {
				s.learn(sa.Spec)
			}
			return false
		})
	}
	s.mu.Lock()
	s.wrote++
	if err != nil {
		s.bad = append(s.bad, err.Error())
	}
	s.mu.Unlock()
	s.note("ctl", "# judged %v", err)
}

// learn adds spec to writes, unless its revision is there.
func (s *seqLab) learn(spec v1alpha1.SetAuthoritySpec) {
	s.mu.Lock()
	_, ok := s.writes.specs[spec.Revision]
	if !ok {
		s.writes.specs[spec.Revision] = spec
	}
	s.mu.Unlock()
	if !ok {
		s.note("observer", "a leader wrote %+v", spec)
	}
}

// reply runs hold once Kamailio answered a write of the set's key.
func (s *seqLab) reply(cmd []string, reply string) {
	s.note("ctl", "< %s: %s", strings.Join(cmd, " "), reply)
	if cmd[0] == "rtpengine.reload" {
		s.mu.Lock()
		s.reload[1] = stamp()
		s.mu.Unlock()
		s.fact("reload-ended", "%s", reply)
	}
	if !s.writesSet(cmd) {
		return
	}
	s.mu.Lock()
	hold := s.hold
	s.hold = nil
	s.mu.Unlock()
	if hold != nil {
		hold()
	}
}

func (s *seqLab) writesSet(cmd []string) bool {
	return len(cmd) == 4 && cmd[0] == "htable.sets" && cmd[1] == "cand" && cmd[2] == fmt.Sprint(seqSet)
}

// vm runs x03seqvm.sh as root. Its error has all that the script printed.
func (s *seqLab) vm(args ...string) ([]byte, error) {
	s.note("observer", "vm %s", strings.Join(args, " "))
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Minute)
	defer cancel()
	var errs bytes.Buffer
	cmd := exec.CommandContext(ctx, filepath.Join(s.dir, "vm"), args...)
	cmd.Stderr = &errs
	out, err := cmd.Output()
	if err != nil {
		err = fmt.Errorf("x03seqvm.sh %s: %w\n%s%s", strings.Join(args, " "), err, out, errs.Bytes())
	}
	return out, err
}

func (s *seqLab) mustVM(args ...string) []byte {
	s.t.Helper()
	out, err := s.vm(args...)
	if err != nil {
		s.t.Fatal(err)
	}
	return out
}

// kill kills container with SIGKILL and waits for its next start.
func (s *seqLab) kill(container string) {
	s.t.Helper()
	started := s.mustVM("kill", container)
	if container == "kamailio" {
		s.started = strings.TrimSpace(string(started))
	}
}
