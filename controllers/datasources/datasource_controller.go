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

package datasources

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/perses/perses/pkg/client/api/v1"
	"github.com/perses/perses/pkg/client/api/validate"
	"github.com/perses/perses/pkg/client/perseshttp"
	persesv1 "github.com/perses/perses/pkg/model/api/v1"
	"github.com/perses/spec/go/common"

	"github.com/perses/perses/pkg/model/api/v1/secret"
	logger "github.com/sirupsen/logrus"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	persesv1alpha2 "github.com/perses/perses-operator/api/v1alpha2"
	persescommon "github.com/perses/perses-operator/internal/perses/common"
	"github.com/perses/perses-operator/internal/subreconciler"
)

var dlog = logger.WithField("module", "datasource_controller")

func (r *PersesDatasourceReconciler) reconcileDatasourcesInAllInstances(ctx context.Context, req ctrl.Request) (*ctrl.Result, error) {
	datasource, ok := datasourceFromContext(ctx)
	if !ok {
		dlog.Error("datasource not found in context")
		res, err := subreconciler.RequeueWithError(fmt.Errorf("datasource not found in context"))
		return r.setStatusToDegraded(ctx, req, res, persescommon.ReasonMissingResource, err)
	}

	var labelSelector labels.Selector
	if datasource.Spec.InstanceSelector == nil {
		labelSelector = labels.Everything()
	} else {
		var err error
		labelSelector, err = metav1.LabelSelectorAsSelector(datasource.Spec.InstanceSelector)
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
		return r.setStatusToDegraded(ctx, req, res, persescommon.ReasonMissingPerses, err)
	}

	var skipped []string
	persesInstances.Items, skipped = r.InstanceTrust.Filter(persesInstances.Items, datasource.Namespace)
	if len(skipped) > 0 {
		dlog.Debugf("Skipping Perses instances not trusted to receive resources from other namespaces: %v", skipped)
	}

	if len(persesInstances.Items) == 0 {
		dlog.Info("No Perses instances found, requeue in 1 minute")
		return r.setStatusToDegraded(ctx, req, &ctrl.Result{RequeueAfter: time.Minute}, persescommon.ReasonMissingPerses, fmt.Errorf("no Perses instances found matching the label selector"))
	}

	pending := false
	synced := false
	for _, persesInstance := range persesInstances.Items {
		if !meta.IsStatusConditionTrue(persesInstance.Status.Conditions, persescommon.TypeAvailablePerses) {
			dlog.Infof("Skipping Perses instance %s/%s (not yet available)", persesInstance.Namespace, persesInstance.Name)
			pending = true
			continue
		}
		ready, err := persescommon.PersesWorkloadReady(ctx, r.APIReader, &persesInstance)
		if err != nil {
			res, err := subreconciler.RequeueWithError(err)
			return r.setStatusToDegraded(ctx, req, res, persescommon.ReasonConnectionFailed, err)
		}
		if !ready {
			pending = true
			continue
		}
		if res, reason, err := r.syncPersesDatasource(ctx, persesInstance, datasource); subreconciler.ShouldHaltOrRequeue(res, err) {
			return r.setStatusToDegraded(ctx, req, res, reason, err)
		}
		synced = true
	}

	if pending {
		if res, err := r.updateDatasourceStatus(ctx, req, func(ds *persesv1alpha2.PersesDatasource) {
			persescommon.SetPartialReconcileConditions(&ds.Status.Conditions, synced)
		}); err != nil {
			return res, err
		}
		return subreconciler.RequeueWithDelay(persescommon.WorkloadRetryInterval)
	}
	return subreconciler.ContinueReconciling()
}

func (r *PersesDatasourceReconciler) syncPersesDatasource(ctx context.Context, perses persesv1alpha2.Perses, datasource *persesv1alpha2.PersesDatasource) (*ctrl.Result, persescommon.ConditionStatusReason, error) {
	clients, err := r.ClientFactory.CreateClientsForAllPods(ctx, r.APIReader, perses)
	if err != nil {
		if errors.Is(err, persescommon.ErrNoReadyPods) {
			// No ready pods to sync to yet (e.g. still starting up or scaled to
			// zero). There is nothing to push now; requeue to retry once pods
			// become ready. Report it as a waiting state rather than a hard
			// connection failure.
			dlog.WithError(err).Info("No ready pods to sync to, will retry")
			return subreconciler.RequeueWithErrorAndReason(err, persescommon.ReasonMissingPerses)
		}
		dlog.WithError(err).Error("Failed to create perses rest clients")
		return subreconciler.RequeueWithErrorAndReason(err, persescommon.ReasonConnectionFailed)
	}

	var errs []error
	var reason persescommon.ConditionStatusReason
	for _, persesClient := range clients {
		if rsn, err := r.syncDatasourceToClient(ctx, persesClient, datasource); err != nil {
			reason = persescommon.MergeReason(reason, rsn)
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		if reason == "" {
			reason = persescommon.ReasonBackendError
		}
		return subreconciler.RequeueWithErrorAndReason(errors.Join(errs...), reason)
	}

	res, err := subreconciler.ContinueReconciling()
	return res, "", err
}

func (r *PersesDatasourceReconciler) syncDatasourceToClient(ctx context.Context, persesClient v1.ClientInterface, datasource *persesv1alpha2.PersesDatasource) (persescommon.ConditionStatusReason, error) {
	_, err := persesClient.Project().Get(datasource.Namespace)

	if err != nil {
		if errors.Is(err, perseshttp.RequestNotFoundError) {
			_, err := persesClient.Project().Create(&persesv1.Project{
				Kind: "Project",
				Metadata: persesv1.Metadata{
					Name: datasource.Namespace,
				},
				Spec: persesv1.ProjectSpec{
					Display: &common.Display{
						Name: datasource.Namespace,
					},
				},
			})

			if err != nil {
				dlog.WithError(err).Errorf("Failed to create perses project: %s", datasource.Namespace)
				return persescommon.ReasonBackendError, err
			}

			dlog.Infof("Project created: %s", datasource.Namespace)
		} else {
			dlog.WithError(err).Errorf("project error: %s", datasource.Namespace)
			return persescommon.ReasonBackendError, err
		}
	}

	datasourceWithName := &persesv1.Datasource{
		Kind: persesv1.KindDatasource,
		Metadata: persesv1.ProjectMetadata{
			Metadata: persesv1.Metadata{
				Name: datasource.Name,
				Tags: persescommon.ParseTags(datasource.Annotations),
			},
		},
		Spec: datasource.Spec.Config.Spec,
	}

	existing, err := persesClient.Datasource(datasource.Namespace).Get(datasource.Name)
	notFound := err != nil && errors.Is(err, perseshttp.RequestNotFoundError)

	if err != nil && !notFound {
		return persescommon.ReasonBackendError, err
	}

	inSync := !notFound && persescommon.DatasourceInSync(existing, datasourceWithName)
	if !inSync {
		if validateErr := validate.New(persesClient.RESTClient()).Datasource(datasourceWithName); validateErr != nil {
			if persescommon.IsClientError(validateErr) {
				dlog.WithError(validateErr).Errorf("Datasource validation failed: %s", datasource.Name)
				return persescommon.ReasonValidationFailed, fmt.Errorf("datasource %q failed server-side validation: %w", datasource.Name, validateErr)
			}
			dlog.WithError(validateErr).Errorf("Datasource validation request failed: %s", datasource.Name)
			return persescommon.ReasonBackendError, fmt.Errorf("datasource %q validation request failed: %w", datasource.Name, validateErr)
		}
	}
	// Sync credentials independently of datasource changes.
	if persescommon.HasSecretConfig(datasource.Spec.Client) {
		_, reason, err := r.syncPersesSecret(ctx, persesClient, datasource)
		if err != nil {
			dlog.WithError(err).Errorf("Failed to create datasource secret: %s", datasource.Name)
			return reason, err
		}
	}

	if inSync {
		return "", nil
	}
	if notFound {
		_, err = persesClient.Datasource(datasource.Namespace).Create(datasourceWithName)
		if err != nil {
			dlog.WithError(err).Errorf("Failed to create datasource: %s", datasource.Name)
			return persescommon.ReasonBackendError, err
		}
		dlog.Infof("Datasource created: %s", datasource.Name)
		return "", nil
	}

	_, err = persesClient.Datasource(datasource.Namespace).Update(datasourceWithName)
	if err != nil {
		dlog.WithError(err).Errorf("Failed to update datasource: %s", datasource.Name)
		return persescommon.ReasonBackendError, err
	}

	dlog.Infof("Datasource updated: %s", datasource.Name)
	return "", nil
}

// creates/updates a Perses Secret with configuration,
// retrieving cert/key data from Secrets, ConfigMaps, or files specified in the PersesDatasource.
func (r *PersesDatasourceReconciler) syncPersesSecret(ctx context.Context, persesClient v1.ClientInterface, datasource *persesv1alpha2.PersesDatasource) (*ctrl.Result, persescommon.ConditionStatusReason, error) {
	namespace := datasource.Namespace
	datasourceName := datasource.Name
	secretName := datasourceName + persescommon.SecretNameSuffix
	basicAuth := datasource.Spec.Client.BasicAuth
	oauth := datasource.Spec.Client.OAuth
	tls := datasource.Spec.Client.TLS

	secretWithName := &persesv1.Secret{
		Kind: persesv1.KindSecret,
		Metadata: persesv1.ProjectMetadata{
			Metadata: persesv1.Metadata{
				Name: secretName,
			},
		},
		Spec: persesv1.SecretSpec{},
	}

	if basicAuth != nil {
		basicAuthConfig := &secret.BasicAuth{}
		basicAuthConfig.Username = basicAuth.Username

		switch basicAuth.Type {
		case persesv1alpha2.SecretSourceTypeSecret, persesv1alpha2.SecretSourceTypeConfigMap:
			passwordData, err := persescommon.GetBasicAuthData(ctx, r.APIReader, namespace, datasourceName, basicAuth)

			if err != nil {
				dlog.WithFields(logger.Fields{
					"datasource": datasourceName,
					"namespace":  namespace,
					"secretName": basicAuth.Name,
				}).WithError(err).Error("Failed to get user basic auth password data for datasource")
				return subreconciler.RequeueWithErrorAndReason(err, persescommon.ReasonInvalidConfiguration)
			}

			basicAuthConfig.Password = passwordData
		case persesv1alpha2.SecretSourceTypeFile:
			basicAuthConfig.PasswordFile = basicAuth.PasswordPath
		}

		secretWithName.Spec.BasicAuth = basicAuthConfig
	}

	if oauth != nil {
		oAuthConfig := &secret.OAuth{
			TokenURL:       oauth.TokenURL,
			Scopes:         oauth.Scopes,
			EndpointParams: oauth.EndpointParams,
		}

		if oauth.AuthStyle != nil && *oauth.AuthStyle != 0 {
			oAuthConfig.AuthStyle = int(*oauth.AuthStyle)
		}

		oAuthConfig.TokenURL = oauth.TokenURL
		switch oauth.Type {
		case persesv1alpha2.SecretSourceTypeSecret, persesv1alpha2.SecretSourceTypeConfigMap:
			clientIDData, clientSecretData, err := persescommon.GetOAuthData(ctx, r.APIReader, namespace, datasourceName, oauth)

			if err != nil {
				dlog.WithFields(logger.Fields{
					"datasource": datasourceName,
					"namespace":  namespace,
					"secretName": oauth.Name,
				}).WithError(err).Error("Failed to get user oauth data for datasource")
				return subreconciler.RequeueWithErrorAndReason(err, persescommon.ReasonInvalidConfiguration)
			}

			oAuthConfig.ClientID = clientIDData
			oAuthConfig.ClientSecret = clientSecretData
		case persesv1alpha2.SecretSourceTypeFile:
			// the clientID is a Hidden field in perses API,
			// but doesn't expose it as a file field for it, so we need to read it and use the value
			if oauth.ClientIDPath == nil {
				return subreconciler.RequeueWithErrorAndReason(
					fmt.Errorf("clientIDPath is required when OAuth type is File for datasource %s", datasourceName),
					persescommon.ReasonInvalidConfiguration,
				)
			}
			clientID, err := persescommon.ReadSecretFile(*oauth.ClientIDPath, r.AllowedSecretFileDirs)
			if err != nil {
				err = fmt.Errorf("invalid OAuth client ID file for datasource %s: %w", datasourceName, err)
				return subreconciler.RequeueWithErrorAndReason(err, persescommon.ReasonInvalidConfiguration)
			}
			oAuthConfig.ClientID = string(clientID)
			if oauth.ClientSecretPath != nil {
				oAuthConfig.ClientSecretFile = *oauth.ClientSecretPath
			}
		}

		secretWithName.Spec.OAuth = oAuthConfig
	}

	if tls != nil {
		insecureSkipVerify := false
		if tls.InsecureSkipVerify != nil {
			insecureSkipVerify = *tls.InsecureSkipVerify
		}
		tlsConfig := &secret.TLSConfig{
			InsecureSkipVerify: insecureSkipVerify,
		}

		if tls.CaCert != nil {
			switch tls.CaCert.Type {
			case persesv1alpha2.SecretSourceTypeSecret, persesv1alpha2.SecretSourceTypeConfigMap:
				caData, _, err := persescommon.GetTLSCertData(ctx, r.APIReader, namespace, datasourceName, tls.CaCert)

				if err != nil {
					dlog.WithFields(logger.Fields{
						"datasource": datasourceName,
						"namespace":  namespace,
						"secretName": tls.CaCert.Name,
					}).WithError(err).Error("Failed to get CA data for datasource")
					return subreconciler.RequeueWithErrorAndReason(err, persescommon.ReasonInvalidConfiguration)
				}

				tlsConfig.CA = caData
			case persesv1alpha2.SecretSourceTypeFile:
				tlsConfig.CAFile = tls.CaCert.CertPath
			}
		}

		if tls.UserCert != nil {
			switch tls.UserCert.Type {
			case persesv1alpha2.SecretSourceTypeSecret, persesv1alpha2.SecretSourceTypeConfigMap:
				certData, keyData, err := persescommon.GetTLSCertData(ctx, r.APIReader, namespace, datasourceName, tls.UserCert)

				if err != nil {
					dlog.WithFields(logger.Fields{
						"datasource": datasourceName,
						"namespace":  namespace,
						"secretName": tls.UserCert.Name,
					}).WithError(err).Error("Failed to get user certificate data for datasource")
					return subreconciler.RequeueWithErrorAndReason(err, persescommon.ReasonInvalidConfiguration)
				}

				tlsConfig.Cert = certData
				tlsConfig.Key = keyData
			case persesv1alpha2.SecretSourceTypeFile:
				tlsConfig.CertFile = tls.UserCert.CertPath

				if tls.UserCert.PrivateKeyPath != nil && len(*tls.UserCert.PrivateKeyPath) > 0 {
					tlsConfig.KeyFile = *tls.UserCert.PrivateKeyPath
				}
			}
		}

		secretWithName.Spec.TLSConfig = tlsConfig
	}

	_, err := persesClient.Secret(namespace).Get(secretName)

	if err != nil {
		if errors.Is(err, perseshttp.RequestNotFoundError) {
			_, err = persesClient.Secret(namespace).Create(secretWithName)

			if err != nil {
				dlog.WithError(err).Errorf("Failed to create secret: %s", secretName)
				return subreconciler.RequeueWithErrorAndReason(err, persescommon.ReasonBackendError)
			}

			dlog.Infof("Secret created: %s", secretName)

			res, err := subreconciler.ContinueReconciling()
			return res, "", err
		}

		return subreconciler.RequeueWithErrorAndReason(err, persescommon.ReasonBackendError)
	} else {
		_, err = persesClient.Secret(namespace).Update(secretWithName)

		if err != nil {
			dlog.WithError(err).Errorf("Failed to update secret: %s", secretName)
			return subreconciler.RequeueWithErrorAndReason(err, persescommon.ReasonBackendError)
		}

		dlog.Infof("Secret updated: %s", secretName)
	}

	res, err := subreconciler.ContinueReconciling()
	return res, "", err
}

func (r *PersesDatasourceReconciler) deleteDatasourceInAllInstances(ctx context.Context, datasourceNamespace string, datasourceName string) (*ctrl.Result, error) {
	persesInstances := &persesv1alpha2.PersesList{}
	var opts []client.ListOption
	err := r.List(ctx, persesInstances, opts...)
	if err != nil {
		dlog.WithError(err).Error("Failed to get perses instances")
		return subreconciler.RequeueWithError(err)
	}

	var skipped []string
	persesInstances.Items, skipped = r.InstanceTrust.Filter(persesInstances.Items, datasourceNamespace)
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
		res, err := r.deleteDatasource(ctx, persesInstance, datasourceNamespace, datasourceName)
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

func (r *PersesDatasourceReconciler) deleteDatasource(ctx context.Context, perses persesv1alpha2.Perses, datasourceNamespace string, datasourceName string) (*ctrl.Result, error) {
	clients, err := r.ClientFactory.CreateClientsForAllPods(ctx, r.APIReader, perses)
	if err != nil {
		if errors.Is(err, persescommon.ErrNoReadyPods) {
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
		if err := r.deleteDatasourceFromClient(persesClient, datasourceNamespace, datasourceName); err != nil {
			errs = append(errs, err)
		}
	}

	if len(errs) > 0 {
		return subreconciler.RequeueWithError(errors.Join(errs...))
	}

	return subreconciler.ContinueReconciling()
}

func (r *PersesDatasourceReconciler) deleteDatasourceFromClient(persesClient v1.ClientInterface, datasourceNamespace string, datasourceName string) error {
	_, err := persesClient.Project().Get(datasourceNamespace)
	if err != nil {
		if errors.Is(err, perseshttp.RequestNotFoundError) {
			return nil
		}
		dlog.WithError(err).Errorf("project error: %s", datasourceNamespace)
		return err
	}

	err = persesClient.Datasource(datasourceNamespace).Delete(datasourceName)
	if err != nil {
		if errors.Is(err, perseshttp.RequestNotFoundError) {
			dlog.Infof("Datasource not found: %s", datasourceName)
		} else {
			dlog.WithError(err).Errorf("Failed to delete datasource: %s", datasourceName)
			return err
		}
	} else {
		dlog.Infof("Datasource deleted: %s", datasourceName)
	}

	secretName := datasourceName + persescommon.SecretNameSuffix
	err = persesClient.Secret(datasourceNamespace).Delete(secretName)
	if err != nil {
		if errors.Is(err, perseshttp.RequestNotFoundError) {
			dlog.Infof("Secret not found: %s", secretName)
		} else {
			dlog.WithError(err).Errorf("Failed to delete secret: %s", secretName)
			return err
		}
	} else {
		dlog.Infof("Secret deleted: %s", secretName)
	}

	return nil
}
