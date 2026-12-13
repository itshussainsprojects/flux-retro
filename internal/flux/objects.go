package flux

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"time"

	autov1 "github.com/fluxcd/image-automation-controller/api/v1"
	imagev1 "github.com/fluxcd/image-reflector-controller/api/v1"
	"github.com/fluxcd/pkg/apis/meta"
	sourcev1 "github.com/fluxcd/source-controller/api/v1"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/kingdonb/flux-retro/internal/annotations"
	"github.com/kingdonb/flux-retro/internal/gitops"
)

// Label carried by every object flux-retro generates.
const (
	ManagedByLabel = "app.kubernetes.io/managed-by"
	ManagedByValue = "flux-retro"
)

// ManagedLabels selects flux-retro's objects.
var ManagedLabels = map[string]string{ManagedByLabel: ManagedByValue}

// IsManaged reports whether flux-retro generated the object (FLX-8).
func IsManaged(labels map[string]string) bool { return labels[ManagedByLabel] == ManagedByValue }

// Builder renders the desired Flux objects.
type Builder struct {
	Annotations        annotations.Config
	ScanInterval       time.Duration
	AutomationInterval time.Duration
	Bot                gitops.Identity
}

// Annotation keys flux-retro keeps on its ImagePolicies.
func (b Builder) WorkloadKey() string  { return b.Annotations.Key("workload") }
func (b Builder) ContainerKey() string { return b.Annotations.Key("container") }
func (b Builder) MarkedKey() string    { return b.Annotations.Key("marked") }

var nonDNS = regexp.MustCompile(`[^a-z0-9]+`)

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}

// ImageRepositoryName is a DNS-label-safe, stable name for an image (FLX-2).
func ImageRepositoryName(image string) string {
	slug := strings.Trim(nonDNS.ReplaceAllString(strings.ToLower(image), "-"), "-")
	if len(slug) > 54 {
		slug = strings.TrimRight(slug[:54], "-")
	}
	if slug == "" {
		slug = "image"
	}
	return slug + "-" + shortHash(image)
}

// ImagePolicyName is the policy for one container of a workload (FLX-5).
func ImagePolicyName(deployment, container string) string {
	name := deployment + "-" + container
	if len(name) <= 253 {
		return name
	}
	return strings.TrimRight(name[:244], "-.") + "-" + shortHash(name)
}

// newestSuffix ends the name of a container's second policy. A container
// name has no dot in it, so no container's own policy can have this name.
const newestSuffix = ".newest"

// NewestPolicyName is the policy that reports the newest version of a
// container's image, whatever range the workload follows (FLX-17).
func NewestPolicyName(deployment, container string) string {
	name := deployment + "-" + container + newestSuffix
	if len(name) <= 253 {
		return name
	}
	return strings.TrimRight(name[:244-len(newestSuffix)], "-.") + "-" + shortHash(name) + newestSuffix
}

// AutomationName is the ImageUpdateAutomation for a GitRepository (FLX-9).
func AutomationName(repo types.NamespacedName) string {
	name := "flux-retro-" + repo.Namespace + "-" + repo.Name
	if len(name) <= 253 {
		return name
	}
	return strings.TrimRight(name[:244], "-.") + "-" + shortHash(name)
}

// RegistryAuth is how an ImageRepository authenticates.
type RegistryAuth struct {
	SecretName     string
	ServiceAccount string
}

// RegistryAuthFor inherits registry credentials from a workload (FLX-4).
func RegistryAuthFor(d *appsv1.Deployment) RegistryAuth {
	spec := d.Spec.Template.Spec
	if len(spec.ImagePullSecrets) > 0 && spec.ImagePullSecrets[0].Name != "" {
		return RegistryAuth{SecretName: spec.ImagePullSecrets[0].Name}
	}
	return RegistryAuth{ServiceAccount: spec.ServiceAccountName}
}

// ImageRepository builds the scanner for an image name (FLX-1, FLX-3).
func (b Builder) ImageRepository(namespace, image string, auth RegistryAuth) *imagev1.ImageRepository {
	r := &imagev1.ImageRepository{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      ImageRepositoryName(image),
			Labels:    map[string]string{ManagedByLabel: ManagedByValue},
		},
		Spec: imagev1.ImageRepositorySpec{
			Image:              image,
			Interval:           metav1.Duration{Duration: b.ScanInterval},
			ServiceAccountName: auth.ServiceAccount,
		},
	}
	if auth.SecretName != "" {
		r.Spec.SecretRef = &meta.LocalObjectReference{Name: auth.SecretName}
	}
	return r
}

// ImagePolicy builds the policy for one container (FLX-5, FLX-6, FLX-7).
func (b Builder) ImagePolicy(d *appsv1.Deployment, container, repository string, p annotations.Policy) *imagev1.ImagePolicy {
	ip := &imagev1.ImagePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: d.Namespace,
			Name:      ImagePolicyName(d.Name, container),
			Labels:    map[string]string{ManagedByLabel: ManagedByValue},
			Annotations: map[string]string{
				b.WorkloadKey():  d.Name,
				b.ContainerKey(): container,
			},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: appsv1.SchemeGroupVersion.String(),
				Kind:       "Deployment",
				Name:       d.Name,
				UID:        d.UID,
				Controller: ptr.To(true),
			}},
		},
		Spec: imagev1.ImagePolicySpec{
			ImageRepositoryRef: meta.NamespacedObjectReference{Name: repository},
		},
	}
	switch {
	case p.SemVer != "":
		ip.Spec.Policy.SemVer = &imagev1.SemVerPolicy{Range: p.SemVer}
	case p.Numerical != "":
		ip.Spec.Policy.Numerical = &imagev1.NumericalPolicy{Order: p.Numerical}
	default:
		ip.Spec.Policy.Alphabetical = &imagev1.AlphabeticalPolicy{Order: p.Alphabetical}
	}
	if p.Filter != "" {
		ip.Spec.FilterTags = &imagev1.TagFilter{Pattern: p.Filter, Extract: p.Extract}
	}
	return ip
}

// NewestPolicy builds the policy that looks past a container's own: the same
// repository and tag filter with the range opened to every version. It is
// nil when the container's policy has no range to look past (FLX-17).
func (b Builder) NewestPolicy(d *appsv1.Deployment, container, repository string, p annotations.Policy) *imagev1.ImagePolicy {
	if p.SemVer == "" || strings.TrimSpace(p.SemVer) == "*" {
		return nil
	}
	p.SemVer = "*"
	ip := b.ImagePolicy(d, container, repository, p)
	ip.Name = NewestPolicyName(d.Name, container)
	return ip
}

// AutomationSubject is the subject line of the commits Flux's
// image-automation-controller makes on flux-retro's behalf (FLX-15).
const AutomationSubject = "flux-retro: update images"

// commitTemplate names the setter of every change, which is how a commit is
// traced back to a workload: the setter is "<namespace>:<policy>".
const commitTemplate = AutomationSubject + `

{{ range $_, $change := .Changed.Changes -}}
- {{ $change.Setter }}: {{ $change.OldValue }} -> {{ $change.NewValue }}
{{ end -}}
`

// Automation builds the ImageUpdateAutomation that pushes tag bumps for a
// source (FLX-9, FLX-10, FLX-11).
func (b Builder) Automation(namespace string, s Source) *autov1.ImageUpdateAutomation {
	return &autov1.ImageUpdateAutomation{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      AutomationName(s.GitRepository),
			Labels:    map[string]string{ManagedByLabel: ManagedByValue},
		},
		Spec: autov1.ImageUpdateAutomationSpec{
			Interval: metav1.Duration{Duration: b.AutomationInterval},
			SourceRef: autov1.CrossNamespaceSourceReference{
				Kind:      sourcev1.GitRepositoryKind,
				Name:      s.GitRepository.Name,
				Namespace: s.GitRepository.Namespace,
			},
			GitSpec: &autov1.GitSpec{
				Checkout: &autov1.GitCheckoutSpec{Reference: sourcev1.GitRepositoryRef{Branch: s.Branch}},
				Commit: autov1.CommitSpec{
					Author:          autov1.CommitUser{Name: b.Bot.Name, Email: b.Bot.Email},
					MessageTemplate: commitTemplate,
				},
				Push: &autov1.PushSpec{Branch: s.Branch},
			},
			PolicySelector: &metav1.LabelSelector{MatchLabels: map[string]string{ManagedByLabel: ManagedByValue}},
			Update:         &autov1.UpdateStrategy{Strategy: autov1.UpdateStrategySetters},
		},
	}
}
