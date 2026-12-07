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

package plan

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// NodeExec returns the Exec that reaches a node by its name: with podman,
// in the kind node container of that name; with ssh, on the host of that
// name, through sudo.
func NodeExec(via string) (Exec, error) {
	if via != "podman" && via != "ssh" {
		return nil, fmt.Errorf("-exec %q is neither podman nor ssh", via)
	}
	return func(ctx context.Context, node string, stdin io.Reader, argv ...string) ([]byte, error) {
		name, args := execArgv(via, node, argv)
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stdin = stdin
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w: %s", via, node, err, strings.TrimSpace(stderr.String()))
		}
		return out, nil
	}, nil
}

func execArgv(via, node string, argv []string) (string, []string) {
	if via == "podman" {
		return "podman", append([]string{"exec", "-i", node}, argv...)
	}
	// ssh hands one command line to the remote shell.
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return "ssh", []string{"-o", "BatchMode=yes", "--", node, "sudo -n " + strings.Join(q, " ")}
}
