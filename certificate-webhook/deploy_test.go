package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	certificates "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	apps "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	rbac "k8s.io/api/rbac/v1"
	registration "k8s.io/kube-aggregator/pkg/apis/apiregistration/v1"
	"sigs.k8s.io/yaml"

	"github.com/flui-cloud/infra/certificate-webhook/solver"
)

func blank(kind string) any {
	switch kind {
	case "Deployment":
		return &apps.Deployment{}
	case "Service":
		return &core.Service{}
	case "ServiceAccount":
		return &core.ServiceAccount{}
	case "APIService":
		return &registration.APIService{}
	case "Role":
		return &rbac.Role{}
	case "RoleBinding":
		return &rbac.RoleBinding{}
	case "ClusterRole":
		return &rbac.ClusterRole{}
	case "ClusterRoleBinding":
		return &rbac.ClusterRoleBinding{}
	case "Issuer":
		return &certificates.Issuer{}
	case "Certificate":
		return &certificates.Certificate{}
	}
	return nil
}

// manifests reads every object, refusing a field Kubernetes does not know.
func manifests(t *testing.T) map[string]any {
	t.Helper()
	files, _ := filepath.Glob("deploy/*.yaml")
	found := map[string]any{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, one := range bytes.Split(raw, []byte("\n---\n")) {
			var head struct {
				Kind     string `json:"kind"`
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
			}
			if err := yaml.Unmarshal(one, &head); err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			into := blank(head.Kind)
			if into == nil {
				t.Fatalf("%s holds an unexpected %q", file, head.Kind)
			}
			if err := yaml.UnmarshalStrict(one, into); err != nil {
				t.Fatalf("%s, %s %s: %v", file, head.Kind, head.Metadata.Name, err)
			}
			found[head.Kind+" "+head.Metadata.Name] = into
		}
	}
	return found
}

func bundled(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("providers")
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(raw))
}

func TestEveryProviderThatWritesDNSIsBundled(t *testing.T) {
	files, _ := filepath.Glob("../providers/*/module.go")
	writing := []string{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if name := filepath.Base(filepath.Dir(file)); name != "fake" && bytes.Contains(raw, []byte(`"dns.create"`)) {
			writing = append(writing, name)
		}
	}
	if got := bundled(t); !slices.Equal(got, writing) {
		t.Fatalf("the image holds %q and %q write DNS records", got, writing)
	}
}

func TestOnlyTheCredentialsOfBundledProvidersCanBeRead(t *testing.T) {
	names := []string{}
	for _, provider := range bundled(t) {
		names = append(names, "flui-dns-"+provider)
	}
	for name, one := range manifests(t) {
		rules := []rbac.PolicyRule{}
		switch r := one.(type) {
		case *rbac.Role:
			rules = r.Rules
		case *rbac.ClusterRole:
			rules = r.Rules
			if len(rules) != 1 || !slices.Equal(rules[0].APIGroups, []string{solver.Group}) || !slices.Equal(rules[0].Resources, []string{solver.Name}) {
				t.Errorf("%s allows %+v", name, rules)
			}
			continue
		default:
			continue
		}
		if len(rules) != 1 || !slices.Equal(rules[0].Resources, []string{"secrets"}) || !slices.Equal(rules[0].Verbs, []string{"get"}) || !slices.Equal(rules[0].ResourceNames, names) {
			t.Errorf("%s allows %+v", name, rules)
		}
	}
}

func TestTheWebhookIsLockedDownAndReachable(t *testing.T) {
	all := manifests(t)
	pod := all["Deployment flui-certificate-webhook"].(*apps.Deployment).Spec.Template
	container := pod.Spec.Containers[0]
	limits := container.SecurityContext
	if !*pod.Spec.SecurityContext.RunAsNonRoot || *pod.Spec.SecurityContext.RunAsUser == 0 || !*limits.ReadOnlyRootFilesystem ||
		*limits.AllowPrivilegeEscalation || !slices.Equal(limits.Capabilities.Drop, []core.Capability{"ALL"}) || limits.Capabilities.Add != nil {
		t.Errorf("%+v %+v", pod.Spec.SecurityContext, limits)
	}
	service := all["Service flui-certificate-webhook"].(*core.Service)
	for k, v := range service.Spec.Selector {
		if pod.Labels[k] != v {
			t.Errorf("the service looks for %s=%s", k, v)
		}
	}
	api := all["APIService v1alpha1."+solver.Group].(*registration.APIService)
	served := all["Certificate flui-certificate-webhook-tls"].(*certificates.Certificate)
	if api.Spec.Group != solver.Group || api.Spec.Service.Name != service.Name || api.Spec.InsecureSkipTLSVerify ||
		api.Annotations["cert-manager.io/inject-ca-from"] != served.Namespace+"/"+served.Name ||
		!slices.Contains(served.Spec.DNSNames, service.Name+"."+service.Namespace+".svc") ||
		pod.Spec.Volumes[0].Secret.SecretName != served.Spec.SecretName {
		t.Errorf("%+v %+v", api.Spec, served.Spec)
	}
}
