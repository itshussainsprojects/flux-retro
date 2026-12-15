// Command manager runs flux-retro: the controller that turns workload
// annotations into Flux image automation, and the web UI in front of it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	helmv2 "github.com/fluxcd/helm-controller/api/v2"
	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/discovery"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/authz"
	"github.com/kingdonb/flux-retro/internal/controller"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/status"
	"github.com/kingdonb/flux-retro/internal/web"
	"github.com/kingdonb/flux-retro/web/ui"
)

type options struct {
	metricsAddr, probeAddr, webAddr string

	watchNamespaces, excludeNamespaces string
	annotationPrefix                   string
	legacyAnnotations                  bool
	scanMode                           string
	scanInterval, automationInterval   time.Duration

	gitAuthorName, gitAuthorEmail string
	workDir                       string

	oidc           auth.Config
	oidcScopes     string
	insecureNoAuth bool
	devUser        string
	lanMode        bool
	lanUser        string
	lanHosts       string

	readOnly bool
}

func main() {
	var o options
	flag.StringVar(&o.metricsAddr, "metrics-bind-address", ":8080", "Address for Prometheus metrics.")
	flag.StringVar(&o.probeAddr, "health-probe-bind-address", ":8081", "Address for /healthz and /readyz.")
	flag.StringVar(&o.webAddr, "web-bind-address", ":9080", "Address for the web UI and API.")

	flag.StringVar(&o.watchNamespaces, "watch-namespaces", "", "Comma-separated namespaces to manage; empty means all.")
	flag.StringVar(&o.excludeNamespaces, "exclude-namespaces", "kube-system,kube-public,kube-node-lease", "Comma-separated namespaces to ignore.")
	flag.StringVar(&o.annotationPrefix, "annotation-prefix", annotations.DefaultPrefix, "Prefix of the annotations flux-retro reads and writes.")
	flag.BoolVar(&o.legacyAnnotations, "legacy-annotations", false, "Also read Flux v1 annotations (fluxcd.io/automated, fluxcd.io/tag.<container>).")
	flag.StringVar(&o.scanMode, "scan-mode", "annotated", `Which workloads get image scanners: "annotated" or "all".`)
	flag.DurationVar(&o.scanInterval, "scan-interval", 5*time.Minute, "Interval of generated ImageRepositories.")
	flag.DurationVar(&o.automationInterval, "automation-interval", 5*time.Minute, "Interval of generated ImageUpdateAutomations.")

	flag.StringVar(&o.gitAuthorName, "git-author-name", "flux-retro", "Committer name, and author of controller commits.")
	flag.StringVar(&o.gitAuthorEmail, "git-author-email", "flux-retro@users.noreply.github.com", "Committer email.")
	flag.StringVar(&o.workDir, "work-dir", "/work", "Directory for Git clones.")

	flag.StringVar(&o.oidc.IssuerURL, "oidc-issuer-url", "", "OIDC issuer URL.")
	flag.StringVar(&o.oidc.ClientID, "oidc-client-id", "", "OIDC client ID. The secret is read from OIDC_CLIENT_SECRET.")
	flag.StringVar(&o.oidc.RedirectURL, "oidc-redirect-url", "", "OIDC redirect URL, ending in /auth/callback.")
	flag.StringVar(&o.oidcScopes, "oidc-scopes", "openid,profile,email,groups", "Comma-separated OIDC scopes.")
	flag.StringVar(&o.oidc.UsernameClaim, "oidc-username-claim", "email", "ID token claim used as the Kubernetes username.")
	flag.StringVar(&o.oidc.GroupsClaim, "oidc-groups-claim", "groups", "ID token claim used as the Kubernetes groups.")
	flag.StringVar(&o.oidc.UsernamePrefix, "oidc-username-prefix", "", "Prefix added to usernames, as configured on the API server.")
	flag.StringVar(&o.oidc.GroupsPrefix, "oidc-groups-prefix", "", "Prefix added to groups, as configured on the API server.")
	flag.StringVar(&o.oidc.CAFile, "oidc-ca-file", "", "File of PEM certificates to trust, besides the system's, when talking to the OIDC issuer. For an issuer with a certificate from a private CA.")
	flag.DurationVar(&o.oidc.SessionTTL, "session-ttl", 8*time.Hour, "Session lifetime.")
	flag.BoolVar(&o.oidc.InsecureCookies, "insecure-cookies", false, "Allow cookies over plain HTTP (local development).")
	flag.BoolVar(&o.insecureNoAuth, "insecure-no-auth", false, "Disable login. Requires a loopback --web-bind-address.")
	flag.StringVar(&o.devUser, "dev-user", "dev@localhost", "Identity used with --insecure-no-auth.")
	flag.BoolVar(&o.lanMode, "lan-mode", false, "No sign-in, for a network you trust: everyone who can reach the UI is one user with full access. Plain HTTP only. Requires --lan-hosts.")
	flag.StringVar(&o.lanUser, "lan-user", "lan@localhost", "Identity used with --lan-mode, and the author of commits made in the UI.")
	flag.StringVar(&o.lanHosts, "lan-hosts", "", "Comma-separated host names the UI is reached by in --lan-mode. Requests for any other name are refused.")

	flag.BoolVar(&o.readOnly, "read-only", false, "Show the dashboard and change nothing: no controller runs, every write is refused, no Secret is read and no Git host is contacted. For a second instance beside the one that makes the changes.")

	zapOpts := zap.Options{}
	zapOpts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zapOpts)))

	if err := run(o); err != nil {
		ctrl.Log.WithName("setup").Error(err, "flux-retro cannot start")
		os.Exit(1)
	}
}

// checkAuth decides how people get in: sign-in (the default), no login on a
// loopback listener (AUTH-9), or LAN mode (AUTH-10). Exactly one of them. It
// returns the LAN-mode authenticator when that is the one.
func checkAuth(o options) (*auth.LAN, error) {
	switch {
	case o.lanMode && o.insecureNoAuth:
		return nil, errors.New("--lan-mode and --insecure-no-auth cannot be combined: choose one")
	case o.lanMode && o.oidc.IssuerURL != "":
		return nil, errors.New("--lan-mode and --oidc-issuer-url cannot be combined: LAN mode has no sign-in")
	case o.lanMode:
		return auth.NewLAN(o.lanUser, splitList(o.lanHosts))
	case o.insecureNoAuth:
		return nil, auth.CheckNoAuthBind(o.webAddr)
	case o.oidc.IssuerURL == "":
		return nil, errors.New("--oidc-issuer-url is required (or --lan-mode for a network you trust, or --insecure-no-auth for local development)")
	}
	return nil, nil
}

func run(o options) error {
	log := ctrl.Log.WithName("setup")

	if o.scanMode != "annotated" && o.scanMode != "all" {
		return fmt.Errorf(`--scan-mode must be "annotated" or "all", not %q`, o.scanMode)
	}
	lan, err := checkAuth(o)
	if err != nil {
		return err
	}
	if !o.readOnly {
		if err := prepareWorkDir(o.workDir); err != nil {
			return err
		}
	}

	scheme := runtime.NewScheme()
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(sourcev1.AddToScheme(scheme))
	utilruntime.Must(kustomizev1.AddToScheme(scheme))
	utilruntime.Must(imagev1.AddToScheme(scheme))
	utilruntime.Must(autov1.AddToScheme(scheme))
	utilruntime.Must(helmv2.AddToScheme(scheme))

	restConfig := ctrl.GetConfigOrDie()
	disco, err := discovery.NewDiscoveryClientForConfig(restConfig)
	if err != nil {
		return err
	}
	detect := func() (flux.APIs, error) { return flux.DetectAPIs(disco) }
	apis, err := detect()
	if err != nil {
		return fmt.Errorf("cannot discover the cluster's APIs: %w", err)
	}

	mgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Scheme: scheme,
		// FluxInstances are read as unstructured objects; without this every
		// such read would go to the API server.
		Client:                 client.Options{Cache: &client.CacheOptions{Unstructured: true}},
		Metrics:                metricsserver.Options{BindAddress: o.metricsAddr},
		HealthProbeBindAddress: o.probeAddr,
	})
	if err != nil {
		return err
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}

	ann := annotations.Config{Prefix: o.annotationPrefix, Legacy: o.legacyAnnotations}
	bot := gitops.Identity{Name: o.gitAuthorName, Email: o.gitAuthorEmail}
	store := &status.Store{}
	cfg := controller.Config{
		ScanAll:           o.scanMode == "all",
		WatchNamespaces:   splitList(o.watchNamespaces),
		ExcludeNamespaces: splitList(o.excludeNamespaces),
	}

	server := &web.Server{
		Reader:      mgr.GetClient(),
		Annotations: ann,
		Watches:     cfg.Watches,
		Status:      store,
		UI:          ui.FS(),
		Log:         ctrl.Log.WithName("web"),

		APIs:          cachedAPIs(apis, detect),
		FluxInstances: fluxInstances(mgr.GetAPIReader()),
	}

	// CTL-13: without the Flux kinds there is nothing to watch. Serve the UI,
	// which explains what is missing, and leave once the kinds appear so the
	// process is restarted with its controller.
	ctx, stop := context.WithCancel(ctrl.SetupSignalHandler())
	defer stop()
	controllerRunning := o.reconciles(apis)
	writer := o.wire(server, mgr.GetClient(), mgr.GetAPIReader(), ann, bot)
	server.ControllerRunning = func() bool { return controllerRunning }
	switch {
	case o.readOnly:
		// CTL-23: no controller, no Git writer, and nothing that restarts
		// the process for a controller it will never run.
		log.Info("READ-ONLY: this instance shows the dashboard and changes nothing. No controller runs, no Secret is read and no Git host is contacted")
	case controllerRunning:
		reconciler := &controller.Reconciler{
			Client:    mgr.GetClient(),
			APIReader: mgr.GetAPIReader(),
			Builder: flux.Builder{
				Annotations: ann, ScanInterval: o.scanInterval, AutomationInterval: o.automationInterval, Bot: bot,
			},
			Config: cfg,
			Writer: writer,
			Status: store,
			Events: eventSink{mgr.GetEventRecorderFor("flux-retro")},
		}
		reconciler.Helm, reconciler.Charts, reconciler.Instances = apis.Helm, apis.Charts, apis.Instances
		if err := reconciler.SetupWithManager(mgr); err != nil {
			return err
		}
		// CTL-22: watches for HelmRelease, OCIRepository and FluxInstance
		// are set up only now. Leave when one of them appears later, so the
		// process is restarted watching it.
		err := mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
			if kinds := flux.WaitForAddedAPIs(ctx, detect, apis, apiPollInterval); kinds != nil {
				log.Info("kinds flux-retro watches are now served that were not at start; exiting to restart watching them", "kinds", kinds)
				stop()
			}
			return nil
		}))
		if err != nil {
			return err
		}
	default:
		log.Info("SETUP MODE: Flux's image controllers are not installed; serving the setup guide only", "flux", apis.Flux, "images", apis.Images)
		err := mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
			if flux.WaitForAPIs(ctx, detect, apiPollInterval) {
				log.Info("the Flux APIs flux-retro needs are now served; exiting to restart with the controller running")
				stop()
			}
			return nil
		}))
		if err != nil {
			return err
		}
	}

	switch {
	case lan != nil:
		log.Info("LAN MODE: THERE IS NO SIGN-IN. Everyone who can reach "+strings.Join(lan.Hosts(), ", ")+" acts as "+o.lanUser+" with "+o.access(),
			"hosts", lan.Hosts(), "user", o.lanUser)
		server.Authn = lan
		server.Authz = authz.AllowAll{}
	case o.insecureNoAuth:
		log.Info("AUTHENTICATION IS DISABLED: every request acts as " + o.devUser + " with " + o.access())
		server.Authn = auth.NewNoAuth(o.devUser)
		server.Authz = authz.AllowAll{}
	default:
		server.Authz = &authz.RBAC{Review: authz.ClientReviewer(mgr.GetClient())}
	}

	// The web server starts once the cache is ready, so it never serves an
	// empty inventory as if it were the truth.
	err = mgr.Add(manager.RunnableFunc(func(ctx context.Context) error {
		if !mgr.GetCache().WaitForCacheSync(ctx) {
			return errors.New("cache did not sync")
		}
		if server.Authn == nil {
			authn, err := newOIDC(ctx, o)
			if err != nil {
				return err
			}
			server.Authn = authn
		}
		log.Info("serving the web UI", "address", o.webAddr)
		return server.Serve(ctx, o.webAddr)
	}))
	if err != nil {
		return err
	}

	log.Info("starting", "scanMode", o.scanMode, "annotationPrefix", ann.Key(""))
	return mgr.Start(ctx)
}

const apiPollInterval = 15 * time.Second

// reconciles says whether this process runs the controller: never when it
// is read-only (CTL-23), and otherwise when the kinds it needs are served
// (CTL-13).
func (o options) reconciles(apis flux.APIs) bool {
	return !o.readOnly && apis.Complete()
}

// access is what everyone has where there is no sign-in.
func (o options) access() string {
	if o.readOnly {
		return "access to see everything and change nothing"
	}
	return "full access"
}

// wire gives the web server what it changes things with: a client that may
// write, a reader of Secrets and the Git writer, which it returns. A
// read-only instance gets none of them (CTL-23): its server is marked
// read-only and there is no writer.
func (o options) wire(s *web.Server, c client.Client, secrets client.Reader, ann annotations.Config, bot gitops.Identity) *gitops.Writer {
	if o.readOnly {
		s.ReadOnly = true
		return nil
	}
	w := &gitops.Writer{Repos: &gitops.Repos{WorkDir: o.workDir, Bot: bot}, Annotations: ann}
	s.Client, s.APIReader, s.Writer = c, secrets, w
	return w
}

// cachedAPIs re-detects the served kinds at most every few seconds while
// something is missing, and rarely once everything is there.
func cachedAPIs(first flux.APIs, detect func() (flux.APIs, error)) func(context.Context) flux.APIs {
	var mu sync.Mutex
	current, at := first, time.Now()
	return func(context.Context) flux.APIs {
		mu.Lock()
		defer mu.Unlock()
		ttl := 5 * time.Second
		if current.Complete() {
			ttl = 5 * time.Minute
		}
		if time.Since(at) > ttl {
			if apis, err := detect(); err == nil {
				current = apis
			}
			at = time.Now()
		}
		return current
	}
}

// fluxInstances lists flux-operator's FluxInstances, which flux-retro only
// reads to word its setup instructions.
func fluxInstances(reader client.Reader) func(context.Context) []web.FluxInstance {
	return func(ctx context.Context) []web.FluxInstance {
		var list unstructured.UnstructuredList
		list.SetGroupVersionKind(schema.GroupVersionKind{Group: "fluxcd.controlplane.io", Version: "v1", Kind: "FluxInstanceList"})
		if err := reader.List(ctx, &list); err != nil {
			return nil
		}
		var out []web.FluxInstance
		for _, item := range list.Items {
			components, _, _ := unstructured.NestedStringSlice(item.Object, "spec", "components")
			out = append(out, web.FluxInstance{Namespace: item.GetNamespace(), Name: item.GetName(), Components: components})
		}
		return out
	}
}

func newOIDC(ctx context.Context, o options) (*auth.OIDC, error) {
	cfg := o.oidc
	cfg.Scopes = splitList(o.oidcScopes)
	cfg.ClientSecret = os.Getenv("OIDC_CLIENT_SECRET") // DEP-4: never a flag
	cfg.Log = ctrl.Log.WithName("auth")

	key := auth.RandomKey()
	if raw := os.Getenv("SESSION_KEY"); raw != "" {
		parsed, err := auth.ParseKey(raw)
		if err != nil {
			return nil, fmt.Errorf("SESSION_KEY: %w", err)
		}
		key = parsed
	} else {
		ctrl.Log.WithName("setup").Info("SESSION_KEY is not set; sessions will not survive a restart")
	}
	sealer, err := auth.NewSealer(key)
	if err != nil {
		return nil, err
	}
	return auth.NewOIDC(ctx, cfg, sealer)
}

// prepareWorkDir makes sure the clone directory exists and is empty: clones
// left by a previous process are not trusted.
func prepareWorkDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("--work-dir: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("--work-dir: %w", err)
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return fmt.Errorf("--work-dir: %w", err)
		}
	}
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// eventSink adapts the manager's recorder to the controller's needs.
//
// It is the core/v1 recorder (k8s.io/client-go/tools/record) on purpose
// (CTL-10). That recorder counts an event again only when its message is the
// same too, so each distinct message is an event of its own. The
// events.k8s.io recorder (tools/events) leaves the message out of what makes
// two events the same: a second message with the same reason for the same
// object becomes a count on the first event, which keeps its old message.
// The core recorder still guards against floods: the same message is one
// event with a count, the tenth distinct message of a reason within ten
// minutes is combined into one event that carries the newest, and an object
// gets 25 events at once and one more every five minutes.
//
// controller-runtime marks GetEventRecorderFor as deprecated. Should it go,
// build the same recorder with record.NewBroadcaster; do not move to
// GetEventRecorder without another answer for the message.
type eventSink struct{ recorder record.EventRecorder }

func (s eventSink) Event(o client.Object, warning bool, reason, message string) {
	eventType := corev1.EventTypeNormal
	if warning {
		eventType = corev1.EventTypeWarning
	}
	s.recorder.Event(o, eventType, reason, message)
}
