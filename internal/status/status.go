// Package status holds the controller's latest findings per workload for the
// web layer to show (CTL-10). It is deliberately in-memory: everything in it
// can be recomputed by reconciling.
package status

import (
	"sort"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
)

// Reason is one finding about a workload.
type Reason struct {
	Container string `json:"container,omitempty"`
	Reason    string `json:"reason"`
	Message   string `json:"message"`
	// Waiting marks a transient state rather than a refusal.
	Waiting bool `json:"waiting,omitempty"`
	// Info marks a finding that is neither: how things are, with nothing
	// refused and nothing to wait for (FLX-21).
	Info bool `json:"info,omitempty"`
}

// Workload is what the controller last found for a workload.
type Workload struct {
	Reasons        []Reason  `json:"reasons,omitempty"`
	LastCommit     string    `json:"lastCommit,omitempty"`
	LastCommitTime time.Time `json:"lastCommitTime,omitzero"`
}

// Add records a finding.
func (w *Workload) Add(container, reason, message string) {
	w.Reasons = append(w.Reasons, Reason{Container: container, Reason: reason, Message: message})
}

// Wait records a transient state.
func (w *Workload) Wait(reason, message string) {
	w.Reasons = append(w.Reasons, Reason{Reason: reason, Message: message, Waiting: true})
}

// Note records how things are for a line: no refusal, and nothing to wait
// for.
func (w *Workload) Note(container, reason, message string) {
	w.Reasons = append(w.Reasons, Reason{Container: container, Reason: reason, Message: message, Info: true})
}

// Signature identifies the set of findings, for change detection.
func (w Workload) Signature() string {
	parts := make([]string, 0, len(w.Reasons))
	for _, r := range w.Reasons {
		parts = append(parts, r.Container+"|"+r.Reason+"|"+r.Message)
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

// Store is a concurrency-safe map of workload findings.
type Store struct {
	mu sync.RWMutex
	m  map[types.NamespacedName]Workload
}

// Get returns the findings for a workload.
func (s *Store) Get(key types.NamespacedName) Workload {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.m[key]
}

// Set replaces the findings for a workload and returns the previous ones.
// A LastCommit already recorded is kept unless the new value carries one.
func (s *Store) Set(key types.NamespacedName, w Workload) (previous Workload) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[types.NamespacedName]Workload{}
	}
	previous = s.m[key]
	if w.LastCommit == "" {
		w.LastCommit, w.LastCommitTime = previous.LastCommit, previous.LastCommitTime
	}
	s.m[key] = w
	return previous
}

// Retain drops entries in a namespace whose names are not in keep.
func (s *Store) Retain(namespace string, keep map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.m {
		if key.Namespace == namespace && !keep[key.Name] {
			delete(s.m, key)
		}
	}
}
