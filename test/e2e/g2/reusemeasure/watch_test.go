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
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/thc1006/dra-voip/test/media/lab"
)

type ended struct{}

func (ended) Interrupt() error   { return nil }
func (ended) Wait() (int, error) { return 0, nil }

// fakeLab is a watcher of testSamples' run, whose commands it answers. The
// command number fail, from 0, fails. dra-voip-node restarts as nodeLogs has
// it, and runs in container c2 from the second sample on.
func fakeLab(t *testing.T, fail int, restart string) watcher {
	t.Helper()
	var samples []sample
	dec := json.NewDecoder(strings.NewReader(testSamples(t)))
	for range 3 {
		var s sample
		if err := dec.Decode(&s); err != nil {
			t.Fatal(err)
		}
		samples = append(samples, s)
	}
	for i := range samples {
		for j := range samples[i].Epochs.Items {
			samples[i].Epochs.Items[j].Spec.PodUID = "pod-" + samples[i].Epochs.Items[j].Spec.ClaimUID
		}
	}
	node := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "dra-voip-system", Name: "node-x", UID: "p1", Labels: map[string]string{"app.kubernetes.io/name": "dra-voip-node"}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "node", ContainerID: "c1", ImageID: "img", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}}}
	relay := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "voip", Name: "r-1", UID: "pod-old"}}
	logs := nodeLogs(t, restart)
	commands, stamps, at := 0, 0, 0
	return watcher{
		target: target{"n", "b"}, clock: []string{"clock"}, kubeconfig: "k",
		exec: func(_ context.Context, argv []string, _ []byte) ([]byte, []byte, error) {
			if commands++; commands-1 == fail {
				stamps, at = 0, min(at+1, 2)
				return nil, nil, errors.New("refused")
			}
			s := samples[at]
			var v any
			switch {
			case argv[0] == "clock":
				up := s.Start.Boottime
				if stamps++; stamps == 2 {
					up, stamps, at = s.End.Boottime-uptimeTick, 0, min(at+1, 2)
				}
				return fmt.Appendf(nil, "boot\n%d.%02d 1.00\n", up/sec, up%sec/uptimeTick), nil, nil
			case slices.Contains(argv, "pods"):
				if at > 0 && restart != "" {
					node.Status.ContainerStatuses[0].ContainerID = "c2"
				}
				v = corev1.PodList{Items: []corev1.Pod{node, relay}}
			case slices.Contains(argv, "relayepochs"):
				v = s.Epochs
			case slices.Contains(argv, "setauthorities"):
				v = s.Sets
			}
			b, err := json.Marshal(v)
			return b, nil, err
		},
		start: func(_ context.Context, argv []string, stdout, _ io.Writer) (lab.Proc, error) {
			if slices.Contains(argv, "r-1") {
				_, err := io.WriteString(stdout, relayLog)
				return ended{}, err
			}
			_, err := io.WriteString(stdout, logs[0])
			logs = logs[1:]
			return ended{}, err
		},
	}
}

func TestWatch(t *testing.T) {
	for _, c := range []struct {
		name    string
		fail    int
		restart string
		want    bounds // Available to the next candidate
	}{
		{"all samples", -1, "", bounds{10 * sec, 21 * sec}},
		// Without the second sample the last negative read is of 2 s, and the
		// relay's authorization at 53 s bounds the candidate.
		{"second sample fails", 7, "", bounds{3 * sec, 21 * sec}},
		{"restart", -1, "Cleaning", bounds{10 * sec, 21 * sec}},
	} {
		dir := filepath.Join(t.TempDir(), "run")
		var out, log bytes.Buffer
		if err := fakeLab(t, c.fail, c.restart).watch(t.Context(), dir, &out, &log); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if out.String() != "ready\n" {
			t.Errorf("%s: printed %q, want ready", c.name, out.String())
		}
		if got := strings.Contains(log.String(), "refused"); got != (c.fail >= 0) {
			t.Errorf("%s: logged %q", c.name, log.String())
		}
		r, err := read(dir)
		if err != nil || r.Intervals["availableToCandidate"] != c.want || (r.Restarts == 1) != (c.restart != "") {
			t.Errorf("%s: read %+v, %v, want a candidate in %v and restart %q", c.name, r, err, c.want, c.restart)
		}
		if err := fakeLab(t, -1, "").watch(t.Context(), dir, io.Discard, io.Discard); err == nil {
			t.Errorf("%s: a second run wrote to the same directory", c.name)
		}
	}
}

// A watch that cannot start, or sees no next candidate, ends at the timeout.
func TestWatchTimeout(t *testing.T) {
	late := fakeLab(t, -1, "")
	late.Block = "other"
	cut := fakeLab(t, -1, "")
	cut.start = func(_ context.Context, _ []string, stdout, _ io.Writer) (lab.Proc, error) {
		_, log, _ := strings.Cut(nodeLogs(t, "")[0], "\n")
		_, err := io.WriteString(stdout, log)
		return ended{}, err
	}
	booted := fakeLab(t, -1, "")
	booted.start = func(_ context.Context, _ []string, stdout, _ io.Writer) (lab.Proc, error) {
		_, err := io.WriteString(stdout, strings.ReplaceAll(nodeLogs(t, "")[0], `"bootID":"boot"`, `"bootID":"x"`))
		return ended{}, err
	}
	never := fakeLab(t, -1, "")
	answer := never.exec
	never.exec = func(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
		b, _, err := answer(ctx, argv, stdin)
		return bytes.ReplaceAll(b, []byte(`"claimUID":"next","epoch"`), []byte(`"claimUID":"x","epoch"`)), nil, err
	}
	for _, c := range []struct {
		name  string
		w     watcher
		ready string
	}{{"no relay", late, ""}, {"log without its start", cut, ""}, {"log of another boot", booted, ""}, {"next relay no candidate", never, "ready\n"}} {
		c.w.pause = time.Millisecond
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		var out bytes.Buffer
		err := c.w.watch(ctx, filepath.Join(t.TempDir(), "run"), &out, io.Discard)
		if !errors.Is(err, context.DeadlineExceeded) || out.String() != c.ready {
			t.Errorf("%s: %v, printed %q, want the deadline and %q", c.name, err, out.String(), c.ready)
		}
	}
}

func TestDriverOf(t *testing.T) {
	running := corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}
	for _, c := range []struct {
		name, namespace, app, container string
		state                           corev1.ContainerState
		ok                              bool
	}{
		{"dra-voip-node", "dra-voip-system", "dra-voip-node", "node", running, true},
		{"another namespace", "x", "dra-voip-node", "node", running, false},
		{"another app", "dra-voip-system", "voip-controller", "node", running, false},
		{"another container", "dra-voip-system", "dra-voip-node", "x", running, false},
		{"not running", "dra-voip-system", "dra-voip-node", "node", corev1.ContainerState{}, false},
	} {
		p := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: c.namespace, UID: "p1", Labels: map[string]string{"app.kubernetes.io/name": c.app}},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: c.container, ContainerID: "c1", ImageID: "img", RestartCount: 2, State: c.state}}}}
		want := driver{}
		if c.ok {
			want = driver{"p1", "c1", "img", 2}
		}
		if got, ok := driverOf(p); ok != c.ok || got != want {
			t.Errorf("%s: %+v, %v, want %+v, %v", c.name, got, ok, want, c.ok)
		}
	}
}
