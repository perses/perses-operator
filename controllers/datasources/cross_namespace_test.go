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

package datasources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/perses/perses-operator/api/v1alpha2"
	"github.com/perses/perses-operator/internal/perses/common"
	v1 "github.com/perses/perses/pkg/client/api/v1"
	clientconfig "github.com/perses/perses/pkg/client/config"
	model "github.com/perses/perses/pkg/model/api/v1"
	speccommon "github.com/perses/spec/go/common"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// A tenant's PersesDatasource must not make the operator copy a Secret from
// another namespace into Perses, where the datasource proxy would send it to
// a tenant-controlled URL.
func TestDatasourceRejectsSecretInAnotherNamespace(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))

	victim := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "cloud-credentials", Namespace: "kube-system"},
		Data:       map[string][]byte{"key": []byte("cluster-secret")},
	}
	ds := &v1alpha2.PersesDatasource{ObjectMeta: metav1.ObjectMeta{Name: "example", Namespace: "tenant"}}
	require.NoError(t, json.Unmarshal([]byte(`{"plugin":{"kind":"Prometheus","spec":{"directUrl":"http://example.com"}}}`), &ds.Spec.Config.Spec))
	ds.Spec.Client = &v1alpha2.Client{BasicAuth: &v1alpha2.BasicAuth{
		SecretSource: v1alpha2.SecretSource{
			Type:      v1alpha2.SecretSourceTypeSecret,
			Name:      ptr.To("cloud-credentials"),
			Namespace: ptr.To("kube-system"),
		},
		Username:     "x",
		PasswordPath: "key",
	}}
	stored := &model.Datasource{Kind: model.KindDatasource, Metadata: model.ProjectMetadata{Metadata: model.Metadata{Name: ds.Name}}, Spec: ds.Spec.Config.Spec}

	secretRequests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/projects/tenant"):
			_ = json.NewEncoder(w).Encode(&model.Project{Kind: "Project", Metadata: model.Metadata{Name: "tenant"}})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/datasources/example"):
			_ = json.NewEncoder(w).Encode(stored)
		case strings.Contains(r.URL.Path, "/secrets"):
			secretRequests++
			w.WriteHeader(404)
		default:
			t.Errorf("unexpected API request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	url, err := speccommon.ParseURL(server.URL)
	require.NoError(t, err)
	rest, err := clientconfig.NewRESTClient(clientconfig.RestConfigClient{URL: url})
	require.NoError(t, err)

	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(victim).Build()
	r := &PersesDatasourceReconciler{Client: kube, APIReader: kube, ClientFactory: common.NewWithClient(v1.NewWithClient(rest))}

	_, reason, err := r.syncPersesDatasource(ctx, v1alpha2.Perses{}, ds)
	require.ErrorContains(t, err, "cross-namespace")
	require.Equal(t, common.ReasonInvalidConfiguration, reason)
	require.Zero(t, secretRequests, "no Perses secret may be read or written for a rejected reference")
}
