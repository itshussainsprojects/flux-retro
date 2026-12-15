package web

import (
	"context"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
	"github.com/kingdonb/flux-retro/internal/imageref"
)

const (
	subjectPrefix  = "flux-retro: "
	logTTL         = 10 * time.Second
	logDepth       = 200
	defaultHistory = 50
)

// historyReadOnly is what a read-only instance says in place of a history
// (WEB-29).
const historyReadOnly = "History is not available on a read-only instance: it is read from Git, with credentials this instance does not hold. See it in the instance that makes the changes."

// HistoryEntry is one of flux-retro's commits (WEB-14).
type HistoryEntry struct {
	Commit     string          `json:"commit"`
	Time       time.Time       `json:"time"`
	Author     string          `json:"author"`
	Email      string          `json:"email,omitempty"`
	Action     string          `json:"action"`
	Subject    string          `json:"subject"`
	Reason     string          `json:"reason,omitempty"`
	Workloads  []WorkloadRef   `json:"workloads"`
	Changes    []HistoryChange `json:"changes,omitempty"`
	Applied    bool            `json:"applied"`
	Repository string          `json:"repository"`
	Branch     string          `json:"branch"`
}

// WorkloadRef names a workload. Kind is empty for a Deployment.
type WorkloadRef struct {
	Kind      string `json:"kind,omitempty"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// refTo names a workload of the given kind.
func refTo(kind, namespace, name string) WorkloadRef {
	if kind == flux.KindDeployment {
		kind = ""
	}
	return WorkloadRef{Kind: kind, Namespace: namespace, Name: name}
}

// HistoryChange is one tag change in a commit.
type HistoryChange struct {
	Kind      string `json:"kind,omitempty"` // "" for a Deployment
	Namespace string `json:"namespace"`
	Name      string `json:"name,omitempty"` // "" when the workload is no longer known
	Container string `json:"container,omitempty"`
	Setter    string `json:"setter,omitempty"`
	Old       string `json:"old"`
	New       string `json:"new"`
}

type cachedLog struct {
	at      time.Time
	entries []gitops.LogEntry
	err     error
}

func (s *Server) forgetLog(ref gitops.RepoRef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.logs, ref)
}

// log reads a branch's recent commits, remembering them briefly so that a
// page refreshing itself does not fetch from the Git host every time.
func (s *Server) log(ctx context.Context, src flux.Source) ([]gitops.LogEntry, error) {
	ref := src.RepoRef()
	s.mu.Lock()
	c, ok := s.logs[ref]
	s.mu.Unlock()
	if ok && s.clock().Sub(c.at) < logTTL {
		return c.entries, c.err
	}
	creds, err := s.credentials(ctx, src)
	var entries []gitops.LogEntry
	if err == nil {
		entries, err = s.Writer.Repos.Log(ctx, ref, creds, logDepth)
	}
	s.mu.Lock()
	if s.logs == nil {
		s.logs = map[gitops.RepoRef]cachedLog{}
	}
	s.logs[ref] = cachedLog{at: s.clock(), entries: entries, err: err}
	s.mu.Unlock()
	return entries, err
}

// kindsNamed is every kind a commit's lines may name. A Deployment is named
// in a Workload line and not in a Tag line.
var kindsNamed = strings.Join(append(append([]string{}, flux.PodKinds...), flux.KindChart, flux.KindInstance), "|")

var (
	workloadLine = regexp.MustCompile(`^Workload: (` + kindsNamed + `) ([^/\s]+)/(\S+)$`)
	tagLine      = regexp.MustCompile(`^Tag: (?:(` + kindsNamed + `) )?([^/\s]+)/(\S+) (\S+) (\S+) -> (\S+)$`)
	setterLine   = regexp.MustCompile(`^- ([^:\s]+):([^:\s]+)(?::tag)?: (\S+) -> (\S+)$`)
	requestedBy  = regexp.MustCompile(`^Requested-by: (.*?)(?: <([^>]*)>)?$`)
)

var subjectActions = []struct{ prefix, action string }{
	{"update images", "automation"},
	{"stop automating ", "deautomate"},
	{"automate ", "automate"},
	{"let ", "unpin"},
	{"untrack ", "untrack"},
	{"track ", "track"},
	{"unlock ", "unlock"},
	{"lock ", "lock"},
	{"update ", "update"},
}

// tagOf reduces an image reference to its tag; a bare tag is returned as is.
func tagOf(value string) string {
	if !strings.ContainsAny(value, "/:") {
		return value
	}
	if ref := imageref.Parse(value); ref.Tag != "" {
		return ref.Tag
	}
	return value
}

// policyOwner is the workload and line an ImagePolicy belongs to.
type policyOwner struct{ kind, name, line string }

// parseCommit turns one of flux-retro's commits into a history entry. owner
// maps "<namespace>:<policy>" to the workload and container the policy
// belongs to. ok is false for commits that are not flux-retro's.
func parseCommit(c gitops.LogEntry, owner map[string]policyOwner) (HistoryEntry, bool) {
	if !strings.HasPrefix(c.Subject, subjectPrefix) {
		return HistoryEntry{}, false
	}
	e := HistoryEntry{
		Commit: c.SHA, Time: c.When, Author: c.Author.Name, Email: c.Author.Email,
		Subject: strings.TrimPrefix(c.Subject, subjectPrefix), Action: "other",
	}
	for _, sa := range subjectActions {
		if strings.HasPrefix(e.Subject, sa.prefix) || e.Subject == strings.TrimSpace(sa.prefix) {
			e.Action = sa.action
			break
		}
	}
	seen := map[WorkloadRef]bool{}
	add := func(kind, ns, name string) {
		ref := refTo(kind, ns, name)
		if !seen[ref] {
			seen[ref] = true
			e.Workloads = append(e.Workloads, ref)
		}
	}
	for _, line := range strings.Split(c.Body, "\n") {
		line = strings.TrimRight(line, " \r")
		if m := workloadLine.FindStringSubmatch(line); m != nil {
			add(m[1], m[2], m[3])
		} else if m := tagLine.FindStringSubmatch(line); m != nil {
			add(m[1], m[2], m[3])
			e.Changes = append(e.Changes, HistoryChange{Kind: refTo(m[1], "", "").Kind, Namespace: m[2], Name: m[3], Container: m[4], Old: m[5], New: m[6]})
		} else if m := setterLine.FindStringSubmatch(line); m != nil {
			ch := HistoryChange{Namespace: m[1], Setter: m[1] + ":" + m[2], Old: tagOf(m[3]), New: tagOf(m[4])}
			if o, ok := owner[ch.Setter]; ok {
				ch.Kind, ch.Name, ch.Container = refTo(o.kind, "", "").Kind, o.name, o.line
			} else {
				// A workload that is gone, or one the user may not see: the
				// policy's name still says its kind, which is what decides
				// who sees the commit (AUTHZ-7).
				ch.Kind = flux.PolicyKind(m[2])
			}
			add(ch.Kind, ch.Namespace, ch.Name)
			e.Changes = append(e.Changes, ch)
		} else if m := requestedBy.FindStringSubmatch(line); m != nil {
			e.Author, e.Email = m[1], m[2]
		} else if strings.HasPrefix(line, "Reason: ") {
			e.Reason = strings.TrimPrefix(line, "Reason: ")
		}
	}
	return e, true
}

// history implements WEB-14.
func (s *Server) history(r *http.Request, u auth.User) (int, any, *apiError) {
	ctx := r.Context()
	limit := defaultHistory
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > logDepth {
			return 0, nil, fail(http.StatusBadRequest, "BadRequest", "limit must be between 1 and %d", logDepth)
		}
		limit = n
	}
	if s.ReadOnly {
		// WEB-29: the history is the Git log, which is read with the
		// credentials a read-only instance does not have.
		return http.StatusOK, map[string]any{"entries": []HistoryEntry{}, "errors": []any{}, "unavailable": historyReadOnly}, nil
	}
	list, err := s.visible(ctx, u)
	if err != nil {
		return 0, nil, fail(http.StatusInternalServerError, "Internal", "cannot list workloads: %v", err)
	}

	type repoState struct {
		src     flux.Source
		applied map[WorkloadRef]string // workload -> commit its Kustomization applied
	}
	var order []gitops.RepoRef
	repos := map[gitops.RepoRef]*repoState{}
	owner := map[string]policyOwner{}
	for _, w := range list {
		for _, c := range w.Containers {
			owner[w.Namespace+":"+flux.PolicyNameFor(w.Kind, w.Name, c.Name)] = policyOwner{w.Kind, w.Name, c.Name}
		}
		if !w.Source.Writable {
			continue
		}
		ref := w.Source.repo
		st, ok := repos[ref]
		if !ok {
			st = &repoState{src: w.Source.src, applied: map[WorkloadRef]string{}}
			repos[ref] = st
			order = append(order, ref)
		}
		st.applied[refTo(w.Kind, w.Namespace, w.Name)] = w.Source.Applied
	}

	type failure struct {
		Repository string `json:"repository"`
		Branch     string `json:"branch"`
		Message    string `json:"message"`
	}
	entries := []HistoryEntry{}
	failures := []failure{}
	canView := map[[2]string]bool{}
	for _, ref := range order {
		st := repos[ref]
		log, err := s.log(ctx, st.src)
		if err != nil {
			failures = append(failures, failure{Repository: gitops.Redact(ref.URL), Branch: ref.Branch, Message: err.Error()})
			continue
		}
		position := map[string]int{}
		for i, c := range log {
			position[c.SHA] = i
		}
		// Without a workload to ask, a commit counts as applied once every
		// Kustomization of the repository has passed it.
		oldest := -1
		for _, sha := range st.applied {
			if i, ok := position[sha]; ok && i > oldest {
				oldest = i
			} else if !ok {
				oldest = len(log)
			}
		}
		for i, c := range log {
			e, ok := parseCommit(c, owner)
			if !ok || len(e.Workloads) == 0 {
				continue
			}
			allowed := true
			e.Applied = true
			for _, w := range e.Workloads {
				kind := w.Kind
				if kind == "" {
					kind = flux.KindDeployment
				}
				ok, asked := canView[[2]string{kind, w.Namespace}]
				if !asked {
					ok = s.Authz.CanViewKind(ctx, u, kind, w.Namespace) && (s.Watches == nil || s.Watches(w.Namespace))
					canView[[2]string{kind, w.Namespace}] = ok
				}
				allowed = allowed && ok
				at := oldest
				if sha, known := st.applied[w]; known {
					if p, found := position[sha]; found {
						at = p
					} else {
						at = -1 // applied something older than the log goes back
					}
				}
				// Position 0 is the newest commit: applied means Flux is at
				// this commit or a newer one.
				e.Applied = e.Applied && at >= 0 && at <= i
			}
			if !allowed {
				continue
			}
			e.Repository, e.Branch = gitops.Redact(ref.URL), ref.Branch
			entries = append(entries, e)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Time.After(entries[j].Time) })
	if len(entries) > limit {
		entries = entries[:limit]
	}
	return http.StatusOK, map[string]any{"entries": entries, "errors": failures}, nil
}
