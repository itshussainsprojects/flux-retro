package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	kustomizev1 "github.com/fluxcd/kustomize-controller/api/v1"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
)

// Setup step states (WEB-15).
const (
	StepDone    = "done"
	StepTodo    = "todo"
	StepBlocked = "blocked"
)

const (
	imageControllers = "image-reflector-controller,image-automation-controller"
	pushOKTTL        = 5 * time.Minute
	pushFailTTL      = 20 * time.Second
	pushTimeout      = 10 * time.Second
)

// FluxInstance is a flux-operator FluxInstance, as far as setup cares.
type FluxInstance struct {
	Namespace  string
	Name       string
	Components []string // spec.components; empty means the operator's default
}

// Setup is the answer of GET /api/v1/setup.
type Setup struct {
	Ready             bool        `json:"ready"`
	Next              string      `json:"next,omitempty"` // first step that is not done
	ControllerRunning bool        `json:"controllerRunning"`
	Distribution      string      `json:"distribution"` // flux-operator, bootstrap, install or none
	Steps             []SetupStep `json:"steps"`
}

// SetupStep is one thing that has to be true before flux-retro is useful.
type SetupStep struct {
	ID      string        `json:"id"`
	Title   string        `json:"title"`
	State   string        `json:"state"`
	Detail  string        `json:"detail"`
	Waiting string        `json:"waiting,omitempty"` // what the page is waiting to see
	Fixes   []Fix         `json:"fixes,omitempty"`
	Sources []SourceCheck `json:"sources,omitempty"`
}

// Fix is one way to complete a step. Several fixes are alternatives.
type Fix struct {
	Label string `json:"label"`
	Intro string `json:"intro,omitempty"`
	// Kind says how Text is to be shown: "command", "yaml", "key" or "" for
	// no text.
	Kind  string `json:"kind,omitempty"`
	Text  string `json:"text,omitempty"`
	Outro string `json:"outro,omitempty"`
}

// SourceCheck is whether flux-retro can push what one GitRepository deploys:
// a verdict on credentials, not on the branch (WEB-23).
type SourceCheck struct {
	// GitRepository is the one workloads are applied from.
	GitRepository string `json:"gitRepository"`
	// PushWith is the GitRepository pushed with, when it is another one
	// (DSC-15), and Secret the secret that holds its credentials; an empty
	// Secret means there are none.
	PushWith string `json:"pushWith,omitempty"`
	Secret   string `json:"secret,omitempty"`
	URL      string `json:"url"`
	Branch   string `json:"branch"`
	// State is ok, no-credentials, no-access, denied, refused or error.
	// No-access is a secret flux-retro could not read, so the Git host was
	// never asked. Refused is a push the host turned down for a rule on the
	// branch; the credentials themselves are in order.
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	Fixes   []Fix  `json:"fixes,omitempty"`
}

// refusedPush returns the refusal remembered for a branch (GIT-21). The
// record is the Git writer's, which the controller shares, so a commit the
// controller made counts as one made here.
func (s *Server) refusedPush(ref gitops.RepoRef) (gitops.Refusal, bool) {
	if s.Writer == nil || s.Writer.Repos == nil {
		return gitops.Refusal{}, false
	}
	return s.Writer.Repos.Refused(ref)
}

type cachedPush struct {
	at    time.Time
	check gitops.PushCheck
}

// pushKey names what a push check is about: a repository and branch, and the
// secret holding the credentials that are pushed with. Two GitRepositories
// of one repository with different keys are judged apart (WEB-26).
type pushKey struct {
	repo   gitops.RepoRef
	secret types.NamespacedName // zero when there are no credentials
}

func keyOf(src flux.Source) pushKey {
	k := pushKey{repo: src.RepoRef()}
	if src.SecretName != "" {
		k.secret = types.NamespacedName{Namespace: src.Pusher().Namespace, Name: src.SecretName}
	}
	return k
}

// The verdicts on a source's credentials (WEB-23). Refused is not among
// them: it is about a branch, and is kept apart.
const (
	PushOK            = "ok"
	PushNoCredentials = "no-credentials"
	PushNoAccess      = "no-access"
	PushDenied        = "denied"
	PushError         = "error"
)

// PushVerdict is what the last check of a source's credentials found
// (WEB-26).
type PushVerdict struct {
	State     string    `json:"state"`
	Message   string    `json:"message,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

// pushState puts the outcome of a push check into one word. secretErr is the
// failure to read the secret, in which case the Git host was never asked.
func pushState(src flux.Source, check gitops.PushCheck, secretErr error) string {
	switch {
	case secretErr != nil:
		return PushNoAccess
	case check.OK:
		return PushOK
	case check.Denied && src.SecretName == "":
		return PushNoCredentials
	case check.Denied:
		return PushDenied
	}
	return PushError
}

// pushCheck asks whether a source's credentials may push, remembering the
// answer for a while: long when it is yes, briefly when it is no so that a
// fix is noticed quickly. What it finds is kept as the source's verdict.
func (s *Server) pushCheck(ctx context.Context, src flux.Source) (gitops.PushCheck, gitops.Credentials, error) {
	key := keyOf(src)
	// remember keeps the verdict for the list of workloads (WEB-26).
	remember := func(check gitops.PushCheck, secretErr error, at time.Time) {
		v := PushVerdict{State: pushState(src, check, secretErr), CheckedAt: at}
		if v.State != PushOK {
			v.Message = check.Message
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.verdicts == nil {
			s.verdicts = map[pushKey]PushVerdict{}
		}
		s.verdicts[key] = v
	}
	if s.ReadOnly {
		// WEB-29: no verdict is kept, because nothing was checked.
		return gitops.PushCheck{Message: errReadOnly.Error()}, gitops.Credentials{}, errReadOnly
	}
	creds, err := s.credentials(ctx, src)
	if err != nil {
		// Nothing was asked of the Git host: the secret itself is out of reach.
		check := gitops.PushCheck{Message: err.Error()}
		remember(check, err, s.clock())
		return check, creds, err
	}
	s.mu.Lock()
	c, ok := s.pushes[key]
	s.mu.Unlock()
	if ok {
		ttl := pushFailTTL
		if c.check.OK {
			ttl = pushOKTTL
		}
		if s.clock().Sub(c.at) < ttl {
			// The secret can be read again, if it could not be meanwhile.
			remember(c.check, nil, c.at)
			return c.check, creds, nil
		}
	}
	probe := s.CanPush
	if probe == nil {
		probe = gitops.CanPush
	}
	cctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()
	check := probe(cctx, src.URL, creds)
	now := s.clock()
	s.mu.Lock()
	if s.pushes == nil {
		s.pushes = map[pushKey]cachedPush{}
	}
	s.pushes[key] = cachedPush{at: now, check: check}
	s.mu.Unlock()
	remember(check, nil, now)
	return check, creds, nil
}

// pushVerdicts gives every workload with a writable source the verdict of
// the last check of its credentials (WEB-26). The Git host is asked only
// about credentials that were never checked.
func (s *Server) pushVerdicts(ctx context.Context, list []Workload) {
	for i := range list {
		src := &list[i].Source
		if !src.Writable {
			continue
		}
		key := keyOf(src.src)
		s.mu.Lock()
		v, ok := s.verdicts[key]
		s.mu.Unlock()
		if !ok {
			s.pushCheck(ctx, src.src)
			s.mu.Lock()
			v, ok = s.verdicts[key]
			s.mu.Unlock()
		}
		if ok {
			src.Push = &v
		}
	}
}

// cannotPush refuses a write whose commit the Git host would not take from
// these credentials (WEB-26). A check that did not reach the repository
// refuses nothing: the write itself will tell.
func cannotPush(src flux.Source, check gitops.PushCheck, secretErr error) *apiError {
	secret := src.Pusher().Namespace + "/" + src.SecretName
	var why string
	switch pushState(src, check, secretErr) {
	case PushNoCredentials:
		why = fmt.Sprintf("GitRepository %s has no credentials", src.Pusher())
	case PushNoAccess:
		why = fmt.Sprintf("GitRepository %s keeps its credentials in secret %s, which flux-retro could not read", src.Pusher(), secret)
	case PushDenied:
		why = fmt.Sprintf("the credentials of GitRepository %s (secret %s) may read the repository and may not push to it", src.Pusher(), secret)
	default:
		return nil
	}
	return fail(http.StatusConflict, "CannotPush", "A commit to %s (branch %s) cannot be pushed: %s. Setup says how to put that right.",
		gitops.Redact(src.URL), src.Branch, why)
}

// setup implements WEB-15.
func (s *Server) setup(r *http.Request, u auth.User) (int, any, *apiError) {
	ctx := r.Context()
	apis := s.apis(ctx)
	out := Setup{ControllerRunning: s.controllerRunning(), Distribution: "none"}

	var instances []FluxInstance
	if apis.Operator && s.FluxInstances != nil {
		instances = s.FluxInstances(ctx)
	}
	var bootstrap *bootstrapInfo
	if apis.Flux {
		bootstrap = s.bootstrapInfo(ctx)
	}
	switch {
	case apis.Operator:
		out.Distribution = "flux-operator"
	case bootstrap != nil:
		out.Distribution = "bootstrap"
	case apis.Flux:
		out.Distribution = "install"
	}

	list, err := s.visible(ctx, u)
	if err != nil {
		return 0, nil, fail(http.StatusInternalServerError, "Internal", "cannot list workloads: %v", err)
	}

	out.Steps = []SetupStep{
		s.stepFlux(apis, out.Distribution),
		s.stepImages(ctx, apis, out, instances, bootstrap),
		s.stepGit(ctx, apis, list),
		s.stepWorkload(apis, list),
	}
	if len(list) == 0 && s.authMode() == "oidc" {
		// UI-33: an empty page may be a binding that names a group another
		// way than the issuer writes it. Say whom Kubernetes was asked about.
		for i := range out.Steps {
			if st := &out.Steps[i]; st.ID == "git-write" && st.State != StepDone && len(st.Sources) == 0 {
				st.Fixes = append(st.Fixes, askedAbout(u))
			}
		}
	}
	blocked := false
	out.Ready = true
	for i := range out.Steps {
		st := &out.Steps[i]
		if st.State == StepDone {
			continue
		}
		out.Ready = false
		st.Title = todoTitles[st.ID]
		if blocked {
			st.State = StepBlocked
			st.Fixes, st.Waiting = nil, ""
			// A step that is not reached yet says what it is for, not how
			// far along things are: the step before it is not done.
			if d, ok := blockedDetails[st.ID]; ok {
				st.Detail = d
			}
			for j := range st.Sources {
				st.Sources[j].Fixes = nil
			}
			continue
		}
		out.Next = st.ID
		blocked = true
	}
	return http.StatusOK, out, nil
}

// blockedDetails replace a step's explanation while an earlier step is open.
var blockedDetails = map[string]string{
	"first-workload": aboutTracking,
}

const aboutTracking = "Tracking a workload makes Flux scan its image for new tags; automating it lets Flux commit them."

// todoTitles name the steps that are still to do. A step's own Title says
// what is true once it is done.
var todoTitles = map[string]string{
	"flux":              "Install Flux",
	"image-controllers": "Install Flux's image controllers",
	"git-write":         "Give Flux's Git credentials write access",
	"first-workload":    "Track your first workload",
}

func (s *Server) stepFlux(apis APIs, distribution string) SetupStep {
	st := SetupStep{ID: "flux", Title: "Flux is installed", State: StepDone}
	if apis.Flux {
		how := map[string]string{
			"flux-operator": "It is managed by the Flux Operator.",
			"bootstrap":     "It was installed with flux bootstrap.",
			"install":       "",
		}[distribution]
		st.Detail = strings.TrimSpace("This cluster serves Flux's Kustomization and GitRepository APIs. " + how)
		return st
	}
	st.State = StepTodo
	st.Detail = "flux-retro adds image automation to a cluster that Flux already manages. This cluster does not serve Flux's Kustomization and GitRepository APIs yet."
	st.Waiting = "Waiting for Flux to appear…"
	st.Fixes = []Fix{
		{
			Label: "flux bootstrap",
			Intro: "Install Flux and point it at the repository that will hold your manifests. The two extra components and the read-write key are what flux-retro needs later.",
			Kind:  "command",
			Text: "flux bootstrap github \\\n  --owner=<owner> --repository=<repository> --branch=main --path=clusters/my-cluster \\\n" +
				"  --components-extra=" + imageControllers + " \\\n  --read-write-key",
			Outro: "Use `flux bootstrap gitlab` or `flux bootstrap git` for other hosts.",
		},
		{
			Label: "Flux Operator",
			Intro: "Install the operator, then describe Flux with a FluxInstance that includes the image controllers.",
			Kind:  "command",
			Text:  "helm install flux-operator oci://ghcr.io/controlplaneio-fluxcd/charts/flux-operator \\\n  --namespace flux-system --create-namespace",
			Outro: "Then apply a FluxInstance whose spec.components lists image-reflector-controller and image-automation-controller.",
		},
	}
	return st
}

func withImageControllers(components []string) []string {
	if len(components) == 0 {
		components = []string{"source-controller", "kustomize-controller", "helm-controller", "notification-controller"}
	}
	out := append([]string{}, components...)
	for _, c := range []string{"image-reflector-controller", "image-automation-controller"} {
		found := false
		for _, have := range out {
			found = found || have == c
		}
		if !found {
			out = append(out, c)
		}
	}
	return out
}

func (s *Server) stepImages(ctx context.Context, apis APIs, setup Setup, instances []FluxInstance, bootstrap *bootstrapInfo) SetupStep {
	st := SetupStep{ID: "image-controllers", Title: "Flux's image controllers are installed", State: StepTodo}
	if !apis.Flux {
		st.Detail = "image-reflector-controller scans registries for new tags and image-automation-controller commits them to Git. flux-retro drives both."
		return st
	}
	if apis.Images {
		missing := s.unavailable(ctx, "image-reflector-controller", "image-automation-controller")
		switch {
		case len(missing) > 0:
			st.Detail = "The image APIs are served, but " + strings.Join(missing, " and ") + " " + plural(len(missing), "is", "are") + " not available yet."
			st.Waiting = "Waiting for the controllers to become available…"
		case !setup.ControllerRunning:
			st.Detail = "The image controllers are installed. flux-retro is restarting to start its own controller."
			st.Waiting = "Waiting for flux-retro to restart…"
		default:
			st.State = StepDone
			st.Detail = "image-reflector-controller and image-automation-controller are running."
		}
		return st
	}

	if apis.ImagesOld {
		st.Detail = "The image controllers are installed, but only at an older API version. flux-retro needs image.toolkit.fluxcd.io/v1, which arrived with Flux 2.7. Upgrade Flux."
		st.Waiting = "Waiting for image.toolkit.fluxcd.io/v1…"
		return st
	}
	st.Detail = "Flux is here, but without its two optional image controllers: image-reflector-controller, which scans registries for new tags, and image-automation-controller, which commits them to Git. flux-retro drives both, so nothing can be automated until they are installed."
	st.Waiting = "Waiting for the image controllers to appear…"

	operator := Fix{
		Label: "Flux Operator",
		Intro: "Add the two controllers to the components of your FluxInstance. If the FluxInstance is kept in Git, make the change there.",
		Kind:  "yaml",
		Text:  "spec:\n  components:\n    - " + strings.Join(withImageControllers(nil), "\n    - "),
	}
	if len(instances) > 0 {
		in := instances[0]
		patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"components": withImageControllers(in.Components)}})
		operator.Intro = fmt.Sprintf("Flux here is managed by the FluxInstance %s/%s. Add the two controllers to its components. If the FluxInstance is kept in Git, make the same change there instead, or the operator's source will undo it.", in.Namespace, in.Name)
		operator.Kind = "command"
		operator.Text = fmt.Sprintf("kubectl -n %s patch fluxinstance %s --type=merge \\\n  -p '%s'", in.Namespace, in.Name, patch)
	}
	boot := Fix{
		Label: "flux bootstrap",
		Intro: "Run your bootstrap command again with two more flags. Bootstrap is idempotent: it upgrades Flux in place. --read-write-key also gives Flux's deploy key the write access the next step asks for.",
		Kind:  "command",
		Text:  "flux bootstrap github --owner=<owner> --repository=<repository> --branch=main --path=<path> \\\n  --components-extra=" + imageControllers + " \\\n  --read-write-key",
	}
	if bootstrap != nil {
		boot.Text = bootstrap.command()
		boot.Outro = "The command is reconstructed from the flux-system GitRepository and Kustomization. Check it against the one you ran, and add --personal or --token-auth if you used them."
	}
	install := Fix{
		Label: "flux install",
		Intro: "For a cluster where Flux was installed with flux install. Running it again adds the controllers and leaves the rest as it is.",
		Kind:  "command",
		Text:  "flux install --components-extra=" + imageControllers,
	}
	switch setup.Distribution {
	case "flux-operator":
		st.Fixes = []Fix{operator, boot, install}
	case "bootstrap":
		st.Fixes = []Fix{boot, operator, install}
	default:
		st.Fixes = []Fix{install, boot, operator}
	}
	return st
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// unavailable returns which of the named Deployments have no available
// replica anywhere in the cluster.
func (s *Server) unavailable(ctx context.Context, names ...string) []string {
	var deps appsv1.DeploymentList
	if err := s.Reader.List(ctx, &deps); err != nil {
		return nil // cannot tell; do not invent a problem
	}
	available := map[string]bool{}
	for i := range deps.Items {
		if deps.Items[i].Status.AvailableReplicas > 0 {
			available[deps.Items[i].Name] = true
		}
	}
	var missing []string
	for _, n := range names {
		if !available[n] {
			missing = append(missing, n)
		}
	}
	return missing
}

// bootstrapInfo is what `flux bootstrap` left behind.
type bootstrapInfo struct {
	URL, Branch, Path string
}

func (s *Server) bootstrapInfo(ctx context.Context) *bootstrapInfo {
	key := types.NamespacedName{Namespace: "flux-system", Name: "flux-system"}
	var ks kustomizev1.Kustomization
	if err := s.Reader.Get(ctx, key, &ks); err != nil {
		return nil
	}
	info := &bootstrapInfo{Path: ks.Spec.Path, Branch: "main"}
	var gr sourcev1.GitRepository
	if err := s.Reader.Get(ctx, key, &gr); err == nil {
		info.URL = gr.Spec.URL
		if branch, _ := flux.TrackedBranch(gr.Spec.Reference); branch != "" && gr.Spec.Reference != nil {
			info.Branch = branch
		}
	}
	return info
}

// repoPath splits a repository URL into host and path without ".git".
func repoPath(raw string) (host, path string) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", ""
	}
	return u.Hostname(), strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")
}

func (b bootstrapInfo) command() string {
	host, path := repoPath(b.URL)
	owner, repo, _ := strings.Cut(path, "/")
	tail := fmt.Sprintf(" --branch=%s --path=%s \\\n  --components-extra=%s \\\n  --read-write-key", b.Branch, strings.TrimPrefix(b.Path, "./"), imageControllers)
	switch {
	case host == "github.com" && repo != "" && !strings.Contains(repo, "/"):
		return fmt.Sprintf("flux bootstrap github --owner=%s --repository=%s", owner, repo) + tail
	case host == "gitlab.com" && repo != "":
		i := strings.LastIndex(path, "/")
		return fmt.Sprintf("flux bootstrap gitlab --owner=%s --repository=%s", path[:i], path[i+1:]) + tail
	case b.URL != "":
		return fmt.Sprintf("flux bootstrap git --url=%s", gitops.Redact(b.URL)) + tail
	}
	return "flux bootstrap github --owner=<owner> --repository=<repository>" + tail
}

func (s *Server) stepGit(ctx context.Context, apis APIs, list []Workload) SetupStep {
	st := SetupStep{ID: "git-write", Title: "Flux's Git credentials can push", State: StepTodo}
	why := "Automating a workload is a commit: flux-retro and image-automation-controller both push to the branch Flux deploys from, using the credentials of the GitRepository."
	if s.ReadOnly {
		// WEB-29: not a step of this instance, and not one to wait for.
		st.Title, st.State = "Git credentials are not checked here", StepDone
		st.Detail = "This instance is read-only: it reads no Git credentials and asks the Git host nothing. Whether commits can be pushed is checked by the instance that makes them."
		return st
	}
	if !apis.Flux {
		st.Detail = why
		return st
	}
	seen := map[pushKey]bool{}
	var sources []flux.Source
	for _, w := range list {
		if key := keyOf(w.Source.src); w.Source.Writable && !seen[key] {
			seen[key] = true
			sources = append(sources, w.Source.src)
		}
	}
	if len(sources) == 0 {
		st.Detail, st.Fixes = nothingToPush(list)
		st.Detail = why + " " + st.Detail
		st.Waiting = "Waiting for a workload flux-retro can manage…"
		return st
	}
	sort.Slice(sources, func(i, j int) bool { return sources[i].GitRepository.String() < sources[j].GitRepository.String() })

	bad, turnedDown := 0, 0
	for _, src := range sources {
		check, creds, secretErr := s.pushCheck(ctx, src)
		sc := SourceCheck{GitRepository: src.GitRepository.String(), URL: gitops.Redact(src.URL), Branch: src.Branch, State: "ok"}
		if src.PushRepository.Name != "" {
			sc.PushWith = src.PushRepository.String()
		}
		if src.SecretName != "" {
			sc.Secret = src.Pusher().Namespace + "/" + src.SecretName
		}
		refused, wasRefused := s.refusedPush(src.RepoRef())
		switch {
		case secretErr != nil:
			bad++
			sc.State, sc.Message = PushNoAccess, check.Message
			sc.Fixes = secretFixes(src, secretErr)
		case !check.OK:
			bad++
			sc.State, sc.Message = pushState(src, check, nil), check.Message
			sc.Fixes = pushFixes(src, creds, check)
		case wasRefused:
			// Not counted against the step: only a push can tell whether
			// the rule is still there, and the step must not wait for one.
			sc.State = "refused"
			turnedDown++
			sc.Message = fmt.Sprintf("The credentials are in order, but the last commit to branch %s, at %s, was refused by the Git host: %s",
				src.Branch, refused.At.UTC().Format("15:04 UTC"), refused.Reason)
			sc.Fixes = []Fix{ruleFix(src)}
		}
		st.Sources = append(st.Sources, sc)
	}
	if bad == 0 {
		st.State = StepDone
		st.Detail = fmt.Sprintf("flux-retro can push to %s.", count(len(sources), "repository", "repositories"))
		if len(sources) == 1 {
			st.Detail = "flux-retro can push to the repository Flux deploys from."
		}
		if turnedDown > 0 {
			st.Detail = "The credentials can push, but a rule on a branch turned the last commit down. Until that rule is gone, changes to what that branch deploys will be refused."
		}
		return st
	}
	st.Detail = why + " " + fmt.Sprintf("%s cannot be pushed to. Flux only needs to read, so the GitRepository it reads with often has no credentials, or a key that may only read.", count(bad, "repository", "repositories"))
	st.Waiting = "Checking again every few seconds…"
	return st
}

// pushURL is the repository's address for a deploy key: an HTTPS address of
// a host is given in its SSH form, anything else as it is.
func pushURL(raw string) string {
	u, err := url.Parse(raw)
	switch {
	case err != nil:
		return gitops.Redact(raw)
	case (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "":
		return "ssh://git@" + u.Hostname() + "/" + strings.Trim(u.Path, "/")
	}
	if u.User != nil {
		u.User = url.User(u.User.Username()) // the user of an SSH address is no secret
	}
	return u.String()
}

// secretFixes say what to do about a secret flux-retro could not read
// (WEB-23, DEP-3): the narrowest grant first.
func secretFixes(src flux.Source, err error) []Fix {
	ns := src.Pusher().Namespace
	if !apierrors.IsForbidden(err) {
		return []Fix{{
			Label: "The secret",
			Intro: fmt.Sprintf("GitRepository %s names secret %s/%s for its credentials, and it could not be read: %v. The Git host was not asked anything.", src.Pusher(), ns, src.SecretName, err),
		}}
	}
	return []Fix{{
		Label: "Let flux-retro read this secret",
		Intro: fmt.Sprintf("GitRepository %s keeps its credentials in secret %s/%s, and flux-retro may not read it. It reads Git credentials with a Role in each namespace its install names, and nowhere else. Name the secret in the chart's values and upgrade:", src.Pusher(), ns, src.SecretName),
		Kind:  "yaml",
		Text:  "gitSecrets:\n  - " + ns + "/" + src.SecretName,
		Outro: fmt.Sprintf("Keep the entries that are listed already. flux-retro can then read this secret and no other in %s.", ns),
	}, {
		Label: "Or every secret in the namespace",
		Intro: fmt.Sprintf("Listing the namespace does for every GitRepository whose credentials are kept in %s:", ns),
		Kind:  "yaml",
		Text:  "gitSecretNamespaces:\n  - " + ns,
		Outro: fmt.Sprintf("That Role lets flux-retro read any secret in %s whose name it knows, so list a namespace only if that is acceptable for everything kept there.", ns),
	}}
}

// ruleFix says what to do about a branch that refuses commits (WEB-23).
func ruleFix(src flux.Source) Fix {
	host, path := repoPath(src.URL)
	fix := Fix{
		Label: "Branch rule",
		Intro: fmt.Sprintf("A rule on branch %s stands in the way, such as one that requires pull requests. Image automation commits straight to the branch Flux deploys from: that is how an update goes out without anyone merging it. Remove that rule for this branch, or exempt the key that pushes from it, and try the change again; this note goes away with the next commit that gets through.", src.Branch),
	}
	switch host {
	case "github.com":
		fix.Outro = fmt.Sprintf("On GitHub the rule is a ruleset (https://github.com/%s/settings/rules) or a branch protection rule (https://github.com/%s/settings/branches). A ruleset can also let deploy keys bypass it.", path, path)
	case "gitlab.com":
		fix.Outro = fmt.Sprintf("On GitLab: https://gitlab.com/%s/-/settings/repository → Protected branches → who is allowed to push.", path)
	}
	return fix
}

// askedAbout names the user and groups that each SubjectAccessReview is for,
// and gives the command that asks Kubernetes the same question (UI-33).
func askedAbout(u auth.User) Fix {
	groups := "in no group"
	if len(u.Groups) > 0 {
		groups = "in the groups " + strings.Join(u.Groups, ", ")
	}
	cmd := "kubectl auth can-i list deployments.apps --namespace=<namespace> --as=" + shellWord(u.Username)
	for _, g := range u.Groups {
		cmd += " --as-group=" + shellWord(g)
	}
	return Fix{
		Label: "Who Kubernetes was asked about",
		Intro: fmt.Sprintf("You are signed in as %s, %s, as your identity provider sent them. A namespace's Deployments, StatefulSets, DaemonSets and CronJobs are shown to you where that user or one of those groups may list them, each kind asked for itself, and none may. A RoleBinding has to name a group exactly as it is written here: a provider may write a group's name otherwise than it shows it to people, with underscores for hyphens, say. To ask Kubernetes the same question, with a namespace you expected to see:", u.Username, groups),
		Kind:  "command",
		Text:  cmd,
		Outro: "\"no\" means that no binding names this user or one of these groups. Add one, or change the one that names the group another way; the page follows within 30 seconds. For the other kinds ask the same of statefulsets.apps, daemonsets.apps or cronjobs.batch.",
	}
}

// shellWord quotes s for a POSIX shell when it is not a plain word.
func shellWord(s string) string {
	plain := s != "" && strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("@%+=:,./_-", r))
	}) < 0
	if plain {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// nothingToPush explains why no repository can be checked: there is no
// workload whose manifest flux-retro could change. It says what is there
// instead, so that the page is not a dead end on a cluster whose workloads
// all come from somewhere else.
func nothingToPush(list []Workload) (detail string, fixes []Fix) {
	manageable := Fix{
		Label: "Add a workload flux-retro can manage",
		Intro: "flux-retro changes Deployments, StatefulSets, DaemonSets and CronJobs that a Flux Kustomization applies from a branch of a GitRepository: from plain manifests, or through a HelmRelease whose values name the image. Keep one that way, for instance under a path one of your Kustomizations already applies, and this step goes on to check that repository's credentials.",
	}
	if len(list) == 0 {
		return "No workload is visible to you yet, so there is nothing to check.", []Fix{manageable}
	}
	var helm, unmanaged, boot, other int
	for _, w := range list {
		switch w.Source.Reason {
		case flux.ReasonHelmManaged:
			helm++
		case flux.ReasonUnmanaged:
			unmanaged++
		case flux.ReasonFluxBootstrap:
			boot++
		default:
			other++
		}
	}
	var why []string
	if helm > 0 {
		why = append(why, count(helm, "is", "are")+" rendered by a Helm release that is not a HelmRelease on this cluster")
	}
	if unmanaged > 0 {
		why = append(why, count(unmanaged, "is", "are")+" not applied by a Flux Kustomization")
	}
	if boot > 0 {
		// DSC-21: their repository may well take a push; they are not
		// changed one at a time.
		why = append(why, count(boot, "is a controller of Flux", "are controllers of Flux")+", which flux bootstrap upgrades")
	}
	if other > 0 {
		why = append(why, count(other, "comes", "come")+" from a source that cannot be pushed to")
	}
	detail = fmt.Sprintf("flux-retro sees %s here and can change none of them: %s. So there is no repository to check.",
		count(len(list), "workload", "workloads"), joinAnd(why))
	fixes = []Fix{manageable}
	if helm > 0 {
		fixes = append(fixes, Fix{
			Label: "Workloads from a Helm release",
			Intro: "flux-retro changes a chart's image tag in the values of its HelmRelease, and for that the HelmRelease has to be on this cluster, applied by a Flux Kustomization from Git. These workloads carry helm-controller's labels, but the HelmRelease they name is not here. They stay on the Deploy page, read-only.",
		})
	}
	return detail, fixes
}

// joinAnd renders a list as prose: "a", "a and b", "a, b and c".
func joinAnd(parts []string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// pushFixes explains how to give a source's credentials write access.
func pushFixes(src flux.Source, creds gitops.Credentials, check gitops.PushCheck) []Fix {
	host, path := repoPath(src.URL)
	secret := "(none)"
	if src.SecretName != "" {
		secret = src.GitRepository.Namespace + "/" + src.SecretName
	}
	scheme := ""
	if u, err := url.Parse(src.URL); err == nil {
		scheme = u.Scheme
	}
	switch {
	case !check.Denied:
		return []Fix{{Label: "What went wrong", Intro: "The repository could not be reached to check. This is not about permissions: " + check.Message}}
	case src.SecretName == "":
		ns := src.GitRepository.Namespace
		return []Fix{
			{
				Label: "A GitRepository to push with",
				Intro: fmt.Sprintf("GitRepository %s reads %s/%s without credentials, which is all Flux needs, and no other GitRepository in namespace %s follows branch %s of that repository with credentials. Keep one beside it for pushing, the way Flux's image automation is usually set up: the same repository and branch, and a secretRef to a deploy key or token that may write. flux-retro and the ImageUpdateAutomation push with it, and Flux goes on reading as it does.",
					src.GitRepository, host, path, ns, src.Branch),
				Kind: "yaml",
				Text: fmt.Sprintf("apiVersion: source.toolkit.fluxcd.io/v1\nkind: GitRepository\nmetadata:\n  name: %s-push\n  namespace: %s\nspec:\n  interval: 1h\n  url: %s\n  ref:\n    branch: %s\n  secretRef:\n    name: %s-push-auth",
					src.GitRepository.Name, ns, pushURL(src.URL), src.Branch, src.GitRepository.Name),
				Outro: "The secret is yours to create: `flux create secret git` makes one with a new deploy key and prints the public key to register with write access.",
			},
			{
				Label: "Or give this one credentials",
				Intro: fmt.Sprintf("GitRepository %s has no spec.secretRef. Reference a secret holding a deploy key or token that may write, and Flux reads and flux-retro pushes with the same credentials.", src.GitRepository),
			},
		}
	case scheme == "ssh":
		fix := Fix{
			Label: "Deploy key",
			Intro: fmt.Sprintf("Secret %s holds an SSH key that may read %s/%s but not write to it. Register its public key with write access:", secret, host, path),
			Kind:  "key",
			Text:  creds.AuthorizedKey(),
		}
		switch host {
		case "github.com":
			fix.Outro = fmt.Sprintf("On GitHub: https://github.com/%s/settings/keys → delete the existing read-only key → Add deploy key → paste → tick “Allow write access”. GitHub cannot change an existing key's access.", path)
		case "gitlab.com":
			fix.Outro = fmt.Sprintf("On GitLab: https://gitlab.com/%s/-/settings/repository → Deploy keys → edit the key → tick “Grant write permissions to this key”.", path)
		default:
			fix.Outro = "Give this key write (push) access in your Git host's deploy key settings."
		}
		if fix.Text == "" {
			fix.Kind = ""
			fix.Intro = fmt.Sprintf("Secret %s holds an SSH key that may read %s/%s but not write to it. Give that key write access in your Git host's deploy key settings.", secret, host, path)
		}
		boot := Fix{
			Label: "flux bootstrap",
			Intro: "If this is the repository Flux was bootstrapped from, re-running bootstrap with --read-write-key replaces the deploy key with one that may write.",
			Kind:  "command",
			Text:  "flux bootstrap … --read-write-key",
		}
		return []Fix{fix, boot}
	default:
		return []Fix{{
			Label: "Access token",
			Intro: fmt.Sprintf("Secret %s holds credentials that may read %s/%s but not push to it. Replace the password or token in that secret with one that may write.", secret, host, path),
			Outro: "On GitHub a fine-grained token needs “Contents: Read and write” on the repository; a classic token needs the repo scope.",
		}}
	}
}

func (s *Server) stepWorkload(apis APIs, list []Workload) SetupStep {
	st := SetupStep{ID: "first-workload", Title: "A workload is tracked", State: StepTodo}
	if !apis.Complete() {
		st.Detail = aboutTracking
		return st
	}
	tracked, automated, writable := 0, 0, 0
	for _, w := range list {
		if w.Tracked {
			tracked++
		}
		if w.Automated {
			automated++
		}
		if w.Source.Writable {
			writable++
		}
	}
	if tracked > 0 {
		st.State = StepDone
		st.Detail = fmt.Sprintf("%s tracked, %d of them automated.", count(tracked, "workload is", "workloads are"), automated)
		return st
	}
	st.Detail = fmt.Sprintf("Everything is in place. %s can be automated, and none is yet.", count(writable, "workload", "workloads"))
	st.Waiting = "Waiting for the first tracked workload…"
	st.Fixes = []Fix{
		{
			Label: "In the dashboard",
			Intro: "Open Deploy, pick a workload and choose Automate. flux-retro commits the annotation and the setter marker for you, and Flux starts scanning the registry.",
		},
		{
			Label: "In Git",
			Intro: "Or annotate a Deployment, StatefulSet, DaemonSet or CronJob yourself and push. flux-retro notices, creates the Flux image objects and commits the setter marker.",
			Kind:  "yaml",
			Text:  "metadata:\n  annotations:\n    " + s.Annotations.Key("automated") + ": \"true\"\n    " + s.Annotations.Key("policy") + ": \"semver:^1.0.0\"",
		},
	}
	return st
}
