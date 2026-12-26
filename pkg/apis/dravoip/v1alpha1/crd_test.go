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

package v1alpha1

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-api/pkg/apis/apiextensions/v1"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1conversion "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	crdvalidation "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel/model"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/listtype"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
	"k8s.io/apiserver/pkg/cel/common"
	"sigs.k8s.io/yaml"
)

type crd struct {
	props *apiextensions.JSONSchemaProps
	s     *structuralschema.Structural
}

// parseCRD decodes a CRD and checks it as the API server does on create,
// including the estimated cost of its rules.
func parseCRD(b []byte) (crd, error) {
	var v1 apiextensionsv1.CustomResourceDefinition
	if err := yaml.UnmarshalStrict(b, &v1); err != nil {
		return crd{}, err
	}
	apiextensionsv1.SetObjectDefaults_CustomResourceDefinition(&v1)
	var in apiextensions.CustomResourceDefinition
	if err := apiextensionsv1conversion.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(&v1, &in, nil); err != nil {
		return crd{}, err
	}
	in.Status.StoredVersions = []string{in.Spec.Versions[0].Name}
	if errs := crdvalidation.ValidateCustomResourceDefinition(context.Background(), &in); len(errs) > 0 {
		return crd{}, errs.ToAggregate()
	}
	s, err := structuralschema.NewStructural(in.Spec.Validation.OpenAPIV3Schema)
	return crd{in.Spec.Validation.OpenAPIV3Schema, s}, err
}

// validate prunes and defaults obj, and old if not nil, then validates the
// create, or the update from old, as the API server does: schema and list
// types with ratcheting, then the CEL rules unless an error blocks them.
func validate(t *testing.T, path string, obj, old map[string]any) field.ErrorList {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	c, err := parseCRD(b)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	sv, _, err := validation.NewSchemaValidator(c.props)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range []map[string]any{obj, old} {
		if o != nil {
			pruning.Prune(o, c.s, true)
			defaulting.Default(o, c.s)
		}
	}
	var errs field.ErrorList
	var opts []cel.Option
	if old == nil {
		errs = validation.ValidateCustomResource(nil, obj, sv)
	} else {
		co := common.NewCorrelatedObject(obj, old, &model.Structural{Structural: c.s})
		errs = validation.ValidateCustomResourceUpdate(nil, obj, old, sv, validation.WithRatcheting(co))
		opts = append(opts, cel.WithRatcheting(co))
	}
	if old == nil || len(listtype.ValidateListSetsAndMaps(nil, c.s, old)) == 0 {
		errs = append(errs, listtype.ValidateListSetsAndMaps(nil, c.s, obj)...)
	}
	for _, e := range errs {
		switch e.Type {
		case field.ErrorTypeNotSupported, field.ErrorTypeRequired, field.ErrorTypeTooLong,
			field.ErrorTypeTooMany, field.ErrorTypeTypeInvalid:
			return errs
		}
	}
	celErrs, _ := cel.NewValidator(c.s, true, celconfig.PerCallLimit).
		Validate(t.Context(), nil, c.s, obj, old, celconfig.RuntimeCELCostBudget, opts...)
	return append(errs, celErrs...)
}

// errorAt reports whether errs has an error of type typ at path.
func errorAt(errs field.ErrorList, typ field.ErrorType, path string) bool {
	for _, e := range errs {
		if e.Field == path && (typ == "" || e.Type == typ) {
			return true
		}
	}
	return false
}

func TestValidateHarness(t *testing.T) {
	const w = "testdata/widgets.yaml"
	widget := func(spec map[string]any) map[string]any {
		return map[string]any{"apiVersion": "test.dra.voip/v1", "kind": "Widget",
			"metadata": map[string]any{"name": "w"}, "spec": spec}
	}
	part := []any{map[string]any{"id": "p"}}
	obj := widget(map[string]any{"name": "abc", "unknown": 1})
	if errs := validate(t, w, obj, nil); len(errs) > 0 {
		t.Errorf("valid widget: %v", errs)
	}
	spec := obj["spec"].(map[string]any)
	if _, ok := spec["unknown"]; ok || spec["size"] != int64(0) || len(spec["parts"].([]any)) != 0 {
		t.Errorf("after pruning and defaulting: %v", spec)
	}
	for _, c := range []struct {
		name     string
		obj, old map[string]any
		want     field.ErrorType
		at       string
	}{
		{"too long", widget(map[string]any{"name": "abcd"}), nil, field.ErrorTypeTooLong, "spec.name"},
		{"rule", widget(map[string]any{"size": int64(1)}), nil, field.ErrorTypeInvalid, "spec"},
		{"list map key twice", widget(map[string]any{"parts": append(part, part...)}), nil,
			field.ErrorTypeDuplicate, "spec.parts[1]"},
		{"transition rule", widget(map[string]any{"size": int64(1), "parts": part}),
			widget(map[string]any{"size": int64(2), "parts": part}), field.ErrorTypeInvalid, "spec"},
	} {
		if errs := validate(t, w, c.obj, c.old); !errorAt(errs, c.want, c.at) {
			t.Errorf("%s: want %q at %s, got %v", c.name, c.want, c.at, errs)
		}
	}
	// A blocking error skips the rules; an unchanged invalid value ratchets.
	if errs := validate(t, w, widget(map[string]any{"name": "abcd", "size": int64(1)}), nil); errorAt(errs, "", "spec") {
		t.Errorf("rules ran after a blocking error: %v", errs)
	}
	old := widget(map[string]any{"name": "abcd"})
	if errs := validate(t, w, widget(map[string]any{"name": "abcd", "size": int64(1), "parts": part}), old); len(errs) > 0 {
		t.Errorf("unchanged invalid name: %v", errs)
	}
}

// An object stored with an empty node, UID or requester still takes updates.
func TestStoredEmptyFields(t *testing.T) {
	hr, bq, re, rd := holderRelease(), blockQuarantine(), relayEpoch(), relayDrain()
	for _, c := range []struct {
		crd    string
		stored map[string]any
		empty  []string
		path   string // the field the update writes
		value  any
	}{
		{hrCRD, toMap(t, &hr), []string{"spec.node", "spec.claimUID"}, "status.result", "Cleared"},
		{bqCRD, toMap(t, &bq), []string{"spec.node"}, "metadata.labels", map[string]any{"k": "v"}},
		{reCRD, toMap(t, &re), []string{"spec.node", "spec.claimUID", "spec.podUID"}, "status.node.phase", "Serving"},
		{rdCRD, toMap(t, &rd), []string{"spec.requester"}, "spec.force", true},
	} {
		for _, f := range c.empty {
			set(c.stored, f, "")
		}
		obj := runtime.DeepCopyJSON(c.stored)
		set(obj, c.path, c.value)
		if errs := validate(t, c.crd, obj, c.stored); len(errs) > 0 {
			t.Errorf("%s: update of a stored object: %v", c.crd, errs)
		}
	}
}

func TestParseCRDRejects(t *testing.T) {
	b, err := os.ReadFile("testdata/widgets.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parseCRD(b); err != nil {
		t.Fatalf("widgets.yaml: %v", err)
	}
	for rule, want := range map[string]string{
		"self.size >=": "compilation failed",
		"self.tags.all(x, self.tags.all(y, x == y))": "exceeds budget",
	} {
		_, err := parseCRD(bytes.Replace(b, []byte("self.size >= oldSelf.size"), []byte(rule), 1))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("rule %q: error %v, want %q", rule, err, want)
		}
	}
}
