package flux

import (
	"context"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// APIs is which of the kinds flux-retro needs the API server serves
// (CTL-13).
type APIs struct {
	Flux      bool // Kustomization and GitRepository
	Images    bool // the three image kinds at image.toolkit.fluxcd.io/v1
	ImagesOld bool // image kinds are served, but only at an older version
	Operator  bool // flux-operator's FluxInstance
	Helm      bool // helm-controller's HelmRelease
	Charts    bool // source-controller's OCIRepository, where charts come from
	Instances bool // flux-operator's FluxInstance at v1
}

// Complete reports whether the controller can run.
func (a APIs) Complete() bool { return a.Flux && a.Images }

// ServerResources is the part of the discovery client DetectAPIs needs.
type ServerResources interface {
	ServerGroups() (*metav1.APIGroupList, error)
	ServerResourcesForGroupVersion(groupVersion string) (*metav1.APIResourceList, error)
}

const (
	sourceGroupVersion    = "source.toolkit.fluxcd.io/v1"
	kustomizeGroupVersion = "kustomize.toolkit.fluxcd.io/v1"
	imageGroup            = "image.toolkit.fluxcd.io"
	imageGroupVersion     = imageGroup + "/v1"
	operatorGroup         = "fluxcd.controlplane.io"
	helmGroupVersion      = "helm.toolkit.fluxcd.io/v2"
)

// DetectAPIs asks the API server which Flux kinds it serves. An error means
// discovery itself failed; a kind that is not served is not an error.
func DetectAPIs(d ServerResources) (APIs, error) {
	var out APIs
	serves := func(groupVersion string, kinds ...string) (bool, error) {
		list, err := d.ServerResourcesForGroupVersion(groupVersion)
		if err != nil {
			if apierrors.IsNotFound(err) {
				return false, nil
			}
			return false, err
		}
		have := map[string]bool{}
		for _, r := range list.APIResources {
			have[r.Kind] = true
		}
		for _, k := range kinds {
			if !have[k] {
				return false, nil
			}
		}
		return true, nil
	}

	source, err := serves(sourceGroupVersion, "GitRepository")
	if err != nil {
		return out, err
	}
	kustomize, err := serves(kustomizeGroupVersion, "Kustomization")
	if err != nil {
		return out, err
	}
	out.Flux = source && kustomize
	if out.Images, err = serves(imageGroupVersion, "ImageRepository", "ImagePolicy", "ImageUpdateAutomation"); err != nil {
		return out, err
	}

	if out.Helm, err = serves(helmGroupVersion, "HelmRelease"); err != nil {
		return out, err
	}
	if out.Charts, err = serves(sourceGroupVersion, "OCIRepository"); err != nil {
		return out, err
	}
	if out.Instances, err = serves(operatorGroup+"/v1", "FluxInstance"); err != nil {
		return out, err
	}

	groups, err := d.ServerGroups()
	if err != nil {
		return out, err
	}
	for _, g := range groups.Groups {
		switch g.Name {
		case imageGroup:
			out.ImagesOld = !out.Images
		case operatorGroup:
			out.Operator = true
		}
	}
	return out, nil
}

// WaitForAPIs blocks until detect reports that the controller can run, or
// ctx ends. It returns true when the APIs appeared.
func WaitForAPIs(ctx context.Context, detect func() (APIs, error), interval time.Duration) bool {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if apis, err := detect(); err == nil && apis.Complete() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

// added names the kinds the running controller watches only when they are
// served at start, and that now serves but start did not.
func added(start, now APIs) []string {
	var out []string
	if now.Helm && !start.Helm {
		out = append(out, "HelmRelease")
	}
	if now.Charts && !start.Charts {
		out = append(out, "OCIRepository")
	}
	if now.Instances && !start.Instances {
		out = append(out, "FluxInstance")
	}
	return out
}

// WaitForAddedAPIs blocks until two checks in a row find a kind served that
// start did not have and the controller would watch, or ctx ends. It returns
// the kinds that appeared, or nil when ctx ended (CTL-22). A kind that goes
// away is not a change; a failed check resets the count.
func WaitForAddedAPIs(ctx context.Context, detect func() (APIs, error), start APIs, interval time.Duration) []string {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	agreed := 0
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		var kinds []string
		if apis, err := detect(); err == nil {
			kinds = added(start, apis)
		}
		if len(kinds) == 0 {
			agreed = 0
			continue
		}
		if agreed++; agreed >= 2 {
			return kinds
		}
	}
}
