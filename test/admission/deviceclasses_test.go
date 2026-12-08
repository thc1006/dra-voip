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
	"net/http"
	"testing"
)

// deviceClass returns a DeviceClass named name with one selector per
// expression.
func deviceClass(name string, expressions ...string) map[string]any {
	var selectors []any
	for _, x := range expressions {
		selectors = append(selectors, map[string]any{"cel": map[string]any{"expression": x}})
	}
	return map[string]any{"apiVersion": "resource.k8s.io/v1", "kind": "DeviceClass",
		"metadata": map[string]any{"name": name}, "spec": map[string]any{"selectors": selectors}}
}

func TestDeviceClassRegex(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin := kubeadmAdmin(e)
	list := collection("resource.k8s.io/v1", "DeviceClass", "")
	const (
		other = "a device class other than dra.voip has a selector that is exactly"
		ours  = "the class dra.voip keeps its selector of the driver dra.voip"
	)
	untilDenied(t, admin, http.MethodPost, list, deviceClass("empty"), other)
	// A cluster may serve resource.k8s.io/v1beta1 too.
	beta := deviceClass("empty")
	beta["apiVersion"] = "resource.k8s.io/v1beta1"
	denied(t, admin, http.MethodPost, collection("resource.k8s.io/v1beta1", "DeviceClass", ""), beta, other)
	for _, x := range []string{
		`device.driver == "dra.voip"`,
		`device.driver == 'dra.voip'`,
		`device.driver ==  "gpu.example.com"`,
		`device.driver == "gpu.example.com" && device.attributes["gpu.example.com"].model == "a"`,
		`device.driver != "gpu.example.com"`,
		`"gpu.example.com" == device.driver`,
	} {
		denied(t, admin, http.MethodPost, list, deviceClass("gpu", x), other)
	}
	allowed(t, admin, http.MethodPost, list, deviceClass("gpu", `device.driver == "gpu.example.com"`))
	allowed(t, admin, http.MethodPost, list, deviceClass("gpu-2", `device.attributes["gpu.example.com"].model == "a"`, `device.driver == 'gpu.example.com'`))

	// The chart's own class.
	path := list + "/dra.voip"
	labeled := getObject(t, admin, path)
	labeled["metadata"].(map[string]any)["labels"] = map[string]any{"a": "b"}
	allowed(t, admin, http.MethodPut, path, labeled)
	extended := getObject(t, admin, path)
	extended["spec"].(map[string]any)["extendedResourceName"] = "example.com/endpoint"
	denied(t, admin, http.MethodPut, path, extended, ours)
	denied(t, admin, http.MethodPut, path, deviceClass("dra.voip", `device.driver == 'dra.voip'`), ours)
}
