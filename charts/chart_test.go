// Package charts_test renders the Helm chart and checks it against
// docs/spec/06-deployment.md (DEP-*).
package charts_test

import (
	"bytes"
	"os/exec"
	"reflect"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

type object = map[string]any

const (
	release   = "retro"
	namespace = "retro-system"
	fullname  = "retro-flux-retro"
)

var oidc = []string{
	"--set", "oidc.issuerURL=https://idp.example.com",
	"--set", "oidc.clientID=flux-retro",
	"--set", "oidc.redirectURL=https://retro.example.com/auth/callback",
	"--set", "oidc.clientSecret=s3cr3t-client-value",
	"--set", "session.key=c2Vzc2lvbi1rZXktdmFsdWUtMzItYnl0ZXMtbG9uZyE=",
}

// helmTemplate renders the chart. A rendering failure is returned as text.
func helmTemplate(t *testing.T, args ...string) (objs []object, stderr string, err error) {
	t.Helper()
	return helmTemplateAs(t, release, namespace, args...)
}

// helmTemplateAs renders the chart as a release of the given name.
func helmTemplateAs(t *testing.T, release, namespace string, args ...string) (objs []object, stderr string, err error) {
	t.Helper()
	if _, lookErr := exec.LookPath("helm"); lookErr != nil {
		t.Skip("helm is not on PATH")
	}
	cmd := exec.Command("helm", append([]string{"template", release, "flux-retro", "--namespace", namespace}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, errb.String(), err
	}
	for _, doc := range strings.Split("\n"+out.String(), "\n---") {
		var o object
		if uerr := yaml.Unmarshal([]byte(doc), &o); uerr != nil {
			t.Fatalf("rendered document is not valid YAML: %v\n%s", uerr, doc)
		}
		if len(o) > 0 {
			objs = append(objs, o)
		}
	}
	return objs, errb.String(), nil
}

func render(t *testing.T, args ...string) []object {
	t.Helper()
	objs, stderr, err := helmTemplate(t, args...)
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, stderr)
	}
	return objs
}

// dig walks nested maps; a missing step yields nil.
func dig(v any, path ...string) any {
	for _, p := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

func str(v any, path ...string) string {
	s, _ := dig(v, path...).(string)
	return s
}

func list(v any, path ...string) []any {
	l, _ := dig(v, path...).([]any)
	return l
}

func strs(v any, path ...string) []string {
	var out []string
	for _, e := range list(v, path...) {
		s, _ := e.(string)
		out = append(out, s)
	}
	return out
}

func ofKind(objs []object, kind string) []object {
	var out []object
	for _, o := range objs {
		if o["kind"] == kind {
			out = append(out, o)
		}
	}
	return out
}

func one(t *testing.T, objs []object, kind string) object {
	t.Helper()
	found := ofKind(objs, kind)
	if len(found) != 1 {
		t.Fatalf("want exactly one %s, got %d", kind, len(found))
	}
	return found[0]
}

func container(t *testing.T, objs []object) (pod, c any) {
	t.Helper()
	pod = dig(one(t, objs, "Deployment"), "spec", "template", "spec")
	cs := list(pod, "containers")
	if len(cs) != 1 {
		t.Fatalf("want one container, got %d", len(cs))
	}
	return pod, cs[0]
}

func hasArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func hasArgPrefix(args []string, prefix string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, prefix) {
			return true
		}
	}
	return false
}

// rules flattens RBAC rules to "group/resource" -> sorted verbs.
func rules(o object) map[string][]string {
	out := map[string][]string{}
	for _, r := range list(o, "rules") {
		for _, g := range strs(r, "apiGroups") {
			for _, res := range strs(r, "resources") {
				verbs := append(out[g+"/"+res], strs(r, "verbs")...)
				sort.Strings(verbs)
				out[g+"/"+res] = verbs
			}
		}
	}
	return out
}

func TestChart(t *testing.T) {
	objs := render(t, oidc...)

	t.Run("DEP-1 pod security", func(t *testing.T) {
		pod, c := container(t, objs)
		sc := dig(c, "securityContext")
		if dig(sc, "readOnlyRootFilesystem") != true {
			t.Error("readOnlyRootFilesystem is not true")
		}
		if dig(sc, "allowPrivilegeEscalation") != false {
			t.Error("allowPrivilegeEscalation is not false")
		}
		if dig(sc, "privileged") == true {
			t.Error("container is privileged")
		}
		if !reflect.DeepEqual(strs(sc, "capabilities", "drop"), []string{"ALL"}) {
			t.Errorf("capabilities.drop = %v", strs(sc, "capabilities", "drop"))
		}
		if add := list(sc, "capabilities", "add"); len(add) != 0 {
			t.Errorf("capabilities.add = %v", add)
		}
		if dig(sc, "runAsNonRoot") != true || dig(pod, "securityContext", "runAsNonRoot") != true {
			t.Error("runAsNonRoot is not true on both pod and container")
		}
		if uid, _ := dig(pod, "securityContext", "runAsUser").(float64); uid == 0 {
			t.Error("pod runs as uid 0 or sets no uid")
		}
		if str(sc, "seccompProfile", "type") != "RuntimeDefault" || str(pod, "securityContext", "seccompProfile", "type") != "RuntimeDefault" {
			t.Error("seccomp profile is not RuntimeDefault")
		}

		// The only volumes are emptyDirs, mounted at /work and /tmp.
		volumes := map[string]bool{}
		for _, v := range list(pod, "volumes") {
			if _, ok := dig(v, "emptyDir").(map[string]any); !ok || len(v.(map[string]any)) != 2 {
				t.Errorf("volume %v is not a plain emptyDir", v)
			}
			volumes[str(v, "name")] = true
		}
		var mounts []string
		for _, m := range list(c, "volumeMounts") {
			if !volumes[str(m, "name")] {
				t.Errorf("mount %v has no emptyDir volume", m)
			}
			mounts = append(mounts, str(m, "mountPath"))
		}
		sort.Strings(mounts)
		if !reflect.DeepEqual(mounts, []string{"/tmp", "/work"}) {
			t.Errorf("writable mounts = %v, want /tmp and /work", mounts)
		}
		if !hasArg(strs(c, "args"), "--work-dir=/work") {
			t.Error("--work-dir does not point at the emptyDir")
		}
	})

	t.Run("DEP-2 cluster-wide RBAC is exactly the allowed set", func(t *testing.T) {
		all := []string{"create", "delete", "get", "list", "patch", "update", "watch"}
		want := map[string][]string{
			"apps/deployments":  {"get", "list", "watch"},
			"apps/statefulsets": {"get", "list", "watch"},
			"apps/daemonsets":   {"get", "list", "watch"},
			"batch/cronjobs":    {"get", "list", "watch"},
			"kustomize.toolkit.fluxcd.io/kustomizations":     {"get", "list", "watch"},
			"helm.toolkit.fluxcd.io/helmreleases":            {"get", "list", "watch"},
			"flagger.app/canaries":                           {"get", "list"},
			"source.toolkit.fluxcd.io/gitrepositories":       {"get", "list", "patch", "watch"},
			"source.toolkit.fluxcd.io/ocirepositories":       {"get", "list", "watch"},
			"image.toolkit.fluxcd.io/imagerepositories":      all,
			"image.toolkit.fluxcd.io/imagepolicies":          all,
			"image.toolkit.fluxcd.io/imageupdateautomations": all,
			"fluxcd.controlplane.io/fluxinstances":           {"get", "list", "watch"},
			"authorization.k8s.io/subjectaccessreviews":      {"create"},
			"/events":              {"create", "list", "patch"},
			"events.k8s.io/events": {"create", "patch"},
		}
		cr := one(t, objs, "ClusterRole")
		if got := rules(cr); !reflect.DeepEqual(got, want) {
			t.Errorf("ClusterRole rules:\n got %v\nwant %v", got, want)
		}
		crb := one(t, objs, "ClusterRoleBinding")
		if str(crb, "roleRef", "kind") != "ClusterRole" || str(crb, "roleRef", "name") != str(cr, "metadata", "name") {
			t.Errorf("ClusterRoleBinding roleRef = %v", crb["roleRef"])
		}
		subjects := list(crb, "subjects")
		if len(subjects) != 1 || str(subjects[0], "kind") != "ServiceAccount" ||
			str(subjects[0], "name") != fullname || str(subjects[0], "namespace") != namespace {
			t.Errorf("ClusterRoleBinding subjects = %v", subjects)
		}
		pod, _ := container(t, objs)
		if str(pod, "serviceAccountName") != fullname || str(one(t, objs, "ServiceAccount"), "metadata", "name") != fullname {
			t.Error("the Deployment does not run as the chart's ServiceAccount")
		}
	})

	t.Run("DEP-3 secrets are readable only through namespaced Roles", func(t *testing.T) {
		for key, verbs := range rules(one(t, objs, "ClusterRole")) {
			if strings.HasSuffix(key, "/secrets") || strings.HasSuffix(key, "/*") || strings.HasPrefix(key, "*/") {
				t.Errorf("ClusterRole grants %s %v", key, verbs)
			}
		}
		// Each want is a namespace, or "<namespace>: <name> <name>" where only
		// those Secrets may be read.
		check := func(objs []object, want ...string) {
			t.Helper()
			roles, bindings := ofKind(objs, "Role"), ofKind(objs, "RoleBinding")
			if len(roles) != len(want) || len(bindings) != len(want) {
				t.Fatalf("want %d Role/RoleBinding pairs, got %d/%d", len(want), len(roles), len(bindings))
			}
			for i, w := range want {
				ns, named, _ := strings.Cut(w, ": ")
				role, rb := roles[i], bindings[i]
				if str(role, "metadata", "namespace") != ns || str(rb, "metadata", "namespace") != ns {
					t.Errorf("pair %d is in %q/%q, want %q", i, str(role, "metadata", "namespace"), str(rb, "metadata", "namespace"), ns)
				}
				if got := rules(role); !reflect.DeepEqual(got, map[string][]string{"/secrets": {"get"}}) {
					t.Errorf("Role in %s grants %v, want only get on secrets", ns, got)
				}
				var names []string
				for _, r := range list(role, "rules") {
					names = append(names, strs(r, "resourceNames")...)
				}
				if got := strings.Join(names, " "); got != named {
					t.Errorf("Role in %s is for the secrets %q, want %q", ns, got, named)
				}
				if str(rb, "roleRef", "kind") != "Role" || str(rb, "roleRef", "name") != str(role, "metadata", "name") {
					t.Errorf("RoleBinding in %s roleRef = %v", ns, rb["roleRef"])
				}
				subjects := list(rb, "subjects")
				if len(subjects) != 1 || str(subjects[0], "name") != fullname || str(subjects[0], "namespace") != namespace {
					t.Errorf("RoleBinding in %s subjects = %v", ns, subjects)
				}
			}
		}
		check(objs, "flux-system")
		check(render(t, append(oidc, "--set", "gitSecretNamespaces={flux-system,tenant-a}")...), "flux-system", "tenant-a")
		check(render(t, append(oidc, "--set", "gitSecretNamespaces=null")...))

		// Named Secrets: one Role in each namespace, for those names alone.
		// A namespace that is listed whole is not narrowed by a name in it.
		check(render(t, append(oidc, "--set", "gitSecretNamespaces={podinfo}",
			"--set", "gitSecrets={tenant-b/deploy,flux-system/push-auth,flux-system/other,flux-system/push-auth,podinfo/key}")...),
			"podinfo", "flux-system: push-auth other", "tenant-b: deploy")
		check(render(t, append(oidc, "--set", "gitSecretNamespaces=null", "--set", "gitSecrets={flux-system/push-auth}")...),
			"flux-system: push-auth")
		for _, bad := range []string{"push-auth", "flux-system/", "/push-auth", "a/b/c"} {
			_, stderr, err := helmTemplate(t, append(oidc, "--set", "gitSecrets={"+bad+"}")...)
			if err == nil || !strings.Contains(stderr, "is not <namespace>/<name>") {
				t.Errorf("gitSecrets={%s}: err %v, stderr %s", bad, err, stderr)
			}
		}
	})

	t.Run("DEP-4 secrets come from a Secret as environment variables", func(t *testing.T) {
		const clientSecret = "s3cr3t-client-value"
		const sessionKey = "c2Vzc2lvbi1rZXktdmFsdWUtMzItYnl0ZXMtbG9uZyE="

		secret := one(t, objs, "Secret")
		if str(secret, "metadata", "name") != fullname {
			t.Errorf("Secret name = %s", str(secret, "metadata", "name"))
		}
		// data values are base64; sigs.k8s.io/yaml leaves them as strings.
		if str(secret, "data", "oidc-client-secret") != "czNjcjN0LWNsaWVudC12YWx1ZQ==" {
			t.Errorf("oidc-client-secret = %q", str(secret, "data", "oidc-client-secret"))
		}
		if str(secret, "data", "session-key") != "YzJWemMybHZiaTFyWlhrdGRtRnNkV1V0TXpJdFlubDBaWE10Ykc5dVp5RT0=" {
			t.Errorf("session-key = %q", str(secret, "data", "session-key"))
		}

		checkEnv := func(objs []object, secretName string) {
			t.Helper()
			_, c := container(t, objs)
			refs := map[string]string{}
			for _, e := range list(c, "env") {
				if _, literal := e.(map[string]any)["value"]; literal {
					t.Errorf("env %s has a literal value", str(e, "name"))
				}
				refs[str(e, "name")] = str(e, "valueFrom", "secretKeyRef", "name") + "/" + str(e, "valueFrom", "secretKeyRef", "key")
			}
			if refs["OIDC_CLIENT_SECRET"] != secretName+"/oidc-client-secret" {
				t.Errorf("OIDC_CLIENT_SECRET comes from %q", refs["OIDC_CLIENT_SECRET"])
			}
			if refs["SESSION_KEY"] != secretName+"/session-key" {
				t.Errorf("SESSION_KEY comes from %q", refs["SESSION_KEY"])
			}
			for _, a := range strs(c, "args") {
				if strings.Contains(a, clientSecret) || strings.Contains(a, sessionKey) ||
					strings.Contains(a, "client-secret") || strings.Contains(a, "session-key") {
					t.Errorf("argument %q carries a secret", a)
				}
			}
			// Nothing else in the Deployment leaks the values either.
			raw, _ := yaml.Marshal(one(t, objs, "Deployment"))
			if bytes.Contains(raw, []byte(clientSecret)) || bytes.Contains(raw, []byte(sessionKey)) {
				t.Error("the Deployment manifest contains a secret value")
			}
		}
		checkEnv(objs, fullname)

		t.Run("existingSecret suppresses the chart's Secret", func(t *testing.T) {
			ext := render(t, append(oidc, "--set", "oidc.existingSecret=my-oidc")...)
			if n := len(ofKind(ext, "Secret")); n != 0 {
				t.Errorf("rendered %d Secrets with existingSecret set", n)
			}
			checkEnv(ext, "my-oidc")
		})

		t.Run("a session key is generated when none is given", func(t *testing.T) {
			gen := render(t, "--set", "oidc.issuerURL=https://idp.example.com", "--set", "oidc.clientID=x",
				"--set", "oidc.redirectURL=https://x/auth/callback")
			if len(str(one(t, gen, "Secret"), "data", "session-key")) < 44 {
				t.Errorf("generated session-key = %q", str(one(t, gen, "Secret"), "data", "session-key"))
			}
		})
	})

	t.Run("DEP-5 service, ingress and probes", func(t *testing.T) {
		_, c := container(t, objs)
		ports := map[string]float64{}
		for _, p := range list(c, "ports") {
			ports[str(p, "name")], _ = dig(p, "containerPort").(float64)
		}
		if !reflect.DeepEqual(ports, map[string]float64{"http": 9080, "health": 8081, "metrics": 8080}) {
			t.Errorf("container ports = %v", ports)
		}
		args := strs(c, "args")
		for _, want := range []string{"--web-bind-address=:9080", "--health-probe-bind-address=:8081", "--metrics-bind-address=:8080"} {
			if !hasArg(args, want) {
				t.Errorf("missing argument %s", want)
			}
		}
		for probe, path := range map[string]string{"livenessProbe": "/healthz", "readinessProbe": "/readyz"} {
			if str(c, probe, "httpGet", "path") != path || str(c, probe, "httpGet", "port") != "health" {
				t.Errorf("%s = %v", probe, dig(c, probe))
			}
		}

		svc := one(t, objs, "Service")
		svcPorts := list(svc, "spec", "ports")
		if len(svcPorts) != 1 || str(svcPorts[0], "targetPort") != "http" {
			t.Errorf("Service ports = %v", svcPorts)
		}
		podLabels, _ := dig(one(t, objs, "Deployment"), "spec", "template", "metadata", "labels").(map[string]any)
		selector, _ := dig(svc, "spec", "selector").(map[string]any)
		if len(selector) == 0 {
			t.Fatal("Service has no selector")
		}
		for k, v := range selector {
			if podLabels[k] != v {
				t.Errorf("Service selector %s=%v does not match the pod labels %v", k, v, podLabels)
			}
		}

		if n := len(ofKind(objs, "Ingress")); n != 0 {
			t.Errorf("Ingress rendered by default (%d)", n)
		}
		ing := one(t, render(t, append(oidc,
			"--set", "ingress.enabled=true",
			"--set", "ingress.className=nginx",
			"--set", "ingress.hosts[0].host=retro.example.com",
			"--set", "ingress.tls[0].secretName=retro-tls",
			"--set", "ingress.tls[0].hosts[0]=retro.example.com")...), "Ingress")
		if str(ing, "spec", "ingressClassName") != "nginx" {
			t.Errorf("ingressClassName = %q", str(ing, "spec", "ingressClassName"))
		}
		rules := list(ing, "spec", "rules")
		if len(rules) != 1 || str(rules[0], "host") != "retro.example.com" {
			t.Fatalf("Ingress rules = %v", rules)
		}
		paths := list(rules[0], "http", "paths")
		if len(paths) != 1 || str(paths[0], "backend", "service", "name") != str(svc, "metadata", "name") ||
			str(paths[0], "backend", "service", "port", "name") != "http" {
			t.Errorf("Ingress paths = %v", paths)
		}
		if str(list(ing, "spec", "tls")[0], "secretName") != "retro-tls" {
			t.Errorf("Ingress tls = %v", dig(ing, "spec", "tls"))
		}
	})

	t.Run("DEP-12 Gateway API route", func(t *testing.T) {
		if n := len(ofKind(objs, "HTTPRoute")); n != 0 {
			t.Errorf("HTTPRoute rendered by default (%d)", n)
		}
		route := []string{
			"--set", "httpRoute.enabled=true",
			"--set", "httpRoute.parentRefs[0].name=shared-gateway",
			"--set", "httpRoute.parentRefs[0].namespace=gateway-system",
			"--set", "httpRoute.parentRefs[0].sectionName=web",
			"--set", "httpRoute.hostnames[0]=retro.example.com",
		}
		with := render(t, append(append([]string{}, oidc...), route...)...)
		r := one(t, with, "HTTPRoute")
		if r["apiVersion"] != "gateway.networking.k8s.io/v1" {
			t.Errorf("apiVersion = %v", r["apiVersion"])
		}
		if str(r, "metadata", "namespace") != namespace {
			t.Errorf("namespace = %q: the route must be next to its Service", str(r, "metadata", "namespace"))
		}
		parents := list(r, "spec", "parentRefs")
		if len(parents) != 1 || !reflect.DeepEqual(parents[0], map[string]any{
			"name": "shared-gateway", "namespace": "gateway-system", "sectionName": "web",
		}) {
			t.Errorf("parentRefs = %v", parents)
		}
		if got := strs(r, "spec", "hostnames"); !reflect.DeepEqual(got, []string{"retro.example.com"}) {
			t.Errorf("hostnames = %v", got)
		}
		rs := list(r, "spec", "rules")
		if len(rs) != 1 {
			t.Fatalf("rules = %v", rs)
		}
		matches := list(rs[0], "matches")
		if len(matches) != 1 || str(matches[0], "path", "type") != "PathPrefix" || str(matches[0], "path", "value") != "/" {
			t.Errorf("matches = %v", matches)
		}
		svc := one(t, with, "Service")
		backends := list(rs[0], "backendRefs")
		if len(backends) != 1 || str(backends[0], "name") != str(svc, "metadata", "name") ||
			dig(backends[0], "port") != dig(list(svc, "spec", "ports")[0], "port") {
			t.Errorf("backendRefs = %v, Service ports = %v", backends, dig(svc, "spec", "ports"))
		}
		for _, kind := range []string{"Gateway", "GatewayClass", "Ingress"} {
			if n := len(ofKind(with, kind)); n != 0 {
				t.Errorf("%d %s rendered: the chart only attaches to a Gateway that exists", n, kind)
			}
		}

		t.Run("the Service port is followed", func(t *testing.T) {
			r := one(t, render(t, append(append(append([]string{}, oidc...), route...), "--set", "service.port=8443")...), "HTTPRoute")
			if port := dig(list(list(r, "spec", "rules")[0], "backendRefs")[0], "port"); port != float64(8443) {
				t.Errorf("backend port = %v", port)
			}
		})
		t.Run("a route that cannot work is refused", func(t *testing.T) {
			for name, c := range map[string]struct {
				args []string
				want string
			}{
				"no parent":      {append(append([]string{}, oidc...), "--set", "httpRoute.enabled=true", "--set", "httpRoute.hostnames[0]=retro.example.com"), "httpRoute.parentRefs is required"},
				"unnamed parent": {append(append([]string{}, oidc...), "--set", "httpRoute.enabled=true", "--set", "httpRoute.parentRefs[0].namespace=gateway-system", "--set", "httpRoute.hostnames[0]=retro.example.com"), "needs a name"},
				"no host name":   {append(append([]string{}, oidc...), "--set", "httpRoute.enabled=true", "--set", "httpRoute.parentRefs[0].name=shared-gateway"), "httpRoute.hostnames is required"},
				"no login":       {append([]string{"--set", "insecureNoAuth=true"}, route...), "cannot be combined with insecureNoAuth"},
			} {
				_, stderr, err := helmTemplate(t, c.args...)
				if err == nil {
					t.Errorf("%s: the chart rendered", name)
				} else if !strings.Contains(stderr, c.want) {
					t.Errorf("%s: failure does not explain itself: %s", name, stderr)
				}
			}
		})
	})

	t.Run("DEP-13 LAN mode", func(t *testing.T) {
		route := []string{
			"--set", "httpRoute.enabled=true",
			"--set", "httpRoute.parentRefs[0].name=shared-gateway",
			"--set", "httpRoute.hostnames[0]=retro.lan",
		}
		lan := render(t, append([]string{"--set", "lanMode.enabled=true"}, route...)...)
		_, c := container(t, lan)
		args := strs(c, "args")
		for _, want := range []string{"--web-bind-address=:9080", "--lan-mode", "--lan-hosts=retro.lan"} {
			if !hasArg(args, want) {
				t.Errorf("missing argument %s in %v", want, args)
			}
		}
		for _, prefix := range []string{"--insecure-no-auth", "--oidc-", "--lan-user", "--dev-user"} {
			if hasArgPrefix(args, prefix) {
				t.Errorf("argument %s… present in LAN mode: %v", prefix, args)
			}
		}
		for _, e := range list(c, "env") {
			if str(e, "name") == "OIDC_CLIENT_SECRET" {
				t.Error("the OIDC client secret is passed in LAN mode")
			}
		}
		// It is served through the Service, which is the point of it.
		one(t, lan, "HTTPRoute")

		t.Run("every host name it is reached by, once", func(t *testing.T) {
			both := render(t, append([]string{
				"--set", "lanMode.enabled=true",
				"--set", "lanMode.user=home@lan",
				"--set", "lanMode.hosts[0]=retro.lan",
				"--set", "lanMode.hosts[1]=other.lan",
				"--set", "ingress.enabled=true",
				"--set", "ingress.hosts[0].host=ingress.lan",
			}, route...)...)
			_, c := container(t, both)
			args := strs(c, "args")
			if !hasArg(args, "--lan-hosts=retro.lan,ingress.lan,other.lan") || !hasArg(args, "--lan-user=home@lan") {
				t.Errorf("args = %v", args)
			}
		})
		t.Run("the host names of a route or ingress that is off do not count", func(t *testing.T) {
			_, stderr, err := helmTemplate(t, "--set", "lanMode.enabled=true",
				"--set", "httpRoute.hostnames[0]=retro.lan", "--set", "ingress.hosts[0].host=ingress.lan")
			if err == nil || !strings.Contains(stderr, "needs a host name") {
				t.Errorf("err = %v, stderr = %s", err, stderr)
			}
		})
		t.Run("it is never combined with another way in, or with TLS", func(t *testing.T) {
			for name, c := range map[string]struct {
				args []string
				want string
			}{
				"no host name": {[]string{"--set", "lanMode.enabled=true"}, "needs a host name"},
				"no login":     {append([]string{"--set", "lanMode.enabled=true", "--set", "insecureNoAuth=true"}, "--set", "lanMode.hosts[0]=retro.lan"), "cannot be combined"},
				"sign-in":      {append(append([]string{"--set", "lanMode.enabled=true"}, oidc...), route...), "cannot be combined"},
				"ingress TLS": {[]string{"--set", "lanMode.enabled=true", "--set", "ingress.enabled=true",
					"--set", "ingress.hosts[0].host=retro.lan", "--set", "ingress.tls[0].secretName=retro-tls"}, "plain HTTP only"},
			} {
				_, stderr, err := helmTemplate(t, c.args...)
				if err == nil {
					t.Errorf("%s: the chart rendered", name)
				} else if !strings.Contains(stderr, c.want) {
					t.Errorf("%s: failure does not explain itself: %s", name, stderr)
				}
			}
		})
	})

	t.Run("DEP-14 sign-in is HTTPS only", func(t *testing.T) {
		with := func(redirect string, more ...string) []string {
			return append([]string{
				"--set", "oidc.issuerURL=https://idp.example.com", "--set", "oidc.clientID=flux-retro",
				"--set", "oidc.redirectURL=" + redirect,
			}, more...)
		}
		for name, c := range map[string]struct {
			args []string
			want []string
		}{
			"plain HTTP":                       {with("http://retro.example.com/auth/callback"), []string{"must start with https://", `"http://retro.example.com/auth/callback"`, "lanMode.enabled"}},
			"plain HTTP, loopback":             {with("http://localhost:9080/auth/callback"), []string{"must start with https://"}},
			"no scheme":                        {with("retro.example.com/auth/callback"), []string{"must start with https://"}},
			"the old way around it":            {with("https://retro.example.com/auth/callback", "--set", "insecureCookies=true"), []string{"insecureCookies is no longer a setting"}},
			"the old way around it, over HTTP": {with("http://retro.example.com/auth/callback", "--set", "insecureCookies=true"), []string{"must start with https://"}},
		} {
			_, stderr, err := helmTemplate(t, c.args...)
			if err == nil {
				t.Errorf("%s: the chart rendered", name)
				continue
			}
			for _, want := range c.want {
				if !strings.Contains(stderr, want) {
					t.Errorf("%s: the failure does not say %q: %s", name, want, stderr)
				}
			}
		}

		// Over HTTPS it renders, behind a route on the Gateway's HTTPS listener,
		// and nothing lets cookies travel in the clear.
		https := render(t, append(append([]string{}, oidc...),
			"--set", "httpRoute.enabled=true",
			"--set", "httpRoute.parentRefs[0].name=shared-gateway",
			"--set", "httpRoute.parentRefs[0].namespace=gateway-system",
			"--set", "httpRoute.parentRefs[0].sectionName=websecure",
			"--set", "httpRoute.hostnames[0]=retro.example.com")...)
		parents := list(one(t, https, "HTTPRoute"), "spec", "parentRefs")
		if len(parents) != 1 || str(parents[0], "sectionName") != "websecure" {
			t.Errorf("parentRefs = %v: the listener to attach to is lost", parents)
		}
		_, c := container(t, https)
		if args := strs(c, "args"); hasArgPrefix(args, "--insecure-cookies") || hasArgPrefix(args, "--lan-") {
			t.Errorf("args = %v", args)
		}
		// Without sign-in there is no redirect URL to judge.
		render(t, "--set", "insecureNoAuth=true")
		render(t, "--set", "lanMode.enabled=true", "--set", "lanMode.hosts[0]=retro.lan")
	})

	t.Run("DEP-16 host aliases for the pod", func(t *testing.T) {
		pod, _ := container(t, render(t, "--set", "insecureNoAuth=true"))
		if dig(pod, "hostAliases") != nil {
			t.Errorf("hostAliases set by default: %v", dig(pod, "hostAliases"))
		}
		pod, _ = container(t, render(t, "--set", "insecureNoAuth=true",
			"--set", "hostAliases[0].ip=192.0.2.10", "--set", "hostAliases[0].hostnames[0]=id.example.com"))
		a := list(pod, "hostAliases")
		if len(a) != 1 || str(a[0], "ip") != "192.0.2.10" || len(list(a[0], "hostnames")) != 1 || list(a[0], "hostnames")[0] != "id.example.com" {
			t.Errorf("hostAliases = %v", a)
		}
	})

	t.Run("DEP-15 a private CA for the issuer", func(t *testing.T) {
		const arg = "--oidc-ca-file=/etc/flux-retro/oidc-ca/ca.crt"
		// caVolume finds the CA volume and checks that it is mounted read-only
		// where the flag points.
		caVolume := func(t *testing.T, objs []object) any {
			t.Helper()
			pod, c := container(t, objs)
			if !hasArg(strs(c, "args"), arg) {
				t.Errorf("missing argument %s in %v", arg, strs(c, "args"))
			}
			var mounted bool
			for _, m := range list(c, "volumeMounts") {
				if str(m, "name") == "oidc-ca" {
					mounted = str(m, "mountPath") == "/etc/flux-retro/oidc-ca" && dig(m, "readOnly") == true
				}
			}
			if !mounted {
				t.Errorf("the CA is not mounted read-only at /etc/flux-retro/oidc-ca: %v", list(c, "volumeMounts"))
			}
			var found any
			for _, v := range list(pod, "volumes") {
				if str(v, "name") == "oidc-ca" {
					found = v
				} else if _, ok := dig(v, "emptyDir").(map[string]any); !ok {
					t.Errorf("DEP-1 volume %v is neither the CA nor an emptyDir", v)
				}
			}
			if found == nil {
				t.Fatalf("no CA volume in %v", list(pod, "volumes"))
			}
			return found
		}

		v := caVolume(t, render(t, append(append([]string{}, oidc...), "--set", "oidc.caBundle.configMap=home-ca")...))
		if str(v, "configMap", "name") != "home-ca" || dig(v, "secret") != nil {
			t.Errorf("volume = %v", v)
		}
		if items := list(v, "configMap", "items"); len(items) != 1 || str(items[0], "key") != "ca.crt" || str(items[0], "path") != "ca.crt" {
			t.Errorf("items = %v", items)
		}

		v = caVolume(t, render(t, append(append([]string{}, oidc...),
			"--set", "oidc.caBundle.secret=home-ca-tls", "--set", "oidc.caBundle.key=root.pem")...))
		if str(v, "secret", "secretName") != "home-ca-tls" || dig(v, "configMap") != nil {
			t.Errorf("volume = %v", v)
		}
		// Whatever the key is called, the file the flag names is the same.
		if items := list(v, "secret", "items"); len(items) != 1 || str(items[0], "key") != "root.pem" || str(items[0], "path") != "ca.crt" {
			t.Errorf("items = %v", items)
		}

		t.Run("nothing is mounted unless asked, or where there is no issuer", func(t *testing.T) {
			for name, args := range map[string][]string{
				"default":  oidc,
				"LAN mode": {"--set", "lanMode.enabled=true", "--set", "lanMode.hosts[0]=retro.lan", "--set", "oidc.caBundle.configMap=home-ca"},
				"no login": {"--set", "insecureNoAuth=true", "--set", "oidc.caBundle.secret=home-ca"},
			} {
				pod, c := container(t, render(t, args...))
				if hasArgPrefix(strs(c, "args"), "--oidc-ca-file") {
					t.Errorf("%s: --oidc-ca-file is passed", name)
				}
				if n := len(list(pod, "volumes")); n != 2 {
					t.Errorf("%s: %d volumes, want the two emptyDirs", name, n)
				}
			}
		})
		t.Run("one source, with a key", func(t *testing.T) {
			for name, c := range map[string]struct {
				args []string
				want string
			}{
				"both":   {[]string{"--set", "oidc.caBundle.configMap=home-ca", "--set", "oidc.caBundle.secret=home-ca"}, "cannot both be set"},
				"no key": {[]string{"--set", "oidc.caBundle.configMap=home-ca", "--set", "oidc.caBundle.key="}, "oidc.caBundle.key is required"},
			} {
				_, stderr, err := helmTemplate(t, append(append([]string{}, oidc...), c.args...)...)
				if err == nil {
					t.Errorf("%s: the chart rendered", name)
				} else if !strings.Contains(stderr, c.want) {
					t.Errorf("%s: failure does not explain itself: %s", name, stderr)
				}
			}
		})
	})

	t.Run("DEP-6 single replica, recreated", func(t *testing.T) {
		d := one(t, objs, "Deployment")
		if n, _ := dig(d, "spec", "replicas").(float64); n != 1 {
			t.Errorf("replicas = %v", dig(d, "spec", "replicas"))
		}
		if str(d, "spec", "strategy", "type") != "Recreate" {
			t.Errorf("strategy = %v", dig(d, "spec", "strategy"))
		}
		if dig(d, "spec", "strategy", "rollingUpdate") != nil {
			t.Error("Recreate strategy carries rollingUpdate settings")
		}
		if n := len(ofKind(objs, "HorizontalPodAutoscaler")); n != 0 {
			t.Error("chart renders an autoscaler")
		}
	})

	t.Run("DEP-7 no accidental unauthenticated UI", func(t *testing.T) {
		t.Run("rendering fails without OIDC", func(t *testing.T) {
			for name, args := range map[string][]string{
				"defaults":              nil,
				"insecureNoAuth=false":  {"--set", "insecureNoAuth=false"},
				"client but no issuer":  {"--set", "oidc.clientID=x", "--set", "oidc.redirectURL=https://x/auth/callback"},
				"devUser is not enough": {"--set", "devUser=dev@example.com"},
			} {
				_, stderr, err := helmTemplate(t, args...)
				if err == nil {
					t.Errorf("%s: chart rendered without authentication", name)
				} else if !strings.Contains(stderr, "oidc.issuerURL is required") || !strings.Contains(stderr, "insecureNoAuth") || !strings.Contains(stderr, "lanMode.enabled") {
					t.Errorf("%s: failure does not explain itself: %s", name, stderr)
				}
			}
		})
		t.Run("an incomplete OIDC configuration fails too", func(t *testing.T) {
			_, stderr, err := helmTemplate(t, "--set", "oidc.issuerURL=https://idp.example.com")
			if err == nil || !strings.Contains(stderr, "oidc.clientID") {
				t.Errorf("err = %v, stderr = %s", err, stderr)
			}
		})
		t.Run("insecureNoAuth binds the web listener to loopback", func(t *testing.T) {
			noauth := render(t, "--set", "insecureNoAuth=true", "--set", "devUser=dev@example.com")
			_, c := container(t, noauth)
			args := strs(c, "args")
			for _, want := range []string{"--insecure-no-auth", "--web-bind-address=127.0.0.1:9080", "--dev-user=dev@example.com"} {
				if !hasArg(args, want) {
					t.Errorf("missing argument %s in %v", want, args)
				}
			}
			if hasArg(args, "--web-bind-address=:9080") || hasArgPrefix(args, "--oidc-") {
				t.Errorf("no-auth args expose the listener or configure OIDC: %v", args)
			}
		})
		t.Run("with OIDC the no-auth flag is absent", func(t *testing.T) {
			_, c := container(t, objs)
			args := strs(c, "args")
			if hasArgPrefix(args, "--insecure-no-auth") || hasArgPrefix(args, "--dev-user") {
				t.Errorf("args = %v", args)
			}
			for _, want := range []string{
				"--oidc-issuer-url=https://idp.example.com", "--oidc-client-id=flux-retro",
				"--oidc-redirect-url=https://retro.example.com/auth/callback",
				"--oidc-scopes=openid,profile,email,groups",
			} {
				if !hasArg(args, want) {
					t.Errorf("missing argument %s in %v", want, args)
				}
			}
		})
	})
}

// Every value maps to its flag, and optional flags appear only when set.
func TestChartFlags(t *testing.T) {
	_, c := container(t, render(t, oidc...))
	defaults := strs(c, "args")
	for _, absent := range []string{"--legacy-annotations", "--insecure-cookies", "--watch-namespaces", "--oidc-username-prefix", "--oidc-groups-prefix", "--oidc-ca-file"} {
		if hasArgPrefix(defaults, absent) {
			t.Errorf("default render passes %s", absent)
		}
	}
	for _, want := range []string{
		"--annotation-prefix=image-automation.fluxcd.io", "--scan-mode=annotated", "--scan-interval=5m",
		"--automation-interval=5m", "--exclude-namespaces=kube-system,kube-public,kube-node-lease",
		"--session-ttl=8h", "--oidc-username-claim=email", "--oidc-groups-claim=groups",
	} {
		if !hasArg(defaults, want) {
			t.Errorf("default render lacks %s: %v", want, defaults)
		}
	}

	_, c = container(t, render(t, append(oidc,
		"--set", "legacyAnnotations=true", "--set", "scanMode=all",
		"--set", "scanInterval=1m", "--set", "automationInterval=2m", "--set", "annotationPrefix=retro.example.com",
		"--set", "watchNamespaces={apps,web}", "--set", "excludeNamespaces={kube-system}",
		"--set", "git.authorName=Retro Bot", "--set", "git.authorEmail=bot@example.com",
		"--set", "oidc.usernamePrefix=oidc:", "--set", "oidc.groupsPrefix=oidc:", "--set", "oidc.usernameClaim=sub",
		"--set", "oidc.groupsClaim=roles", "--set", "oidc.scopes={openid,email}", "--set", "session.ttl=1h",
		"--set", "extraArgs={--zap-log-level=debug}")...))
	args := strs(c, "args")
	for _, want := range []string{
		"--legacy-annotations", "--scan-mode=all", "--scan-interval=1m", "--automation-interval=2m",
		"--annotation-prefix=retro.example.com", "--watch-namespaces=apps,web", "--exclude-namespaces=kube-system",
		"--git-author-name=Retro Bot", "--git-author-email=bot@example.com", "--oidc-username-prefix=oidc:",
		"--oidc-groups-prefix=oidc:", "--oidc-username-claim=sub", "--oidc-groups-claim=roles",
		"--oidc-scopes=openid,email", "--session-ttl=1h", "--zap-log-level=debug",
	} {
		if !hasArg(args, want) {
			t.Errorf("missing %s in %v", want, args)
		}
	}

	if _, stderr, err := helmTemplate(t, append(oidc, "--set", "scanMode=everything")...); err == nil || !strings.Contains(stderr, "scanMode") {
		t.Errorf("invalid scanMode accepted: %v %s", err, stderr)
	}
}

// Spec: DEP-18 — a read-only release: the flag, a ClusterRole that only
// reads, and no way to a Secret through RBAC.
func TestChartReadOnly(t *testing.T) {
	read := []string{"get", "list", "watch"}
	want := map[string][]string{
		"apps/deployments":  read,
		"apps/statefulsets": read,
		"apps/daemonsets":   read,
		"batch/cronjobs":    read,
		"kustomize.toolkit.fluxcd.io/kustomizations":     read,
		"helm.toolkit.fluxcd.io/helmreleases":            read,
		"flagger.app/canaries":                           {"get", "list"},
		"source.toolkit.fluxcd.io/gitrepositories":       read,
		"source.toolkit.fluxcd.io/ocirepositories":       read,
		"image.toolkit.fluxcd.io/imagerepositories":      read,
		"image.toolkit.fluxcd.io/imagepolicies":          read,
		"image.toolkit.fluxcd.io/imageupdateautomations": read,
		"fluxcd.controlplane.io/fluxinstances":           read,
	}
	withReview := map[string][]string{"authorization.k8s.io/subjectaccessreviews": {"create"}}
	for k, v := range want {
		withReview[k] = v
	}

	for name, c := range map[string]struct {
		args  []string
		rules map[string][]string
	}{
		"no login":        {[]string{"--set", "insecureNoAuth=true"}, want},
		"LAN mode":        {[]string{"--set", "lanMode.enabled=true", "--set", "lanMode.hosts={view.home.arpa}"}, want},
		"sign-in":         {oidc, withReview},
		"with namespaces": {[]string{"--set", "insecureNoAuth=true", "--set", "gitSecretNamespaces={flux-system,tenant-a}"}, want},
	} {
		t.Run(name, func(t *testing.T) {
			objs := render(t, append([]string{"--set", "readOnly=true"}, c.args...)...)
			_, ctr := container(t, objs)
			if args := strs(ctr, "args"); !hasArg(args, "--read-only") {
				t.Errorf("the flag is not passed: %v", args)
			}
			if got := rules(one(t, objs, "ClusterRole")); !reflect.DeepEqual(got, c.rules) {
				t.Errorf("ClusterRole rules:\n got %v\nwant %v", got, c.rules)
			}
			if n := len(ofKind(objs, "Role")) + len(ofKind(objs, "RoleBinding")); n != 0 {
				t.Errorf("%d Roles and RoleBindings are rendered; a read-only instance gets none", n)
			}
			for _, kind := range []string{"ClusterRole", "Role"} {
				for _, o := range ofKind(objs, kind) {
					for key := range rules(o) {
						if strings.HasSuffix(key, "/secrets") || strings.HasSuffix(key, "/*") || strings.HasPrefix(key, "*/") {
							t.Errorf("%s %s grants %s", kind, str(o, "metadata", "name"), key)
						}
					}
				}
			}
		})
	}

	t.Run("not the default", func(t *testing.T) {
		objs := render(t, oidc...)
		_, ctr := container(t, objs)
		if hasArg(strs(ctr, "args"), "--read-only") {
			t.Error("the default render is read-only")
		}
		if len(ofKind(objs, "Role")) == 0 {
			t.Error("the default render has no Role for Git credentials")
		}
	})

	t.Run("refused with Secrets named for it to read", func(t *testing.T) {
		_, stderr, err := helmTemplate(t, "--set", "readOnly=true", "--set", "insecureNoAuth=true", "--set", "gitSecrets={flux-system/push-auth}")
		if err == nil || !strings.Contains(stderr, "readOnly cannot be combined with gitSecrets") {
			t.Errorf("err %v, stderr %s", err, stderr)
		}
	})

	t.Run("still refused without a way in", func(t *testing.T) {
		if _, stderr, err := helmTemplate(t, "--set", "readOnly=true"); err == nil || !strings.Contains(stderr, "oidc.issuerURL is required") {
			t.Errorf("err %v, stderr %s", err, stderr)
		}
	})

	t.Run("beside the instance that writes, no name is shared", func(t *testing.T) {
		main, stderr, err := helmTemplateAs(t, "flux-retro", "flux-retro", oidc...)
		if err != nil {
			t.Fatalf("%v\n%s", err, stderr)
		}
		view, stderr, err := helmTemplateAs(t, "flux-retro-view", "flux-retro-view", "--set", "readOnly=true", "--set", "insecureNoAuth=true")
		if err != nil {
			t.Fatalf("%v\n%s", err, stderr)
		}
		// Cluster-scoped objects by name; namespaced ones by namespace too.
		// The Roles for Secrets live in the Secrets' namespace, not the
		// release's, so they count as well.
		id := func(o object) string {
			kind, _ := o["kind"].(string)
			if kind == "ClusterRole" || kind == "ClusterRoleBinding" {
				return kind + "/" + str(o, "metadata", "name")
			}
			return kind + "/" + str(o, "metadata", "namespace") + "/" + str(o, "metadata", "name")
		}
		seen := map[string]bool{}
		for _, o := range main {
			seen[id(o)] = true
		}
		for _, kind := range []string{"ClusterRole", "ClusterRoleBinding"} {
			if !seen[kind+"/flux-retro"] {
				t.Fatalf("the writing release has no %s named flux-retro: %v", kind, seen)
			}
		}
		for _, o := range view {
			if kind, _ := o["kind"].(string); (kind == "Role" || kind == "RoleBinding" || kind == "ClusterRole" || kind == "ClusterRoleBinding") && seen[id(o)] {
				t.Errorf("both releases render %s", id(o))
			}
		}
		crb := one(t, view, "ClusterRoleBinding")
		subjects := list(crb, "subjects")
		if str(crb, "roleRef", "name") != "flux-retro-view" || len(subjects) != 1 ||
			str(subjects[0], "name") != "flux-retro-view" || str(subjects[0], "namespace") != "flux-retro-view" {
			t.Errorf("the read-only release's binding = %v", crb)
		}
	})
}
