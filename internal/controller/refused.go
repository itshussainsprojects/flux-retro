package controller

import (
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/types"

	"github.com/kingdonb/flux-retro/internal/flux"
	"github.com/kingdonb/flux-retro/internal/gitops"
)

// ReasonPushRefused is reported when the Git host refuses the controller's
// commit for a rule on the branch (CTL-19). It is the web layer's word for
// the same refusal of a dashboard change.
const ReasonPushRefused = "PushRefused"

// refusedRetry is how long a commit the Git host refused for the branch is
// held back before it is tried again with nothing having changed (CTL-19).
// The host is not down: only someone changing the rule makes the next push
// go through, and nothing in the cluster says when that happened.
const refusedRetry = 10 * time.Minute

// heldCommit is a commit the Git host refused.
type heldCommit struct {
	what    string // the revision and the markers it was to change
	at      time.Time
	message string
}

func commitKey(src flux.Source, changes []gitops.MarkerChange) string {
	return fmt.Sprintf("%s %v", src.SHA, changes)
}

func (r *Reconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// hold remembers that the commit for a workload was refused.
func (r *Reconciler) hold(key types.NamespacedName, src flux.Source, changes []gitops.MarkerChange, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.held == nil {
		r.held = map[types.NamespacedName]heldCommit{}
	}
	r.held[key] = heldCommit{what: commitKey(src, changes), at: r.clock(), message: message}
}

// release forgets a held commit.
func (r *Reconciler) release(key types.NamespacedName) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.held, key)
}

// heldBack reports whether the commit for a workload is not to be tried now,
// because the host refused the same commit a short while ago, with what the
// host said and how long until it is tried again. The commit is tried at
// once when the revision Flux has applied or the wanted markers are not
// what was refused: a push that went through moves the branch, so that
// covers a rule that is gone too.
func (r *Reconciler) heldBack(key types.NamespacedName, src flux.Source, changes []gitops.MarkerChange) (message string, wait time.Duration, held bool) {
	r.mu.Lock()
	was, ok := r.held[key]
	r.mu.Unlock()
	if !ok {
		return "", 0, false
	}
	wait = refusedRetry - r.clock().Sub(was.at)
	if was.what != commitKey(src, changes) || wait <= 0 {
		r.release(key)
		return "", 0, false
	}
	return was.message, wait, true
}

// refuse notes that a refused commit is to be tried again after wait.
func (p *pass) refuse(wait time.Duration) {
	if p.refused == 0 || wait < p.refused {
		p.refused = wait
	}
}
