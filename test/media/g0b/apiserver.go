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

package g0b

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// APIServerManifest is the API server's static Pod manifest on cp, and
// APIServerStopped where StopAPIServer keeps it: on the same file
// system, outside the directory kubelet reads.
const (
	APIServerManifest = "/etc/kubernetes/manifests/kube-apiserver.yaml"
	APIServerStopped  = "/etc/kubernetes/dravoip-kube-apiserver.yaml.stopped"
)

// APIServerCommands are the commands on cp of StopAPIServer, or with start
// of StartAPIServer: the move of the manifest, and the check it repeats
// until it holds.
func APIServerCommands(start bool) (move, check []string) {
	from, to := APIServerManifest, APIServerStopped
	check = []string{"sudo", "-n", "crictl", "ps", "--name", "^kube-apiserver$", "--state", "running", "-q"}
	if start {
		from, to = to, from
		check = slices.Concat(kubectl, []string{"get", "--raw", "/readyz"})
	}
	return []string{"sudo", "-n", "sh", "-c", `test -e "$1" && ! test -e "$2" && mv -- "$1" "$2"`, "sh", from, to}, check
}

// APIServerChange is a stop or start of the API server on cp: when its
// manifest was moved, on the lab host's clock before and after the
// command, and when the change was first seen.
type APIServerChange struct {
	MoveStart time.Time `json:"moveStart"`
	MoveEnd   time.Time `json:"moveEnd"`
	Seen      time.Time `json:"seen"`
}

// StopAPIServer moves the API server's manifest out of kubelet's
// manifest directory on cp and waits up to timeout until no
// kube-apiserver container runs there. A manifest already kept aside is
// an error, as is one missing.
func StopAPIServer(ctx context.Context, d Deps, timeout time.Duration) (APIServerChange, error) {
	move, check := APIServerCommands(false)
	return moveAPIServer(ctx, d, move, timeout, func(ctx context.Context) error {
		out, err := d.vm(ctx, "cp", check...)
		if err == nil && strings.TrimSpace(string(out)) != "" {
			err = fmt.Errorf("kube-apiserver still runs: %s", strings.TrimSpace(string(out)))
		}
		return err
	})
}

// StartAPIServer moves the manifest back and waits up to timeout until
// the API server answers /readyz with ok.
func StartAPIServer(ctx context.Context, d Deps, timeout time.Duration) (APIServerChange, error) {
	move, check := APIServerCommands(true)
	return moveAPIServer(ctx, d, move, timeout, func(ctx context.Context) error {
		out, err := d.vm(ctx, "cp", check...)
		if err == nil && strings.TrimSpace(string(out)) != "ok" {
			err = fmt.Errorf("/readyz says %q", out)
		}
		return err
	})
}

// moveAPIServer runs move on cp, which moves the manifest unless its
// target exists, and polls done until it holds.
func moveAPIServer(ctx context.Context, d Deps, move []string, timeout time.Duration, done func(context.Context) error) (APIServerChange, error) {
	var c APIServerChange
	c.MoveStart = d.Now()
	_, err := d.vm(ctx, "cp", move...)
	c.MoveEnd = d.Now()
	if err != nil {
		return c, fmt.Errorf("move %s to %s on cp: %w", move[len(move)-2], move[len(move)-1], err)
	}
	for start := d.Mono(); ; {
		err := done(ctx)
		if err == nil {
			c.Seen = d.Now()
			return c, nil
		}
		if d.Mono()-start >= timeout {
			return c, fmt.Errorf("not within %v: %w", timeout, err)
		}
		if err := d.Sleep(ctx, pollEvery); err != nil {
			return c, err
		}
	}
}
