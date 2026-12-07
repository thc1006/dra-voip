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
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/test/media/lab"
)

// clusterHost is a build host whose phases are the ssh keys and the
// cluster.
func clusterHost(t *testing.T, vm func(e Env) func(vm, cmd string) ([]byte, error)) (*buildHost, error) {
	l := newBuildHost(t)
	if vm != nil {
		l.tl.vm = vm(l.e)
	}
	forUp(t, sshKeys, upPhase{"cluster", clusterPhase})
	return l, l.up()
}

// vmCmds returns the commands up ran on vm, without the pushes.
func vmCmds(l *buildHost, vm string) []string {
	var out []string
	for _, c := range l.h.calls {
		if c[0] == "ssh" && vmOf(c[len(c)-3]) == vm {
			if a := unquote(l.h.t, c[len(c)-1]); a[0] != "sh" {
				out = append(out, strings.Join(a, " "))
			}
		}
	}
	return out
}

func TestClusterWaitsForCRI(t *testing.T) {
	tries := 0
	l, err := clusterHost(t, func(Env) func(vm, cmd string) ([]byte, error) {
		return func(vm, cmd string) ([]byte, error) {
			if vm == "cp" && cmd == "sudo crictl info" {
				switch tries++; tries {
				case 1:
					return nil, &lab.ExitError{Code: 1, Stderr: "connect: connection refused"}
				case 2:
					return []byte(criInfoJSON(false, true)), nil
				}
			}
			return nil, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := vmCmds(l, "cp"); tries != 3 || got[3] != "sudo timeout 900 kubeadm init --config /var/lib/dravoip/kubeadm/config/init.json" ||
		!l.e.Now().Equal(testNow.Add(2*criRetry)) {
		t.Errorf("%d tries, at %v, on cp %q", tries, l.e.Now(), got)
	}
	for name, info := range map[string]string{"never ready": criInfoJSON(false, true), "cgroupfs": criInfoJSON(true, false)} {
		t.Run(name, func(t *testing.T) {
			l, err := clusterHost(t, func(Env) func(vm, cmd string) ([]byte, error) {
				return func(vm, cmd string) ([]byte, error) {
					if vm == "cp" && cmd == "sudo crictl info" {
						return []byte(info), nil
					}
					return nil, nil
				}
			})
			if err == nil || !strings.Contains(err.Error(), "the CRI of cp is not ready in 2m0s") {
				t.Errorf("up: %v", err)
			}
			for _, c := range vmCmds(l, "cp") {
				if strings.Contains(c, "kubeadm") {
					t.Errorf("ran %q", c)
				}
			}
		})
	}
}

func TestClusterSequence(t *testing.T) {
	l, err := clusterHost(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"cp":       {"sudo crictl info", "sudo timeout 900 kubeadm init --config " + kubeadmDir + "/init.json", "sudo cat -- /etc/kubernetes/pki/ca.crt"},
		"worker-a": {"sudo crictl info", "sudo timeout 900 kubeadm join --config " + kubeadmDir + "/join.json"},
		"ua-1":     nil,
	}
	for vm, w := range want {
		if got := vmCmds(l, vm); strings.Join(got, ";") != strings.Join(w, ";") {
			t.Errorf("on %s: %q", vm, got)
		}
	}
	var join struct {
		Discovery struct {
			BootstrapToken struct {
				Token        string   `json:"token"`
				CACertHashes []string `json:"caCertHashes"`
			} `json:"bootstrapToken"`
		} `json:"discovery"`
	}
	if err := json.Unmarshal([]byte(l.tl.vmFS["worker-b"][kubeadmDir+"/join.json"]), &join); err != nil {
		t.Fatal(err)
	}
	hash, _ := lab.CACertHash(testCA)
	if b := join.Discovery.BootstrapToken; len(b.CACertHashes) != 1 || b.CACertHashes[0] != hash || b.Token == "" ||
		!strings.Contains(l.tl.vmFS["cp"][kubeadmDir+"/init.json"], b.Token) {
		t.Errorf("join %+v", b)
	}
}

func TestClusterTokenNotLogged(t *testing.T) {
	var log bytes.Buffer
	var token string
	l := newBuildHost(t)
	l.e.Log = &log
	l.tl.vm = func(vm, cmd string) ([]byte, error) {
		if vm == "worker-b" && strings.Contains(cmd, "kubeadm join") {
			token = strings.Split(strings.Split(l.tl.vmFS["cp"][kubeadmDir+"/init.json"], `"token": "`)[1], `"`)[0]
			return nil, &lab.ExitError{Code: 1, Stderr: "bad token " + token}
		}
		return nil, nil
	}
	forUp(t, sshKeys, upPhase{"cluster", clusterPhase})
	err := l.up()
	if err == nil || token == "" || strings.Contains(err.Error(), token) || strings.Contains(log.String(), token) || !strings.Contains(err.Error(), "<token>") {
		t.Errorf("up: %v; token %q", err, token)
	}
}
