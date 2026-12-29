// Copyright The Perses Authors
// Licensed under the Apache License, Version 2.0 (the \"License\");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an \"AS IS\" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package controllers

import (
	"context"
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/perses/perses/pkg/client/perseshttp"
	persesv1 "github.com/perses/perses/pkg/model/api/v1"
	speccommon "github.com/perses/spec/go/common"
	specdatasource "github.com/perses/spec/go/datasource"
	specplugin "github.com/perses/spec/go/plugin"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	persesv1alpha2 "github.com/perses/perses-operator/api/v1alpha2"
	globaldatasourcecontroller "github.com/perses/perses-operator/controllers/globaldatasources"
	internal "github.com/perses/perses-operator/internal/perses"
	"github.com/perses/perses-operator/internal/perses/common"
)

var _ = Describe("GlobalDatasource controller", Ordered, func() {
	Context("GlobalDatasource controller test", func() {
		const PersesName = "perses-for-globaldatasource"
		const GlobalDatasourceName = "my-custom-globaldatasource"
		const PersesSecretName = GlobalDatasourceName + "-secret"

		ctx := context.Background()

		var namespace *corev1.Namespace
		var PersesNamespace string
		var persesNamespaceName types.NamespacedName
		globaldatasourceNamespaceName := types.NamespacedName{Name: GlobalDatasourceName}

		var newSecret *persesv1.GlobalSecret
		var newGlobalDatasource *persesv1.GlobalDatasource

		BeforeAll(func() {
			By("Creating the Namespace to perform the tests")
			namespace = &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					GenerateName: "perses-globaldatasource-test-",
				},
			}
			err := k8sClient.Create(ctx, namespace)
			Expect(err).To(Not(HaveOccurred()))
			PersesNamespace = namespace.Name
			persesNamespaceName = types.NamespacedName{Name: PersesName, Namespace: PersesNamespace}

			By("Creating the custom resource for the Kind Perses")
			perses := &persesv1alpha2.Perses{}
			err = k8sClient.Get(ctx, persesNamespaceName, perses)
			if err != nil && errors.IsNotFound(err) {

				perses := &persesv1alpha2.Perses{
					ObjectMeta: metav1.ObjectMeta{
						Name:      PersesName,
						Namespace: PersesNamespace,
					},
					Spec: persesv1alpha2.PersesSpec{
						ContainerPort: ptr.To(int32(8080)),
					},
				}

				err = k8sClient.Create(ctx, perses)
				Expect(err).To(Not(HaveOccurred()))

				// Set the Perses instance status to Available so child controllers
				// consider it ready for syncing.
				// Use Eventually to handle potential resource version conflicts
				Eventually(func() error {
					// Fetch the latest version of the resource
					if err := k8sClient.Get(ctx, persesNamespaceName, perses); err != nil {
						return err
					}
					perses.Status.Conditions = []metav1.Condition{{
						Type:               common.TypeAvailablePerses,
						Status:             metav1.ConditionTrue,
						Reason:             "Testing",
						Message:            "Available for testing",
						LastTransitionTime: metav1.Now(),
					}}
					if err := k8sClient.Status().Update(ctx, perses); err != nil {
						return err
					}
					return readyDatasourceWorkload(ctx, perses)
				}, time.Second*10, time.Millisecond*250).Should(Succeed())
			}

			newSecret = &persesv1.GlobalSecret{
				Kind: persesv1.KindGlobalSecret,
				Metadata: persesv1.Metadata{
					Name: PersesSecretName,
				},
				Spec: persesv1.SecretSpec{},
			}

			newGlobalDatasource = &persesv1.GlobalDatasource{
				Kind: persesv1.KindGlobalDatasource,
				Metadata: persesv1.Metadata{
					Name: GlobalDatasourceName,
				},
				Spec: specdatasource.Spec{
					Display: &speccommon.Display{
						Name: GlobalDatasourceName,
					},
					Default: true,
					Plugin: specplugin.Plugin{
						Kind: "Prometheus",
						Spec: map[string]any{},
					},
				},
			}
		})

		AfterAll(func() {
			By("Deleting the Namespace to perform the tests")
			_ = k8sClient.Delete(ctx, namespace)
		})

		It("should successfully reconcile a custom resource globaldatasource for Perses", func() {
			By("Creating the custom resource for the Kind PersesGlobalDatasource")

			globaldatasource := &persesv1alpha2.PersesGlobalDatasource{}
			err := k8sClient.Get(ctx, globaldatasourceNamespaceName, globaldatasource)
			if err != nil && errors.IsNotFound(err) {
				globaldatasource = &persesv1alpha2.PersesGlobalDatasource{
					ObjectMeta: metav1.ObjectMeta{
						Name: GlobalDatasourceName,
					},
					Spec: persesv1alpha2.DatasourceSpec{
						InstanceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"test.perses.dev/datasource": PersesName}},
						Config: persesv1alpha2.Datasource{
							Spec: newGlobalDatasource.Spec,
						},
					},
				}

				err = k8sClient.Create(ctx, globaldatasource)
				Expect(err).To(Not(HaveOccurred()))
			}

			By("Checking if the custom resource was successfully created")
			Eventually(func() error {
				found := &persesv1alpha2.PersesGlobalDatasource{}
				return k8sClient.Get(ctx, globaldatasourceNamespaceName, found)
			}, time.Minute, time.Second).Should(Succeed())

			// Mock the Perses API to assert that Is creating a new globaldatasource when reconciling
			mockPersesClient, validateServer := internal.NewMockClientWithValidation()
			defer validateServer.Close()
			mockGlobalDatasource := new(internal.MockGlobalDatasource)
			mockGlobalSecret := new(internal.MockGlobalSecret)

			mockPersesClient.On("GlobalDatasource").Return(mockGlobalDatasource)
			mockPersesClient.On("GlobalSecret").Return(mockGlobalSecret)
			getGlobalDatasource := mockGlobalDatasource.On("Get", GlobalDatasourceName).Return(&persesv1.GlobalDatasource{}, perseshttp.RequestNotFoundError)
			mockGlobalDatasource.On("Create", newGlobalDatasource).Return(&persesv1.GlobalDatasource{}, nil)
			mockGlobalSecret.On("Create", newSecret).Return(&persesv1.GlobalSecret{}, nil)

			By("Reconciling the custom resource created")
			globaldatasourceReconciler := &globaldatasourcecontroller.PersesGlobalDatasourceReconciler{
				Client:        k8sClient,
				APIReader:     k8sClient,
				Scheme:        k8sClient.Scheme(),
				ClientFactory: common.NewWithClient(mockPersesClient),
				InstanceTrust: common.NewInstanceTrust([]string{PersesNamespace}),
			}

			_, err = globaldatasourceReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: globaldatasourceNamespaceName,
			})

			Expect(err).To(Not(HaveOccurred()))

			// The globaldatasource was created in the Perses API
			getGlobalDatasource.Unset()
			mockGlobalDatasource.On("Get", GlobalDatasourceName).Return(&persesv1.GlobalDatasource{}, nil)

			By("Checking if the Perses API was called to create a globaldatasource")
			Eventually(func() error {
				if !mockGlobalDatasource.AssertExpectations(GinkgoT()) {
					return fmt.Errorf("The Perses API was not called to create a globaldatasource")
				}
				return nil
			}, time.Minute, time.Second).Should(Succeed())

			By("Checking the Status Conditions added to the Perses globaldatasource instance")
			Eventually(func() error {
				globaldatasourceWithStatus := &persesv1alpha2.PersesGlobalDatasource{}
				err = k8sClient.Get(ctx, globaldatasourceNamespaceName, globaldatasourceWithStatus)

				if len(globaldatasourceWithStatus.Status.Conditions) == 0 {
					return fmt.Errorf("No status condition was added to the perses globaldatasource instance")
				}

				availableCond := apimeta.FindStatusCondition(globaldatasourceWithStatus.Status.Conditions, common.TypeAvailablePerses)
				if availableCond == nil {
					return fmt.Errorf("Available condition not found on the perses globaldatasource instance")
				}
				expectedAvailable := metav1.Condition{Type: common.TypeAvailablePerses,
					Status: metav1.ConditionTrue, Reason: "Reconciled",
					Message: fmt.Sprintf("GlobalDatasource (%s) created successfully", globaldatasourceWithStatus.Name)}
				if availableCond.Message != expectedAvailable.Message || availableCond.Reason != expectedAvailable.Reason || availableCond.Status != expectedAvailable.Status || availableCond.Type != expectedAvailable.Type {
					return fmt.Errorf("The Available status condition is not as expected. Expected %v but received %v", expectedAvailable, *availableCond)
				}

				degradedCond := apimeta.FindStatusCondition(globaldatasourceWithStatus.Status.Conditions, common.TypeDegradedPerses)
				if degradedCond == nil {
					return fmt.Errorf("Degraded condition not found on the perses globaldatasource instance")
				}
				expectedDegraded := metav1.Condition{Type: common.TypeDegradedPerses,
					Status: metav1.ConditionFalse, Reason: "Reconciled",
					Message: fmt.Sprintf("GlobalDatasource (%s) reconciled successfully", globaldatasourceWithStatus.Name)}
				if degradedCond.Message != expectedDegraded.Message || degradedCond.Reason != expectedDegraded.Reason || degradedCond.Status != expectedDegraded.Status || degradedCond.Type != expectedDegraded.Type {
					return fmt.Errorf("The Degraded status condition is not as expected. Expected %v but received %v", expectedDegraded, *degradedCond)
				}

				return err
			}, time.Minute, time.Second).Should(Succeed())

			mockGlobalDatasource.On("Delete", GlobalDatasourceName).Return(nil)
			mockGlobalSecret.On("Delete", PersesSecretName).Return(nil)

			globaldatasourceToDelete := &persesv1alpha2.PersesGlobalDatasource{}
			err = k8sClient.Get(ctx, globaldatasourceNamespaceName, globaldatasourceToDelete)
			Expect(err).To(Not(HaveOccurred()))

			By("Deleting the custom resource")
			err = k8sClient.Delete(ctx, globaldatasourceToDelete)
			Expect(err).To(Not(HaveOccurred()))

			_, err = globaldatasourceReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: globaldatasourceNamespaceName,
			})

			Expect(err).To(Not(HaveOccurred()))

			By("Checking if the Perses API was called to delete a globaldatasource")
			Eventually(func() error {
				if !mockGlobalDatasource.AssertExpectations(GinkgoT()) {
					return fmt.Errorf("The Perses API was not called to create a globaldatasource")
				}
				return nil
			}, time.Minute, time.Second).Should(Succeed())
		})

		It("should show the error on CR global datasource status when the backend returns one", func() {
			By("Creating the custom resource for the Kind PersesGlobalDatasource")

			globaldatasource := &persesv1alpha2.PersesGlobalDatasource{}
			err := k8sClient.Get(ctx, globaldatasourceNamespaceName, globaldatasource)
			if err != nil && errors.IsNotFound(err) {
				globaldatasource = &persesv1alpha2.PersesGlobalDatasource{
					ObjectMeta: metav1.ObjectMeta{
						Name: GlobalDatasourceName,
					},
					Spec: persesv1alpha2.DatasourceSpec{
						InstanceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"test.perses.dev/datasource": PersesName}},
						Config: persesv1alpha2.Datasource{
							Spec: newGlobalDatasource.Spec,
						},
					},
				}

				err = k8sClient.Create(ctx, globaldatasource)
				Expect(err).To(Not(HaveOccurred()))
			}

			By("Checking if the custom resource was successfully created")
			Eventually(func() error {
				found := &persesv1alpha2.PersesGlobalDatasource{}
				return k8sClient.Get(ctx, globaldatasourceNamespaceName, found)
			}, time.Minute, time.Second).Should(Succeed())

			// Mock the Perses API to assert that Is creating a new globaldatasource when reconciling
			mockPersesClient, validateServer := internal.NewMockClientWithValidation()
			defer validateServer.Close()
			mockGlobalDatasource := new(internal.MockGlobalDatasource)
			mockGlobalSecret := new(internal.MockGlobalSecret)

			mockPersesClient.On("GlobalDatasource").Return(mockGlobalDatasource)
			mockPersesClient.On("GlobalSecret").Return(mockGlobalSecret)
			mockGlobalDatasource.On("Get", GlobalDatasourceName).Return(&persesv1.GlobalDatasource{}, perseshttp.RequestNotFoundError)
			mockGlobalDatasource.On("Create", newGlobalDatasource).Return(&persesv1.GlobalDatasource{}, perseshttp.RequestInternalError)
			mockGlobalSecret.On("Create", newSecret).Return(&persesv1.GlobalSecret{}, nil)

			By("Reconciling the custom resource created")
			globaldatasourceReconciler := &globaldatasourcecontroller.PersesGlobalDatasourceReconciler{
				Client:        k8sClient,
				APIReader:     k8sClient,
				Scheme:        k8sClient.Scheme(),
				ClientFactory: common.NewWithClient(mockPersesClient),
				InstanceTrust: common.NewInstanceTrust([]string{PersesNamespace}),
			}

			_, err = globaldatasourceReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: globaldatasourceNamespaceName,
			})

			Expect(err).To(HaveOccurred())

			By("Checking if the Perses API was called to create a globaldatasource")
			Eventually(func() error {
				if !mockGlobalDatasource.AssertExpectations(GinkgoT()) {
					return fmt.Errorf("The Perses API was not called to create a globaldatasource")
				}
				return nil
			}, time.Minute, time.Second).Should(Succeed())

			By("Checking the Status Conditions added to the Perses globaldatasource instance")
			Eventually(func() error {
				globaldatasourceWithStatus := &persesv1alpha2.PersesGlobalDatasource{}
				err = k8sClient.Get(ctx, globaldatasourceNamespaceName, globaldatasourceWithStatus)

				if len(globaldatasourceWithStatus.Status.Conditions) == 0 {
					return fmt.Errorf("No status condition was added to the perses globaldatasource instance")
				}

				degradedCond := apimeta.FindStatusCondition(globaldatasourceWithStatus.Status.Conditions, common.TypeDegradedPerses)
				if degradedCond == nil {
					return fmt.Errorf("Degraded condition not found on the perses globaldatasource instance")
				}
				expectedDegraded := metav1.Condition{Type: common.TypeDegradedPerses,
					Status: metav1.ConditionTrue, Reason: string(common.ReasonBackendError),
					Message: "something wrong happened with the request to the API.  Message: internal server error StatusCode: 500"}
				if degradedCond.Message != expectedDegraded.Message || degradedCond.Reason != expectedDegraded.Reason || degradedCond.Status != expectedDegraded.Status || degradedCond.Type != expectedDegraded.Type {
					return fmt.Errorf("The Degraded status condition is not as expected. Expected %v but received %v", expectedDegraded, *degradedCond)
				}

				availableCond := apimeta.FindStatusCondition(globaldatasourceWithStatus.Status.Conditions, common.TypeAvailablePerses)
				if availableCond == nil {
					return fmt.Errorf("Available condition not found on the perses globaldatasource instance")
				}
				expectedAvailable := metav1.Condition{Type: common.TypeAvailablePerses,
					Status: metav1.ConditionFalse, Reason: string(common.ReasonBackendError),
					Message: "something wrong happened with the request to the API.  Message: internal server error StatusCode: 500"}
				if availableCond.Message != expectedAvailable.Message || availableCond.Reason != expectedAvailable.Reason || availableCond.Status != expectedAvailable.Status || availableCond.Type != expectedAvailable.Type {
					return fmt.Errorf("The Available status condition is not as expected. Expected %v but received %v", expectedAvailable, *availableCond)
				}

				return err
			}, time.Minute, time.Second).Should(Succeed())

			mockGlobalDatasource.On("Delete", GlobalDatasourceName).Return(nil)
			mockGlobalSecret.On("Delete", PersesSecretName).Return(nil)

			globaldatasourceToDelete := &persesv1alpha2.PersesGlobalDatasource{}
			err = k8sClient.Get(ctx, globaldatasourceNamespaceName, globaldatasourceToDelete)
			Expect(err).To(Not(HaveOccurred()))

			By("Deleting the custom resource")
			err = k8sClient.Delete(ctx, globaldatasourceToDelete)
			Expect(err).To(Not(HaveOccurred()))

			_, err = globaldatasourceReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: globaldatasourceNamespaceName,
			})

			Expect(err).To(Not(HaveOccurred()))

			By("Checking if the Perses API was called to delete a globaldatasource")
			Eventually(func() error {
				if !mockGlobalDatasource.AssertExpectations(GinkgoT()) {
					return fmt.Errorf("The Perses API was not called to create a globaldatasource")
				}
				return nil
			}, time.Minute, time.Second).Should(Succeed())
		})

		It("should return an error when the Perses API delete call fails", func() {
			By("Creating the custom resource for the Kind PersesGlobalDatasource")
			globaldatasource := &persesv1alpha2.PersesGlobalDatasource{}
			err := k8sClient.Get(ctx, globaldatasourceNamespaceName, globaldatasource)
			if err != nil && errors.IsNotFound(err) {
				globaldatasource = &persesv1alpha2.PersesGlobalDatasource{
					ObjectMeta: metav1.ObjectMeta{
						Name: GlobalDatasourceName,
					},
					Spec: persesv1alpha2.DatasourceSpec{
						InstanceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"test.perses.dev/datasource": PersesName}},
						Config: persesv1alpha2.Datasource{
							Spec: newGlobalDatasource.Spec,
						},
					},
				}

				err = k8sClient.Create(ctx, globaldatasource)
				Expect(err).To(Not(HaveOccurred()))
			}

			mockPersesClient, validateServer := internal.NewMockClientWithValidation()
			defer validateServer.Close()
			mockGlobalDatasource := new(internal.MockGlobalDatasource)

			mockPersesClient.On("GlobalDatasource").Return(mockGlobalDatasource)
			mockGlobalDatasource.On("Delete", GlobalDatasourceName).Return(perseshttp.RequestInternalError)

			globaldatasourceReconciler := &globaldatasourcecontroller.PersesGlobalDatasourceReconciler{
				Client:        k8sClient,
				APIReader:     k8sClient,
				Scheme:        k8sClient.Scheme(),
				ClientFactory: common.NewWithClient(mockPersesClient),
				InstanceTrust: common.NewInstanceTrust([]string{PersesNamespace}),
			}

			globaldatasourceToDelete := &persesv1alpha2.PersesGlobalDatasource{}
			err = k8sClient.Get(ctx, globaldatasourceNamespaceName, globaldatasourceToDelete)
			Expect(err).To(Not(HaveOccurred()))

			By("Deleting the custom resource")
			err = k8sClient.Delete(ctx, globaldatasourceToDelete)
			Expect(err).To(Not(HaveOccurred()))

			By("Reconciling should return an error because the backend delete failed")
			_, err = globaldatasourceReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: globaldatasourceNamespaceName,
			})
			Expect(err).To(HaveOccurred())
			mockGlobalDatasource.AssertCalled(GinkgoT(), "Delete", GlobalDatasourceName)
		})

		It("should set degraded status with ValidationFailed reason when server-side validation fails", func() {
			By("Creating the custom resource for the Kind PersesGlobalDatasource")
			globaldatasource := &persesv1alpha2.PersesGlobalDatasource{}
			err := k8sClient.Get(ctx, globaldatasourceNamespaceName, globaldatasource)
			if err != nil && errors.IsNotFound(err) {
				globaldatasource = &persesv1alpha2.PersesGlobalDatasource{
					ObjectMeta: metav1.ObjectMeta{
						Name: GlobalDatasourceName,
					},
					Spec: persesv1alpha2.DatasourceSpec{
						InstanceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"test.perses.dev/datasource": PersesName}},
						Config: persesv1alpha2.Datasource{
							Spec: newGlobalDatasource.Spec,
						},
					},
				}

				err = k8sClient.Create(ctx, globaldatasource)
				Expect(err).To(Not(HaveOccurred()))
			}

			By("Checking if the custom resource was successfully created")
			Eventually(func() error {
				found := &persesv1alpha2.PersesGlobalDatasource{}
				return k8sClient.Get(ctx, globaldatasourceNamespaceName, found)
			}, time.Minute, time.Second).Should(Succeed())

			mockPersesClient, validateServer := internal.NewMockClientWithValidationError("invalid global datasource plugin kind")
			defer validateServer.Close()
			mockGlobalDatasource := new(internal.MockGlobalDatasource)

			mockPersesClient.On("GlobalDatasource").Return(mockGlobalDatasource)
			mockGlobalDatasource.On("Get", GlobalDatasourceName).Return(&persesv1.GlobalDatasource{}, perseshttp.RequestNotFoundError)

			By("Reconciling the custom resource - validation should fail before Create is called")
			globaldatasourceReconciler := &globaldatasourcecontroller.PersesGlobalDatasourceReconciler{
				Client:        k8sClient,
				APIReader:     k8sClient,
				Scheme:        k8sClient.Scheme(),
				ClientFactory: common.NewWithClient(mockPersesClient),
				InstanceTrust: common.NewInstanceTrust([]string{PersesNamespace}),
			}

			_, err = globaldatasourceReconciler.Reconcile(ctx, reconcile.Request{
				NamespacedName: globaldatasourceNamespaceName,
			})

			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("failed server-side validation"))

			By("Checking that Create was never called on the Perses API")
			mockGlobalDatasource.AssertNotCalled(GinkgoT(), "Create")

			By("Checking the Status Conditions show ValidationFailed")
			Eventually(func() error {
				gdWithStatus := &persesv1alpha2.PersesGlobalDatasource{}
				err = k8sClient.Get(ctx, globaldatasourceNamespaceName, gdWithStatus)

				if len(gdWithStatus.Status.Conditions) == 0 {
					return fmt.Errorf("No status condition was added to the perses globaldatasource instance")
				}

				degradedCond := apimeta.FindStatusCondition(gdWithStatus.Status.Conditions, common.TypeDegradedPerses)
				if degradedCond == nil {
					return fmt.Errorf("Degraded condition not found on the perses globaldatasource instance")
				}
				if degradedCond.Status != metav1.ConditionTrue {
					return fmt.Errorf("Expected Degraded=True but got %s", degradedCond.Status)
				}
				if degradedCond.Reason != string(common.ReasonValidationFailed) {
					return fmt.Errorf("Expected reason %s but got %s", common.ReasonValidationFailed, degradedCond.Reason)
				}

				availableCond := apimeta.FindStatusCondition(gdWithStatus.Status.Conditions, common.TypeAvailablePerses)
				if availableCond == nil {
					return fmt.Errorf("Available condition not found on the perses globaldatasource instance")
				}
				if availableCond.Status != metav1.ConditionFalse {
					return fmt.Errorf("Expected Available=False but got %s", availableCond.Status)
				}
				if availableCond.Reason != string(common.ReasonValidationFailed) {
					return fmt.Errorf("Expected reason %s but got %s", common.ReasonValidationFailed, availableCond.Reason)
				}

				return err
			}, time.Minute, time.Second).Should(Succeed())

			By("Cleaning up")
			gdToDelete := &persesv1alpha2.PersesGlobalDatasource{}
			err = k8sClient.Get(ctx, globaldatasourceNamespaceName, gdToDelete)
			Expect(err).To(Not(HaveOccurred()))
			err = k8sClient.Delete(ctx, gdToDelete)
			Expect(err).To(Not(HaveOccurred()))
		})
	})
})
