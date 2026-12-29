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

package admission

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
)

// TestServe serves a kube-apiserver with the chart to a test of another
// package until its stdin ends. Set 7 has the member DRAVOIP_SERVE_MEMBER, an
// IP:port, and a Ready relay on worker-a, where the DRAVOIP_SERVE_DRAINS
// relays drain-<i> have the RelayEpochs re-<100+i>. File descriptor 3 gets
// the URL, where every client is an administrator, and voip-controller's
// arguments.
func TestServe(t *testing.T) {
	member, err := netip.ParseAddrPort(os.Getenv("DRAVOIP_SERVE_MEMBER"))
	if err != nil {
		t.Skip("run by TestControllerHandover in test/media/kamailiocfg")
	}
	e := startEnv(t)
	install(t, e, slices.Concat(withRelayImage, withKamailio)...)
	admin := kubeadmAdmin(e)
	sa := setAuthority("set-7")
	spec := sa["spec"].(map[string]any)
	spec["setID"], spec["member"] = 7, "udp:"+member.String()
	mustCreate(t, admin, sa)
	eo := endpointOwnership("worker-a")
	ip := member.Addr().String()
	eo["metadata"].(map[string]any)["name"] = "demo." + ip
	spec = eo["spec"].(map[string]any)
	spec["localIP"] = ip
	spec["blocks"] = []any{map[string]any{"name": blockName(7), "advertisedIP": ip, "mediaFirst": 20100, "mediaLast": 20103,
		"gateIngress":  map[string]any{"transport": "UDP", "bindIP": ip, "port": member.Port()},
		"relayBackend": map[string]any{"transport": "TCP", "bindIP": "127.0.0.1", "port": 26001}, "kamailioSetID": 7, "authority": "dra"}}
	mustCreate(t, admin, eo)
	mustCreate(t, e.Admin(), map[string]any{"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": "worker-a"}})
	relay, uid := runningRelay(t, e, "relay-7")
	registrable(t, e, 7, uid)
	relayStatus(t, e, relay, true)
	drains, _ := strconv.Atoi(os.Getenv("DRAVOIP_SERVE_DRAINS"))
	for i := range drains {
		_, uid := runningRelay(t, e, fmt.Sprintf("drain-%d", i))
		registrable(t, e, 100+i, uid)
	}

	var d appsv1.Deployment
	fromObject(t, getObject(t, admin, collection("apps/v1", "Deployment", system)+"/voip-controller"), &d)
	u, err := url.Parse(e.url)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(&httputil.ReverseProxy{Transport: e.admin.Transport, FlushInterval: -1,
		Rewrite: func(r *httputil.ProxyRequest) { r.SetURL(u) }})
	defer front.Close()
	defer front.CloseClientConnections()
	out := os.NewFile(3, "served")
	if err := json.NewEncoder(out).Encode(map[string]any{"URL": front.URL, "Args": d.Spec.Template.Spec.Containers[0].Args}); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}
