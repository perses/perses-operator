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
	"os"
	"sort"
	"strings"

	"github.com/perses/perses-operator/api/v1alpha2"
)

const (
	TrustedInstanceNamespacesFlag = "trusted-instance-namespaces"
	TrustAllNamespaces            = "*"

	serviceAccountNamespacePath = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
)

// InstanceTrust decides which Perses instances may receive the operator's
// ServiceAccount token and resources defined in other namespaces. Anyone
// allowed to create a Perses CR controls the server it points to, so only
// instances in namespaces chosen by the cluster administrator are trusted.
// A nil *InstanceTrust trusts no namespace.
type InstanceTrust struct {
	all        bool
	namespaces map[string]struct{}
}

func NewInstanceTrust(namespaces []string) *InstanceTrust {
	t := &InstanceTrust{namespaces: make(map[string]struct{})}
	for _, ns := range namespaces {
		ns = strings.TrimSpace(ns)
		switch ns {
		case "":
		case TrustAllNamespaces:
			t.all = true
		default:
			t.namespaces[ns] = struct{}{}
		}
	}
	return t
}

// ParseInstanceTrust builds an InstanceTrust from the comma-separated flag
// value, falling back to the operator's own namespace when the flag is empty.
func ParseInstanceTrust(flagValue string, operatorNamespace string) *InstanceTrust {
	if strings.TrimSpace(flagValue) == "" {
		return NewInstanceTrust([]string{operatorNamespace})
	}
	return NewInstanceTrust(strings.Split(flagValue, ","))
}

// OperatorNamespace returns the namespace the operator runs in, or "" if it
// cannot be determined (e.g. when running outside a cluster).
func OperatorNamespace() string {
	if ns := os.Getenv("POD_NAMESPACE"); ns != "" {
		return ns
	}
	data, err := os.ReadFile(serviceAccountNamespacePath)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func (t *InstanceTrust) IsTrusted(perses *v1alpha2.Perses) bool {
	if t == nil || perses == nil {
		return false
	}
	if t.all {
		return true
	}
	_, ok := t.namespaces[perses.Namespace]
	return ok
}

// CanReceiveFrom reports whether resources from sourceNamespace may be synced
// to the given instance. An empty sourceNamespace denotes a cluster-scoped
// resource.
func (t *InstanceTrust) CanReceiveFrom(perses *v1alpha2.Perses, sourceNamespace string) bool {
	if perses == nil {
		return false
	}
	if sourceNamespace != "" && perses.Namespace == sourceNamespace {
		return true
	}
	return t.IsTrusted(perses)
}

// String returns a human-readable description for logs.
func (t *InstanceTrust) String() string {
	if t == nil {
		return "none"
	}
	if t.all {
		return TrustAllNamespaces
	}
	if len(t.namespaces) == 0 {
		return "none"
	}
	names := make([]string, 0, len(t.namespaces))
	for ns := range t.namespaces {
		names = append(names, ns)
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

// Filter splits instances into those that may receive resources from
// sourceNamespace and the "namespace/name" keys of those that may not.
func (t *InstanceTrust) Filter(instances []v1alpha2.Perses, sourceNamespace string) ([]v1alpha2.Perses, []string) {
	allowed := make([]v1alpha2.Perses, 0, len(instances))
	var skipped []string
	for i := range instances {
		if t.CanReceiveFrom(&instances[i], sourceNamespace) {
			allowed = append(allowed, instances[i])
		} else {
			skipped = append(skipped, instances[i].Namespace+"/"+instances[i].Name)
		}
	}
	return allowed, skipped
}
