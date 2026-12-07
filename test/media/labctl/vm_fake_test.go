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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// vmHost is a fakeHost with the five lab VMs behind ssh. run maps
// "<vm> <remote argv joined by spaces>" to its output and vmFail to its
// error, which comes with any output run has for it; vmFiles maps
// "<vm> <path>" to what the remote file reader prints. hook runs before
// the argv it is keyed by is answered; start starts the host's
// long-running commands.
type vmHost struct {
	*fakeHost
	start   lab.Starter
	hook    map[string]func()
	run     map[string]string
	vmFail  map[string]error
	vmFiles map[string]string
	ssh     []string
}

func newVMHost(t *testing.T) *vmHost {
	return &vmHost{fakeHost: newFakeHost(t), hook: map[string]func(){}, run: map[string]string{}, vmFail: map[string]error{}, vmFiles: map[string]string{}}
}

func (h *vmHost) env() Env {
	e := h.fakeHost.env()
	e.Exec = h.exec
	key := filepath.Join(h.t.TempDir(), "id_ed25519")
	if err := os.WriteFile(key, []byte("key\n"), 0o600); err != nil {
		h.t.Fatal(err)
	}
	e.SSH = lab.SSH{User: "dravoip", Key: key, KnownHosts: key + ".known_hosts"}
	return e
}

func (h *vmHost) exec(ctx context.Context, argv []string, stdin []byte) ([]byte, []byte, error) {
	if argv[0] != "ssh" {
		return h.fakeHost.exec(ctx, argv, stdin)
	}
	vm := ""
	for _, v := range lab.G0b().VMs {
		if slices.Contains(argv, "dravoip@"+v.Mgmt.String()) {
			vm = v.Name
		}
	}
	remote := unquote(h.t, argv[len(argv)-1])
	h.mu.Lock()
	defer h.mu.Unlock()
	key := vm + " " + strings.Join(remote, " ")
	h.ssh = append(h.ssh, key)
	if n := len(remote); n > 3 && remote[0] == "sh" && strings.HasPrefix(remote[2], "if [ ! -e") && remote[n-2] == "sh" {
		text, ok := h.vmFiles[vm+" "+remote[n-1]]
		if !ok {
			return nil, nil, &lab.ExitError{Code: 3}
		}
		return []byte(text), nil, nil
	}
	if f := h.hook[key]; f != nil {
		f()
	}
	if err := h.vmFail[key]; err != nil {
		return []byte(h.run[key]), []byte(err.Error()), err
	}
	out, ok := h.run[key]
	if !ok {
		h.t.Errorf("fake VM cannot run %q", key)
		return nil, nil, &lab.ExitError{Code: 127}
	}
	return []byte(out), nil, nil
}

// unquote reverses lab.ShellQuote: words split at spaces outside single
// quotes, with \' as a quote.
func unquote(t *testing.T, s string) []string {
	var out []string
	var w strings.Builder
	quoted := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\'':
			quoted = !quoted
		case !quoted && c == '\\' && i+1 < len(s):
			i++
			w.WriteByte(s[i])
		case !quoted && c == ' ':
			out = append(out, w.String())
			w.Reset()
		default:
			w.WriteByte(c)
		}
	}
	out = append(out, w.String())
	if q, err := lab.ShellQuote(out); err != nil || q != s {
		t.Fatalf("cannot unquote %q", s)
	}
	return out
}
