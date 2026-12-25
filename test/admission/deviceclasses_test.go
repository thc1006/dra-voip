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

// driverClasses are DeviceClasses of other drivers' charts: NVIDIA
// (kubernetes-sigs/dra-driver-nvidia-gpu a624b6ac7), AMD
// (ROCm/k8s-gpu-dra-driver e9b56d90c), Intel
// (intel/intel-resource-drivers-for-kubernetes 31035ee2c) and
// kubernetes-sigs/dra-example-driver bc58f5cfc.
var driverClasses = map[string][]string{
	"gpu.nvidia.com":       {`device.driver == 'gpu.nvidia.com' && device.attributes['gpu.nvidia.com'].type == 'gpu'`},
	"mig.nvidia.com":       {`device.driver == 'gpu.nvidia.com' && device.attributes['gpu.nvidia.com'].type == 'mig'`},
	"admin.gpu.nvidia.com": {`device.driver == 'gpu.nvidia.com' && device.attributes['gpu.nvidia.com'].type == 'admin'`},
	"vfio.gpu.nvidia.com":  {`device.driver == 'gpu.nvidia.com' && device.attributes['gpu.nvidia.com'].type == 'vfio'`},
	"compute-domain-channel.nvidia.com": {`device.driver == 'compute-domain.nvidia.com' && ` +
		`device.attributes['compute-domain.nvidia.com'].type == 'imex-channel'`},
	"compute-domain-daemon.nvidia.com": {`device.driver == 'compute-domain.nvidia.com' && ` +
		`device.attributes['compute-domain.nvidia.com'].type == 'daemon'`},
	"compute-domain-default-channel.nvidia.com": {`device.driver == 'compute-domain.nvidia.com' && ` +
		`device.attributes['compute-domain.nvidia.com'].type == 'channel' && device.attributes['compute-domain.nvidia.com'].id == 0`},
	"gpu.amd.com": {`device.driver == 'gpu.amd.com'`},
	"gpu.amd.com-spx": {"device.driver == 'gpu.amd.com' && (!has(device.attributes[\"gpu.amd.com\"].computePartition) ||\n" +
		` device.attributes["gpu.amd.com"].computePartition == "spx")`},
	"gpu.intel.com": {`device.driver == "gpu.intel.com"`,
		`device.attributes["gpu.intel.com"].driver == 'i915' || device.attributes["gpu.intel.com"].driver == 'xe'`},
	"gaudi.intel.com": {`device.driver == "gaudi.intel.com"`},
	"qat.intel.com":   {`device.driver == "qat.intel.com"`},
	"gpu.example.com": {`device.driver == 'gpu.example.com'`},
}

// refusedClasses are DeviceClasses that the policy refuses.
var refusedClasses = map[string][]string{
	"empty":       nil,
	"attributes":  {`device.attributes["gpu.example.com"].model == "a"`},
	"voip":        {`device.driver == "dra.voip"`},
	"voip-and":    {`device.driver == 'dra.voip' && device.attributes['dra.voip'].block == 1`},
	"or":          {`device.driver == "gpu.example.com" || device.driver == "dra.voip"`},
	"and-or":      {`device.driver == "gpu.example.com" && false || true`},
	"two-groups":  {`device.driver == "gpu.example.com" && (true) || (true)`},
	"paren-text":  {`device.driver == 'gpu.example.com' && ('(' == '') || (')' != '')`},
	"paren-text2": {`device.driver == 'gpu.example.com' && ("(" == "") || (")" != "")`},
	"quote-text":  {`device.driver == 'gpu.example.com' && '"' == '' || '"' != ''`},
	"quote-text2": {`device.driver == 'gpu.example.com' && "'" == "" || "'" != ""`},
	"conditional": {`device.driver == "gpu.example.com" && false ? false : true`},
	"second":      {`device.attributes["gpu.example.com"].model == "a" && device.driver == "gpu.example.com"`},
	"not":         {`!(device.driver == "gpu.example.com" && false)`},
	"not-equal":   {`device.driver != "gpu.example.com"`},
	"swapped":     {`"gpu.example.com" == device.driver`},
	"is-false":    {`device.driver == 'gpu.example.com' == false`},
	// The policy reads no selector with a comment, a backslash or a
	// triple quote.
	"comment":      {`device.driver == 'gpu.example.com' && true // a`},
	"backslash":    {`device.driver == 'gpu.example.com' && device.attributes['gpu.example.com'].model == 'a\\b'`},
	"triple-quote": {`device.driver == 'gpu.example.com' && device.attributes['gpu.example.com'].model == '''a'''`},
	"three-double": {`device.driver == 'gpu.example.com' && device.attributes['gpu.example.com'].model == """a"""`},
	"optional":     {`device.driver == 'gpu.example.com' && device.attributes['gpu.example.com'].?model.orValue('') == 'a'`},
	"five-deep":    {`device.driver == 'gpu.example.com' && (((((true)))))`},
}

func TestDeviceClassRegex(t *testing.T) {
	e := startEnv(t)
	install(t, e)
	admin := kubeadmAdmin(e)
	list := collection("resource.k8s.io/v1", "DeviceClass", "")
	const (
		other = "a device class other than dra.voip has a selector that starts with device.driver =="
		ours  = "the class dra.voip keeps its selector of the driver dra.voip"
	)
	untilDenied(t, admin, http.MethodPost, list, deviceClass("empty"), other)
	// A cluster may serve resource.k8s.io/v1beta2 too.
	beta := deviceClass("empty")
	beta["apiVersion"] = "resource.k8s.io/v1beta2"
	denied(t, admin, http.MethodPost, collection("resource.k8s.io/v1beta2", "DeviceClass", ""), beta, other)
	for name, expressions := range refusedClasses {
		denied(t, admin, http.MethodPost, list, deviceClass(name, expressions...), other)
	}
	for name, expressions := range driverClasses {
		allowed(t, admin, http.MethodPost, list, deviceClass(name, expressions...))
	}
	allowed(t, admin, http.MethodPost, list, deviceClass("gpu-2", `device.attributes["gpu.example.com"].model == "a"`, `device.driver == 'gpu.example.com'`))
	allowed(t, admin, http.MethodPost, list, deviceClass("four-deep", `device.driver == 'gpu.example.com' && ((((true || false))))`))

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
