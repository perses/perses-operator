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

package perses

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/perses/perses-operator/api/v1alpha2"
	"github.com/perses/perses-operator/internal/perses/common"
)

func TestReconcileProvisioning_MissingSecretSetsDegradedCondition(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, v1alpha2.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))

	persesObj := &v1alpha2.Perses{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-perses",
			Namespace: "test-ns",
		},
		Spec: v1alpha2.PersesSpec{
			Provisioning: &v1alpha2.Provisioning{
				SecretRefs: []*v1alpha2.ProvisioningSecret{
					{
						SecretKeySelector: corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: "prov-secret",
							},
							Key: "config.json",
						},
					},
				},
			},
		},
		Status: v1alpha2.PersesStatus{
			Conditions: []metav1.Condition{
				{
					Type:    common.TypeDegradedPerses,
					Status:  metav1.ConditionFalse,
					Reason:  "Reconciled",
					Message: "Perses (test-perses) reconciled successfully",
				},
				{
					Type:    common.TypeAvailablePerses,
					Status:  metav1.ConditionTrue,
					Reason:  "Reconciled",
					Message: "Perses (test-perses) created successfully",
				},
			},
			Provisioning: []v1alpha2.SecretVersion{
				{Name: "prov-secret", Version: "1"},
			},
		},
	}

	fakeClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&v1alpha2.Perses{}).
		WithObjects(persesObj).
		Build()

	reconciler := &PersesReconciler{
		Client:    fakeClient,
		APIReader: fakeClient,
		Scheme:    scheme,
	}

	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "test-perses", Namespace: "test-ns"}}
	ctx := withPerses(context.Background(), persesObj)

	// Missing Secret must set Degraded=True rather than leaving stale Degraded=False.
	_, err := reconciler.reconcileProvisioning(ctx, req)
	require.Error(t, err)

	updated := &v1alpha2.Perses{}
	require.NoError(t, fakeClient.Get(context.Background(), req.NamespacedName, updated))
	degraded := meta.FindStatusCondition(updated.Status.Conditions, common.TypeDegradedPerses)
	require.NotNil(t, degraded)
	assert.Equal(t, metav1.ConditionTrue, degraded.Status)
	assert.Equal(t, "ProvisioningSecretUnavailable", degraded.Reason)
	assert.Contains(t, degraded.Message, "test-ns/prov-secret")

	// Recreating the Secret allows reconciliation to succeed and clear Degraded=False.
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "prov-secret",
			Namespace: "test-ns",
		},
		Data: map[string][]byte{"config.json": []byte("{}")},
	}
	require.NoError(t, fakeClient.Create(context.Background(), secret))

	_, err = reconciler.reconcileProvisioning(withPerses(context.Background(), updated), req)
	require.NoError(t, err)
	_, err = reconciler.setStatusToComplete(withPerses(context.Background(), updated), req)
	require.NoError(t, err)

	recovered := &v1alpha2.Perses{}
	require.NoError(t, fakeClient.Get(context.Background(), req.NamespacedName, recovered))
	degraded = meta.FindStatusCondition(recovered.Status.Conditions, common.TypeDegradedPerses)
	require.NotNil(t, degraded)
	assert.Equal(t, metav1.ConditionFalse, degraded.Status)
	assert.Equal(t, "Reconciled", degraded.Reason)
}
