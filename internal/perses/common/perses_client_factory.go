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

package common

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/perses/perses/pkg/client/api/v1"
	clientConfig "github.com/perses/perses/pkg/client/config"
	"github.com/perses/perses/pkg/model/api/v1/secret"
	speccommon "github.com/perses/spec/go/common"

	persesv1alpha2 "github.com/perses/perses-operator/api/v1alpha2"
)

const tokenPath = "/var/run/secrets/kubernetes.io/serviceaccount/token"

// ErrNoReadyPods is returned by CreateClientsForAllPods when a Perses instance
// has no ready pods to sync to. Callers use errors.Is to distinguish "nothing
// to act on" (e.g. scaled to zero, or a delete after the pods are gone) from a
// genuine failure that warrants an errored requeue.
var ErrNoReadyPods = errors.New("no ready pods found for Perses instance")

type PersesClientFactory interface {
	CreateClient(ctx context.Context, client client.Reader, perses persesv1alpha2.Perses) (v1.ClientInterface, error)
	CreateClientsForAllPods(ctx context.Context, k8sClient client.Reader, perses persesv1alpha2.Perses) ([]v1.ClientInterface, error)
}

type PersesClientCacheInvalidator interface {
	ForgetInstance(key string)
}

const defaultClientCacheTTL = 5 * time.Minute

type clientCacheEntry struct {
	client      v1.ClientInterface
	fingerprint string
	createdAt   time.Time
}

type PersesClientFactoryWithConfig struct {
	mtx         sync.RWMutex
	cache       map[string]map[string]clientCacheEntry
	ttl         time.Duration
	lastSweep   time.Time
	allowedDirs []string
	trust       *InstanceTrust
	tokenPath   string
}

func NewWithConfig(trust *InstanceTrust, allowedDirs ...string) *PersesClientFactoryWithConfig {
	return &PersesClientFactoryWithConfig{
		cache:       make(map[string]map[string]clientCacheEntry),
		ttl:         defaultClientCacheTTL,
		allowedDirs: allowedDirs,
		trust:       trust,
		tokenPath:   tokenPath,
	}
}

// ForgetInstance removes all cached clients for the given Perses instance key ("namespace/name").
func (f *PersesClientFactoryWithConfig) ForgetInstance(key string) {
	f.mtx.Lock()
	entries := f.cache[key]
	delete(f.cache, key)
	f.mtx.Unlock()

	for _, entry := range entries {
		closeClientConnections(entry.client)
	}
}

// sweepExpiredLocked removes cache entries whose TTL has elapsed.
// It runs at most once per TTL interval to amortise the iteration cost.
// Caller must hold f.mtx write lock.
func (f *PersesClientFactoryWithConfig) sweepExpiredLocked() {
	now := time.Now()
	if now.Sub(f.lastSweep) < f.ttl {
		return
	}
	for instanceKey, subMap := range f.cache {
		for subKey, entry := range subMap {
			if now.Sub(entry.createdAt) >= f.ttl {
				closeClientConnections(entry.client)
				delete(subMap, subKey)
			}
		}
		if len(subMap) == 0 {
			delete(f.cache, instanceKey)
		}
	}
	f.lastSweep = now
}

func closeClientConnections(c v1.ClientInterface) {
	if c == nil {
		return
	}
	if rest := c.RESTClient(); rest != nil && rest.Client != nil {
		rest.Client.CloseIdleConnections()
	}
}

func configFingerprint(perses persesv1alpha2.Perses) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ns=%s,name=%s,gen=%d,", perses.Namespace, perses.Name, perses.Generation)
	if perses.Spec.ContainerPort != nil {
		fmt.Fprintf(&b, "port=%d,", *perses.Spec.ContainerPort)
	}
	fmt.Fprintf(&b, "apiPrefix=%s,", perses.Spec.Config.APIPrefix)
	fmt.Fprintf(&b, "tls=%v,", isTLSEnabled(&perses))
	fmt.Fprintf(&b, "k8sAuth=%v,", isKubernetesAuthEnabled(&perses))
	fmt.Fprintf(&b, "clientTLS=%v,", isClientTLSEnabled(&perses))
	if isClientOAuthEnabled(&perses) {
		oauth := perses.Spec.Client.OAuth
		oauthName := ""
		if oauth.Name != nil {
			oauthName = *oauth.Name
		}
		oauthNS := ""
		if oauth.Namespace != nil {
			oauthNS = *oauth.Namespace
		}
		clientIDPath := ""
		if oauth.ClientIDPath != nil {
			clientIDPath = *oauth.ClientIDPath
		}
		fmt.Fprintf(&b, "oauth=type:%s,name:%s,ns:%s,tokenURL:%s,idPath:%s,", oauth.Type, oauthName, oauthNS, oauth.TokenURL, clientIDPath)
	}
	serverURLFlag := flag.Lookup(PersesServerURLFlag)
	if serverURLFlag != nil {
		fmt.Fprintf(&b, "serverURL=%s,", serverURLFlag.Value.String())
	}
	return b.String()
}

// cacheHit returns the cached client if it exists, has the matching fingerprint,
// and has not expired. Caller must hold at least RLock.
func (f *PersesClientFactoryWithConfig) cacheHit(instanceKey, subKey, fingerprint string) (v1.ClientInterface, bool) {
	entry, ok := f.cache[instanceKey][subKey]
	if !ok {
		return nil, false
	}
	if entry.fingerprint != fingerprint {
		return nil, false
	}
	if time.Since(entry.createdAt) >= f.ttl {
		return nil, false
	}
	return entry.client, true
}

func (f *PersesClientFactoryWithConfig) getProtocolAndPort(perses *persesv1alpha2.Perses) (string, int32) {
	httpProtocol := "http"
	if isTLSEnabled(perses) {
		httpProtocol = "https"
	}
	containerPort := DefaultContainerPort
	if perses.Spec.ContainerPort != nil {
		containerPort = *perses.Spec.ContainerPort
	}
	return httpProtocol, containerPort
}

func (f *PersesClientFactoryWithConfig) buildBaseConfig(ctx context.Context, k8sClient client.Reader, perses *persesv1alpha2.Perses) (clientConfig.RestConfigClient, error) {
	config := clientConfig.RestConfigClient{}

	if isKubernetesAuthEnabled(perses) && isClientOAuthEnabled(perses) {
		return config, fmt.Errorf("kubernetesAuth and oauth are mutually exclusive; cannot configure both for Perses %s/%s", perses.Namespace, perses.Name)
	}

	if isKubernetesAuthEnabled(perses) {
		if !f.trust.IsTrusted(perses) {
			return config, fmt.Errorf("kubernetesAuth is not allowed for Perses instance %s/%s: namespace %q is not listed in --%s",
				perses.Namespace, perses.Name, perses.Namespace, TrustedInstanceNamespacesFlag)
		}
		tokenBytes, err := os.ReadFile(f.tokenPath)
		if err != nil {
			return config, fmt.Errorf("failed to read service account token from %s: %w", f.tokenPath, err)
		}
		saToken := string(tokenBytes)
		if saToken == "" {
			return config, fmt.Errorf("service account token is empty, ensure the Perses operator has the correct permissions")
		}
		config.Headers = map[string]string{
			"Authorization": "Bearer " + saToken,
		}
	}

	if isClientTLSEnabled(perses) {
		tls := perses.Spec.Client.TLS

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
				caData, _, err := GetTLSCertData(ctx, k8sClient, perses.Namespace, perses.Name, tls.CaCert)
				if err != nil {
					return config, err
				}
				tlsConfig.CA = caData
			case persesv1alpha2.SecretSourceTypeFile:
				caData, err := ReadSecretFile(tls.CaCert.CertPath, f.allowedDirs)
				if err != nil {
					return config, fmt.Errorf("invalid CA cert file for Perses %s/%s: %w", perses.Namespace, perses.Name, err)
				}
				tlsConfig.CA = string(caData)
			}
		}

		if tls.UserCert != nil {
			switch tls.UserCert.Type {
			case persesv1alpha2.SecretSourceTypeSecret, persesv1alpha2.SecretSourceTypeConfigMap:
				cert, key, err := GetTLSCertData(ctx, k8sClient, perses.Namespace, perses.Name, tls.UserCert)
				if err != nil {
					return config, err
				}
				tlsConfig.Cert = cert
				tlsConfig.Key = key
			case persesv1alpha2.SecretSourceTypeFile:
				if tls.UserCert.PrivateKeyPath == nil || *tls.UserCert.PrivateKeyPath == "" {
					return config, fmt.Errorf("privateKeyPath is required when user cert type is file for Perses %s/%s", perses.Namespace, perses.Name)
				}
				cert, err := ReadSecretFile(tls.UserCert.CertPath, f.allowedDirs)
				if err != nil {
					return config, fmt.Errorf("invalid user cert file for Perses %s/%s: %w", perses.Namespace, perses.Name, err)
				}
				key, err := ReadSecretFile(*tls.UserCert.PrivateKeyPath, f.allowedDirs)
				if err != nil {
					return config, fmt.Errorf("invalid user cert private key file for Perses %s/%s: %w", perses.Namespace, perses.Name, err)
				}
				tlsConfig.Cert = string(cert)
				tlsConfig.Key = string(key)
			}
		}

		config.TLSConfig = tlsConfig
	}

	// OAuth 2.0 client_credentials: the token URL points at Perses's own native
	// provider token endpoint (e.g. <perses-url>/api/auth/providers/oidc/<slug>/token).
	// Perses exchanges these credentials with the external identity provider, syncs
	// the user, and issues its own token. The underlying REST client fetches and
	// auto-refreshes that token, so tokens are always minted by Perses itself.
	if isClientOAuthEnabled(perses) {
		oauthCfg := perses.Spec.Client.OAuth

		authStyle := 0
		if oauthCfg.AuthStyle != nil {
			authStyle = int(*oauthCfg.AuthStyle)
		}

		oauthConfig := &secret.OAuth{
			TokenURL:       oauthCfg.TokenURL,
			Scopes:         oauthCfg.Scopes,
			AuthStyle:      authStyle,
			EndpointParams: oauthCfg.EndpointParams,
		}

		switch oauthCfg.Type {
		case persesv1alpha2.SecretSourceTypeSecret, persesv1alpha2.SecretSourceTypeConfigMap:
			clientID, clientSecret, err := GetOAuthData(ctx, k8sClient, perses.Namespace, perses.Name, oauthCfg)
			if err != nil {
				return config, err
			}
			oauthConfig.ClientID = clientID
			oauthConfig.ClientSecret = clientSecret
		case persesv1alpha2.SecretSourceTypeFile:
			if oauthCfg.ClientIDPath == nil {
				return config, fmt.Errorf("clientIDPath is required when OAuth type is file for Perses %s/%s", perses.Namespace, perses.Name)
			}
			if oauthCfg.ClientSecretPath == nil {
				return config, fmt.Errorf("clientSecretPath is required when OAuth type is file for Perses %s/%s", perses.Namespace, perses.Name)
			}
			clientID, err := ReadSecretFile(*oauthCfg.ClientIDPath, f.allowedDirs)
			if err != nil {
				return config, fmt.Errorf("invalid OAuth client ID file for Perses %s/%s: %w", perses.Namespace, perses.Name, err)
			}
			oauthConfig.ClientID = string(clientID)
			clientSecret, err := ReadSecretFile(*oauthCfg.ClientSecretPath, f.allowedDirs)
			if err != nil {
				return config, fmt.Errorf("invalid OAuth client secret file for Perses %s/%s: %w", perses.Namespace, perses.Name, err)
			}
			oauthConfig.ClientSecret = string(clientSecret)
		default:
			return config, fmt.Errorf("unsupported OAuth source type %q for Perses %s/%s", oauthCfg.Type, perses.Namespace, perses.Name)
		}

		config.OAuth = oauthConfig
	}

	return config, nil
}

func (f *PersesClientFactoryWithConfig) createClientForURL(urlStr string, baseConfig clientConfig.RestConfigClient) (v1.ClientInterface, error) {
	parsedURL, err := speccommon.ParseURL(urlStr)
	if err != nil {
		return nil, err
	}

	config := baseConfig
	config.URL = parsedURL

	restClient, err := clientConfig.NewRESTClient(config)
	if err != nil {
		return nil, err
	}

	return v1.NewWithClient(restClient), nil
}

// podOAuthTransport owns both connection pools. oauth2.Transport alone does not
// forward CloseIdleConnections, which the client cache uses on eviction.
type podOAuthTransport struct {
	*oauth2.Transport
	tokenTransport http.RoundTripper
}

func (t *podOAuthTransport) CloseIdleConnections() {
	for _, transport := range []http.RoundTripper{t.Base, t.tokenTransport} {
		if closer, ok := transport.(interface{ CloseIdleConnections() }); ok {
			closer.CloseIdleConnections()
		}
	}
}

func (f *PersesClientFactoryWithConfig) createPodClientForURL(urlStr string, baseConfig clientConfig.RestConfigClient, tokenTLSConfig *secret.TLSConfig) (v1.ClientInterface, error) {
	oauth := baseConfig.OAuth
	if oauth == nil {
		return f.createClientForURL(urlStr, baseConfig)
	}
	clientSecret, err := oauth.GetClientSecret()
	if err != nil {
		return nil, err
	}

	// Keep upstream REST construction, but do not let its OAuth setup share the
	// API transport's service-name pin with requests to the native token URL.
	baseConfig.OAuth = nil
	c, err := f.createClientForURL(urlStr, baseConfig)
	if err != nil {
		return nil, err
	}
	httpClient := c.RESTClient().Client
	tokenTransport, err := clientConfig.NewRoundTripper(httpClient.Timeout, tokenTLSConfig)
	if err != nil {
		httpClient.CloseIdleConnections()
		return nil, err
	}
	tokenClient := &http.Client{Transport: tokenTransport, Timeout: httpClient.Timeout}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, tokenClient)
	oauthConfig := &clientcredentials.Config{
		ClientID:     oauth.ClientID,
		ClientSecret: clientSecret,
		TokenURL:     oauth.TokenURL,
		Scopes:       oauth.Scopes,
		AuthStyle:    oauth2.AuthStyle(oauth.AuthStyle),
		// Perses v0.55.0 NewRESTClient does not forward EndpointParams.
	}
	httpClient.Transport = &podOAuthTransport{
		Transport: &oauth2.Transport{
			Base:   httpClient.Transport,
			Source: oauthConfig.TokenSource(ctx),
		},
		tokenTransport: tokenTransport,
	}
	return c, nil
}

func (f *PersesClientFactoryWithConfig) getServiceURL(perses *persesv1alpha2.Perses) string {
	httpProtocol, containerPort := f.getProtocolAndPort(perses)

	serverURLFlag := flag.Lookup(PersesServerURLFlag)
	if serverURLFlag != nil && serverURLFlag.Value.String() != "" {
		return serverURLFlag.Value.String()
	}

	return fmt.Sprintf("%s://%s.%s.svc.cluster.local:%d%s", httpProtocol, perses.Name, perses.Namespace, containerPort, perses.Spec.Config.APIPrefix)
}

// buildClient builds a single REST client targeting the Perses Service URL.
func (f *PersesClientFactoryWithConfig) buildClient(ctx context.Context, k8sClient client.Reader, perses persesv1alpha2.Perses) (v1.ClientInterface, error) {
	baseConfig, err := f.buildBaseConfig(ctx, k8sClient, &perses)
	if err != nil {
		return nil, err
	}
	return f.createClientForURL(f.getServiceURL(&perses), baseConfig)
}

func (f *PersesClientFactoryWithConfig) CreateClient(ctx context.Context, k8sClient client.Reader, perses persesv1alpha2.Perses) (v1.ClientInterface, error) {
	instanceKey := fmt.Sprintf("%s/%s", perses.Namespace, perses.Name)
	fingerprint := configFingerprint(perses)

	return f.getOrBuildCached(instanceKey, "", fingerprint, func() (v1.ClientInterface, error) {
		return f.buildClient(ctx, k8sClient, perses)
	})
}

// getOrBuildCached returns the cached client for instanceKey/subKey when its
// fingerprint matches and it has not expired, otherwise it builds a new one via
// build and stores it. The build runs without any lock held to avoid blocking
// other controllers during slow operations (TLS cert fetches from the API server).
//
// The TTL bounds credential staleness (SA token, TLS certs) so the fingerprint
// only tracks config shape (Generation, port, TLS flags).
func (f *PersesClientFactoryWithConfig) getOrBuildCached(instanceKey, subKey, fingerprint string, build func() (v1.ClientInterface, error)) (v1.ClientInterface, error) {
	// Check cache under read lock — no file I/O needed.
	f.mtx.RLock()
	if cached, ok := f.cacheHit(instanceKey, subKey, fingerprint); ok {
		f.mtx.RUnlock()
		return cached, nil
	}
	f.mtx.RUnlock()

	newClient, err := build()
	if err != nil {
		return nil, err
	}

	// Store in cache under write lock. Re-check in case another goroutine raced.
	f.mtx.Lock()
	if cached, ok := f.cacheHit(instanceKey, subKey, fingerprint); ok {
		f.mtx.Unlock()
		return cached, nil
	}
	if old, exists := f.cache[instanceKey][subKey]; exists {
		closeClientConnections(old.client)
	}
	if f.cache[instanceKey] == nil {
		f.cache[instanceKey] = make(map[string]clientCacheEntry)
	}
	f.cache[instanceKey][subKey] = clientCacheEntry{
		client:      newClient,
		fingerprint: fingerprint,
		createdAt:   time.Now(),
	}
	f.sweepExpiredLocked()
	f.mtx.Unlock()

	return newClient, nil
}

func (f *PersesClientFactoryWithConfig) CreateClientsForAllPods(ctx context.Context, k8sClient client.Reader, perses persesv1alpha2.Perses) ([]v1.ClientInterface, error) {
	serverURLFlag := flag.Lookup(PersesServerURLFlag)
	if (serverURLFlag != nil && serverURLFlag.Value.String() != "") || perses.Spec.Config.Database.SQL != nil {
		c, err := f.CreateClient(ctx, k8sClient, perses)
		if err != nil {
			return nil, err
		}
		return []v1.ClientInterface{c}, nil
	}

	baseConfig, err := f.buildBaseConfig(ctx, k8sClient, &perses)
	if err != nil {
		return nil, err
	}

	// Preserve the original TLS settings for the token URL. Only API requests
	// dial pods by IP while verifying the Service FQDN.
	tokenTLSConfig := baseConfig.TLSConfig
	if isTLSEnabled(&perses) {
		apiTLSConfig := secret.TLSConfig{}
		if baseConfig.TLSConfig != nil {
			apiTLSConfig = *baseConfig.TLSConfig
		}
		apiTLSConfig.ServerName = fmt.Sprintf("%s.%s.svc.cluster.local", perses.Name, perses.Namespace)
		baseConfig.TLSConfig = &apiTLSConfig
	}

	podList := &corev1.PodList{}
	err = k8sClient.List(ctx, podList,
		client.InNamespace(perses.Namespace),
		client.MatchingLabels(SelectorLabelsForPerses(perses.Name, &perses)),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to list pods for Perses instance %s/%s: %w", perses.Namespace, perses.Name, err)
	}

	httpProtocol, containerPort := f.getProtocolAndPort(&perses)

	instanceKey := fmt.Sprintf("%s/%s", perses.Namespace, perses.Name)
	fingerprint := configFingerprint(perses)

	var clients []v1.ClientInterface
	for i := range podList.Items {
		pod := &podList.Items[i]
		if !isPodReady(pod) {
			continue
		}
		hostPort := net.JoinHostPort(pod.Status.PodIP, strconv.Itoa(int(containerPort)))
		urlStr := fmt.Sprintf("%s://%s%s", httpProtocol, hostPort, perses.Spec.Config.APIPrefix)
		c, err := f.getOrBuildCached(instanceKey, pod.Status.PodIP, fingerprint, func() (v1.ClientInterface, error) {
			return f.createPodClientForURL(urlStr, baseConfig, tokenTLSConfig)
		})
		if err != nil {
			return nil, err
		}
		clients = append(clients, c)
	}

	if len(clients) == 0 {
		return nil, fmt.Errorf("%w %s/%s", ErrNoReadyPods, perses.Namespace, perses.Name)
	}

	return clients, nil
}

type PersesClientFactoryWithClient struct {
	client v1.ClientInterface
}

func NewWithClient(client v1.ClientInterface) PersesClientFactory {
	return &PersesClientFactoryWithClient{client: client}
}

func (f *PersesClientFactoryWithClient) CreateClient(_ context.Context, _ client.Reader, _ persesv1alpha2.Perses) (v1.ClientInterface, error) {
	return f.client, nil
}

func (f *PersesClientFactoryWithClient) CreateClientsForAllPods(_ context.Context, _ client.Reader, _ persesv1alpha2.Perses) ([]v1.ClientInterface, error) {
	return []v1.ClientInterface{f.client}, nil
}
