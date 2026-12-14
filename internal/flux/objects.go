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
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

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

// AppliedFromKey is the annotation on an ImageUpdateAutomation that names
// the GitRepository its workloads are applied from, when that is not the one
// it pushes with (FLX-10).
func (b Builder) AppliedFromKey() string { return b.Annotations.Key("applied-from") }

// CapKey is the annotation that keeps the cap a policy was narrowed to.
func (b Builder) CapKey() string { return b.Annotations.Key("cap") }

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

// RegistryAuthFor inherits registry credentials from a pod workload's pod
// spec (FLX-4).
func RegistryAuthFor(spec *corev1.PodSpec) RegistryAuth {
	if len(spec.ImagePullSecrets) > 0 && spec.ImagePullSecrets[0].Name != "" {
		return RegistryAuth{SecretName: spec.ImagePullSecrets[0].Name}
	}
	return RegistryAuth{ServiceAccount: spec.ServiceAccountName}
}

// ScanExclusions are the tags a scan leaves out (FLX-20). The first is
// Flux's own default, which a list of our own would otherwise replace. The
// second is how a registry names what is attached to an image or a chart:
// a signature, an attestation, an SBOM, each a tag made of the digest it
// belongs to. None of them is a version anyone could run.
var ScanExclusions = []string{`^.*\.sig$`, `^sha256-[a-f0-9]{64}(\..+)?$`}

var attachment = regexp.MustCompile(ScanExclusions[1])

// IsVersionTag reports whether a tag could be a version of the image, and
// not something attached to one (FLX-20).
func IsVersionTag(tag string) bool {
	return !attachment.MatchString(tag) && !strings.HasSuffix(tag, ".sig")
}

// ImageRepository builds the scanner for an image name (FLX-1, FLX-3,
// FLX-20).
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
			ExclusionList:      append([]string(nil), ScanExclusions...),
		},
	}
	if auth.SecretName != "" {
		r.Spec.SecretRef = &meta.LocalObjectReference{Name: auth.SecretName}
	}
	return r
}

// ImagePolicy builds the policy for one container (FLX-5, FLX-6, FLX-7).
func (b Builder) ImagePolicy(d *appsv1.Deployment, container, repository string, p annotations.Policy) *imagev1.ImagePolicy {
	return b.Policy(ForDeployment(d), container, repository, p)
}

// Policy builds the policy for one version line of a workload (FLX-5,
// FLX-6, FLX-7, FLX-18).
func (b Builder) Policy(w *Workload, line, repository string, p annotations.Policy) *imagev1.ImagePolicy {
	p = Capped(p, w.Cap) // FLX-19
	ip := &imagev1.ImagePolicy{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: w.Namespace(),
			Name:      w.PolicyName(line),
			Labels:    map[string]string{ManagedByLabel: ManagedByValue},
			Annotations: map[string]string{
				b.WorkloadKey():  w.ID(),
				b.ContainerKey(): line,
			},
			OwnerReferences: []metav1.OwnerReference{w.owner()},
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
	if w.Cap != "" {
		ip.Annotations[b.CapKey()] = w.Cap
	}
	return ip
}

// NewestPolicy builds the policy that looks past a container's own: the same
// repository and tag filter with the range opened to every version. It is
// nil when the container's policy has no range to look past (FLX-17).
func (b Builder) NewestPolicy(d *appsv1.Deployment, container, repository string, p annotations.Policy) *imagev1.ImagePolicy {
	return b.Newest(ForDeployment(d), container, repository, p)
}

// Newest is NewestPolicy for one version line of any workload.
func (b Builder) Newest(w *Workload, line, repository string, p annotations.Policy) *imagev1.ImagePolicy {
	// A capped policy has something to look past whatever its range.
	if p.SemVer == "" || (strings.TrimSpace(p.SemVer) == "*" && w.Cap == "") {
		return nil
	}
	p.SemVer = "*"
	open := *w
	open.Cap = ""
	ip := b.Policy(&open, line, repository, p)
	ip.Name = w.NewestPolicyName(line)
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
	push := s.Pusher()
	var notes map[string]string
	if push != s.GitRepository {
		notes = map[string]string{b.AppliedFromKey(): s.GitRepository.String()}
	}
	return &autov1.ImageUpdateAutomation{
		ObjectMeta: metav1.ObjectMeta{
			Annotations: notes,
			Namespace:   namespace,
			Name:        AutomationName(s.GitRepository),
			Labels:      map[string]string{ManagedByLabel: ManagedByValue},
		},
		Spec: autov1.ImageUpdateAutomationSpec{
			Interval: metav1.Duration{Duration: b.AutomationInterval},
			SourceRef: autov1.CrossNamespaceSourceReference{
				Kind:      sourcev1.GitRepositoryKind,
				Name:      push.Name,
				Namespace: push.Namespace,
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
