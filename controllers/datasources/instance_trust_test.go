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
	"io"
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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// recordingFactory records which Perses instances a client was requested for.
type recordingFactory struct {
	client    v1.ClientInterface
	instances []string
}

func (f *recordingFactory) CreateClient(_ context.Context, _ client.Reader, perses v1alpha2.Perses) (v1.ClientInterface, error) {
	f.instances = append(f.instances, perses.Namespace+"/"+perses.Name)
	return f.client, nil
}

func (f *recordingFactory) CreateClientsForAllPods(ctx context.Context, reader client.Reader, perses v1alpha2.Perses) ([]v1.ClientInterface, error) {
	c, err := f.CreateClient(ctx, reader, perses)
	return []v1.ClientInterface{c}, err
}

func availablePerses(namespace string) *v1alpha2.Perses {
	return &v1alpha2.Perses{
		ObjectMeta: metav1.ObjectMeta{Name: "perses", Namespace: namespace},
		Status: v1alpha2.PersesStatus{Conditions: []metav1.Condition{{
			Type: common.TypeAvailablePerses, Status: metav1.ConditionTrue, Reason: "Reconciled",
		}}},
	}
}

// A PersesDatasource without instanceSelector must only reach Perses instances
// in its own namespace or in a trusted namespace, never another tenant's.
func TestDatasourceSyncsOnlyToTrustedOrSameNamespaceInstances(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/projects/") && !strings.Contains(r.URL.Path, "/datasources"):
			_ = json.NewEncoder(w).Encode(&model.Project{Kind: "Project", Metadata: model.Metadata{Name: "tenant-a"}})
		case r.Method == http.MethodGet:
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = io.Copy(w, r.Body)
		}
	}))
	defer server.Close()
	url, err := speccommon.ParseURL(server.URL)
	require.NoError(t, err)
	rest, err := clientconfig.NewRESTClient(clientconfig.RestConfigClient{URL: url})
	require.NoError(t, err)

	ds := &v1alpha2.PersesDatasource{ObjectMeta: metav1.ObjectMeta{Name: "example", Namespace: "tenant-a"}}
	require.NoError(t, json.Unmarshal([]byte(`{"plugin":{"kind":"Prometheus","spec":{"directUrl":"http://example.com"}}}`), &ds.Spec.Config.Spec))

	kube := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(availablePerses("coo"), availablePerses("tenant-a"), availablePerses("tenant-b")).
		Build()
	factory := &recordingFactory{client: v1.NewWithClient(rest)}
	r := &PersesDatasourceReconciler{
		Client:        kube,
		APIReader:     kube,
		ClientFactory: factory,
		InstanceTrust: common.NewInstanceTrust([]string{"coo"}),
	}

	_, err = r.reconcileDatasourcesInAllInstances(withDatasource(context.Background(), ds), ctrl.Request{})
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"coo/perses", "tenant-a/perses"}, factory.instances)

	factory.instances = nil
	_, err = r.deleteDatasourceInAllInstances(context.Background(), ds.Namespace, ds.Name)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"coo/perses", "tenant-a/perses"}, factory.instances)
}
