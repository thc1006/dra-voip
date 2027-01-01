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

package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thc1006/dra-voip/experimental/voice"
	"github.com/thc1006/dra-voip/experimental/voice/substrate"
	"github.com/thc1006/dra-voip/experimental/voice/wire"
	"github.com/thc1006/dra-voip/test/media/inject"
)

const actorJSON = `{"metadata":{"uid":"11000000-0000-4000-8000-000000000001","name":"agent","atespace":"lab","version":"9"},
	"actorTemplate":{"name":"voice","atespace":"lab"},
	"status":{"state":"ACTOR_STATE_RUNNING","lastAssignedGeneration":1,"workerAssignment":{"workerNamespace":"workers","workerPool":"pool",
		"workerPodUid":"22000000-0000-4000-8000-000000000002","actorActivationUid":"33000000-0000-4000-8000-000000000003",
		"sandboxRuntime":{"sandboxClass":"gvisor"}}}}`

// kubectlAte shows the Actor of the file beside it. PORT is the worker's.
const kubectlAte = `#!/bin/sh
case "$*" in
"get actor agent -a lab -o json") exec cat "${0%/*}/actor" ;;
"proxy actor agent 0:8080 -a lab --address 127.0.0.1")
	echo "Proxying 127.0.0.1:PORT -> lab/agent:8080" >&2
	exec sleep 60 ;;
esac
exit 1
`

// TestActor has the Actor change while its worker makes the reply, which the
// caller must then not hear.
func TestActor(t *testing.T) {
	for _, tc := range []struct{ name, old, now string }{
		{"no change", "", ""},
		{"other Actor", `"11000000`, `"44000000`},
		{"other worker", `"22000000`, `"44000000`},
		{"other activation", `"33000000`, `"44000000`},
		{"other version", `"9"`, `"10"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			show := func(actor string) {
				if err := os.WriteFile(filepath.Join(dir, "actor"), []byte(actor), 0o600); err != nil {
					t.Error(err)
				}
			}
			show(actorJSON)
			worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				turn, err := wire.Decode(r.Body)
				if err != nil {
					t.Error(err)
				}
				show(strings.Replace(actorJSON, tc.old, tc.now, 1))
				_ = json.NewEncoder(w).Encode(turn)
			}))
			defer worker.Close()
			_, workerPort, _ := strings.Cut(worker.Listener.Addr().String(), ":")
			program := filepath.Join(dir, "kubectl-ate")
			if err := os.WriteFile(program, []byte(strings.Replace(kubectlAte, "PORT", workerPort, 1)), 0o700); err != nil {
				t.Fatal(err)
			}
			client := substrate.Client{Binary: program, Atespace: "lab", Namespace: "workers", Pool: "pool", Runtime: "gvisor"}
			l := start(t, &Endpoint{Worker: voice.ActorBackend{Client: client, Name: "agent", UID: "11000000-0000-4000-8000-000000000001"},
				Budget: limit, Audio: inject.PCMU(660, 8000, 5), Session: voice.Config{Live: true}})
			to := l.answer()
			l.ack(to)
			if tc.old == "" {
				l.event("start", 1)
				l.reply(l.e.Audio)
			} else {
				l.event("worker-unavailable", 1)
				l.reply(inject.PCMU(440, 8000, 12))
			}
			l.silent()
			l.bye(to)
			l.served()
		})
	}
}
