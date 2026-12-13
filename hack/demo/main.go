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

	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	"github.com/go-logr/logr"
	"github.com/go-logr/stdr"
	appsv1 "k8s.io/api/apps/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
}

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
	lanHosts := flag.String("lan-hosts", "", "run in LAN mode (--lan-mode of the real binary), answering for these comma-separated host names")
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

	objs := []client.Object{
		fluxtest.GitRepository(remote.URL(), sha),
		fluxtest.Kustomization("./apps", sha),
	}
	for _, m := range manifests(fleet) {
		objs = append(objs, fluxtest.Deployment(t, m))
	}
	for _, m := range strings.Split(strays, "\n---\n") {
		var d appsv1.Deployment
		if err := yaml.Unmarshal([]byte(m), &d); err != nil {
			log.Fatal(err)
		}
		d.UID = types.UID("uid-" + d.Name)
		objs = append(objs, &d)
	}
	c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithObjects(objs...).Build()

	ann := annotations.Config{Prefix: prefix}
	bot := gitops.Identity{Name: "flux-retro", Email: "flux-retro@users.noreply.example.com"}
	writer := &gitops.Writer{Repos: &gitops.Repos{WorkDir: filepath.Join(dir, "work"), Bot: bot}, Annotations: ann}
	store := &status.Store{}
	cfg := controller.Config{ExcludeNamespaces: []string{"flux-system"}}
	rec := &controller.Reconciler{
		Client: c, APIReader: c,
		Builder: flux.Builder{Annotations: ann, ScanInterval: 5 * time.Minute, AutomationInterval: 5 * time.Minute, Bot: bot},
		Config:  cfg, Writer: writer, Status: store,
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
			return web.APIs{Flux: at > noFlux, Images: at > noImages, Operator: at > noFlux}
		},
		ControllerRunning: func() bool { return stage.Load() > noImages },
		FluxInstances: func(context.Context) []web.FluxInstance {
			return []web.FluxInstance{{
				Namespace: "flux-system", Name: "flux",
				Components: []string{"source-controller", "kustomize-controller", "helm-controller", "notification-controller"},
			}}
		},
		CanPush: func(ctx context.Context, url string, creds gitops.Credentials) gitops.PushCheck {
			if stage.Load() <= readOnly {
				return gitops.PushCheck{Denied: true, Message: "ERROR: The key you are authenticating with has been marked as read only."}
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
			}
			if at <= noImages {
				continue // setup mode: no image controllers, and flux-retro's controller is not running
			}
			p.installImageControllers(ctx)
			p.reflect(ctx)
			if at == ready {
				p.automate(ctx)
			}
			for _, ns := range []string{"shop", "payments", "monitoring"} {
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

	fmt.Printf("\n  flux-retro demo: http://%s\n  the pretend fleet repository: %s\n  (payments is read-only for %s, to show what that looks like)\n\n", *addr, remote.Dir, *user)
	if err := server.Serve(ctx, *addr); err != nil && err != web.ErrServerClosed {
		log.Fatal(err)
	}
}

// demoAuthz lets the demo user see everything and change everything outside
// the payments namespace.
type demoAuthz struct{}

func (demoAuthz) CanView(context.Context, auth.User, string) bool                 { return true }
func (demoAuthz) CanWriteRelease(context.Context, auth.User, string, string) bool { return true }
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
		out = append(out, files[n])
	}
	return out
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
		d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: "flux-system", Name: name, UID: types.UID("uid-" + name)}}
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
	fluxtest.Sync(&demoT{}, p.c, head, manifests(p.files())...)
	p.log.Info("applied", "revision", head[:7])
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
			major := strings.SplitN(strings.TrimLeft(sv.Range, "^~>=v "), ".", 2)[0]
			if _, err := strconv.Atoi(major); err == nil && !strings.HasPrefix(t, major+".") {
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
	for name, content := range p.files() {
		next := marked.ReplaceAllStringFunc(content, func(line string) string {
			m := marked.FindStringSubmatch(line)
			var pol imagev1.ImagePolicy
			if err := p.c.Get(ctx, types.NamespacedName{Namespace: m[5], Name: m[6]}, &pol); err != nil || pol.Status.LatestRef == nil {
				return line
			}
			if latest := pol.Status.LatestRef.Tag; latest != m[3] {
				what = append(what, fmt.Sprintf("- %s:%s: %s:%s -> %s:%s", m[5], m[6], m[2], m[3], m[2], latest))
				return m[1] + m[2] + ":" + latest + m[4]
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
	p.log.Info("automation pushed", "revision", sha[:7], "changes", what)
}
