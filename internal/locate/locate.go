// Package locate finds where in a Git tree a container's image tag is decided
// (docs/spec/03-git-writeback.md, LOC-*).
//
// It walks the same graph kustomize-controller builds from a Flux
// Kustomization's spec.path — kustomization files, their resources, patches
// and image overrides — rather than searching the repository for a name.
package locate

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	yaml "go.yaml.in/yaml/v3"

	"github.com/kingdonb/flux-retro/internal/imageref"
	"github.com/kingdonb/flux-retro/internal/yamledit"
)

// Reasons carried by *Error.
const (
	ReasonManifestNotFound    = "ManifestNotFound"
	ReasonAmbiguousManifest   = "AmbiguousManifest"
	ReasonContainerNotFound   = "ContainerNotFound"
	ReasonImageOverridden     = "ImageOverridden"
	ReasonUnsupportedPatch    = "UnsupportedPatch"
	ReasonKustomizationImages = "KustomizationImages"
	ReasonSubstituted         = "Substituted"
	ReasonDigestPinned        = "DigestPinned"
	ReasonInvalidPath         = "InvalidPath"

	// A workload rendered by a HelmRelease (LOC-14, LOC-15).
	ReasonAmbiguousValues     = "AmbiguousValues"
	ReasonValuesImageNotFound = "ValuesImageNotFound"
	ReasonValuesTagUnset      = "ValuesTagUnset"
	// ReasonValuesTagNotSeparate: the tag is part of one `image:` string, so
	// there is no line to take out of the values (GIT-18).
	ReasonValuesTagNotSeparate = "ValuesTagNotSeparate"
	ReasonPostRendered         = "PostRendered"

	// An object with one version line of its own (LOC-17, LOC-18).
	ReasonFollowsRange = "FollowsRange"
	ReasonVersionUnset = "VersionUnset"
)

// Kinds of document a workload is declared by.
const (
	KindDeployment = "Deployment"
	// The other kinds with a pod template (DSC-19).
	KindStatefulSet = "StatefulSet"
	KindDaemonSet   = "DaemonSet"
	KindCronJob     = "CronJob"

	KindHelmRelease = "HelmRelease"
	// KindOCIRepository is a chart: its version is the tag the OCIRepository
	// pulls (LOC-17).
	KindOCIRepository = "OCIRepository"
	// KindFluxInstance is Flux itself, installed by the Flux Operator: its
	// version is the one the FluxInstance asks for (LOC-18).
	KindFluxInstance = "FluxInstance"
)

// The single version line of a chart and of a FluxInstance, named where a
// Deployment names a container.
const (
	LineChart = "chart"
	LineFlux  = "flux"
)

// apiGroups is the API group each kind of document must have.
var apiGroups = map[string]string{
	KindHelmRelease:   "helm.toolkit.fluxcd.io/",
	KindOCIRepository: "source.toolkit.fluxcd.io/",
	KindFluxInstance:  "fluxcd.controlplane.io/",
}

// podKind is where a kind with a pod template keeps it.
type podKind struct {
	// api is the one apiVersion a document of the kind must have (LOC-4).
	api string
	// spec is the path to the pod spec (LOC-19).
	spec []string
}

var templateSpec = []string{"spec", "template", "spec"}

// podKinds are the kinds whose containers are found by name (LOC-6).
var podKinds = map[string]podKind{
	KindDeployment:  {api: "apps/v1", spec: templateSpec},
	KindStatefulSet: {api: "apps/v1", spec: templateSpec},
	KindDaemonSet:   {api: "apps/v1", spec: templateSpec},
	KindCronJob:     {api: "batch/v1", spec: []string{"spec", "jobTemplate", "spec", "template", "spec"}},
}

const maxDepth = 32

// Error is a refusal with a machine-readable reason.
type Error struct {
	Reason  string
	Message string
}

func (e *Error) Error() string { return e.Reason + ": " + e.Message }

func errf(reason, format string, args ...any) *Error {
	return &Error{Reason: reason, Message: fmt.Sprintf(format, args...)}
}

// Source is what the locator needs from the Flux Kustomization (DSC-7).
type Source struct {
	Path             string
	TargetNamespace  string
	NamePrefix       string
	NameSuffix       string
	OverriddenImages []string // image names in the Kustomization's spec.images
}

// Workload identifies the object to find in Git.
type Workload struct {
	// Kind is KindDeployment when empty, or another kind with a pod template
	// (DSC-19). KindHelmRelease is for containers a chart renders: Namespace
	// and Name are then the HelmRelease's (LOC-12).
	Kind       string
	Namespace  string
	Name       string
	Containers []string
	// Images is the image each container is running, by container name. A
	// HelmRelease's values are searched by it (LOC-13).
	Images map[string]string
}

// Site is the place that decides a container's tag.
type Site struct {
	File    string // slash-separated, relative to the repository root
	Doc     int
	Path    yamledit.Path
	TagOnly bool   // a kustomize newTag or a values tag, not a full image reference
	Image   string // image name Git produces (LOC-10)
	Tag     string // tag Git produces
	// Over is set when the site is in a patch whose value replaced another
	// one: the file that one is in. Taking the site's line out would leave
	// that value in force (DSC-18).
	Over string
}

// Result is the located workload.
type Result struct {
	File        string // manifest declaring the workload
	Doc         int
	Annotations map[string]string
	Sites       map[string]Site   // by container
	Errors      map[string]*Error // by container
}

// Find locates a workload's manifest and, per container, its tag site.
func Find(fsys fs.FS, src Source, w Workload) (*Result, *Error) {
	start := path.Clean(strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(src.Path)), "/"))
	// A path with ".." that climbs above the root is not silently clamped.
	if raw := path.Clean(strings.TrimSpace(src.Path)); raw == ".." || strings.HasPrefix(raw, "../") {
		return nil, errf(ReasonInvalidPath, "path %q escapes the repository", src.Path)
	}
	if start == "" {
		start = "."
	}
	if info, err := fs.Stat(fsys, start); err != nil || !info.IsDir() {
		return nil, errf(ReasonInvalidPath, "path %q is not a directory in the repository", src.Path)
	}

	kind := w.Kind
	if kind == "" {
		kind = KindDeployment
	}
	wk := &walker{fsys: fsys, kind: kind, onPath: map[string]bool{}}
	wk.dir(start, 0, true)

	var matches []candidate
	for _, c := range wk.found {
		name, ns := c.name, c.namespace
		for _, f := range c.chain {
			name = f.k.NamePrefix + name + f.k.NameSuffix
			if f.k.Namespace != "" {
				ns = f.k.Namespace
			}
		}
		name = src.NamePrefix + name + src.NameSuffix
		if src.TargetNamespace != "" {
			ns = src.TargetNamespace
		}
		if name == w.Name && (ns == "" || ns == w.Namespace) {
			matches = append(matches, c)
		}
	}
	switch len(matches) {
	case 0:
		e := errf(ReasonManifestNotFound, "no %s %s/%s is declared under %q", kind, w.Namespace, w.Name, src.Path)
		if len(wk.remote) > 0 {
			// LOC-2, DSC-18: say what was not looked into.
			e.Message += fmt.Sprintf(". Remote bases are not read (%s): what one declares cannot be changed from here, and a patch for it in this repository is not its document",
				strings.Join(wk.remote, ", "))
		}
		return nil, e
	case 1:
	default:
		var files []string
		for _, m := range matches {
			files = append(files, m.file)
		}
		sort.Strings(files)
		return nil, errf(ReasonAmbiguousManifest, "%s %s/%s is declared more than once: %s",
			kind, w.Namespace, w.Name, strings.Join(files, ", "))
	}

	c := matches[0]
	res := &Result{
		File: c.file, Doc: c.doc,
		Annotations: map[string]string{},
		Sites:       map[string]Site{},
		Errors:      map[string]*Error{},
	}
	if ann := yamledit.MapGet(yamledit.MapGet(c.root, "metadata"), "annotations"); ann != nil && ann.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(ann.Content); i += 2 {
			res.Annotations[ann.Content[i].Value] = ann.Content[i+1].Value
		}
	}
	overridden := map[string]bool{}
	for _, n := range src.OverriddenImages {
		overridden[n] = true
	}
	for _, name := range w.Containers {
		var site Site
		var err *Error
		switch kind {
		case KindHelmRelease:
			site, err = wk.valuesSite(c, name, w.Images[name])
		case KindOCIRepository, KindFluxInstance:
			site, err = wk.versionSite(c, kind, name)
		default:
			site, err = wk.site(c, name, overridden)
		}
		if err != nil {
			res.Errors[name] = err
		} else {
			res.Sites[name] = site
		}
	}
	return res, nil
}

// --- kustomization model -----------------------------------------------

type kustomization struct {
	Resources             []string `yaml:"resources"`
	Bases                 []string `yaml:"bases"`
	Components            []string `yaml:"components"`
	Namespace             string   `yaml:"namespace"`
	NamePrefix            string   `yaml:"namePrefix"`
	NameSuffix            string   `yaml:"nameSuffix"`
	Images                []kimage `yaml:"images"`
	Patches               []kpatch `yaml:"patches"`
	PatchesStrategicMerge []string `yaml:"patchesStrategicMerge"`
	PatchesJSON6902       []kpatch `yaml:"patchesJson6902"`
}

type kimage struct {
	Name    string `yaml:"name"`
	NewName string `yaml:"newName"`
	NewTag  string `yaml:"newTag"`
	Digest  string `yaml:"digest"`
}

type kpatch struct {
	Path   string   `yaml:"path"`
	Patch  string   `yaml:"patch"`
	Target *ktarget `yaml:"target"`
}

type ktarget struct {
	Kind               string `yaml:"kind"`
	Name               string `yaml:"name"`
	Namespace          string `yaml:"namespace"`
	LabelSelector      string `yaml:"labelSelector"`
	AnnotationSelector string `yaml:"annotationSelector"`
}

var kustomizationFiles = []string{"kustomization.yaml", "kustomization.yml", "Kustomization"}

type frame struct {
	dir  string
	file string
	k    kustomization
}

type candidate struct {
	file      string
	doc       int
	root      *yaml.Node
	name      string
	namespace string
	chain     []*frame // innermost first
}

// --- walk --------------------------------------------------------------

type walker struct {
	fsys   fs.FS
	kind   string
	stack  []*frame // outermost first
	onPath map[string]bool
	found  []candidate
	// remote lists the entries that were skipped because they are not in
	// the repository (LOC-2).
	remote []string
}

func (w *walker) kustomizationFile(dir string) string {
	for _, name := range kustomizationFiles {
		p := path.Join(dir, name)
		if info, err := fs.Stat(w.fsys, p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

// dir walks a directory. plainOK allows the Flux behaviour of treating a
// directory without a kustomization file as a pile of manifests (LOC-3).
func (w *walker) dir(dir string, depth int, plainOK bool) {
	if depth > maxDepth || w.onPath[dir] {
		return
	}
	w.onPath[dir] = true
	defer delete(w.onPath, dir)

	if file := w.kustomizationFile(dir); file != "" {
		w.kustomization(dir, file, depth)
	} else if plainOK {
		w.plain(dir, depth)
	}
}

func (w *walker) kustomization(dir, file string, depth int) {
	data, err := fs.ReadFile(w.fsys, file)
	if err != nil {
		return
	}
	f := &frame{dir: dir, file: file}
	if yaml.Unmarshal(data, &f.k) != nil {
		return
	}
	w.stack = append(w.stack, f)
	defer func() { w.stack = w.stack[:len(w.stack)-1] }()

	entries := append(append(append([]string{}, f.k.Resources...), f.k.Bases...), f.k.Components...)
	for _, entry := range entries {
		p, ok := localPath(dir, entry)
		if !ok {
			if isRemote(entry) && !slices.Contains(w.remote, withoutUser(entry)) {
				w.remote = append(w.remote, withoutUser(entry))
			}
			continue
		}
		info, err := fs.Stat(w.fsys, p)
		switch {
		case err != nil:
		case info.IsDir():
			w.dir(p, depth+1, false)
		default:
			w.manifest(p)
		}
	}
}

func (w *walker) plain(dir string, depth int) {
	entries, err := fs.ReadDir(w.fsys, dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		p := path.Join(dir, name)
		// Stat rather than trust the entry type: a symlink is resolved by the
		// filesystem, which refuses links that leave the repository (LOC-11).
		info, err := fs.Stat(w.fsys, p)
		if err != nil {
			continue
		}
		switch {
		case info.IsDir():
			if !strings.HasPrefix(name, ".") {
				w.dir(p, depth+1, true)
			}
		case strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml"):
			w.manifest(p)
		}
	}
}

func (w *walker) manifest(file string) {
	data, err := fs.ReadFile(w.fsys, file)
	if err != nil {
		return
	}
	docs, err := yamledit.Parse(data)
	if err != nil {
		return
	}
	for i, doc := range docs {
		root := yamledit.Root(doc)
		if !isKind(root, w.kind) {
			continue
		}
		meta := yamledit.MapGet(root, "metadata")
		chain := make([]*frame, len(w.stack))
		for j, f := range w.stack {
			chain[len(w.stack)-1-j] = f
		}
		w.found = append(w.found, candidate{
			file: file, doc: i, root: root,
			name: scalar(meta, "name"), namespace: scalar(meta, "namespace"),
			chain: chain,
		})
	}
}

// isRemote reports whether a kustomization entry names something outside
// the repository: a URL or a remote base.
func isRemote(entry string) bool {
	entry = strings.TrimSpace(entry)
	return strings.Contains(entry, "://") || strings.HasPrefix(entry, "git@") ||
		strings.Contains(entry, "?ref=") || strings.HasPrefix(entry, "github.com/")
}

// withoutUser is a remote entry as a message may show it: without the user
// and password a URL can carry.
func withoutUser(entry string) string {
	entry = strings.TrimSpace(entry)
	scheme, rest, ok := strings.Cut(entry, "://")
	if !ok {
		return entry
	}
	host, tail, _ := strings.Cut(rest, "/")
	if i := strings.LastIndex(host, "@"); i >= 0 {
		host = host[i+1:]
	}
	if tail != "" {
		host += "/" + tail
	}
	return scheme + "://" + host
}

// localPath resolves a kustomization entry to a path inside the repository.
func localPath(dir, entry string) (string, bool) {
	entry = strings.TrimSpace(entry)
	if entry == "" || isRemote(entry) || path.IsAbs(entry) {
		return "", false
	}
	p := path.Clean(path.Join(dir, entry))
	if p == ".." || strings.HasPrefix(p, "../") || !fs.ValidPath(p) {
		return "", false
	}
	return p, true
}

// isKind reports whether a document declares the kind of workload looked for
// (LOC-4, LOC-12, LOC-17, LOC-18). A kind that is not known matches nothing.
func isKind(root *yaml.Node, kind string) bool {
	if scalar(root, "kind") != kind {
		return false
	}
	api := scalar(root, "apiVersion")
	if group, ok := apiGroups[kind]; ok {
		return strings.HasPrefix(api, group)
	}
	pk, ok := podKinds[kind]
	return ok && api == pk.api
}

func scalar(m *yaml.Node, key string) string {
	if v := yamledit.MapGet(m, key); v != nil && v.Kind == yaml.ScalarNode {
		return v.Value
	}
	return ""
}

// --- per-container site ------------------------------------------------

// containerImage finds a container's image scalar in a document or patch of
// a kind with a pod template, under that kind's pod spec (LOC-6, LOC-19).
func containerImage(root *yaml.Node, kind, container string) (yamledit.Path, string, bool) {
	podSpec := podKinds[kind].spec
	if podSpec == nil {
		return nil, "", false
	}
	spec := root
	for _, key := range podSpec {
		spec = yamledit.MapGet(spec, key)
	}
	for _, list := range []string{"containers", "initContainers"} {
		seq := yamledit.MapGet(spec, list)
		if seq == nil || seq.Kind != yaml.SequenceNode {
			continue
		}
		for _, el := range seq.Content {
			if scalar(el, "name") != container {
				continue
			}
			img := yamledit.MapGet(el, "image")
			if img == nil || img.Kind != yaml.ScalarNode {
				continue
			}
			p := append(yamledit.Keys(podSpec...),
				yamledit.Key(list), yamledit.Match("name", container), yamledit.Key("image"))
			return p, img.Value, true
		}
	}
	return nil, "", false
}

func (w *walker) site(c candidate, container string, overridden map[string]bool) (Site, *Error) {
	p, value, ok := containerImage(c.root, w.kind, container)
	if !ok {
		return Site{}, errf(ReasonContainerNotFound, "container %q has no image in %s", container, c.file)
	}
	site := Site{File: c.file, Doc: c.doc, Path: p}
	ref := imageref.Parse(value)

	names := map[string]bool{c.name: true}
	cur := c.name
	for _, f := range c.chain {
		// Patches run before the image transformer inside one kustomization.
		for _, pt := range f.patches() {
			moved, err := w.applyPatch(f, pt, names, container)
			if err != nil {
				return Site{}, err
			}
			if moved != nil {
				site, value = moved.site, moved.value
				ref = imageref.Parse(value)
			}
		}
		for i, img := range f.k.Images {
			if img.Name != ref.Name {
				continue
			}
			if img.Digest != "" {
				return Site{}, errf(ReasonImageOverridden, "%s pins %s by digest", f.file, img.Name)
			}
			if img.NewName != "" {
				ref.Name = img.NewName
			}
			switch {
			case img.NewTag != "":
				site = Site{
					File: f.file, Doc: 0, TagOnly: true,
					Path: yamledit.Path{yamledit.Key("images"), yamledit.Index(i), yamledit.Key("newTag")},
				}
				ref.Tag, value = img.NewTag, img.NewTag
			case img.NewName != "" && !site.TagOnly:
				return Site{}, errf(ReasonImageOverridden,
					"%s renames %s to %s without setting newTag, so a marker on the manifest would undo the rename",
					f.file, img.Name, img.NewName)
			}
		}
		cur = f.k.NamePrefix + cur + f.k.NameSuffix
		names[cur] = true
	}

	switch {
	case overridden[ref.Name]:
		return Site{}, errf(ReasonKustomizationImages, "image %s is overridden by the Flux Kustomization's spec.images", ref.Name)
	case strings.Contains(value, "${"):
		return Site{}, errf(ReasonSubstituted, "image %q uses variable substitution", value)
	case ref.Digest != "":
		return Site{}, errf(ReasonDigestPinned, "image %q is pinned by digest", value)
	}
	site.Image, site.Tag = ref.Name, ref.Tag
	return site, nil
}

type patchSource struct {
	file   string // "" for inline
	inline string
	target *ktarget
	json   bool // declared as JSON6902
}

func (f *frame) patches() []patchSource {
	var out []patchSource
	for _, s := range f.k.PatchesStrategicMerge {
		if strings.Contains(s, "\n") || strings.Contains(s, ": ") {
			out = append(out, patchSource{inline: s})
		} else {
			out = append(out, patchSource{file: s})
		}
	}
	for _, p := range f.k.PatchesJSON6902 {
		out = append(out, patchSource{file: p.Path, inline: p.Patch, target: p.Target, json: true})
	}
	for _, p := range f.k.Patches {
		out = append(out, patchSource{file: p.Path, inline: p.Patch, target: p.Target})
	}
	return out
}

type moved struct {
	site  Site
	value string
}

// jsonImagePaths are, by kind, the paths of a JSON6902 operation that can set
// a container's image (LOC-9, LOC-19).
var jsonImagePaths = func() map[string]*regexp.Regexp {
	out := map[string]*regexp.Regexp{}
	for kind, pk := range podKinds {
		out[kind] = regexp.MustCompile(`^/` + strings.Join(pk.spec, "/") + `/(containers|initContainers)(/[^/]+(/image)?)?$`)
	}
	return out
}()

// patchDocs reads a patch: its documents, the file it is in ("" when inline)
// and how to name it in a message.
func (w *walker) patchDocs(f *frame, pt patchSource) (docs []*yaml.Node, file, where string) {
	var data []byte
	if pt.file != "" {
		p, ok := localPath(f.dir, pt.file)
		if !ok {
			return nil, "", ""
		}
		b, err := fs.ReadFile(w.fsys, p)
		if err != nil {
			return nil, "", ""
		}
		data, file = b, p
	} else {
		data = []byte(pt.inline)
	}
	docs, err := yamledit.Parse(data)
	if err != nil {
		return nil, "", ""
	}
	where = file
	if where == "" {
		where = "an inline patch in " + f.file
	}
	return docs, file, where
}

// applyPatch reports whether a patch sets the container's image. A file-based
// strategic-merge patch moves the site (LOC-7); anything else that touches
// the image is refused (LOC-9). A patch counts when it is for the workload's
// kind: one for a Deployment says nothing about a StatefulSet of that name.
func (w *walker) applyPatch(f *frame, pt patchSource, names map[string]bool, container string) (*moved, *Error) {
	docs, file, where := w.patchDocs(f, pt)

	var result *moved
	for i, doc := range docs {
		root := yamledit.Root(doc)
		if root == nil {
			continue
		}
		if root.Kind == yaml.SequenceNode { // JSON6902 operations
			if !targetMatches(pt.target, w.kind, names, false) {
				continue
			}
			for _, op := range root.Content {
				if re := jsonImagePaths[w.kind]; re != nil && re.MatchString(scalar(op, "path")) {
					return nil, errf(ReasonUnsupportedPatch, "%s sets container images with a JSON patch", where)
				}
			}
			continue
		}
		if pt.json || root.Kind != yaml.MappingNode {
			continue
		}
		// Strategic-merge patch.
		if pt.target != nil {
			if !targetMatches(pt.target, w.kind, names, true) {
				continue
			}
		} else if scalar(root, "kind") != w.kind || !names[scalar(yamledit.MapGet(root, "metadata"), "name")] {
			continue
		}
		p, value, ok := containerImage(root, w.kind, container)
		if !ok {
			continue
		}
		if file == "" {
			return nil, errf(ReasonUnsupportedPatch, "%s sets the image of container %q", where, container)
		}
		result = &moved{site: Site{File: file, Doc: i, Path: p}, value: value}
	}
	return result, nil
}

// targetMatches evaluates a kustomize patch target against the workload.
// Selectors that cannot be evaluated here count as a match, so that a patch
// which might apply is never ignored.
func targetMatches(t *ktarget, kind string, names map[string]bool, nilMatches bool) bool {
	if t == nil {
		return nilMatches
	}
	if t.Kind != "" && t.Kind != kind {
		return false
	}
	if t.Name != "" {
		re, err := regexp.Compile("^(?:" + t.Name + ")$")
		if err != nil {
			return true
		}
		matched := false
		for n := range names {
			matched = matched || re.MatchString(n)
		}
		if !matched {
			return false
		}
	}
	return true
}
