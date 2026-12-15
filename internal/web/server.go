package web

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/authz"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/imageref"
	"github.com/kingdonb/flux-retro/internal/status"
)

const (
	maxBody    = 64 << 10
	pendingTTL = 10 * time.Minute
	gitTimeout = 90 * time.Second
)

// Server is the web layer: API, login endpoints and the embedded UI.
type Server struct {
	Reader      client.Reader // cached reads
	Client      client.Client // reconcile requests
	APIReader   client.Reader // uncached, for Git credentials
	Annotations annotations.Config
	Watches     func(namespace string) bool
	Status      *status.Store
	Writer      *gitops.Writer
	Authn       auth.Authenticator
	Authz       authz.Authorizer
	UI          fs.FS
	Log         logr.Logger

	// APIs reports which Flux kinds the cluster serves. nil means all of them.
	APIs func(ctx context.Context) APIs
	// ControllerRunning is false in setup mode (CTL-13). nil means running.
	ControllerRunning func() bool
	// FluxInstances lists the flux-operator instances, to tailor setup
	// instructions. nil means none.
	FluxInstances func(ctx context.Context) []FluxInstance
	// ReadOnly makes this a server that shows and never changes (WEB-29):
	// every write is refused, no Secret is read and no Git host is asked
	// anything. Such a server is given no Writer, Client or APIReader.
	ReadOnly bool
	// CanPush overrides the push check (GIT-17); nil uses gitops.CanPush.
	CanPush func(ctx context.Context, url string, creds gitops.Credentials) gitops.PushCheck

	mu      sync.Mutex
	pending map[types.NamespacedName]pendingChange
	logs    map[gitops.RepoRef]cachedLog
	pushes  map[pushKey]cachedPush
	// verdicts is what the last push check of each source found (WEB-26).
	verdicts map[pushKey]PushVerdict
	now      func() time.Time

	// trails holds how each workload's last change went (WEB-24).
	trailMu sync.Mutex
	trails  map[types.NamespacedName]*trail
}

// APIs is which of the kinds flux-retro needs the API server serves.
type APIs = flux.APIs

// AllAPIs is a cluster with everything installed.
var AllAPIs = APIs{Flux: true, Images: true, Helm: true, Charts: true, Instances: true}

func (s *Server) apis(ctx context.Context) APIs {
	if s.APIs == nil {
		return AllAPIs
	}
	return s.APIs(ctx)
}

// controllerRunning is about the cluster's controller. A read-only server
// has none of its own and waits for none: the instance beside it has it.
func (s *Server) controllerRunning() bool {
	return s.ReadOnly || s.ControllerRunning == nil || s.ControllerRunning()
}

// errReadOnly is why a read-only server reads no Git credentials (WEB-29).
var errReadOnly = errors.New("this instance of flux-retro is read-only: it reads no Git credentials")

// credentials reads the Git credentials of a source. A read-only server has
// nothing to read them with, and does not try (WEB-29).
func (s *Server) credentials(ctx context.Context, src flux.Source) (gitops.Credentials, error) {
	if s.ReadOnly || s.APIReader == nil {
		return gitops.Credentials{}, errReadOnly
	}
	return flux.LoadCredentials(ctx, s.APIReader, src)
}

type pendingChange struct {
	Pending
	done func(Workload) bool
}

type apiError struct {
	Status  int              `json:"-"`
	Code    string           `json:"code"`
	Message string           `json:"message"`
	Reasons []gitops.Problem `json:"reasons,omitempty"`
}

func fail(status int, code, format string, args ...any) *apiError {
	return &apiError{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

type ctxKey struct{}

func sessionFrom(ctx context.Context) *auth.Session {
	s, _ := ctx.Value(ctxKey{}).(*auth.Session)
	return s
}

// Handler returns the server's routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.Authn.Register(mux)

	mux.Handle("GET /api/v1/me", s.api(false, s.me))
	mux.Handle("GET /api/v1/workloads", s.api(false, s.listWorkloads))
	mux.Handle("PUT /api/v1/workloads/{namespace}/{name}/automation", s.api(true, s.setAutomation))
	mux.Handle("DELETE /api/v1/workloads/{namespace}/{name}/automation", s.api(true, s.untrack))
	mux.Handle("POST /api/v1/workloads/{namespace}/{name}/image", s.api(true, s.setImage))
	mux.Handle("PUT /api/v1/workloads/{namespace}/{name}/lock", s.api(true, s.setLock))
	mux.Handle("POST /api/v1/releases", s.api(true, s.release))
	mux.Handle("POST /api/v1/tracks", s.api(true, s.track))
	mux.Handle("GET /api/v1/history", s.api(false, s.history))
	mux.Handle("GET /api/v1/setup", s.api(false, s.setup))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, fail(http.StatusNotFound, "NotFound", "no such endpoint"))
	})

	static := http.FileServerFS(s.UI)
	mux.Handle("GET /static/", http.StripPrefix("/static/", static))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.Authn.Session(r); !ok {
			// AUTH-6: pages go to login and come back to where they were.
			http.Redirect(w, r, "/auth/login?return_to="+url.QueryEscape(r.URL.RequestURI()), http.StatusFound)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFileFS(w, r, s.UI, "index.html")
	})
	var h http.Handler = mux
	// AUTH-10: an authenticator may refuse requests before anything is served.
	if g, ok := s.Authn.(interface {
		Guard(http.Handler) http.Handler
	}); ok {
		h = g.Guard(h)
	}
	return securityHeaders(h)
}

// authMode is "oidc", "lan" (AUTH-10) or "none" (AUTH-9).
func (s *Server) authMode() string {
	if m, ok := s.Authn.(interface{ Mode() string }); ok {
		return m.Mode()
	}
	if s.Authn.Disabled() {
		return "none"
	}
	return "oidc"
}

// securityHeaders implements WEB-10.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

type apiHandler func(r *http.Request, user auth.User) (status int, body any, err *apiError)

// api wraps a handler with session, CSRF and JSON handling.
func (s *Server) api(mutating bool, h apiHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		sess, ok := s.Authn.Session(r)
		if !ok {
			writeError(w, fail(http.StatusUnauthorized, "Unauthenticated", "sign in at /auth/login"))
			return
		}
		if mutating && s.ReadOnly {
			// WEB-29: refused before anything is read, planned or cloned.
			writeError(w, fail(http.StatusForbidden, "ReadOnly", "This instance of flux-retro is read-only: it changes nothing. Make the change in the instance that is not read-only."))
			return
		}
		if mutating {
			// AUTH-7
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(sess.CSRF)) != 1 {
				writeError(w, fail(http.StatusForbidden, "CSRF", "missing or wrong X-CSRF-Token"))
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, sess))
		status, body, apiErr := h(r, sess.User)
		if apiErr != nil {
			if apiErr.Status >= 500 {
				s.Log.Info("request failed", "path", r.URL.Path, "code", apiErr.Code, "message", apiErr.Message)
			}
			writeError(w, apiErr)
			return
		}
		writeJSON(w, status, body)
	})
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeError(w http.ResponseWriter, e *apiError) {
	writeJSON(w, e.Status, map[string]any{"error": e})
}

// decode reads a JSON request body (WEB-7).
func decode(r *http.Request, v any) *apiError {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		return fail(http.StatusBadRequest, "BadRequest", "Content-Type must be application/json")
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fail(http.StatusBadRequest, "BadRequest", "invalid JSON body: %v", err)
	}
	if dec.More() {
		return fail(http.StatusBadRequest, "BadRequest", "unexpected data after the JSON body")
	}
	return nil
}

func (s *Server) inventory(ctx context.Context) *Inventory {
	return &Inventory{Reader: s.Reader, Annotations: s.Annotations, Watches: s.Watches, Status: s.Status, APIs: s.apis(ctx)}
}

// visible lists the workloads a user may see, with what they may do.
func (s *Server) visible(ctx context.Context, u auth.User) ([]Workload, error) {
	list, err := s.inventory(ctx).List(ctx, func(kind, ns string) bool { return s.Authz.CanViewKind(ctx, u, kind, ns) })
	if err != nil {
		return nil, err
	}
	for i := range list {
		w := &list[i]
		w.CanWrite = s.canWrite(ctx, u, w.Kind, types.NamespacedName{Namespace: w.Namespace, Name: w.Name})
		if hr := w.Source.src.HelmRelease; w.CanWrite && hr.Name != "" && flux.IsPodKind(w.Kind) {
			w.CanWrite = s.Authz.CanWriteRelease(ctx, u, hr.Namespace, hr.Name) // AUTHZ-5
		}
		w.Pending = s.pendingFor(*w)
	}
	s.follow(ctx, list)
	for i := range list {
		w := &list[i]
		w.Trail = s.trailFor(types.NamespacedName{Namespace: w.Namespace, Name: flux.WorkloadID(w.Kind, w.Name)})
	}
	return list, nil
}

// canWrite reports whether the user may patch the workload's own object: a
// Deployment (AUTHZ-2), or an object of any other kind (AUTHZ-6, AUTHZ-7).
func (s *Server) canWrite(ctx context.Context, u auth.User, kind string, key types.NamespacedName) bool {
	if s.ReadOnly {
		return false // WEB-29: whatever the authorizer says
	}
	if kind == flux.KindDeployment {
		return s.Authz.CanWrite(ctx, u, key.Namespace, key.Name)
	}
	return s.Authz.CanWriteKind(ctx, u, kind, key.Namespace, key.Name)
}

func (s *Server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// --- read endpoints ------------------------------------------------------

func (s *Server) me(r *http.Request, u auth.User) (int, any, *apiError) {
	return http.StatusOK, map[string]any{
		"username":     u.Username,
		"name":         u.Name,
		"email":        u.Email,
		"groups":       u.Groups,
		"csrfToken":    sessionFrom(r.Context()).CSRF,
		"authDisabled": s.Authn.Disabled(),
		"authMode":     s.authMode(),
		"readOnly":     s.ReadOnly,
		"prefix":       s.Annotations.Key(""),
	}, nil
}

func (s *Server) listWorkloads(r *http.Request, u auth.User) (int, any, *apiError) {
	ctx := r.Context()
	list, err := s.visible(ctx, u)
	if err != nil {
		return 0, nil, fail(http.StatusInternalServerError, "Internal", "cannot list workloads: %v", err)
	}
	if list == nil {
		list = []Workload{}
	}
	if !s.ReadOnly {
		s.pushVerdicts(ctx, list)
	}
	return http.StatusOK, map[string]any{"workloads": list, "generatedAt": s.clock()}, nil
}

// pendingFor returns the workload's pending change, dropping it once it is
// live or too old (WEB-9).
func (s *Server) pendingFor(w Workload) *Pending {
	key := types.NamespacedName{Namespace: w.Namespace, Name: flux.WorkloadID(w.Kind, w.Name)}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.pending[key]
	if !ok {
		return nil
	}
	if p.done(w) || s.clock().Sub(p.Since) > pendingTTL {
		delete(s.pending, key)
		return nil
	}
	out := p.Pending
	return &out
}

func (s *Server) setPending(key types.NamespacedName, action, commit string, done func(Workload) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		s.pending = map[types.NamespacedName]pendingChange{}
	}
	s.pending[key] = pendingChange{Pending: Pending{Action: action, Commit: commit, Since: s.clock()}, done: done}
}

// --- write endpoints -----------------------------------------------------

// subject is a workload a user is allowed to change, with its Git target.
type subject struct {
	w *flux.Workload
	// wanted is the annotations that say what is wanted for the workload:
	// its own, or for a pod workload a chart renders, those of its HelmRelease.
	wanted map[string]string
	src    flux.Source
	target gitops.Target
	images map[string]string
	names  struct{ regular, init []string }
	// rendered is every pod workload the subject's HelmRelease renders into
	// its namespace, the subject among them; shares names, for each of the
	// subject's lines that shares its place in the values, the line that
	// holds it (DSC-17).
	rendered []*flux.Workload
	shares   map[string]flux.Holder
}

// key names the subject among the workloads of every kind.
func (sub *subject) key() types.NamespacedName {
	return types.NamespacedName{Namespace: sub.w.Namespace(), Name: sub.w.ID()}
}

// share works out which of the subject's lines share their place in the
// values when the HelmRelease's annotations are wanted. They are the same
// annotations for every pod workload the release renders (DSC-17).
func (sub *subject) share(cfg annotations.Config, wanted map[string]string) {
	sub.shares = flux.SharedLines(sub.rendered, func(wl *flux.Workload) []string {
		return policyLines(cfg, wanted, wl)
	})[sub.w]
}

// policyName is the ImagePolicy a marker on one of the subject's lines
// names: the line's own, or its holder's where the line shares its place in
// the values (FLX-21).
func (sub *subject) policyName(line string) string {
	if holder, ok := sub.shares[line]; ok {
		return holder.PolicyName()
	}
	return sub.w.PolicyName(line)
}

// kindOf reads the kind a request names; a Deployment when it names none
// (WEB-17).
func kindOf(raw string) (string, *apiError) {
	switch {
	case raw == "":
		return flux.KindDeployment, nil
	case flux.IsPodKind(raw), raw == flux.KindChart, raw == flux.KindInstance:
		return raw, nil
	}
	return "", fail(http.StatusBadRequest, "BadRequest", "kind must be %s, %s or %s",
		strings.Join(flux.PodKinds, ", "), flux.KindChart, flux.KindInstance)
}

// resolve finds the workload and checks the caller may change it (WEB-7,
// AUTHZ-2). Workloads the caller cannot see are indistinguishable from ones
// that do not exist.
func (s *Server) resolve(r *http.Request, u auth.User) (*subject, *apiError) {
	return s.resolveFor(r, u, false)
}

// resolveFor is resolve. With undo, a workload whose annotations and markers
// may only be taken out is found too (DSC-21).
func (s *Server) resolveFor(r *http.Request, u auth.User, undo bool) (*subject, *apiError) {
	kind, e := kindOf(r.URL.Query().Get("kind"))
	if e != nil {
		return nil, e
	}
	return s.lookupFor(r.Context(), u, kind, types.NamespacedName{Namespace: r.PathValue("namespace"), Name: r.PathValue("name")}, undo)
}

// find reads the workload of a kind. It is nil when there is none: no such
// object, or an OCIRepository that holds no chart.
func (s *Server) find(ctx context.Context, kind string, key types.NamespacedName) (*flux.Workload, error) {
	if flux.IsPodKind(kind) {
		wl, err := flux.GetPods(ctx, s.Reader, kind, key)
		if err != nil {
			return nil, client.IgnoreNotFound(err)
		}
		if s.apis(ctx).Instances && flux.PartOfInstance(wl.Object.GetLabels()).Name != "" {
			return nil, nil // part of a FluxInstance, not a row (DSC-12)
		}
		return wl, nil
	}
	others, _, err := flux.Others(ctx, s.Reader, s.apis(ctx), key.Namespace)
	if err != nil {
		return nil, err
	}
	for _, wl := range others {
		if wl.Kind == kind && wl.Name() == key.Name {
			return wl, nil
		}
	}
	return nil, nil
}

func (s *Server) lookup(ctx context.Context, u auth.User, kind string, key types.NamespacedName) (*subject, *apiError) {
	return s.lookupFor(ctx, u, kind, key, false)
}

// lookupFor is lookup. With undo, a workload whose annotations and markers
// may only be taken out is found too (DSC-21).
func (s *Server) lookupFor(ctx context.Context, u auth.User, kind string, key types.NamespacedName, undo bool) (*subject, *apiError) {
	notFound := fail(http.StatusNotFound, "NotFound", "no %s %s", kind, key)

	if (s.Watches != nil && !s.Watches(key.Namespace)) || !s.Authz.CanViewKind(ctx, u, kind, key.Namespace) {
		return nil, notFound
	}
	wl, err := s.find(ctx, kind, key)
	if err != nil {
		return nil, fail(http.StatusInternalServerError, "Internal", "cannot read %s: %v", kind, err)
	}
	if wl == nil {
		return nil, notFound
	}
	if !s.canWrite(ctx, u, kind, key) {
		return nil, fail(http.StatusForbidden, "Forbidden", "you may not change %s %s (needs permission to patch it)", kind, key)
	}
	if apis := s.apis(ctx); !apis.Flux || !apis.Images {
		return nil, fail(http.StatusConflict, "SetupIncomplete", "Flux's image controllers are not installed yet; see Setup")
	}
	src, err := wl.Discover(ctx, s.Reader)
	if err != nil {
		return nil, fail(http.StatusInternalServerError, "Internal", "cannot trace the workload's source: %v", err)
	}
	// AUTHZ-5, for a pod workload of any kind.
	if hr := src.HelmRelease; hr.Name != "" && !s.Authz.CanWriteRelease(ctx, u, hr.Namespace, hr.Name) {
		return nil, fail(http.StatusForbidden, "Forbidden",
			"you may not change HelmRelease %s, which renders %s %s (needs permission to patch it)", hr, kind, key)
	}
	if !src.Writable() && !(undo && src.Undoable) {
		return nil, fail(http.StatusConflict, src.Reason, "%s", src.Message)
	}
	// DSC-11: with no pinned version in Git there is nothing to change.
	switch {
	case wl.Follows != "":
		return nil, fail(http.StatusConflict, flux.ReasonFollowsRange,
			"%s follows the range %q: Flux already upgrades it, without a commit. Pin one version in Git to manage it here.", wl, wl.Follows)
	case wl.Reason != "":
		return nil, fail(http.StatusConflict, wl.Reason, "%s %s", wl, wl.Message)
	}
	// WEB-26: a commit that could not be pushed is not planned either.
	check, creds, secretErr := s.pushCheck(ctx, src)
	if e := cannotPush(src, check, secretErr); e != nil {
		return nil, e
	}
	wanted, err := wl.Intent(ctx, s.Reader)
	if err != nil {
		return nil, fail(http.StatusInternalServerError, "Internal", "cannot read the workload's HelmRelease: %v", err)
	}
	sub := &subject{w: wl, wanted: wanted, src: src, images: wl.Images, target: src.TargetFor(creds, wl)}
	sub.names.regular, sub.names.init = wl.Regular, wl.Init
	if release := wl.Release(); release.Name != "" {
		pods, err := flux.ListPods(ctx, s.Reader, key.Namespace, nil)
		if err != nil {
			return nil, fail(http.StatusInternalServerError, "Internal", "cannot list the workloads of HelmRelease %s: %v", release, err)
		}
		for _, other := range pods {
			if other.Kind == kind && other.Name() == key.Name {
				sub.rendered = append(sub.rendered, wl)
			} else if other.Release() == release {
				sub.rendered = append(sub.rendered, other)
			}
		}
		sub.share(s.Annotations, wanted)
	}
	return sub, nil
}

// change is one commit to make: the edits of one or more workloads that are
// declared in the same repository and branch.
type change struct {
	subject string
	body    []string
	action  string
	items   []changeItem
	// notes go to whoever reviews the change, not into the commit.
	notes []string
}

type changeItem struct {
	sub  *subject
	edit gitops.Edit
	done func(Workload) bool
}

func (c change) steps() []gitops.Step {
	steps := make([]gitops.Step, len(c.items))
	for i, it := range c.items {
		steps[i] = gitops.Step{Target: it.sub.target, Edit: it.edit}
	}
	return steps
}

func (c change) commit(author *gitops.Identity) gitops.Commit {
	body := append([]string{}, c.body...)
	named := map[string]bool{}
	for _, it := range c.items {
		line := "Workload: " + it.sub.w.String()
		if !named[line] {
			named[line] = true
			body = append(body, line)
		}
	}
	return gitops.Commit{Subject: c.subject, Body: body, Author: author}
}

// failures says, for each HelmRelease the change is made on that has failed,
// that it has and with what message (DSC-16).
func (c change) failures() []string {
	var notes []string
	told := map[types.NamespacedName]bool{}
	for _, it := range c.items {
		src := it.sub.src
		if src.ReleaseFailed == "" || told[src.HelmRelease] {
			continue
		}
		told[src.HelmRelease] = true
		notes = append(notes, fmt.Sprintf(
			"HelmRelease %s has failed: %s. What runs now may be what ran before that upgrade, not what Git says. "+
				"The change is not held back for it: helm-controller tries again when the values change.",
			src.HelmRelease, strings.TrimRight(src.ReleaseFailed, ". ")))
	}
	return notes
}

// Plan is what a write would do (WEB-12).
type Plan struct {
	Repository string            `json:"repository"`
	Branch     string            `json:"branch"`
	Subject    string            `json:"subject"`
	Message    string            `json:"message"`
	Author     gitops.Identity   `json:"author"`
	Head       string            `json:"head"`
	Changed    bool              `json:"changed"`
	Workloads  []string          `json:"workloads"`
	Files      []gitops.FileDiff `json:"files"`
	// Rollout is what the change will set running (WEB-16).
	Rollout []Rollout `json:"rollout"`
	// Notes say what the change leaves undone and why (WEB-18).
	Notes []string `json:"notes,omitempty"`
}

func refusal(problems []gitops.Problem) *apiError {
	e := fail(http.StatusUnprocessableEntity, problems[0].Reason, "%s", problems[0].Message)
	e.Reasons = problems
	return e
}

// run plans or carries out changes as the user and maps the outcome to a
// response (WEB-8, WEB-9, WEB-12).
func (s *Server) run(r *http.Request, u auth.User, changes ...change) (int, any, *apiError) {
	author := gitops.Identity{Name: u.Name, Email: u.Email}
	if author.Name == "" {
		author.Name = u.Username
	}
	if author.Email == "" {
		author.Email = u.Username
	}
	dryRun := r.URL.Query().Get("dryRun") == "true"
	// A Git operation should finish even if the browser goes away, but not
	// hang forever.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), gitTimeout)
	defer cancel()

	// Several commits are planned before any is made, so a refusal for one
	// repository stops them all (WEB-13).
	if dryRun || len(changes) > 1 {
		plans := make([]Plan, 0, len(changes))
		changed := false
		for _, ch := range changes {
			out, err := s.Writer.CheckAll(ctx, ch.steps(), "")
			if err != nil {
				return 0, nil, fail(http.StatusBadGateway, "GitError", "%v", err)
			}
			if len(out.Problems) > 0 {
				return 0, nil, refusal(out.Problems)
			}
			commit := ch.commit(&author)
			src := ch.items[0].sub.src
			plan := Plan{
				Repository: gitops.Redact(src.URL), Branch: src.Branch,
				Subject: "flux-retro: " + commit.Subject, Message: commit.Message(), Author: author,
				Head: out.Head, Changed: out.Changed, Files: out.Files,
				Rollout: s.rollout(ctx, ch), Notes: append(ch.failures(), ch.notes...),
			}
			if plan.Files == nil {
				plan.Files = []gitops.FileDiff{}
			}
			for _, it := range ch.items {
				plan.Workloads = append(plan.Workloads, it.sub.w.Label())
			}
			plans = append(plans, plan)
			changed = changed || out.Changed
		}
		if dryRun {
			return http.StatusOK, map[string]any{"dryRun": true, "changed": changed, "plans": plans}, nil
		}
	}

	type made struct {
		Commit     string `json:"commit"`
		Changed    bool   `json:"changed"`
		Repository string `json:"repository"`
		Branch     string `json:"branch"`
	}
	var commits []made
	changed := false
	for _, ch := range changes {
		src := ch.items[0].sub.src
		started := s.clock()
		out, err := s.Writer.ApplyAll(ctx, ch.steps(), ch.commit(&author))
		var refused *gitops.RefusedError
		if errors.As(err, &refused) {
			msg := err.Error()
			return 0, nil, fail(http.StatusConflict, "PushRefused", "%s%s.", strings.ToUpper(msg[:1]), msg[1:])
		}
		if err != nil {
			return 0, nil, fail(http.StatusBadGateway, "GitError", "%v", err)
		}
		if len(out.Problems) > 0 {
			return 0, nil, refusal(out.Problems)
		}
		commits = append(commits, made{Commit: out.Head, Changed: out.Changed, Repository: gitops.Redact(src.URL), Branch: src.Branch})
		if !out.Changed {
			continue
		}
		changed = true
		for _, it := range ch.items {
			key := it.sub.key()
			s.setPending(key, ch.action, out.Head, it.done)
			s.startTrail(ctx, it, ch.action, out.Head, started, out.Took)
			s.Log.Info("committed", "workload", key.String(), "action", ch.action, "commit", out.Head, "user", u.Username)
		}
		s.forgetLog(src.RepoRef())
		if err := flux.RequestReconcile(ctx, s.Client, src.GitRepository); err != nil {
			s.Log.Info("could not request a GitRepository reconcile", "error", err.Error())
		}
	}
	body := map[string]any{"commit": commits[0].Commit, "changed": changed, "commits": commits}
	if !changed {
		return http.StatusOK, body, nil
	}
	return http.StatusAccepted, body, nil
}

func one(sub *subject, edit gitops.Edit, subject, action string, done func(Workload) bool) change {
	return change{subject: subject, action: action, items: []changeItem{{sub: sub, edit: edit, done: done}}}
}

type automationRequest struct {
	Automated *bool   `json:"automated"`
	Policy    *string `json:"policy"`
	// Unpin, with automating a chart, also takes the image tags out of the
	// values of the HelmReleases that install it (WEB-22).
	Unpin bool `json:"unpin"`
}

func (s *Server) setAutomation(r *http.Request, u auth.User) (int, any, *apiError) {
	var req automationRequest
	if e := decode(r, &req); e != nil {
		return 0, nil, e
	}
	if req.Automated == nil {
		return 0, nil, fail(http.StatusBadRequest, "BadRequest", `"automated" is required`)
	}
	sub, e := s.resolve(r, u)
	if e != nil {
		return 0, nil, e
	}

	if req.Unpin && (!*req.Automated || sub.w.Kind != flux.KindChart) {
		return 0, nil, fail(http.StatusBadRequest, "BadRequest", `"unpin" goes with automating a chart: it hands the images of its releases over to it`)
	}
	if *req.Automated {
		if e := s.chartLed(r.Context(), sub); e != nil {
			return 0, nil, e
		}
	}

	// Work out what the annotations will be, and refuse a result that the
	// controller would then reject.
	ann := s.Annotations.Render(*req.Automated, req.Policy)
	intent, selected, err := s.after(sub, ann)
	if err != nil {
		return 0, nil, fail(http.StatusBadRequest, "InvalidAnnotations", "%v", err)
	}

	// A locked workload keeps its annotation but gets no marker (CTL-12).
	edit := gitops.Edit{Annotations: &ann, LiveImages: map[string]string{}}
	s.markers(&edit, sub, selected, *req.Automated && !intent.Locked)

	verb, action := "track", "track"
	if *req.Automated {
		verb, action = "automate", "automate"
	} else if intent.Tracked && wasAutomated(s.Annotations, sub.wanted) {
		verb, action = "stop automating", "deautomate"
	}
	want := *req.Automated
	ch := one(sub, edit, verb+" "+sub.w.Label(), action,
		func(w Workload) bool { return w.Tracked && w.Automated == want })
	if sub.w.Kind == flux.KindInstance && want {
		s.pairOperator(r.Context(), u, sub, &ch)
	}
	if sub.w.Kind == flux.KindChart && want {
		s.leadReleases(r.Context(), u, sub, &ch, req.Unpin)
	}
	return s.run(r, u, ch)
}

// pairOperator adds the operator's chart to a change that automates a
// FluxInstance (WEB-18). Flux moves forward only as far as its operator
// installs, so automating one without the other stops at the next release.
// Where the chart cannot join the commit, the plan says why.
func (s *Server) pairOperator(ctx context.Context, u auth.User, sub *subject, ch *change) {
	op, err := flux.FindOperator(ctx, s.Reader, s.apis(ctx))
	if err != nil || !op.Found() {
		return
	}
	alone := func(format string, args ...any) {
		ch.notes = append(ch.notes, fmt.Sprintf(format, args...)+
			" Flux will then be upgraded only as far as the operator that runs installs.")
	}
	if op.Chart.Name == "" {
		alone("The Flux Operator's own version is not automated with it: it is not installed from an OCIRepository that Git declares.")
		return
	}
	chart, e := s.lookup(ctx, u, flux.KindChart, op.Chart)
	if e != nil {
		alone("The Flux Operator's chart %s is not automated with it: %s", op.Chart, e.Message)
		return
	}
	if wasAutomated(s.Annotations, chart.wanted) {
		return
	}
	if chart.src.RepoRef() != sub.src.RepoRef() {
		alone("The Flux Operator's chart %s is declared in another repository or branch, so it is not part of this commit: automate it there.", op.Chart)
		return
	}
	ann := s.Annotations.Render(true, nil)
	intent, selected, err := s.after(chart, ann)
	if err != nil {
		alone("The Flux Operator's chart %s is not automated with it: %v.", op.Chart, err)
		return
	}
	edit := gitops.Edit{Annotations: &ann, LiveImages: map[string]string{}}
	s.markers(&edit, chart, selected, !intent.Locked)
	ch.items = append(ch.items, changeItem{sub: chart, edit: edit,
		done: func(w Workload) bool { return w.Tracked && w.Automated }})
	ch.subject += " and its operator"
}

// after returns what the workload's annotations will ask for once ch is
// applied, and the containers that will be selected. The lines that share
// their place in a HelmRelease's values are worked out again for it: a
// marker is named as the controller will want it then (FLX-21).
func (s *Server) after(sub *subject, ch annotations.Change) (annotations.Intent, []string, error) {
	result := map[string]string{}
	for k, v := range sub.wanted {
		result[k] = v
	}
	for _, k := range ch.Remove {
		delete(result, k)
	}
	for k, v := range ch.Set {
		result[k] = v
	}
	sub.share(s.Annotations, result)
	intent, err := s.Annotations.Parse(result)
	if err != nil {
		return intent, nil, err
	}
	selected, err := intent.Select(sub.names.regular, sub.names.init)
	return intent, selected, err
}

// markers adds the marker changes for the selected containers to an edit.
// Setting a marker is guarded by the live image (CTL-4), except where the
// HelmRelease has failed: what runs then is not what Git says, and the
// marker is not held back for it (CTL-17).
func (s *Server) markers(edit *gitops.Edit, sub *subject, selected []string, present bool) {
	for _, c := range selected {
		edit.Markers = append(edit.Markers, gitops.MarkerChange{
			Container: c, Policy: sub.policyName(c), Present: present,
		})
		if present && sub.src.ReleaseFailed == "" {
			if edit.LiveImages == nil {
				edit.LiveImages = map[string]string{}
			}
			edit.LiveImages[c] = sub.images[c]
		}
	}
}

func wasAutomated(cfg annotations.Config, wanted map[string]string) bool {
	in, err := cfg.Parse(wanted)
	return err == nil && in.Automated
}

func isLocked(cfg annotations.Config, wanted map[string]string) bool {
	in, err := cfg.Parse(wanted)
	return err == nil && in.Locked
}

func (s *Server) untrack(r *http.Request, u auth.User) (int, any, *apiError) {
	// DSC-21: what an earlier release put on Flux's own controllers can
	// still be taken out.
	sub, e := s.resolveFor(r, u, true)
	if e != nil {
		return 0, nil, e
	}
	edit := gitops.Edit{Untrack: true}
	for _, c := range append(append([]string{}, sub.names.regular...), sub.names.init...) {
		edit.Markers = append(edit.Markers, gitops.MarkerChange{
			Container: c, Policy: sub.policyName(c), Present: false,
		})
	}
	return s.run(r, u, one(sub, edit, "untrack "+sub.w.Label(), "untrack",
		func(w Workload) bool { return !w.Tracked && w.Invalid == "" }))
}

type lockRequest struct {
	Locked  *bool  `json:"locked"`
	Message string `json:"message"`
}

const maxLockMessage = 200

// setLock implements WEB-11.
func (s *Server) setLock(r *http.Request, u auth.User) (int, any, *apiError) {
	var req lockRequest
	if e := decode(r, &req); e != nil {
		return 0, nil, e
	}
	if req.Locked == nil {
		return 0, nil, fail(http.StatusBadRequest, "BadRequest", `"locked" is required`)
	}
	msg := strings.TrimSpace(req.Message)
	if len(msg) > maxLockMessage || strings.ContainsAny(msg, "\r\n") {
		return 0, nil, fail(http.StatusBadRequest, "BadRequest", "the lock message must be one line of at most %d characters", maxLockMessage)
	}
	sub, e := s.resolve(r, u)
	if e != nil {
		return 0, nil, e
	}
	ann := s.Annotations.RenderLock(*req.Locked, u.Username, msg)
	intent, selected, err := s.after(sub, ann)
	if err != nil {
		return 0, nil, fail(http.StatusBadRequest, "InvalidAnnotations", "%v", err)
	}
	edit := gitops.Edit{Annotations: &ann}
	if intent.Automated {
		s.markers(&edit, sub, selected, !*req.Locked)
	}
	verb := "unlock"
	if *req.Locked {
		verb = "lock"
	}
	want := *req.Locked
	ch := one(sub, edit, verb+" "+sub.w.Label(), verb,
		func(w Workload) bool { return w.Locked == want })
	if msg != "" && *req.Locked {
		ch.body = []string{"Reason: " + msg}
	}
	return s.run(r, u, ch)
}

type imageRequest struct {
	Container string `json:"container"`
	Tag       string `json:"tag"`
}

// tagChange validates a tag change for a workload (WEB-6, WEB-7).
func (s *Server) tagChange(ctx context.Context, sub *subject, container, tag string) (changeItem, string, *apiError) {
	name := sub.w.Namespace() + "/" + sub.w.Name()
	if !imageref.ValidTag(tag) {
		return changeItem{}, "", fail(http.StatusBadRequest, "InvalidTag", "%q is not a valid image tag", tag)
	}
	image, ok := sub.images[container]
	if !ok {
		return changeItem{}, "", fail(http.StatusBadRequest, "BadRequest", "%s has no %s %q", sub.w, sub.w.LineWord(), container)
	}
	if e := s.withinCap(ctx, sub, tag); e != nil {
		return changeItem{}, "", e
	}
	if isLocked(s.Annotations, sub.wanted) {
		return changeItem{}, "", fail(http.StatusConflict, "Locked", "%s is locked. Unlock it first.", name)
	}
	if wasAutomated(s.Annotations, sub.wanted) {
		return changeItem{}, "", fail(http.StatusConflict, "Automated",
			"%s is automated; automation would immediately replace the tag. Turn automation off first.", name)
	}
	item := changeItem{
		sub:  sub,
		edit: gitops.Edit{Tag: &gitops.TagChange{Container: container, Tag: tag}},
		done: func(w Workload) bool {
			for _, c := range w.Containers {
				if c.Name == container {
					return c.Tag == tag
				}
			}
			return true
		},
	}
	old := imageref.Parse(image).Tag
	if old == "" {
		old = "(untagged)"
	}
	if sub.w.Kind != flux.KindDeployment {
		name = sub.w.Kind + " " + name
	}
	return item, fmt.Sprintf("Tag: %s %s %s -> %s", name, container, old, tag), nil
}

// withinCap refuses a Flux version the operator that runs is not known to
// install: the FluxInstance would stop reconciling until its operator is
// upgraded (FLX-19, WEB-18).
func (s *Server) withinCap(ctx context.Context, sub *subject, tag string) *apiError {
	u, ok := sub.w.Object.(*unstructured.Unstructured)
	if !ok || sub.w.Kind != flux.KindInstance {
		return nil
	}
	want, err := semver.StrictNewVersion(strings.TrimPrefix(tag, "v"))
	if err != nil {
		return fail(http.StatusBadRequest, "InvalidTag", "%q is not a Flux version", tag)
	}
	known := ""
	var have imagev1.ImagePolicy
	if err := s.Reader.Get(ctx, types.NamespacedName{Namespace: sub.w.Namespace(), Name: sub.w.PolicyName(flux.LineFlux)}, &have); err == nil {
		known = have.Annotations[flux.Builder{Annotations: s.Annotations}.CapKey()]
	}
	limit, err := semver.StrictNewVersion(flux.InstanceCap(ctx, s.APIReader, u, known))
	if err != nil || !want.GreaterThan(limit) {
		return nil
	}
	return fail(http.StatusConflict, "OperatorTooOld",
		"Flux %s is newer than the Flux Operator that runs is known to install (up to %s). Upgrade the operator first.", want, limit)
}

func (s *Server) setImage(r *http.Request, u auth.User) (int, any, *apiError) {
	var req imageRequest
	if e := decode(r, &req); e != nil {
		return 0, nil, e
	}
	if !imageref.ValidTag(req.Tag) {
		return 0, nil, fail(http.StatusBadRequest, "InvalidTag", "%q is not a valid image tag", req.Tag)
	}
	sub, e := s.resolve(r, u)
	if e != nil {
		return 0, nil, e
	}
	item, line, e := s.tagChange(r.Context(), sub, req.Container, req.Tag)
	if e != nil {
		return 0, nil, e
	}
	return s.run(r, u, change{
		subject: fmt.Sprintf("update %s %s to %s", sub.w.Label(), req.Container, req.Tag),
		body:    []string{line}, action: "update", items: []changeItem{item},
	})
}

type releaseRequest struct {
	Updates []struct {
		// Kind is the kind of workload; a Deployment when empty (WEB-17).
		Kind      string `json:"kind"`
		Namespace string `json:"namespace"`
		Name      string `json:"name"`
		Container string `json:"container"`
		Tag       string `json:"tag"`
	} `json:"updates"`
}

const maxReleaseUpdates = 200

// release implements WEB-13: several tag changes, one commit per repository
// and branch.
func (s *Server) release(r *http.Request, u auth.User) (int, any, *apiError) {
	var req releaseRequest
	if e := decode(r, &req); e != nil {
		return 0, nil, e
	}
	if len(req.Updates) == 0 || len(req.Updates) > maxReleaseUpdates {
		return 0, nil, fail(http.StatusBadRequest, "BadRequest", `"updates" must list between 1 and %d updates`, maxReleaseUpdates)
	}
	ctx := r.Context()
	var order []gitops.RepoRef
	byRepo := map[gitops.RepoRef]*change{}
	seen := map[string]bool{}
	subs := map[types.NamespacedName]*subject{}
	for _, up := range req.Updates {
		kind, e := kindOf(up.Kind)
		if e != nil {
			return 0, nil, e
		}
		named := types.NamespacedName{Namespace: up.Namespace, Name: up.Name}
		key := types.NamespacedName{Namespace: up.Namespace, Name: flux.WorkloadID(kind, up.Name)}
		if id := key.String() + "/" + up.Container; seen[id] {
			return 0, nil, fail(http.StatusBadRequest, "BadRequest", "%s %s %s is listed twice", kind, named, up.Container)
		} else {
			seen[id] = true
		}
		sub, ok := subs[key]
		if !ok {
			if sub, e = s.lookup(ctx, u, kind, named); e != nil {
				return 0, nil, e
			}
			subs[key] = sub
		}
		item, line, e := s.tagChange(ctx, sub, up.Container, up.Tag)
		if e != nil {
			return 0, nil, e
		}
		repo := sub.src.RepoRef()
		ch, ok := byRepo[repo]
		if !ok {
			ch = &change{action: "update"}
			byRepo[repo] = ch
			order = append(order, repo)
		}
		// One workload may have several containers updated; its edits must
		// stay separate steps, but it is named once.
		ch.items = append(ch.items, item)
		ch.body = append(ch.body, line)
	}
	changes := make([]change, 0, len(order))
	for _, repo := range order {
		ch := *byRepo[repo]
		n := len(ch.items)
		ch.subject = fmt.Sprintf("update %d images", n)
		if n == 1 {
			ch.subject = "update 1 image"
		}
		changes = append(changes, ch)
	}
	return s.run(r, u, changes...)
}

// ErrServerClosed is returned by Serve after a clean shutdown.
var ErrServerClosed = http.ErrServerClosed

// Serve runs the server until ctx is done.
func (s *Server) Serve(ctx context.Context, addr string) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	go s.watchTrails(ctx)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
