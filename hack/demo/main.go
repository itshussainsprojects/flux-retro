// Command demo runs flux-retro's real web server, controller and Git writer
// against a pretend cluster: an in-memory API server, a Git repository in a
// temporary directory, and stand-ins for the Flux controllers. No cluster,
// registry or network is needed.
//
//	go run ./hack/demo            # then open http://127.0.0.1:9080
//	go run ./hack/demo --setup no-images --setup-advance 30s
//
// The second form starts with a cluster where Flux runs under the Flux
// Operator without the image controllers, and moves one step further through
// the setup guide every 30 seconds, as if someone were following it.
//
// What is real: everything under internal/ and the UI. What is pretend: the
// three goroutines at the bottom of this file, which play source/kustomize
// controller (apply Git to the cluster a few seconds after a push),
// image-reflector (report tags from a canned registry) and image-automation
// (rewrite marked lines and push).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	"github.com/go-logr/logr"
	"github.com/go-logr/stdr"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/controller"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/gittest"
	"github.com/kingdonb/flux-retro/internal/status"
	"github.com/kingdonb/flux-retro/internal/web"
	"github.com/kingdonb/flux-retro/web/ui"
)

const prefix = annotations.DefaultPrefix

// registry is what the pretend image-reflector finds, newest first.
var registry = map[string][]string{
	"ghcr.io/stefanprodan/podinfo": {"7.0.0", "6.7.1", "6.7.0", "6.6.3", "6.6.2", "6.5.4", "6.5.0", "5.2.1"},
	"ghcr.io/acme/storefront":      {"2.4.0", "2.3.9", "2.3.8"},
	"ghcr.io/acme/checkout":        {"1.9.1", "1.9.0", "1.8.2"},
	"ghcr.io/acme/api":             {"main-20261210", "main-20261202", "main-20261118", "pr-812"},
	"redis":                        {"7.4.2", "7.4.1", "7.2.7"},
	"ghcr.io/acme/catalog":         {"3.2.0", "3.1.1", "3.1.0"},
	"ghcr.io/acme/mailer":          {"0.10.0", "0.9.5", "0.9.4"},
	"ghcr.io/acme/orders-db":       {"16.4.0", "16.3.1", "16.3.0"},
	"ghcr.io/acme/log-agent":       {"2.2.0", "2.1.3", "2.1.2"},
	"ghcr.io/acme/reports":         {"1.3.0", "1.2.1", "1.2.0"},
	"ghcr.io/acme/alerts":          {"0.5.0", "0.4.2", "0.4.1"},
	// Charts, and Flux itself, are versions in a registry like any other.
	"ghcr.io/acme/reviews":                               {"1.6.0", "1.5.2", "1.4.0"},
	"ghcr.io/acme/charts/reviews":                        {"1.6.0", "1.5.2", "1.4.0"},
	"ghcr.io/acme/charts/search":                         {"3.0.0", "2.3.1", "2.3.0"},
	"ghcr.io/controlplaneio-fluxcd/charts/flux-operator": {"0.40.0", "0.39.0", "0.38.0"},
	"ghcr.io/fluxcd/flux-manifests":                      {"v2.8.1", "v2.8.0", "v2.7.5", "v2.7.3"},
}

// operatorShips is the newest Flux each version of the pretend Flux Operator
// installs. An operator installs only the Flux versions it was built with,
// which is why Flux is upgraded by two versions and in this order.
var operatorShips = map[string]string{"0.38.0": "2.7.5", "0.39.0": "2.8.0", "0.40.0": "2.8.1"}

// fleet is the repository Flux applies. Formatting and comments are as a
// person would write them, to show that commits leave them alone.
var fleet = map[string]string{
	"README.md": "# fleet\n\nCluster state for the flux-retro demo.\n",
	"apps/shop/podinfo.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: podinfo
  namespace: shop
  annotations:
    ` + prefix + `/automated: "false"
    ` + prefix + `/policy: semver:^6.0.0
spec:
  replicas: 2   # two is plenty
  selector:
    matchLabels: {app: podinfo}
  template:
    metadata:
      labels: {app: podinfo}
    spec:
      containers:
        - name: podinfod
          image: ghcr.io/stefanprodan/podinfo:6.5.0
          ports:
            - containerPort: 9898
`,
	"apps/shop/storefront.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: storefront
  namespace: shop
  annotations:
    ` + prefix + `/automated: "true"
spec:
  selector:
    matchLabels: {app: storefront}
  template:
    metadata:
      labels: {app: storefront}
    spec:
      containers:
        - name: web
          image: ghcr.io/acme/storefront:2.3.9 # {"$imagepolicy": "shop:storefront-web"}
`,
	"apps/shop/checkout.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: checkout
  namespace: shop
  annotations:
    ` + prefix + `/automated: "true"
    ` + prefix + `/locked: "true"
    ` + prefix + `/locked_user: sam@example.com
    ` + prefix + `/locked_msg: holding 1.8 until the payment migration is done
spec:
  selector:
    matchLabels: {app: checkout}
  template:
    metadata:
      labels: {app: checkout}
    spec:
      containers:
        - name: checkout
          image: ghcr.io/acme/checkout:1.8.2
`,
	"apps/shop/cart.yaml": `# The cart service and its cache.
apiVersion: apps/v1
kind: Deployment
metadata:
  name: cart
  namespace: shop
spec:
  selector:
    matchLabels: {app: cart}
  template:
    metadata:
      labels: {app: cart}
    spec:
      initContainers:
        - name: migrate
          image: ghcr.io/acme/api:main-20261118
      containers:
        - name: cart
          image: ghcr.io/acme/api:main-20261118
        - name: cache
          image: redis:7.2.7
`,
	// Workloads nobody tracks yet, to try "Track all" on. The one in
	// payments is read-only for the demo's user, and is left out.
	"apps/shop/catalog.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: catalog
  namespace: shop
spec:
  selector:
    matchLabels: {app: catalog}
  template:
    metadata:
      labels: {app: catalog}
    spec:
      containers:
        - name: catalog
          image: ghcr.io/acme/catalog:3.1.0
`,
	"apps/shop/mailer.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: mailer
  namespace: shop
spec:
  selector:
    matchLabels: {app: mailer}
  template:
    metadata:
      labels: {app: mailer}
    spec:
      containers:
        - name: mailer
          image: ghcr.io/acme/mailer:0.9.4
`,
	// One of each other kind of pod workload: they are rows as a Deployment is.
	"apps/shop/orders-db.yaml": `apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: orders-db
  namespace: shop
spec:
  serviceName: orders-db
  selector:
    matchLabels: {app: orders-db}
  template:
    metadata:
      labels: {app: orders-db}
    spec:
      containers:
        - name: db
          image: ghcr.io/acme/orders-db:16.3.0
`,
	"apps/shop/log-agent.yaml": `apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: log-agent
  namespace: shop
spec:
  selector:
    matchLabels: {app: log-agent}
  template:
    metadata:
      labels: {app: log-agent}
    spec:
      containers:
        - name: agent
          image: ghcr.io/acme/log-agent:2.1.2
`,
	"apps/shop/reports.yaml": `apiVersion: batch/v1
kind: CronJob
metadata:
  name: reports
  namespace: shop
spec:
  schedule: "0 3 * * *"
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: OnFailure
          containers:
            - name: report
              image: ghcr.io/acme/reports:1.2.0
`,
	"apps/payments/invoices.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: invoices
  namespace: payments
spec:
  selector:
    matchLabels: {app: invoices}
  template:
    metadata:
      labels: {app: invoices}
    spec:
      containers:
        - name: invoices
          image: ghcr.io/acme/invoices:4.0.2
`,
	"apps/payments/ledger.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: ledger
  namespace: payments
  annotations:
    ` + prefix + `/automated: "false"
    ` + prefix + `/policy: glob:main-*
spec:
  selector:
    matchLabels: {app: ledger}
  template:
    metadata:
      labels: {app: ledger}
    spec:
      containers:
        - name: ledger
          image: ghcr.io/acme/api:main-20261202
`,
	"apps/payments/vault-agent.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: vault-agent
  namespace: payments
  annotations:
    ` + prefix + `/automated: "false"
spec:
  selector:
    matchLabels: {app: vault-agent}
  template:
    metadata:
      labels: {app: vault-agent}
    spec:
      containers:
        - name: agent
          image: registry.internal.example/vault-agent:1.18.2
`,
	// A HelmRelease with both lines in Git: its chart pinned at a version,
	// and its image named in its values. One row, upgraded one way.
	"apps/shop/reviews.yaml": `apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: reviews
  namespace: shop
spec:
  interval: 10m
  url: oci://ghcr.io/acme/charts/reviews
  ref:
    tag: "1.4.0"
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: reviews
  namespace: shop
spec:
  interval: 10m
  chartRef:
    kind: OCIRepository
    name: reviews
  values:
    image:
      repository: ghcr.io/acme/reviews
      tag: 1.4.0
`,
	// A chart that follows a range: Flux automates it already, with no commit.
	"apps/shop/search.yaml": `apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: search
  namespace: shop
spec:
  interval: 10m
  url: oci://ghcr.io/acme/charts/search
  ref:
    semver: "2.x"
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: search
  namespace: shop
spec:
  interval: 10m
  chartRef:
    kind: OCIRepository
    name: search
`,
	// Flux itself: the operator's chart, and the FluxInstance it serves.
	"apps/flux-system/flux-operator.yaml": `apiVersion: source.toolkit.fluxcd.io/v1
kind: OCIRepository
metadata:
  name: flux-operator
  namespace: flux-system
  annotations:
    ` + prefix + `/automated: "false"
spec:
  interval: 1h
  url: oci://ghcr.io/controlplaneio-fluxcd/charts/flux-operator
  ref:
    tag: "0.38.0"
---
apiVersion: helm.toolkit.fluxcd.io/v2
kind: HelmRelease
metadata:
  name: flux-operator
  namespace: flux-system
spec:
  interval: 1h
  chartRef:
    kind: OCIRepository
    name: flux-operator
`,
	"apps/flux-system/flux.yaml": `apiVersion: fluxcd.controlplane.io/v1
kind: FluxInstance
metadata:
  name: flux
  namespace: flux-system
  annotations:
    ` + prefix + `/automated: "false"
spec:
  distribution:
    version: "2.7.3"
    registry: ghcr.io/fluxcd
  components:
    - source-controller
    - kustomize-controller
    - helm-controller
    - notification-controller
    - image-reflector-controller
    - image-automation-controller
`,
}

// platform is a second repository, applied by a Kustomization of its own.
// The key of its GitRepository may read and may not push, so its rows show
// what that looks like: nothing is offered that would fail at the commit,
// and "Track all" and "Update all" leave them out. No commit ever lands in
// it, so the pretend Flux has nothing to do for it.
var platform = map[string]string{
	"README.md": "# platform\n\nMonitoring for the flux-retro demo.\n",
	"apps/monitoring/alerts.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: alerts
  namespace: monitoring
  annotations:
    ` + prefix + `/automated: "false"
spec:
  selector:
    matchLabels: {app: alerts}
  template:
    metadata:
      labels: {app: alerts}
    spec:
      containers:
        - name: alerts
          image: ghcr.io/acme/alerts:0.4.1
`,
	"apps/monitoring/uptime.yaml": `apiVersion: apps/v1
kind: Deployment
metadata:
  name: uptime
  namespace: monitoring
spec:
  selector:
    matchLabels: {app: uptime}
  template:
    metadata:
      labels: {app: uptime}
    spec:
      containers:
        - name: uptime
          image: ghcr.io/acme/uptime:1.2.0
`,
}

// Workloads that are in the cluster but not in the repository.
const strays = `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: grafana
  namespace: monitoring
  labels:
    helm.toolkit.fluxcd.io/name: grafana
    helm.toolkit.fluxcd.io/namespace: monitoring
spec:
  template:
    spec:
      containers:
        - name: grafana
          image: grafana/grafana:11.4.0
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: debug-shell
  namespace: monitoring
spec:
  template:
    spec:
      containers:
        - name: shell
          image: nicolaka/netshoot:v0.13
`

// The stages of the setup guide the demo can pretend to be in.
var stages = []string{"no-flux", "no-images", "read-only", "ready"}

func main() {
	addr := flag.String("addr", "127.0.0.1:9080", "address of the web UI (loopback only: there is no login)")
	user := flag.String("user", "jane@example.com", "the user every request acts as")
	uiDir := flag.String("ui-dir", "", "serve the UI from this directory instead of the embedded copy (edit and reload)")
	setup := flag.String("setup", "ready", "pretend the cluster is at this stage of setup: "+strings.Join(stages, ", "))
	advance := flag.Duration("setup-advance", 0, "move to the next setup stage this often, as if someone followed the guide (0: stay)")
	branchRule := flag.Bool("branch-rule", false, "pretend the branch takes pull requests only: every commit is refused by the Git host")
	lanHosts := flag.String("lan-hosts", "", "run in LAN mode (--lan-mode of the real binary), answering for these comma-separated host names")
	readOnlyRepo := flag.Bool("read-only-repo", true, "add a second repository whose key may read and may not push, to show what that looks like; left out when --setup starts before ready, so that the guide can be finished")
	flag.Parse()
	var authn auth.Authenticator = auth.NewNoAuth(*user)
	if *lanHosts != "" {
		lan, err := auth.NewLAN(*user, strings.Split(*lanHosts, ","))
		if err != nil {
			log.Fatal(err)
		}
		authn = lan
	}
	if err := auth.CheckNoAuthBind(*addr); err != nil {
		log.Fatal(err)
	}
	var stage atomic.Int32
	stage.Store(-1)
	for i, name := range stages {
		if name == *setup {
			stage.Store(int32(i))
		}
	}
	if stage.Load() < 0 {
		log.Fatalf("--setup must be one of %s", strings.Join(stages, ", "))
	}
	const noFlux, noImages, readOnly, ready = 0, 1, 2, 3

	dir, err := os.MkdirTemp("", "flux-retro-demo-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger := stdr.New(log.New(os.Stderr, "", log.Ltime))
	ctrl.SetLogger(logger)

	t := &demoT{dir: dir}
	remote := gittest.New(t, fleet)
	sha := remote.SHA()

	// Flux reads without credentials, and a GitRepository beside the one it
	// deploys from holds the key that pushes (DSC-15).
	push := fluxtest.GitRepository(remote.URL(), sha)
	push.Name = fluxtest.GitRepositoryKey.Name + "-push"
	push.Spec.SecretRef = &meta.LocalObjectReference{Name: push.Name + "-auth"}
	objs := []client.Object{
		fluxtest.GitRepository(remote.URL(), sha),
		push,
		fluxtest.Secret(push.Name+"-auth", nil),
		fluxtest.Kustomization("./apps", sha),
	}
	for _, m := range manifests(fleet) {
		switch kindOf(m) {
		case "Deployment", "StatefulSet", "DaemonSet", "CronJob":
			objs = append(objs, fluxtest.Object(t, m))
		case "OCIRepository":
			objs = append(objs, pulled(fluxtest.Chart(t, m)))
		case "HelmRelease":
			objs = append(objs, fluxtest.HelmRelease(t, m))
		case "FluxInstance":
			objs = append(objs, fluxtest.Instance(t, m, "v2.7.3"))
		}
	}
	objs = append(objs, operatorDeployment("0.38.0"),
		// What the two charts of the shop render. The values of reviews name
		// its image; the image of search is its chart's own.
		rendered("shop", "reviews", "app", "ghcr.io/acme/reviews:1.4.0", nil),
		rendered("shop", "search", "app", "ghcr.io/acme/search:2.3.1", nil))
	for _, m := range strings.Split(strays, "\n---\n") {
		var d appsv1.Deployment
		if err := yaml.Unmarshal([]byte(m), &d); err != nil {
			log.Fatal(err)
		}
		d.UID = types.UID("uid-" + d.Name)
		objs = append(objs, &d)
	}
	// A second repository, whose key cannot push. Setup says so, and how to
	// put it right; nothing in the demo does, so that step stays open.
	const deniedMessage = "ERROR: The key you are authenticating with has been marked as read only."
	platformURL := ""
	if *readOnlyRepo && stage.Load() == ready {
		second := gittest.New(t, platform)
		platformURL = second.URL()
		gr := fluxtest.GitRepository(platformURL, second.SHA())
		gr.Name = "platform"
		gr.Spec.SecretRef = &meta.LocalObjectReference{Name: "platform-deploy-key"}
		ks := fluxtest.Kustomization("./apps", second.SHA())
		ks.Name = "platform"
		ks.Spec.SourceRef.Name = gr.Name
		objs = append(objs, gr, ks, fluxtest.Secret(gr.Spec.SecretRef.Name, nil))
		for _, m := range manifests(platform) {
			d := fluxtest.Deployment(t, m)
			d.Labels[flux.KustomizeNameLabel] = ks.Name
			objs = append(objs, d)
		}
	}
	c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(objs...).Build()

	ann := annotations.Config{Prefix: prefix}
	bot := gitops.Identity{Name: "flux-retro", Email: "flux-retro@users.noreply.example.com"}
	writer := &gitops.Writer{Repos: &gitops.Repos{WorkDir: filepath.Join(dir, "work"), Bot: bot}, Annotations: ann}
	if *branchRule {
		// Only flux-retro's commits are refused, so that the pretend Flux,
		// which commits to the same repository to play its part, keeps going.
		remote.ProtectFrom(bot.Email, "GH013: Repository rule violations found for refs/heads/main.", "- Changes must be made through a pull request.")
	}
	store := &status.Store{}
	cfg := controller.Config{}
	rec := &controller.Reconciler{
		Client: c, APIReader: c,
		Builder: flux.Builder{Annotations: ann, ScanInterval: 5 * time.Minute, AutomationInterval: 5 * time.Minute, Bot: bot},
		Config:  cfg, Writer: writer, Status: store,
		Helm: true, Charts: true, Instances: true,
	}
	server := &web.Server{
		Reader: c, Client: c, APIReader: c,
		Annotations: ann, Watches: cfg.Watches, Status: store, Writer: writer,
		Authn: authn, Authz: demoAuthz{},
		UI: ui.FS(), Log: logger.WithName("web"),
		// The cluster is an in-memory one that serves everything, so the
		// stage decides what the server is told it serves.
		APIs: func(context.Context) web.APIs {
			at := stage.Load()
			flux := at > noFlux
			return web.APIs{Flux: flux, Images: at > noImages, Operator: flux, Helm: flux, Charts: flux, Instances: flux}
		},
		ControllerRunning: func() bool { return stage.Load() > noImages },
		FluxInstances: func(context.Context) []web.FluxInstance {
			return []web.FluxInstance{{
				Namespace: "flux-system", Name: "flux",
				Components: []string{"source-controller", "kustomize-controller", "helm-controller", "notification-controller"},
			}}
		},
		CanPush: func(ctx context.Context, url string, creds gitops.Credentials) gitops.PushCheck {
			if stage.Load() <= readOnly || (platformURL != "" && url == platformURL) {
				return gitops.PushCheck{Denied: true, Message: deniedMessage}
			}
			return gitops.CanPush(ctx, url, creds)
		},
	}
	if *uiDir != "" {
		server.UI = os.DirFS(*uiDir)
	}

	p := &pretend{c: c, remote: remote, log: logger.WithName("pretend-flux")}
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			at := stage.Load()
			if at > noFlux {
				p.sync(ctx)
				p.operate(ctx)
			}
			if at <= noImages {
				continue // setup mode: no image controllers, and flux-retro's controller is not running
			}
			p.installImageControllers(ctx)
			p.reflect(ctx)
			if at == ready {
				p.automate(ctx)
			}
			for _, ns := range []string{"shop", "payments", "monitoring", "flux-system"} {
				if _, err := rec.Reconcile(ctx, ctrl.Request{NamespacedName: types.NamespacedName{Name: ns}}); err != nil && ctx.Err() == nil {
					logger.Error(err, "reconcile", "namespace", ns)
				}
			}
		}
	}()

	if *advance > 0 {
		go func() {
			tick := time.NewTicker(*advance)
			defer tick.Stop()
			for stage.Load() < ready {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					logger.Info("setup moved on", "stage", stages[stage.Add(1)])
				}
			}
		}()
	}

	fmt.Printf("\n  flux-retro demo: http://%s\n  the pretend fleet repository: %s\n  (payments is read-only for %s, to show what that looks like)\n", *addr, remote.Dir, *user)
	if platformURL != "" {
		fmt.Println("  (alerts and uptime in monitoring come from a second repository whose key cannot push)")
	}
	fmt.Println()
	if err := server.Serve(ctx, *addr); err != nil && err != web.ErrServerClosed {
		log.Fatal(err)
	}
}

// demoAuthz lets the demo user see everything and change everything outside
// the payments namespace.
type demoAuthz struct{}

func (demoAuthz) CanView(context.Context, auth.User, string) bool                 { return true }
func (demoAuthz) CanViewKind(context.Context, auth.User, string, string) bool     { return true }
func (demoAuthz) CanWriteRelease(context.Context, auth.User, string, string) bool { return true }
func (demoAuthz) CanWriteKind(_ context.Context, _ auth.User, _, namespace, _ string) bool {
	return namespace != "payments"
}
func (demoAuthz) CanWrite(_ context.Context, _ auth.User, namespace, _ string) bool {
	return namespace != "payments"
}

// manifests returns the YAML documents under apps/, in a stable order.
func manifests(files map[string]string) []string {
	var names []string
	for name := range files {
		if strings.HasPrefix(name, "apps/") && strings.HasSuffix(name, ".yaml") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var out []string
	for _, n := range names {
		for _, doc := range strings.Split(files[n], "\n---\n") {
			if strings.TrimSpace(doc) != "" {
				out = append(out, doc)
			}
		}
	}
	return out
}

// kindOf is the kind of a YAML document.
func kindOf(doc string) string {
	var meta struct {
		Kind string `json:"kind"`
	}
	_ = yaml.Unmarshal([]byte(doc), &meta)
	return meta.Kind
}

// deployments are the documents the pretend kustomize-controller applies as
// pod workloads: Deployments, StatefulSets, DaemonSets and CronJobs.
func deployments(docs []string) []string {
	var out []string
	for _, doc := range docs {
		if flux.IsPodKind(kindOf(doc)) {
			out = append(out, doc)
		}
	}
	return out
}

// pulled is the pretend source-controller's part for a chart that follows a
// range: it holds the newest version of the range.
func pulled(o *sourcev1.OCIRepository) *sourcev1.OCIRepository {
	if ref := o.Spec.Reference; ref != nil && ref.SemVer != "" {
		if c, err := semver.NewConstraint(ref.SemVer); err == nil {
			for _, tag := range registry[strings.TrimPrefix(o.Spec.URL, "oci://")] {
				if v, err := semver.NewVersion(tag); err == nil && c.Check(v) {
					o.Status.Artifact = &meta.Artifact{Revision: tag + "@sha256:demo"}
					break
				}
			}
		}
	}
	return o
}

// rendered is a Deployment as the chart of a HelmRelease of the same name
// renders it.
func rendered(namespace, name, container, image string, labels map[string]string) *appsv1.Deployment {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
		Namespace: namespace, Name: name, UID: types.UID("uid-" + namespace + "-" + name),
		Labels: map[string]string{flux.HelmNameLabel: name, flux.HelmNamespaceLabel: namespace},
	}}
	for k, v := range labels {
		d.Labels[k] = v
	}
	d.Spec.Template.Spec.Containers = []corev1.Container{{Name: container, Image: image}}
	return d
}

// operatorDeployment is the Flux Operator as its chart renders it.
func operatorDeployment(version string) *appsv1.Deployment {
	return rendered("flux-system", "flux-operator", "manager", "ghcr.io/controlplaneio-fluxcd/flux-operator:v"+version,
		map[string]string{"app.kubernetes.io/name": "flux-operator"})
}

// demoT lets the test fixtures run outside `go test`.
type demoT struct {
	testing.TB
	dir string
	n   int
}

func (d *demoT) Helper()                   {}
func (d *demoT) Fatal(args ...any)         { log.Fatal(args...) }
func (d *demoT) Fatalf(f string, a ...any) { log.Fatalf(f, a...) }
func (d *demoT) Skip(args ...any)          { log.Fatal(args...) }
func (d *demoT) TempDir() string {
	d.n++
	p := filepath.Join(d.dir, "tmp", strconv.Itoa(d.n))
	if err := os.MkdirAll(p, 0o755); err != nil {
		log.Fatal(err)
	}
	return p
}

// pretend plays the Flux controllers.
type pretend struct {
	c      client.Client
	remote *gittest.Remote
	log    logr.Logger
	seen   string
	since  time.Time
	images bool
}

func (p *pretend) applied(ctx context.Context) string {
	var ks kustomizev1.Kustomization
	if err := p.c.Get(ctx, fluxtest.KustomizationKey, &ks); err != nil {
		return ""
	}
	return flux.RevisionSHA(ks.Status.LastAppliedRevision)
}

func (p *pretend) files() map[string]string {
	out := map[string]string{}
	it, err := p.remote.Head().Files()
	if err != nil {
		return out
	}
	defer it.Close()
	for {
		f, err := it.Next()
		if err != nil {
			return out
		}
		out[f.Name], _ = f.Contents()
	}
}

// installImageControllers makes the two optional Flux controllers appear,
// which is what the setup guide waits for.
func (p *pretend) installImageControllers(ctx context.Context) {
	if p.images {
		return
	}
	p.images = true
	for _, name := range []string{"image-reflector-controller", "image-automation-controller"} {
		d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
			Namespace: "flux-system", Name: name, UID: types.UID("uid-" + name),
			// As the Flux Operator labels what it installs for a FluxInstance.
			Labels: map[string]string{flux.InstanceNameLabel: "flux", flux.InstanceNamespaceLabel: "flux-system"},
		}}
		if err := p.c.Create(ctx, d); err != nil {
			p.log.Error(err, "create", "deployment", name)
			continue
		}
		d.Status.AvailableReplicas = 1
		if err := p.c.Status().Update(ctx, d); err != nil {
			p.log.Error(err, "status", "deployment", name)
		}
	}
}

// sync is source-controller and kustomize-controller: a few seconds after a
// push, the cluster matches Git.
func (p *pretend) sync(ctx context.Context) {
	head := p.remote.SHA()
	if head == p.applied(ctx) {
		return
	}
	if head != p.seen {
		p.seen, p.since = head, time.Now()
	}
	if time.Since(p.since) < 4*time.Second {
		return
	}
	docs := manifests(p.files())
	for _, doc := range docs {
		p.apply(ctx, doc)
	}
	fluxtest.Sync(&demoT{}, p.c, head, deployments(docs)...)
	p.release(ctx)
	p.rollOut(ctx)
	p.log.Info("applied", "revision", head[:7])
}

// release is helm-controller's record of an upgrade: the chart version a
// release was last deployed with, as <version>+<digest>, and when. A
// change's trail waits for it.
func (p *pretend) release(ctx context.Context) {
	var list helmv2.HelmReleaseList
	if err := p.c.List(ctx, &list); err != nil {
		return
	}
	for i := range list.Items {
		hr := &list.Items[i]
		key, ok := flux.ChartOf(hr)
		if !ok {
			continue
		}
		var chart sourcev1.OCIRepository
		if err := p.c.Get(ctx, key, &chart); err != nil || chart.Spec.Reference == nil || chart.Spec.Reference.Tag == "" {
			continue
		}
		version := chart.Spec.Reference.Tag + "+demo"
		if h := hr.Status.History; len(h) > 0 && h[0].ChartVersion == version {
			continue
		}
		now := metav1.Now()
		hr.Status.History = helmv2.Snapshots{{ChartVersion: version, Status: "deployed", FirstDeployed: now, LastDeployed: now}}
		if err := p.c.Update(ctx, hr); err != nil {
			p.log.Info("could not record the release", "release", hr.Name, "error", err.Error())
		}
	}
}

// rollOut is the kubelet, after each revision that is applied: every
// Deployment runs its template at once, and says since when. A change's
// trail waits for that.
func (p *pretend) rollOut(ctx context.Context) {
	var list appsv1.DeploymentList
	if err := p.c.List(ctx, &list); err != nil {
		return
	}
	for i := range list.Items {
		d := &list.Items[i]
		n := int32(1)
		if d.Spec.Replicas != nil {
			n = *d.Spec.Replicas
		}
		d.Status = appsv1.DeploymentStatus{
			ObservedGeneration: d.Generation, Replicas: n, UpdatedReplicas: n, AvailableReplicas: n, ReadyReplicas: n,
			Conditions: []appsv1.DeploymentCondition{{
				Type: appsv1.DeploymentProgressing, Status: corev1.ConditionTrue, Reason: "NewReplicaSetAvailable", LastUpdateTime: metav1.Now(),
			}},
		}
		if err := p.c.Status().Update(ctx, d); err != nil {
			p.log.Info("could not roll out", "deployment", d.Name, "error", err.Error())
		}
	}
	// A StatefulSet and a DaemonSet say that their pods run the template; a
	// CronJob has nothing to say until its next run.
	for _, kind := range []string{flux.KindStatefulSet, flux.KindDaemonSet} {
		pods, err := flux.ListPods(ctx, p.c, "", nil)
		if err != nil {
			return
		}
		for _, w := range pods {
			if w.Kind == kind {
				fluxtest.RolledOut(&demoT{}, p.c, kind, client.ObjectKeyFromObject(w.Object))
			}
		}
	}
}

// apply is kustomize-controller for the two kinds that are not Deployments,
// and source-controller pulling the chart an OCIRepository asks for.
func (p *pretend) apply(ctx context.Context, doc string) {
	t := &demoT{}
	switch kindOf(doc) {
	case "OCIRepository":
		want := pulled(fluxtest.Chart(t, doc))
		var live sourcev1.OCIRepository
		if err := p.c.Get(ctx, client.ObjectKeyFromObject(want), &live); err != nil {
			return
		}
		live.Annotations, live.Spec, live.Status = want.Annotations, want.Spec, want.Status
		_ = p.c.Update(ctx, &live)
	case "HelmRelease":
		// kustomize-controller applies the HelmRelease; helm-controller then
		// renders its chart: the image the values name, or the chart's own,
		// which in this demo has the chart's version for a tag.
		want := fluxtest.HelmRelease(t, doc)
		var live helmv2.HelmRelease
		if err := p.c.Get(ctx, client.ObjectKeyFromObject(want), &live); err != nil {
			return
		}
		live.Annotations, live.Spec = want.Annotations, want.Spec
		_ = p.c.Update(ctx, &live)
		var d appsv1.Deployment
		if want.Namespace == "flux-system" || p.c.Get(ctx, client.ObjectKeyFromObject(want), &d) != nil || len(d.Spec.Template.Spec.Containers) == 0 {
			return // the Flux Operator is operate's
		}
		running := &d.Spec.Template.Spec.Containers[0]
		image := running.Image
		var values struct {
			Image struct{ Repository, Tag string }
		}
		if want.Spec.Values != nil {
			_ = json.Unmarshal(want.Spec.Values.Raw, &values)
		}
		if values.Image.Repository != "" && values.Image.Tag != "" {
			image = values.Image.Repository + ":" + values.Image.Tag
		} else if key, ok := flux.ChartOf(want); ok {
			var chart sourcev1.OCIRepository
			if err := p.c.Get(ctx, key, &chart); err == nil && chart.Spec.Reference != nil && chart.Spec.Reference.Tag != "" {
				image = image[:strings.LastIndex(image, ":")+1] + chart.Spec.Reference.Tag
			}
		}
		if image != running.Image {
			running.Image = image
			_ = p.c.Update(ctx, &d)
			p.log.Info("helm-controller upgraded a release", "release", client.ObjectKeyFromObject(want).String(), "image", image)
		}
	case "FluxInstance":
		want := fluxtest.Instance(t, doc, "")
		live := &unstructured.Unstructured{}
		live.SetGroupVersionKind(flux.InstanceGVK)
		if err := p.c.Get(ctx, client.ObjectKeyFromObject(want), live); err != nil {
			return
		}
		live.SetAnnotations(want.GetAnnotations())
		live.Object["spec"] = want.Object["spec"]
		_ = p.c.Update(ctx, live)
	}
}

// operate is helm-controller upgrading the Flux Operator to its chart's
// version, and then the operator itself: it installs the Flux that the
// FluxInstance asks for if it ships it, and says in an Event when it ships a
// newer one.
func (p *pretend) operate(ctx context.Context) {
	var chart sourcev1.OCIRepository
	if err := p.c.Get(ctx, types.NamespacedName{Namespace: "flux-system", Name: "flux-operator"}, &chart); err != nil || chart.Spec.Reference == nil {
		return
	}
	version := chart.Spec.Reference.Tag
	ships, err := semver.NewVersion(operatorShips[version])
	if err != nil {
		return
	}
	var d appsv1.Deployment
	if err := p.c.Get(ctx, types.NamespacedName{Namespace: "flux-system", Name: "flux-operator"}, &d); err == nil {
		if image := "ghcr.io/controlplaneio-fluxcd/flux-operator:v" + version; d.Spec.Template.Spec.Containers[0].Image != image {
			d.Spec.Template.Spec.Containers[0].Image = image
			_ = p.c.Update(ctx, &d)
			p.log.Info("the Flux Operator was upgraded", "version", version, "installs Flux up to", ships.String())
		}
	}

	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(flux.InstanceGVK)
	if err := p.c.Get(ctx, types.NamespacedName{Namespace: "flux-system", Name: "flux"}, u); err != nil {
		return
	}
	asked, _, _ := unstructured.NestedString(u.Object, "spec", "distribution", "version")
	want, err := semver.NewVersion(asked)
	if err != nil {
		return
	}
	cond := map[string]any{"type": meta.ReadyCondition, "status": "True", "reason": "ReconciliationSucceeded", "observedGeneration": u.GetGeneration()}
	st := map[string]any{"lastAppliedRevision": flux.InstanceRunning(u) + "@sha256:demo"}
	if want.GreaterThan(ships) {
		cond["status"], cond["reason"] = "False", "BuildFailed"
		cond["message"] = fmt.Sprintf("version %s: no match found for semver", asked)
	} else {
		st["lastAppliedRevision"] = "v" + want.String() + "@sha256:demo"
	}
	st["conditions"] = []any{cond}
	if was, _, _ := unstructured.NestedString(u.Object, "status", "lastAppliedRevision"); was != st["lastAppliedRevision"] {
		u.Object["status"] = st
		_ = p.c.Update(ctx, u)
		p.log.Info("the Flux Operator installed Flux", "version", st["lastAppliedRevision"])
	}
	if want.LessThan(ships) {
		ev := &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Namespace: "flux-system", Name: "flux.outdated-" + ships.String()},
			InvolvedObject: corev1.ObjectReference{Kind: flux.KindInstance, Namespace: "flux-system", Name: "flux"},
			Type:           corev1.EventTypeNormal, Reason: flux.OutdatedReason,
			Message: fmt.Sprintf("Flux v%s is outdated, the latest stable version is v%s", want, ships),
		}
		_ = p.c.Create(ctx, ev) // already there on every tick but the first
	}
}

// reflect is image-reflector-controller.
func (p *pretend) reflect(ctx context.Context) {
	var repos imagev1.ImageRepositoryList
	if err := p.c.List(ctx, &repos); err != nil {
		return
	}
	tagsOf := map[string][]string{}
	for i := range repos.Items {
		r := &repos.Items[i]
		if r.Status.LastScanResult != nil {
			tagsOf[r.Name] = registry[r.Spec.Image]
			continue
		}
		tags, ok := registry[r.Spec.Image]
		cond := metav1.Condition{Type: meta.ReadyCondition, Status: metav1.ConditionTrue, Reason: "Succeeded", Message: "successful scan"}
		if !ok {
			cond.Status, cond.Reason = metav1.ConditionFalse, "AuthenticationFailed"
			cond.Message = fmt.Sprintf("GET https://%s/v2/: UNAUTHORIZED: authentication required", strings.SplitN(r.Spec.Image, "/", 2)[0])
		}
		apimeta.SetStatusCondition(&r.Status.Conditions, cond)
		r.Status.LastScanResult = &imagev1.ScanResult{TagCount: len(tags), ScanTime: metav1.Now(), LatestTags: tags}
		tagsOf[r.Name] = tags
		_ = p.c.Update(ctx, r)
	}
	var pols imagev1.ImagePolicyList
	if err := p.c.List(ctx, &pols); err != nil {
		return
	}
	for i := range pols.Items {
		pol := &pols.Items[i]
		latest := pick(pol, tagsOf[pol.Spec.ImageRepositoryRef.Name])
		if latest == "" || (pol.Status.LatestRef != nil && pol.Status.LatestRef.Tag == latest) {
			continue
		}
		var repo imagev1.ImageRepository
		if err := p.c.Get(ctx, types.NamespacedName{Namespace: pol.Namespace, Name: pol.Spec.ImageRepositoryRef.Name}, &repo); err != nil {
			continue
		}
		pol.Status.LatestRef = &imagev1.ImageRef{Name: repo.Spec.Image, Tag: latest}
		apimeta.SetStatusCondition(&pol.Status.Conditions, metav1.Condition{
			Type: meta.ReadyCondition, Status: metav1.ConditionTrue, Reason: "Succeeded", Message: "Latest image tag resolved to " + latest,
		})
		_ = p.c.Update(ctx, pol)
	}
}

// pick is a toy policy evaluator: enough for the demo's policies, nothing
// like the real thing.
func pick(pol *imagev1.ImagePolicy, tags []string) string {
	var ok []string
	for _, t := range tags {
		if f := pol.Spec.FilterTags; f != nil && f.Pattern != "" {
			if re, err := regexp.Compile(f.Pattern); err != nil || !re.MatchString(t) {
				continue
			}
		}
		if sv := pol.Spec.Policy.SemVer; sv != nil {
			c, err := semver.NewConstraint(sv.Range)
			v, verr := semver.NewVersion(t)
			if err != nil || verr != nil || !c.Check(v) {
				continue
			}
		}
		ok = append(ok, t)
	}
	if len(ok) == 0 {
		return ""
	}
	return ok[0] // the registry lists newest first
}

var marked = regexp.MustCompile(`(?m)^(\s*(?:- )?image:\s*)(\S+):(\S+)(\s*# \{"\$imagepolicy": "([^":]+):([^":]+)"\})\s*$`)

// markedTag is a line whose marker sets a tag alone: a chart's version, or
// Flux's.
var markedTag = regexp.MustCompile(`(?m)^(\s*(?:tag|version):\s*"?)([^"\s]+)("?\s*# \{"\$imagepolicy": "([^":]+):([^":]+):tag"\})\s*$`)

// automate is image-automation-controller: it moves marked lines to the
// policy's latest tag and pushes.
func (p *pretend) automate(ctx context.Context) {
	var autos autov1.ImageUpdateAutomationList
	if err := p.c.List(ctx, &autos); err != nil || len(autos.Items) == 0 {
		return
	}
	if p.remote.SHA() != p.applied(ctx) {
		return
	}
	changed := map[string]string{}
	var what []string
	// An automation writes for the policies of its own namespace.
	has, wrote := map[string]bool{}, map[string]bool{}
	for _, auto := range autos.Items {
		has[auto.Namespace] = true
	}
	for name, content := range p.files() {
		next := marked.ReplaceAllStringFunc(content, func(line string) string {
			m := marked.FindStringSubmatch(line)
			var pol imagev1.ImagePolicy
			if err := p.c.Get(ctx, types.NamespacedName{Namespace: m[5], Name: m[6]}, &pol); err != nil || pol.Status.LatestRef == nil || !has[m[5]] {
				return line
			}
			if latest := pol.Status.LatestRef.Tag; latest != m[3] {
				wrote[m[5]] = true
				what = append(what, fmt.Sprintf("- %s:%s: %s:%s -> %s:%s", m[5], m[6], m[2], m[3], m[2], latest))
				return m[1] + m[2] + ":" + latest + m[4]
			}
			return line
		})
		next = markedTag.ReplaceAllStringFunc(next, func(line string) string {
			m := markedTag.FindStringSubmatch(line)
			var pol imagev1.ImagePolicy
			if err := p.c.Get(ctx, types.NamespacedName{Namespace: m[4], Name: m[5]}, &pol); err != nil || pol.Status.LatestRef == nil || !has[m[4]] {
				return line
			}
			if latest := pol.Status.LatestRef.Tag; latest != m[2] {
				wrote[m[4]] = true
				what = append(what, fmt.Sprintf("- %s:%s:tag: %s -> %s", m[4], m[5], m[2], latest))
				return m[1] + latest + m[3]
			}
			return line
		})
		if next != content {
			changed[name] = next
		}
	}
	if len(changed) == 0 {
		return
	}
	sort.Strings(what)
	// The message is what flux.Builder's commit template renders.
	sha := p.remote.Push(flux.AutomationSubject+"\n\n"+strings.Join(what, "\n")+"\n", changed)
	// The controller says what it pushed and when; a change's trail reads it.
	now := metav1.Now()
	for i := range autos.Items {
		auto := &autos.Items[i]
		if !wrote[auto.Namespace] {
			continue
		}
		auto.Status.LastPushCommit, auto.Status.LastPushTime = sha, &now
		if err := p.c.Update(ctx, auto); err != nil {
			p.log.Info("could not record the push", "automation", auto.Name, "error", err.Error())
		}
	}
	p.log.Info("automation pushed", "revision", sha[:7], "changes", what)
}
