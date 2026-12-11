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

package dashboards

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/perses/perses/pkg/client/api/validate"
	"github.com/perses/perses/pkg/client/perseshttp"
	persesv1 "github.com/perses/perses/pkg/model/api/v1"
	persesv1Common "github.com/perses/spec/go/common"

	v1 "github.com/perses/perses/pkg/client/api/v1"

	logger "github.com/sirupsen/logrus"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	persesv1alpha2 "github.com/perses/perses-operator/api/v1alpha2"
	"github.com/perses/perses-operator/internal/perses/common"
	"github.com/perses/perses-operator/internal/subreconciler"
)

var dlog = logger.WithField("module", "dashboard_controller")

func (r *PersesDashboardReconciler) reconcileDashboardInAllInstances(ctx context.Context, req ctrl.Request) (*ctrl.Result, error) {
	dashboard, ok := dashboardFromContext(ctx)
	if !ok {
		dlog.Error("dashboard not found in context")
		res, err := subreconciler.RequeueWithError(fmt.Errorf("dashboard not found in context"))
		return r.setStatusToDegraded(ctx, req, res, common.ReasonMissingResource, err)
	}

	var labelSelector labels.Selector
	if dashboard.Spec.InstanceSelector == nil {
		labelSelector = labels.Everything()
	} else {
		var err error
		labelSelector, err = metav1.LabelSelectorAsSelector(dashboard.Spec.InstanceSelector)
		if err != nil {
			return subreconciler.RequeueWithError(err)
		}
	}

	persesInstances := &persesv1alpha2.PersesList{}
	opts := &client.ListOptions{
		LabelSelector: labelSelector,
	}
	err := r.List(ctx, persesInstances, opts)
	if err != nil {
		dlog.WithError(err).Error("Failed to get perses instances")
		res, err := subreconciler.RequeueWithError(err)
		return r.setStatusToDegraded(ctx, req, res, common.ReasonMissingPerses, err)
	}

	var skipped []string
	persesInstances.Items, skipped = r.InstanceTrust.Filter(persesInstances.Items, dashboard.Namespace)
	if len(skipped) > 0 {
		dlog.Debugf("Skipping Perses instances not trusted to receive resources from other namespaces: %v", skipped)
	}

	if len(persesInstances.Items) == 0 {
		dlog.Info("No Perses instances found, retrying in 1 minute")
		return r.setStatusToDegraded(ctx, req, &ctrl.Result{RequeueAfter: time.Minute}, common.ReasonMissingPerses, fmt.Errorf("no Perses instances found matching the label selector"))
	}

	for _, persesInstance := range persesInstances.Items {
		if !meta.IsStatusConditionTrue(persesInstance.Status.Conditions, common.TypeAvailablePerses) {
			dlog.Infof("Skipping Perses instance %s/%s (not yet available)", persesInstance.Namespace, persesInstance.Name)
			continue
		}
		if res, reason, err := r.syncPersesDashboard(ctx, persesInstance, dashboard); subreconciler.ShouldHaltOrRequeue(res, err) {
			return r.setStatusToDegraded(ctx, req, res, reason, err)
		}
	}

	return subreconciler.ContinueReconciling()
}

func (r *PersesDashboardReconciler) syncPersesDashboard(ctx context.Context, perses persesv1alpha2.Perses, dashboard *persesv1alpha2.PersesDashboard) (*ctrl.Result, common.ConditionStatusReason, error) {
	clients, err := r.ClientFactory.CreateClientsForAllPods(ctx, r.APIReader, perses)
	if err != nil {
		if errors.Is(err, common.ErrNoReadyPods) {
			// No ready pods to sync to yet (e.g. still starting up or scaled to
			// zero). There is nothing to push now; requeue to retry once pods
			// become ready. Report it as a waiting state rather than a hard
			// connection failure.
			dlog.WithError(err).Info("No ready pods to sync to, will retry")
			return subreconciler.RequeueWithErrorAndReason(err, common.ReasonMissingPerses)
		}
		dlog.WithError(err).Error("Failed to create perses rest clients")
		return subreconciler.RequeueWithErrorAndReason(err, common.ReasonConnectionFailed)
	}

	var errs []error
	var reason common.ConditionStatusReason
	for _, persesClient := range clients {
		if rsn, err := r.syncDashboardToClient(ctx, persesClient, dashboard); err != nil {
			reason = common.MergeReason(reason, rsn)
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		if reason == "" {
			reason = common.ReasonBackendError
		}
		return subreconciler.RequeueWithErrorAndReason(errors.Join(errs...), reason)
	}

	res, err := subreconciler.ContinueReconciling()
	return res, "", err
}

func (r *PersesDashboardReconciler) syncDashboardToClient(ctx context.Context, persesClient v1.ClientInterface, dashboard *persesv1alpha2.PersesDashboard) (common.ConditionStatusReason, error) {
	_, err := persesClient.Project().Get(dashboard.Namespace)

	if err != nil {
		if errors.Is(err, perseshttp.RequestNotFoundError) {
			_, err := persesClient.Project().Create(&persesv1.Project{
				Kind: "Project",
				Metadata: persesv1.Metadata{
					Name: dashboard.Namespace,
				},
				Spec: persesv1.ProjectSpec{
					Display: &persesv1Common.Display{
						Name: dashboard.Namespace,
					},
				},
			})

			if err != nil {
				dlog.WithError(err).Errorf("Failed to create perses project: %s", dashboard.Namespace)
				return common.ReasonBackendError, err
			}

			dlog.Infof("Project created: %s", dashboard.Namespace)
		} else {
			dlog.WithError(err).Errorf("project error: %s", dashboard.Namespace)
			return common.ReasonBackendError, err
		}
	}

	persesDashboard := &persesv1.Dashboard{
		Kind: persesv1.KindDashboard,
		Metadata: persesv1.ProjectMetadata{
			Metadata: persesv1.Metadata{
				Name: dashboard.Name,
				Tags: common.ParseTags(dashboard.Annotations),
			},
		},
		Spec: dashboard.Spec.Config.Spec,
	}

	existing, err := persesClient.Dashboard(dashboard.Namespace).Get(dashboard.Name)
	notFound := err != nil && errors.Is(err, perseshttp.RequestNotFoundError)

	if err != nil && !notFound {
		return common.ReasonBackendError, err
	}

	if !notFound && common.DashboardInSync(existing, persesDashboard) {
		dlog.Debugf("Dashboard already in sync: %s", dashboard.Name)
		return "", nil
	}

	if validateErr := validate.New(persesClient.RESTClient()).Dashboard(persesDashboard); validateErr != nil {
		if common.IsClientError(validateErr) {
			dlog.WithError(validateErr).Errorf("Dashboard validation failed: %s", dashboard.Name)
			return common.ReasonValidationFailed, fmt.Errorf("dashboard %q failed server-side validation: %w", dashboard.Name, validateErr)
		}
		dlog.WithError(validateErr).Errorf("Dashboard validation request failed: %s", dashboard.Name)
		return common.ReasonBackendError, fmt.Errorf("dashboard %q validation request failed: %w", dashboard.Name, validateErr)
	}

	if notFound {
		_, err = persesClient.Dashboard(dashboard.Namespace).Create(persesDashboard)
		if err != nil {
			dlog.WithError(err).Errorf("Failed to create dashboard: %s", dashboard.Name)
			return common.ReasonBackendError, err
		}
		dlog.Infof("Dashboard created: %s", dashboard.Name)
		return "", nil
	}

	_, err = persesClient.Dashboard(dashboard.Namespace).Update(persesDashboard)
	if err != nil {
		dlog.WithError(err).Errorf("Failed to update dashboard: %s", dashboard.Name)
		return common.ReasonBackendError, err
	}

	dlog.Infof("Dashboard updated: %s", dashboard.Name)
	return "", nil
}

func (r *PersesDashboardReconciler) deleteDashboardInAllInstances(ctx context.Context, _ ctrl.Request, dashbboardNamespace string, dashboardName string) (*ctrl.Result, error) {
	persesInstances := &persesv1alpha2.PersesList{}
	var opts []client.ListOption
	err := r.List(ctx, persesInstances, opts...)
	if err != nil {
		dlog.WithError(err).Error("Failed to get perses instances")
		return subreconciler.RequeueWithError(err)
	}

	var skipped []string
	persesInstances.Items, skipped = r.InstanceTrust.Filter(persesInstances.Items, dashbboardNamespace)
	if len(skipped) > 0 {
		dlog.Debugf("Skipping Perses instances not trusted to receive resources from other namespaces: %v", skipped)
	}

	if len(persesInstances.Items) == 0 {
		dlog.Info("No Perses instances found")
		return subreconciler.DoNotRequeue()
	}

	// An instance without ready pods asks for a retry; keep going so the other
	// instances are still cleaned up now, then requeue once at the end.
	var retry *ctrl.Result
	for _, persesInstance := range persesInstances.Items {
		res, err := r.deleteDashboard(ctx, persesInstance, dashbboardNamespace, dashboardName)
		if err != nil {
			return res, err
		}
		if res != nil && res.RequeueAfter > 0 {
			retry = res
		}
	}

	if retry != nil {
		return retry, nil
	}
	return subreconciler.DoNotRequeue()
}

func (r *PersesDashboardReconciler) deleteDashboard(ctx context.Context, perses persesv1alpha2.Perses, dashboardNamespace string, dashboardName string) (*ctrl.Result, error) {
	clients, err := r.ClientFactory.CreateClientsForAllPods(ctx, r.APIReader, perses)
	if err != nil {
		if errors.Is(err, common.ErrNoReadyPods) {
			// No ready pod can be reached now, but unready pods or retained
			// volumes can still contain the resource, so pending cleanup must retry.
			dlog.WithError(err).Info("No ready pods to delete from, waiting and retrying")
			return subreconciler.RequeueWithDelay(30 * time.Second)
		}
		dlog.WithError(err).Error("Failed to create perses rest clients")
		return subreconciler.RequeueWithError(err)
	}

	var errs []error
	for _, persesClient := range clients {
		if err := r.deleteDashboardFromClient(persesClient, dashboardNamespace, dashboardName); err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return subreconciler.RequeueWithError(errors.Join(errs...))
	}

	return subreconciler.ContinueReconciling()
}

func (r *PersesDashboardReconciler) deleteDashboardFromClient(persesClient v1.ClientInterface, dashboardNamespace string, dashboardName string) error {
	_, err := persesClient.Project().Get(dashboardNamespace)
	if err != nil {
		if errors.Is(err, perseshttp.RequestNotFoundError) {
			return nil
		}
		dlog.WithError(err).Errorf("project error: %s", dashboardNamespace)
		return err
	}

	err = persesClient.Dashboard(dashboardNamespace).Delete(dashboardName)
	if err != nil {
		if errors.Is(err, perseshttp.RequestNotFoundError) {
			dlog.Infof("Dashboard not found: %s", dashboardName)
			return nil
		}
		dlog.WithError(err).Errorf("Failed to delete dashboard: %s", dashboardName)
		return err
	}

	dlog.Infof("Dashboard deleted: %s", dashboardName)
	return nil
}
