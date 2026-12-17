/*
Copyright 2026.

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

package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	onesv1alpha1 "github.com/aviznetworks/aviz-operator/api/v1alpha1"
)

func TestAllowedNamespaces(t *testing.T) {
	dir := t.TempDir()
	own, empty, missing := filepath.Join(dir, "own"), filepath.Join(dir, "empty"), filepath.Join(dir, "missing")
	const ownNS, teamA, teamB = "operator-ns", "team-a", "team-b"
	for file, content := range map[string]string{own: ownNS, empty: "\n"} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		setting, file string
		want          []string // nil for an error
	}{
		{"", own, []string{ownNS}},
		{" , ", own, []string{ownNS}},
		{teamA, own, []string{teamA}},
		{teamA + ", " + teamB + ",", own, []string{teamA, teamB}},
		{teamA, missing, []string{teamA}},
		{"", missing, nil},
		{"", empty, nil},
	} {
		t.Setenv("ONES_ALLOWED_NAMESPACES", tc.setting)
		got, err := allowedNamespaces(tc.file)
		if (err != nil) != (tc.want == nil) || !slices.Equal(got, tc.want) {
			t.Errorf("ONES_ALLOWED_NAMESPACES=%q: got %v, %v; want %v", tc.setting, got, err, tc.want)
		}
	}
}

func TestIgnoredObjects(t *testing.T) {
	in := func(ns string) metav1.ObjectMeta { return metav1.ObjectMeta{Namespace: ns, Name: "blue"} }
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&onesv1alpha1.Tenant{ObjectMeta: in("allowed")}, &onesv1alpha1.Tenant{ObjectMeta: in("other")},
		&onesv1alpha1.GPUAllocation{ObjectMeta: in("other")}, &onesv1alpha1.VPCPeering{ObjectMeta: in("other")},
		&onesv1alpha1.FabricNetworkPolicy{ObjectMeta: in("other")},
	).Build()
	want := []string{"FabricNetworkPolicy other/blue", "GPUAllocation other/blue",
		"Tenant other/blue", "VPCPeering other/blue"}
	if got, err := ignoredObjects(t.Context(), c, []string{"allowed"}); err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v; want %v", got, err, want)
	}
}
