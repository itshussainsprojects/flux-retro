package authz

import (
	"context"
	"errors"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kingdonb/flux-retro/internal/auth"
	"github.com/kingdonb/flux-retro/internal/fluxtest"
)

var jane = auth.User{Username: "jane@example.com", Groups: []string{"dev"}}

type recorder struct {
	specs   []authorizationv1.SubjectAccessReviewSpec
	allowed bool
	err     error
}

func (r *recorder) review(_ context.Context, spec authorizationv1.SubjectAccessReviewSpec) (bool, error) {
	r.specs = append(r.specs, spec)
	return r.allowed, r.err
}

func TestRBAC(t *testing.T) {
	ctx := context.Background()

	t.Run("AUTHZ-1 viewing asks to list deployments in the namespace", func(t *testing.T) {
		rec := &recorder{allowed: true}
		a := &RBAC{Review: rec.review}
		if !a.CanView(ctx, jane, "prod") {
			t.Fatal("denied")
		}
		s := rec.specs[0]
		ra := s.ResourceAttributes
		if s.User != "jane@example.com" || len(s.Groups) != 1 || s.Groups[0] != "dev" {
			t.Errorf("subject = %s %v", s.User, s.Groups)
		}
		if ra.Verb != "list" || ra.Group != "apps" || ra.Resource != "deployments" || ra.Namespace != "prod" || ra.Name != "" {
			t.Errorf("attributes = %+v", ra)
		}
	})
	t.Run("AUTHZ-2 writing asks to patch that deployment", func(t *testing.T) {
		rec := &recorder{allowed: false}
		a := &RBAC{Review: rec.review}
		if a.CanWrite(ctx, jane, "prod", "podinfo") {
			t.Fatal("allowed")
		}
		ra := rec.specs[0].ResourceAttributes
		if ra.Verb != "patch" || ra.Namespace != "prod" || ra.Name != "podinfo" || ra.Resource != "deployments" {
			t.Errorf("attributes = %+v", ra)
		}
	})
	t.Run("AUTHZ-5 writing a chart's workload asks to patch its HelmRelease", func(t *testing.T) {
		rec := &recorder{allowed: true}
		a := &RBAC{Review: rec.review}
		if !a.CanWriteRelease(ctx, jane, "releases", "podinfo") {
			t.Fatal("denied")
		}
		ra := rec.specs[0].ResourceAttributes
		if ra.Verb != "patch" || ra.Group != "helm.toolkit.fluxcd.io" || ra.Resource != "helmreleases" ||
			ra.Namespace != "releases" || ra.Name != "podinfo" {
			t.Errorf("attributes = %+v", ra)
		}
		// Not answered from what was decided for a Deployment of that name.
		rec.allowed = false
		if a.CanWrite(ctx, jane, "releases", "podinfo") {
			t.Fatal("the Deployment was allowed from the HelmRelease's answer")
		}
		if !AllowAll.CanWriteRelease(AllowAll{}, ctx, jane, "x", "y") {
			t.Fatal("AllowAll denied")
		}
	})
	t.Run("AUTHZ-6 writing a chart or a FluxInstance asks to patch that object", func(t *testing.T) {
		rec := &recorder{allowed: true}
		a := &RBAC{Review: rec.review}
		if !a.CanWriteKind(ctx, jane, "OCIRepository", "apps", "podinfo") || !a.CanWriteKind(ctx, jane, "FluxInstance", "flux-system", "flux") {
			t.Fatal("denied")
		}
		ra := rec.specs[0].ResourceAttributes
		if ra.Verb != "patch" || ra.Group != "source.toolkit.fluxcd.io" || ra.Resource != "ocirepositories" || ra.Namespace != "apps" || ra.Name != "podinfo" {
			t.Errorf("attributes = %+v", ra)
		}
		ra = rec.specs[1].ResourceAttributes
		if ra.Verb != "patch" || ra.Group != "fluxcd.controlplane.io" || ra.Resource != "fluxinstances" || ra.Namespace != "flux-system" || ra.Name != "flux" {
			t.Errorf("attributes = %+v", ra)
		}
		// Not answered from what was decided for a Deployment of that name.
		rec.allowed = false
		if a.CanWrite(ctx, jane, "apps", "podinfo") {
			t.Fatal("the Deployment was allowed from the OCIRepository's answer")
		}
		// A kind flux-retro does not know is refused without asking.
		rec.allowed = true
		asked := len(rec.specs)
		if a.CanWriteKind(ctx, jane, "Secret", "apps", "podinfo") || len(rec.specs) != asked {
			t.Fatal("an unknown kind was asked about or allowed")
		}
		if !(AllowAll{}).CanWriteKind(ctx, jane, "FluxInstance", "x", "y") || (AllowAll{}).CanWriteKind(ctx, jane, "Secret", "x", "y") {
			t.Fatal("AllowAll: a workload kind denied, or an unknown kind allowed")
		}
	})
	t.Run("AUTHZ-7 a StatefulSet, DaemonSet or CronJob is seen and changed by its own resource", func(t *testing.T) {
		for _, tc := range []struct{ kind, group, resource string }{
			{"StatefulSet", "apps", "statefulsets"},
			{"DaemonSet", "apps", "daemonsets"},
			{"CronJob", "batch", "cronjobs"},
		} {
			rec := &recorder{allowed: true}
			a := &RBAC{Review: rec.review}
			if !a.CanViewKind(ctx, jane, tc.kind, "prod") || !a.CanWriteKind(ctx, jane, tc.kind, "prod", "web") {
				t.Fatalf("%s: denied", tc.kind)
			}
			ra := rec.specs[0].ResourceAttributes
			if ra.Verb != "list" || ra.Group != tc.group || ra.Version != "v1" || ra.Resource != tc.resource || ra.Namespace != "prod" || ra.Name != "" {
				t.Errorf("%s view: attributes = %+v", tc.kind, ra)
			}
			ra = rec.specs[1].ResourceAttributes
			if ra.Verb != "patch" || ra.Group != tc.group || ra.Resource != tc.resource || ra.Namespace != "prod" || ra.Name != "web" {
				t.Errorf("%s change: attributes = %+v", tc.kind, ra)
			}
			// Not answered from what was decided for a Deployment of that name.
			rec.allowed = false
			if a.CanView(ctx, jane, "prod") || a.CanWrite(ctx, jane, "prod", "web") {
				t.Fatalf("the Deployment was allowed from the %s's answer", tc.kind)
			}
			if len(rec.specs) != 4 {
				t.Fatalf("%s: reviews = %d, want 4 distinct questions", tc.kind, len(rec.specs))
			}
		}
		// A Deployment, a chart and a FluxInstance are seen by listing Deployments.
		rec := &recorder{allowed: true}
		a := &RBAC{Review: rec.review}
		for _, kind := range []string{"Deployment", "OCIRepository", "FluxInstance"} {
			if !a.CanViewKind(ctx, jane, kind, "prod") {
				t.Fatalf("%s: denied", kind)
			}
		}
		if ra := rec.specs[0].ResourceAttributes; len(rec.specs) != 1 || ra.Verb != "list" || ra.Resource != "deployments" {
			t.Errorf("reviews = %d, first %+v; want one, to list deployments", len(rec.specs), ra)
		}
		// A kind flux-retro does not know is refused without asking.
		if a.CanViewKind(ctx, jane, "Job", "prod") || a.CanWriteKind(ctx, jane, "Job", "prod", "web") || len(rec.specs) != 1 {
			t.Fatal("an unknown kind was asked about or allowed")
		}
		if !(AllowAll{}).CanViewKind(ctx, jane, "CronJob", "x") || (AllowAll{}).CanViewKind(ctx, jane, "Job", "x") ||
			!(AllowAll{}).CanWriteKind(ctx, jane, "DaemonSet", "x", "y") {
			t.Fatal("AllowAll: a workload kind denied, or an unknown kind allowed")
		}
	})
	t.Run("AUTHZ-3 decisions are cached for 30 seconds, per user and question", func(t *testing.T) {
		now := time.Now()
		rec := &recorder{allowed: true}
		a := &RBAC{Review: rec.review, Now: func() time.Time { return now }}
		a.CanView(ctx, jane, "prod")
		a.CanView(ctx, jane, "prod")
		if len(rec.specs) != 1 {
			t.Fatalf("reviews = %d, want 1", len(rec.specs))
		}
		a.CanView(ctx, jane, "staging")
		a.CanWrite(ctx, jane, "prod", "podinfo")
		a.CanView(ctx, auth.User{Username: "bob"}, "prod")
		a.CanView(ctx, auth.User{Username: jane.Username, Groups: []string{"dev", "admins"}}, "prod")
		if len(rec.specs) != 5 {
			t.Fatalf("reviews = %d, want 5 distinct questions", len(rec.specs))
		}
		// A revoked permission is noticed once the entry expires.
		rec.allowed = false
		now = now.Add(29 * time.Second)
		if !a.CanView(ctx, jane, "prod") {
			t.Fatal("cache entry expired early")
		}
		now = now.Add(2 * time.Second)
		if a.CanView(ctx, jane, "prod") {
			t.Fatal("stale decision served after 30s")
		}
	})
	t.Run("AUTHZ-4 a failed review denies and is not cached", func(t *testing.T) {
		rec := &recorder{allowed: true, err: errors.New("apiserver down")}
		a := &RBAC{Review: rec.review}
		if a.CanView(ctx, jane, "prod") || a.CanWrite(ctx, jane, "prod", "podinfo") {
			t.Fatal("allowed on error")
		}
		rec.err = nil
		if !a.CanView(ctx, jane, "prod") {
			t.Fatal("the failure was cached")
		}
	})
}

// Spec: AUTHZ-1, AUTHZ-4. The reviewer creates a real SubjectAccessReview
// object and reads the server's verdict from its status.
func TestClientReviewer(t *testing.T) {
	var seen *authorizationv1.SubjectAccessReview
	verdict := true
	c := fake.NewClientBuilder().WithScheme(fluxtest.Scheme()).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.CreateOption) error {
			sar, ok := obj.(*authorizationv1.SubjectAccessReview)
			if !ok {
				return errors.New("unexpected object")
			}
			seen = sar.DeepCopy()
			sar.Status.Allowed = verdict
			return nil
		},
	}).Build()

	a := &RBAC{Review: ClientReviewer(c)}
	if !a.CanWrite(context.Background(), jane, "prod", "podinfo") {
		t.Fatal("denied")
	}
	if seen == nil || seen.Spec.User != jane.Username || seen.Spec.ResourceAttributes.Verb != "patch" {
		t.Fatalf("review = %+v", seen)
	}
	verdict = false
	if a.CanWrite(context.Background(), jane, "prod", "other") {
		t.Fatal("allowed against the server's verdict")
	}
	var all Authorizer = AllowAll{}
	if !all.CanView(context.Background(), auth.User{}, "x") || !all.CanWrite(context.Background(), auth.User{}, "x", "y") {
		t.Fatal("AllowAll denied")
	}
}
