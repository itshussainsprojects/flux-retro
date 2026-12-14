package gitops

import "time"

// Refusal is the last push to a branch that the Git host refused for a rule
// on it (GIT-21).
type Refusal struct {
	At time.Time
	// Reason is what the host said, in its own words.
	Reason string
}

// Refused returns the refusal remembered for a repository and branch: the
// last push to it was refused, whoever asked for it, and none has gone
// through since (GIT-21).
func (r *Repos) Refused(ref RepoRef) (Refusal, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	was, ok := r.refused[ref]
	return was, ok
}

// noteRefusal remembers that a push was refused, or with nil that one went
// through.
func (r *Repos) noteRefusal(ref RepoRef, refused *RefusedError) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if refused == nil {
		delete(r.refused, ref)
		return
	}
	if r.refused == nil {
		r.refused = map[RepoRef]Refusal{}
	}
	r.refused[ref] = Refusal{At: time.Now(), Reason: refused.Reason}
}
