package web

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/kingdonb/flux-retro/internal/flux"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var canaryListGVK = schema.GroupVersionKind{Group: "flagger.app", Version: "v1beta1", Kind: "CanaryList"}

type canaryTrail struct {
	// Images records the requested revision once the target first holds it.
	// Keep it even if another rollout subsequently changes the target.
	images   map[string]string
	last     string
	changed  bool
	held     bool
	lastHeld time.Time
}

type canaryStatus struct {
	phase, message string
	weight, tries  *int64
	suspended      bool
	promoted       string
}

func readCanaryStatus(c *unstructured.Unstructured) canaryStatus {
	var s canaryStatus
	s.phase, _, _ = unstructured.NestedString(c.Object, "status", "phase")
	s.suspended, _, _ = unstructured.NestedBool(c.Object, "spec", "suspend")
	s.message, _, _ = unstructured.NestedString(c.Object, "status", "message")
	if w, ok, _ := unstructured.NestedInt64(c.Object, "status", "canaryWeight"); ok {
		s.weight = &w
	}
	if n, ok, _ := unstructured.NestedInt64(c.Object, "status", "iterations"); ok {
		s.tries = &n
	}
	conditions, _, _ := unstructured.NestedSlice(c.Object, "status", "conditions")
	for _, raw := range conditions {
		cond, ok := raw.(map[string]any)
		if !ok || cond["type"] != "Promoted" {
			continue
		}
		s.promoted, _, _ = unstructured.NestedString(cond, "lastTransitionTime")
		if msg, _, _ := unstructured.NestedString(cond, "message"); msg != "" {
			s.message = msg
		}
		break
	}
	return s
}

func (s canaryStatus) active() bool {
	switch s.phase {
	case "Progressing", "Waiting", "WaitingPromotion", "Promoting", "Finalising":
		return true
	}
	return false
}

func (s canaryStatus) failure() string {
	detail := "Flagger failed; the primary has not promoted this image"
	if s.weight != nil {
		switch *s.weight {
		case 0:
			detail = "Flagger rolled back; the primary has not promoted this image"
		// Flagger's scheduler routes its total weight (100) to the canary
		// when the primary fails promotion; analysis.maxWeight is a different limit.
		case 100:
			detail = "Flagger promotion failed; traffic remains on the canary"
		default:
			detail += fmt.Sprintf(" (reported canary weight %d)", *s.weight)
		}
	}
	if s.message != "" {
		detail += ": " + s.message
	}
	return detail
}

func (s canaryStatus) detail() string {
	phase := s.phase
	if phase == "" {
		phase = "waiting for controller"
	}
	parts := []string{"Flagger: " + phase}
	if s.suspended {
		parts = append(parts, "Canary suspended")
	} else if s.phase == "Waiting" || s.phase == "WaitingPromotion" {
		parts = append(parts, "held by a Flagger gate")
	}
	if s.weight != nil {
		parts = append(parts, fmt.Sprintf("canary weight %d", *s.weight))
	}
	if s.tries != nil {
		parts = append(parts, fmt.Sprintf("iterations %d", *s.tries))
	}
	return strings.Join(parts, " · ")
}

// canaryFor matches a Canary's target, not the Canary's own Git source or
// name. The controller installs no CRD and needs no access on clusters that
// don't serve the Flagger API.
func canaryFor(ctx context.Context, r client.Reader, kind string, key types.NamespacedName) (*unstructured.Unstructured, error) {
	if kind != flux.KindDeployment && kind != flux.KindDaemonSet {
		return nil, nil
	}
	list := &unstructured.UnstructuredList{}
	list.SetGroupVersionKind(canaryListGVK)
	if err := r.List(ctx, list, client.InNamespace(key.Namespace)); err != nil {
		if apimeta.IsNoMatchError(err) || apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	var found *unstructured.Unstructured
	for i := range list.Items {
		c := &list.Items[i]
		if c.GetNamespace() != key.Namespace || c.GetDeletionTimestamp() != nil {
			continue
		}
		name, _, _ := unstructured.NestedString(c.Object, "spec", "targetRef", "name")
		targetKind, _, _ := unstructured.NestedString(c.Object, "spec", "targetRef", "kind")
		api, _, _ := unstructured.NestedString(c.Object, "spec", "targetRef", "apiVersion")
		if name != key.Name || kind != targetKind || api != appsv1.SchemeGroupVersion.String() {
			continue
		}
		if found != nil {
			return nil, fmt.Errorf("more than one Flagger Canary targets %s %s", kind, key)
		}
		found = c
	}
	return found, nil
}

func holdsImages(images, want map[string]string) bool {
	if len(want) == 0 {
		return false
	}
	for name, image := range want {
		if image == "" || images[name] != image {
			return false
		}
	}
	return true
}

// requestedImages captures only containers that the change asks to change. For
// releases with no named edits use the target's image references; do not guess
// from a phase or from Flagger's internal hash.
func requestedImages(t *trail, row *Workload, live map[string]string) map[string]string {
	names := t.changedLines
	if t.wrote {
		names = nil
		for _, c := range lines(row) {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 {
		return maps.Clone(live)
	}
	out := make(map[string]string, len(names))
	for _, name := range names {
		if img := live[name]; img != "" {
			out[name] = img
		} else {
			return nil
		}
	}
	return out
}

func (s *Server) observeCanary(ctx context.Context, t *trail, p *TrailStep, row *Workload, key types.NamespacedName, c *unstructured.Unstructured, ready bool, now time.Time) bool {
	cs := readCanaryStatus(c)
	t.canary.held = cs.suspended || cs.active()
	if t.canary.held {
		t.canary.lastHeld = now
	}
	p.Detail = cs.detail()
	revision := cs.phase + "/" + cs.promoted
	if t.canary.last == "" {
		t.canary.last = revision
	} else if t.canary.last != revision {
		t.canary.changed = true
	}
	target, err := flux.GetPods(ctx, s.Reader, row.Kind, key)
	if err != nil {
		return false
	}
	if ready && len(t.canary.images) == 0 {
		t.canary.images = requestedImages(t, row, target.Images)
	}
	if len(t.canary.images) == 0 {
		return false
	}
	primaryKey := types.NamespacedName{Namespace: key.Namespace, Name: key.Name + "-primary"}
	primary, err := flux.GetPods(ctx, s.Reader, row.Kind, primaryKey)
	if err == nil && holdsImages(primary.Images, t.canary.images) {
		if at, note, done := rolledOut(primary.Object); done && note == "" && runsReplicas(primary.Object) {
			p.Detail = "Flagger primary runs the requested image"
			p.end(at, now)
			return true
		}
	}
	if !holdsImages(target.Images, t.canary.images) {
		p.Detail = "Target now asks for another image before promotion"
		t.End, t.Outcome = &now, TrailSuperseded
		return false
	}
	if cs.phase == "Failed" && t.canary.changed {
		p.Detail = cs.failure()
		t.End, t.Outcome = &now, TrailFailed
	}
	return false
}

// A controller can report completion at zero replicas. Unlike the canary
// target, the serving primary must have an actual running replica.
func runsReplicas(obj client.Object) bool {
	switch o := obj.(type) {
	case *appsv1.Deployment:
		return o.Status.AvailableReplicas > 0
	case *appsv1.DaemonSet:
		return o.Status.NumberAvailable > 0
	}
	return false
}
