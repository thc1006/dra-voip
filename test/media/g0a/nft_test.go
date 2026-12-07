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

package g0a

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thc1006/dra-voip/test/media/containers"
	"github.com/thc1006/dra-voip/test/media/topology"
)

// fakeNftclock answers as nftclock does and appends each command to the
// file in $1.
const fakeNftclock = `while read -r verb rest; do
	echo "$verb $rest" >> "$1"
	case $verb in
	prep) echo "echo prep $rest"; echo ok ;;
	inject) id=${rest%% *}; echo "echo $id ${rest#* }"; echo "inject $id 1000000000 1000500000" ;;
	*) echo "error $verb unknown command" ;;
	esac
done
echo bye >&2`

// nftRuntime runs script as the attached container and records its argv.
func nftRuntime(t *testing.T, script string) (*containers.Runtime, *[]string, string) {
	log := filepath.Join(t.TempDir(), "commands")
	var argv []string
	return &containers.Runtime{Name: "podman", Attach: func(ctx context.Context, args ...string) *exec.Cmd {
		argv = args
		return exec.CommandContext(ctx, "sh", "-c", script, "sh", log)
	}}, &argv, log
}

func testNFTSpec() containers.Spec {
	return nftSpec(topology.G0a(), map[string]string{runLabel: "r1"}, "/bin/nftclock")
}

func TestStartNFT(t *testing.T) {
	rt, argv, log := nftRuntime(t, fakeNftclock)
	n, err := StartNFT(t.Context(), rt, testNFTSpec())
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := n.Close()
	if err != nil || stderr != "bye\n" {
		t.Errorf("Close = %q, %v; want the container's stderr", stderr, err)
	}
	want := "run -i --rm --pull=never --name dravoip-g0a-nft-helper --label io.dravoip.run=r1 --memory=16g --memory-swap=16g" +
		" --network container:dravoip-g0a-relay-1 --cap-add NET_ADMIN -v /bin/nftclock:/usr/local/bin/nftclock:ro " +
		NftHelperImage + " nftclock"
	if got := strings.Join(*argv, " "); got != want {
		t.Errorf("argv\n got %s\nwant %s", got, want)
	}
	b, _ := os.ReadFile(log)
	if got := string(b); got != "prep add table inet dravoip\nprep add chain inet dravoip in { type filter hook input priority 0; }\n" {
		t.Errorf("nftclock got:\n%s", got)
	}
}

func TestStartNFTPrepError(t *testing.T) {
	rt, _, _ := nftRuntime(t, `read -r l; echo "detail prep Error: Could not process rule: Operation not permitted"
		echo "error prep Error: Could not process rule: Operation not permitted"; cat >/dev/null`)
	n, err := StartNFT(t.Context(), rt, testNFTSpec())
	if err == nil || !strings.Contains(err.Error(), "Operation not permitted") {
		t.Errorf("StartNFT error = %v, want nft's", err)
	}
	if _, err := n.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

func TestNFTNoReply(t *testing.T) {
	old := nftTimeout
	nftTimeout = 100 * time.Millisecond
	t.Cleanup(func() { nftTimeout = old })
	rt, _, _ := nftRuntime(t, "exec sleep 30")
	start := time.Now()
	n, err := StartNFT(t.Context(), rt, testNFTSpec())
	if err == nil || !strings.Contains(err.Error(), "no reply") {
		t.Errorf("StartNFT error = %v, want no reply", err)
	}
	if _, err := n.Close(); err == nil {
		t.Error("Close of a container that ignored its stdin: no error")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %v", d)
	}
}
