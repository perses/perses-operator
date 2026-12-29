// Copyright The Perses Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package common

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	persesv1alpha2 "github.com/perses/perses-operator/api/v1alpha2"
)

func persesIn(namespace string) *persesv1alpha2.Perses {
	return &persesv1alpha2.Perses{ObjectMeta: metav1.ObjectMeta{Name: "perses", Namespace: namespace}}
}

func TestParseInstanceTrust(t *testing.T) {
	tests := []struct {
		name      string
		flag      string
		operator  string
		trusted   []string
		untrusted []string
	}{
		{name: "defaults to operator namespace", operator: "coo", trusted: []string{"coo"}, untrusted: []string{"tenant", ""}},
		{name: "unknown operator namespace trusts nothing", untrusted: []string{"coo", "tenant", ""}},
		{name: "explicit list replaces default", flag: "a, b", operator: "coo", trusted: []string{"a", "b"}, untrusted: []string{"coo"}},
		{name: "wildcard trusts all", flag: "*", operator: "coo", trusted: []string{"coo", "tenant"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			trust := ParseInstanceTrust(tt.flag, tt.operator)
			for _, ns := range tt.trusted {
				assert.True(t, trust.IsTrusted(persesIn(ns)), "namespace %q should be trusted", ns)
			}
			for _, ns := range tt.untrusted {
				assert.False(t, trust.IsTrusted(persesIn(ns)), "namespace %q should not be trusted", ns)
			}
		})
	}
}

func TestNilInstanceTrust(t *testing.T) {
	var trust *InstanceTrust
	assert.False(t, trust.IsTrusted(persesIn("coo")))
	assert.True(t, trust.CanReceiveFrom(persesIn("tenant"), "tenant"))
	assert.False(t, trust.CanReceiveFrom(persesIn("tenant"), "other"))
	assert.False(t, trust.CanReceiveFrom(persesIn("tenant"), ""))
}

func TestInstanceTrustFilter(t *testing.T) {
	trust := NewInstanceTrust([]string{"coo"})
	instances := []persesv1alpha2.Perses{*persesIn("coo"), *persesIn("tenant-a"), *persesIn("tenant-b")}

	allowed, skipped := trust.Filter(instances, "tenant-a")
	assert.Equal(t, []string{"coo", "tenant-a"}, namespacesOf(allowed))
	assert.Equal(t, []string{"tenant-b/perses"}, skipped)

	// Cluster-scoped resources only go to trusted instances.
	allowed, skipped = trust.Filter(instances, "")
	assert.Equal(t, []string{"coo"}, namespacesOf(allowed))
	assert.Equal(t, []string{"tenant-a/perses", "tenant-b/perses"}, skipped)
}

func namespacesOf(instances []persesv1alpha2.Perses) []string {
	var out []string
	for _, p := range instances {
		out = append(out, p.Namespace)
	}
	return out
}

func kubernetesAuthPerses(namespace string) persesv1alpha2.Perses {
	p := persesIn(namespace)
	p.Spec.ContainerPort = ptr.To(int32(8080))
	p.Spec.Client = &persesv1alpha2.Client{KubernetesAuth: &persesv1alpha2.KubernetesAuth{Enable: ptr.To(true)}}
	return *p
}

// The operator's ServiceAccount token must never be sent to a Perses instance
// that a tenant could have created.
func TestBuildClientKubernetesAuthRequiresTrustedNamespace(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte("operator-token"), 0o600))
	reader := fake.NewClientBuilder().WithScheme(newScheme()).Build()

	factory := NewWithConfig(NewInstanceTrust([]string{"coo"}))
	factory.tokenPath = tokenFile

	c, err := factory.buildClient(context.Background(), reader, kubernetesAuthPerses("tenant"))
	require.ErrorContains(t, err, "kubernetesAuth is not allowed")
	assert.Nil(t, c)

	c, err = factory.buildClient(context.Background(), reader, kubernetesAuthPerses("coo"))
	require.NoError(t, err)
	assert.Equal(t, "Bearer operator-token", c.RESTClient().Headers["Authorization"])
}

func TestBuildClientWithoutKubernetesAuthIgnoresTrust(t *testing.T) {
	reader := fake.NewClientBuilder().WithScheme(newScheme()).Build()
	factory := NewWithConfig(nil)

	p := persesIn("tenant")
	c, err := factory.buildClient(context.Background(), reader, *p)
	require.NoError(t, err)
	assert.Empty(t, c.RESTClient().Headers["Authorization"])
}
