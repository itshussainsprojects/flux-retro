// Package authz decides what a signed-in user may do by asking Kubernetes
// (docs/spec/05-web.md, AUTHZ-*). flux-retro has no permission model of its
// own: whoever may patch a Deployment may change its automation.
package authz

import (
	"context"
	"strings"
	"sync"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kingdonb/flux-retro/internal/auth"
)

// Authorizer answers the two questions the web layer asks.
type Authorizer interface {
	// CanView reports whether the user may see workloads in a namespace.
	CanView(ctx context.Context, u auth.User, namespace string) bool
	// CanWrite reports whether the user may change a workload.
	CanWrite(ctx context.Context, u auth.User, namespace, name string) bool
	// CanWriteRelease reports whether the user may change a HelmRelease,
	// which is what changes for a workload a chart renders (AUTHZ-5).
	CanWriteRelease(ctx context.Context, u auth.User, namespace, name string) bool
}

// AllowAll permits everything; it backs --insecure-no-auth.
type AllowAll struct{}

func (AllowAll) CanView(context.Context, auth.User, string) bool          { return true }
func (AllowAll) CanWrite(context.Context, auth.User, string, string) bool { return true }
func (AllowAll) CanWriteRelease(context.Context, auth.User, string, string) bool {
	return true
}

const cacheTTL = 30 * time.Second

// Reviewer performs one access review. It exists so tests can stand in for
// the API server.
type Reviewer func(ctx context.Context, spec authorizationv1.SubjectAccessReviewSpec) (bool, error)

// ClientReviewer creates SubjectAccessReviews through a Kubernetes client.
func ClientReviewer(c client.Client) Reviewer {
	return func(ctx context.Context, spec authorizationv1.SubjectAccessReviewSpec) (bool, error) {
		sar := &authorizationv1.SubjectAccessReview{Spec: spec}
		if err := c.Create(ctx, sar); err != nil {
			return false, err
		}
		return sar.Status.Allowed, nil
	}
}

// RBAC authorizes through SubjectAccessReview, caching decisions briefly
// (AUTHZ-3).
type RBAC struct {
	Review Reviewer
	Now    func() time.Time

	mu    sync.Mutex
	cache map[string]decision
}

type decision struct {
	allowed bool
	at      time.Time
}

// resource is the kind of object a review asks about.
type resource struct{ group, version, name string }

var (
	deployments  = resource{"apps", "v1", "deployments"}
	helmReleases = resource{"helm.toolkit.fluxcd.io", "v2", "helmreleases"}
)

func (r *RBAC) CanView(ctx context.Context, u auth.User, namespace string) bool {
	return r.can(ctx, u, deployments, "list", namespace, "")
}

func (r *RBAC) CanWrite(ctx context.Context, u auth.User, namespace, name string) bool {
	return r.can(ctx, u, deployments, "patch", namespace, name)
}

func (r *RBAC) CanWriteRelease(ctx context.Context, u auth.User, namespace, name string) bool {
	return r.can(ctx, u, helmReleases, "patch", namespace, name)
}

func (r *RBAC) can(ctx context.Context, u auth.User, res resource, verb, namespace, name string) bool {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	key := strings.Join([]string{u.Username, strings.Join(u.Groups, ","), res.group, res.name, verb, namespace, name}, "\x00")

	r.mu.Lock()
	d, ok := r.cache[key]
	r.mu.Unlock()
	if ok && now().Sub(d.at) < cacheTTL {
		return d.allowed
	}

	allowed, err := r.Review(ctx, authorizationv1.SubjectAccessReviewSpec{
		User:   u.Username,
		Groups: u.Groups,
		ResourceAttributes: &authorizationv1.ResourceAttributes{
			Group: res.group, Version: res.version, Resource: res.name,
			Verb: verb, Namespace: namespace, Name: name,
		},
	})
	if err != nil {
		return false // AUTHZ-4: fail closed, and do not cache the failure
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cache == nil {
		r.cache = map[string]decision{}
	}
	// Keep the cache from growing without bound.
	if len(r.cache) > 10000 {
		for k, v := range r.cache {
			if now().Sub(v.at) >= cacheTTL {
				delete(r.cache, k)
			}
		}
	}
	r.cache[key] = decision{allowed: allowed, at: now()}
	return allowed
}
