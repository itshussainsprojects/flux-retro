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
	"sync"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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

	mu      sync.Mutex
	pending map[types.NamespacedName]pendingChange
	now     func() time.Time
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
	return securityHeaders(mux)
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

func (s *Server) inventory() *Inventory {
	return &Inventory{Reader: s.Reader, Annotations: s.Annotations, Watches: s.Watches, Status: s.Status}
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
		"prefix":       s.Annotations.Key(""),
	}, nil
}

func (s *Server) listWorkloads(r *http.Request, u auth.User) (int, any, *apiError) {
	ctx := r.Context()
	list, err := s.inventory().List(ctx, func(ns string) bool { return s.Authz.CanView(ctx, u, ns) })
	if err != nil {
		return 0, nil, fail(http.StatusInternalServerError, "Internal", "cannot list workloads: %v", err)
	}
	for i := range list {
		w := &list[i]
		w.CanWrite = s.Authz.CanWrite(ctx, u, w.Namespace, w.Name)
		w.Pending = s.pendingFor(*w)
	}
	if list == nil {
		list = []Workload{}
	}
	return http.StatusOK, map[string]any{"workloads": list, "generatedAt": s.clock()}, nil
}

// pendingFor returns the workload's pending change, dropping it once it is
// live or too old (WEB-9).
func (s *Server) pendingFor(w Workload) *Pending {
	key := types.NamespacedName{Namespace: w.Namespace, Name: w.Name}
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
	d      *appsv1.Deployment
	src    flux.Source
	target gitops.Target
	images map[string]string
	names  struct{ regular, init []string }
}

// resolve finds the workload and checks the caller may change it (WEB-7,
// AUTHZ-2). Workloads the caller cannot see are indistinguishable from ones
// that do not exist.
func (s *Server) resolve(r *http.Request, u auth.User) (*subject, *apiError) {
	ctx := r.Context()
	key := types.NamespacedName{Namespace: r.PathValue("namespace"), Name: r.PathValue("name")}
	notFound := fail(http.StatusNotFound, "NotFound", "no Deployment %s", key)

	if (s.Watches != nil && !s.Watches(key.Namespace)) || !s.Authz.CanView(ctx, u, key.Namespace) {
		return nil, notFound
	}
	var d appsv1.Deployment
	if err := s.Reader.Get(ctx, key, &d); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, notFound
		}
		return nil, fail(http.StatusInternalServerError, "Internal", "cannot read Deployment: %v", err)
	}
	if !s.Authz.CanWrite(ctx, u, key.Namespace, key.Name) {
		return nil, fail(http.StatusForbidden, "Forbidden", "you may not change Deployment %s (needs permission to patch it)", key)
	}
	src, err := flux.Discover(ctx, s.Reader, &d)
	if err != nil {
		return nil, fail(http.StatusInternalServerError, "Internal", "cannot trace the workload's source: %v", err)
	}
	if !src.Writable() {
		return nil, fail(http.StatusConflict, src.Reason, "%s", src.Message)
	}
	creds, err := flux.LoadCredentials(ctx, s.APIReader, src)
	if err != nil {
		return nil, fail(http.StatusInternalServerError, "GitError", "%v", err)
	}
	sub := &subject{
		d: &d, src: src, images: map[string]string{},
		target: gitops.Target{Repo: src.RepoRef(), Creds: creds, Source: src.Locate, Namespace: d.Namespace, Name: d.Name},
	}
	for _, c := range d.Spec.Template.Spec.Containers {
		sub.names.regular = append(sub.names.regular, c.Name)
		sub.images[c.Name] = c.Image
	}
	for _, c := range d.Spec.Template.Spec.InitContainers {
		sub.names.init = append(sub.names.init, c.Name)
		sub.images[c.Name] = c.Image
	}
	return sub, nil
}

// commit applies an edit as the user and maps the outcome to a response
// (WEB-8, WEB-9).
func (s *Server) commit(r *http.Request, u auth.User, sub *subject, edit gitops.Edit, subject, action string, done func(Workload) bool) (int, any, *apiError) {
	author := gitops.Identity{Name: u.Name, Email: u.Email}
	if author.Name == "" {
		author.Name = u.Username
	}
	if author.Email == "" {
		author.Email = u.Username
	}
	// A Git operation should finish even if the browser goes away, but not
	// hang forever.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), gitTimeout)
	defer cancel()

	out, err := s.Writer.Apply(ctx, sub.target, edit, gitops.Commit{
		Subject: subject,
		Body:    []string{fmt.Sprintf("Workload: Deployment %s/%s", sub.d.Namespace, sub.d.Name)},
		Author:  &author,
	})
	if err != nil {
		return 0, nil, fail(http.StatusBadGateway, "GitError", "%v", err)
	}
	if len(out.Problems) > 0 {
		e := fail(http.StatusUnprocessableEntity, out.Problems[0].Reason, "%s", out.Problems[0].Message)
		e.Reasons = out.Problems
		return 0, nil, e
	}
	body := map[string]any{"commit": out.Head, "changed": out.Changed}
	if !out.Changed {
		return http.StatusOK, body, nil
	}
	key := client.ObjectKeyFromObject(sub.d)
	s.setPending(key, action, out.Head, done)
	if err := flux.RequestReconcile(ctx, s.Client, sub.src.GitRepository); err != nil {
		s.Log.Info("could not request a GitRepository reconcile", "error", err.Error())
	}
	s.Log.Info("committed", "workload", key.String(), "action", action, "commit", out.Head, "user", u.Username)
	return http.StatusAccepted, body, nil
}

type automationRequest struct {
	Automated *bool   `json:"automated"`
	Policy    *string `json:"policy"`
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

	// Work out what the annotations will be, and refuse a result that the
	// controller would then reject.
	change := s.Annotations.Render(*req.Automated, req.Policy)
	result := map[string]string{}
	for k, v := range sub.d.Annotations {
		result[k] = v
	}
	for _, k := range change.Remove {
		delete(result, k)
	}
	for k, v := range change.Set {
		result[k] = v
	}
	intent, err := s.Annotations.Parse(result)
	var selected []string
	if err == nil {
		selected, err = intent.Select(sub.names.regular, sub.names.init)
	}
	if err != nil {
		return 0, nil, fail(http.StatusBadRequest, "InvalidAnnotations", "%v", err)
	}

	edit := gitops.Edit{Annotations: &change, LiveImages: map[string]string{}}
	for _, c := range selected {
		edit.Markers = append(edit.Markers, gitops.MarkerChange{
			Container: c, Policy: flux.ImagePolicyName(sub.d.Name, c), Present: *req.Automated,
		})
		if *req.Automated {
			edit.LiveImages[c] = sub.images[c]
		}
	}

	verb, action := "track", "track"
	if *req.Automated {
		verb, action = "automate", "automate"
	} else if intent.Tracked && wasAutomated(s.Annotations, sub.d) {
		verb, action = "stop automating", "deautomate"
	}
	want := *req.Automated
	return s.commit(r, u, sub, edit, fmt.Sprintf("%s %s/%s", verb, sub.d.Namespace, sub.d.Name), action,
		func(w Workload) bool { return w.Tracked && w.Automated == want })
}

func wasAutomated(cfg annotations.Config, d *appsv1.Deployment) bool {
	in, err := cfg.Parse(d.Annotations)
	return err == nil && in.Automated
}

func (s *Server) untrack(r *http.Request, u auth.User) (int, any, *apiError) {
	sub, e := s.resolve(r, u)
	if e != nil {
		return 0, nil, e
	}
	edit := gitops.Edit{Untrack: true}
	for _, c := range append(append([]string{}, sub.names.regular...), sub.names.init...) {
		edit.Markers = append(edit.Markers, gitops.MarkerChange{
			Container: c, Policy: flux.ImagePolicyName(sub.d.Name, c), Present: false,
		})
	}
	return s.commit(r, u, sub, edit, fmt.Sprintf("untrack %s/%s", sub.d.Namespace, sub.d.Name), "untrack",
		func(w Workload) bool { return !w.Tracked && w.Invalid == "" })
}

type imageRequest struct {
	Container string `json:"container"`
	Tag       string `json:"tag"`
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
	if _, ok := sub.images[req.Container]; !ok {
		return 0, nil, fail(http.StatusBadRequest, "BadRequest", "Deployment %s/%s has no container %q", sub.d.Namespace, sub.d.Name, req.Container)
	}
	if wasAutomated(s.Annotations, sub.d) {
		// WEB-6
		return 0, nil, fail(http.StatusConflict, "Automated",
			"%s/%s is automated; automation would immediately replace the tag. Turn automation off first.", sub.d.Namespace, sub.d.Name)
	}
	edit := gitops.Edit{Tag: &gitops.TagChange{Container: req.Container, Tag: req.Tag}}
	return s.commit(r, u, sub, edit,
		fmt.Sprintf("update %s/%s %s to %s", sub.d.Namespace, sub.d.Name, req.Container, req.Tag), "update",
		func(w Workload) bool {
			for _, c := range w.Containers {
				if c.Name == req.Container {
					return c.Tag == req.Tag
				}
			}
			return true
		})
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
