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

package chart

import (
	"bytes"
	"os"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/thc1006/dra-voip/config/kamailio"
)

// The chart's g2.cfg is the one the Kamailio tests run.
func TestKamailioCfg(t *testing.T) {
	b, err := os.ReadFile("files/g2.cfg")
	if err != nil || !bytes.Equal(b, kamailio.G2) {
		t.Errorf("files/g2.cfg differs from config/kamailio/g2.cfg (%v): cp config/kamailio/g2.cfg deployments/helm/dra-voip/files/", err)
	}
	var cm corev1.ConfigMap
	objs := mustRender(t)
	if ns := get(t, objs, "ConfigMap", "kamailio-cfg", &cm); ns != "kamailio" || cm.Data["g2.cfg"]+"\n" != string(kamailio.G2) ||
		cm.Data["ua.list"] != "1 192.0.2.0 24 0\n" {
		t.Errorf("ConfigMap kamailio-cfg in %q with ua.list %q and g2.cfg equal %v", ns, cm.Data["ua.list"], cm.Data["g2.cfg"]+"\n" == string(kamailio.G2))
	}
}

func TestKamailioValues(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"--set", "kamailio.listen=192.0.2.1"}, `kamailio.listen must be IPv4:port, not "192.0.2.1"`},
		{[]string{"--set", "kamailio.uaList="}, "kamailio.uaList: list the UAs' addresses"},
	} {
		if _, err := render(t, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("render %q: %v, want %q", c.args, err, c.want)
		}
	}
	// None of it with witness source none.
	for _, o := range mustRender(t, "--set", "witness.source=none", "--set", "kamailio.listen=", "--set", "images.executor=") {
		if o.namespace == "kamailio" {
			t.Errorf("with witness source none: %s %s/%s", o.kind, o.namespace, o.name)
		}
	}
}
