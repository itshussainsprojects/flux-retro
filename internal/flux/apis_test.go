package flux_test

import (
	"context"
	"errors"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kingdonb/flux-retro/internal/flux"
)

// fakeDiscovery serves group/version -> kinds.
type fakeDiscovery struct {
	served map[string][]string
	broken bool
}

func (f fakeDiscovery) ServerGroups() (*metav1.APIGroupList, error) {
	if f.broken {
		return nil, errors.New("connection refused")
	}
	seen := map[string]bool{}
	out := &metav1.APIGroupList{}
	for gv := range f.served {
		parsed, _ := schema.ParseGroupVersion(gv)
		if !seen[parsed.Group] {
			seen[parsed.Group] = true
			out.Groups = append(out.Groups, metav1.APIGroup{Name: parsed.Group})
		}
	}
	return out, nil
}

func (f fakeDiscovery) ServerResourcesForGroupVersion(gv string) (*metav1.APIResourceList, error) {
	if f.broken {
		return nil, errors.New("connection refused")
	}
	kinds, ok := f.served[gv]
	if !ok {
		return nil, apierrors.NewNotFound(schema.GroupResource{}, gv)
	}
	out := &metav1.APIResourceList{GroupVersion: gv}
	for _, k := range kinds {
		out.APIResources = append(out.APIResources, metav1.APIResource{Kind: k})
	}
	return out, nil
}

var (
	core = map[string][]string{
		"source.toolkit.fluxcd.io/v1":    {"GitRepository", "HelmRepository"},
		"kustomize.toolkit.fluxcd.io/v1": {"Kustomization"},
	}
	imageKinds = []string{"ImageRepository", "ImagePolicy", "ImageUpdateAutomation"}
)

func with(base map[string][]string, gv string, kinds ...string) map[string][]string {
	out := map[string][]string{gv: kinds}
	for k, v := range base {
		out[k] = v
	}
	return out
}

// Spec: CTL-13.
func TestDetectAPIs(t *testing.T) {
	cases := []struct {
		name   string
		served map[string][]string
		want   flux.APIs
	}{
		{"no Flux at all", map[string][]string{"apps/v1": {"Deployment"}}, flux.APIs{}},
		{"Flux without the image controllers", core, flux.APIs{Flux: true}},
		{"everything", with(core, "image.toolkit.fluxcd.io/v1", imageKinds...), flux.APIs{Flux: true, Images: true}},
		{"only one image controller", with(core, "image.toolkit.fluxcd.io/v1", "ImageRepository", "ImagePolicy"), flux.APIs{Flux: true, ImagesOld: true}},
		{"image APIs older than v1", with(core, "image.toolkit.fluxcd.io/v1beta2", imageKinds...), flux.APIs{Flux: true, ImagesOld: true}},
		{"flux-operator", with(core, "fluxcd.controlplane.io/v1", "FluxInstance"), flux.APIs{Flux: true, Operator: true, Instances: true}},
		{"a flux-operator older than v1", with(core, "fluxcd.controlplane.io/v1beta1", "FluxInstance"), flux.APIs{Flux: true, Operator: true}},
		{"charts in OCIRepositories", map[string][]string{
			"source.toolkit.fluxcd.io/v1":    {"GitRepository", "OCIRepository"},
			"kustomize.toolkit.fluxcd.io/v1": {"Kustomization"},
		}, flux.APIs{Flux: true, Charts: true}},
		{"helm-controller", with(core, "helm.toolkit.fluxcd.io/v2", "HelmRelease"), flux.APIs{Flux: true, Helm: true}},
		{"HelmReleases older than v2", with(core, "helm.toolkit.fluxcd.io/v2beta2", "HelmRelease"), flux.APIs{Flux: true}},
		{"source-controller only", map[string][]string{"source.toolkit.fluxcd.io/v1": {"GitRepository"}}, flux.APIs{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := flux.DetectAPIs(fakeDiscovery{served: tc.served})
			if err != nil || got != tc.want {
				t.Fatalf("got %+v, err = %v", got, err)
			}
			if got.Complete() != (tc.want.Flux && tc.want.Images) {
				t.Fatalf("Complete() = %v", got.Complete())
			}
		})
	}
	t.Run("a discovery failure is an error, not an empty cluster", func(t *testing.T) {
		if _, err := flux.DetectAPIs(fakeDiscovery{broken: true}); err == nil {
			t.Fatal("expected an error")
		}
	})
}

// Spec: CTL-13.
func TestWaitForAPIs(t *testing.T) {
	t.Run("returns once the missing kinds appear", func(t *testing.T) {
		calls := 0
		detect := func() (flux.APIs, error) {
			calls++
			switch {
			case calls == 1:
				return flux.APIs{}, errors.New("discovery failed")
			case calls < 4:
				return flux.APIs{Flux: true}, nil
			}
			return flux.APIs{Flux: true, Images: true}, nil
		}
		if !flux.WaitForAPIs(context.Background(), detect, time.Millisecond) || calls != 4 {
			t.Fatalf("calls = %d", calls)
		}
	})
	t.Run("gives up when the context ends", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if flux.WaitForAPIs(ctx, func() (flux.APIs, error) { return flux.APIs{Flux: true}, nil }, time.Millisecond) {
			t.Fatal("reported the APIs as present")
		}
	})
}

// Spec: CTL-22.
func TestWaitForAddedAPIs(t *testing.T) {
	start := flux.APIs{Flux: true, Images: true, Charts: true}
	t.Run("returns the kinds that appear, once two checks agree", func(t *testing.T) {
		both := flux.APIs{Flux: true, Images: true, Charts: true, Helm: true, Instances: true}
		type check struct {
			apis flux.APIs
			err  error
		}
		seq := []check{
			{apis: start},
			{apis: both},                          // once is not enough
			{err: errors.New("discovery failed")}, // a failure is no change
			{apis: both},                          // the count starts again
			{apis: flux.APIs{Flux: true, Images: true}}, // a kind going away is not a reason
			{apis: both},
			{apis: flux.APIs{Flux: true, Images: true, Charts: true, Helm: true, Instances: true, Operator: true}},
		}
		calls := 0
		detect := func() (flux.APIs, error) {
			c := seq[min(calls, len(seq)-1)]
			calls++
			return c.apis, c.err
		}
		got := flux.WaitForAddedAPIs(context.Background(), detect, start, time.Millisecond)
		if len(got) != 2 || got[0] != "HelmRelease" || got[1] != "FluxInstance" {
			t.Fatalf("got %v after %d calls", got, calls)
		}
		if calls != 7 {
			t.Fatalf("calls = %d", calls)
		}
	})
	t.Run("nothing new: waits until the context ends", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		gone := func() (flux.APIs, error) { return flux.APIs{Flux: true, Images: true}, nil }
		if got := flux.WaitForAddedAPIs(ctx, gone, start, time.Millisecond); got != nil {
			t.Fatalf("got %v", got)
		}
	})
}
