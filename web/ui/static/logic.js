// Pure UI logic: no DOM, no network. Everything the page decides — what is
// listed, which controls are usable and why, what a confirmation says, what a
// request looks like — lives here so it can be tested with `node --test`.

// ABOUT is what every view says about flux-retro itself, beside its name
// (UI-29): a label, what the label means, and where the same automation is
// written by hand. It is the same for everyone and takes nothing from the
// API.
export const ABOUT = Object.freeze({
  label: "vibe coded",
  title:
    "flux-retro is vibe coded: a theatrical prop, training wheels for the image automation that ships inside Flux. " +
    "It is not offered as a product to depend on. Help with it is best effort, and nobody should plan around it being maintained. " +
    "This link shows how to do the same without flux-retro.",
  link: "https://github.com/kingdonb/flux-retro/blob/main/docs/without-flux-retro.md",
});

export const DEFAULT_POLICY = "semver:*";

export const STATUS_LABELS = {
  untracked: "Not tracked",
  scanning: "Scanning",
  error: "Scan failed",
  "up-to-date": "Up to date",
  "update-available": "Update available",
  automated: "Automated",
};

// Human explanations for the reasons a workload cannot be written back.
const SOURCE_REASONS = {
  Unmanaged: "Not applied by a Flux Kustomization",
  HelmManaged: "Rendered by a Helm release that is not a HelmRelease on this cluster",
  UnsupportedSource: "Source is not a GitRepository",
  UnsupportedRef: "GitRepository does not track a branch",
  UnsupportedProvider: "Git provider is not supported",
  DigestPinned: "Pinned by digest: there is no version in Git to follow",
  VersionUnset: "No version is pinned in Git",
  UnsupportedRegistry: "Flux is installed from a registry whose releases flux-retro does not follow",
  // DSC-21: one controller of a bootstrapped Flux is not upgraded alone.
  FluxBootstrap: "Part of Flux, installed by flux bootstrap: run flux bootstrap again to upgrade it",
};

export function shortSHA(sha) {
  return (sha || "").slice(0, 7);
}

// repoLabel shortens a repository URL for display and never shows
// credentials that may be embedded in it.
export function repoLabel(url) {
  if (!url) return "";
  let s = url.replace(/^[a-z+]+:\/\//i, "");
  const at = s.indexOf("@");
  const slash = s.indexOf("/");
  if (at >= 0 && (slash < 0 || at < slash)) s = s.slice(at + 1);
  return s.replace(/\.git$/, "");
}

// SOURCE_STATES are the verdicts of Setup's push step in words (UI-25).
export const SOURCE_STATES = {
  ok: "can push",
  "no-credentials": "no credentials",
  "no-access": "secret not readable",
  denied: "read-only key",
  refused: "last commit refused",
  error: "check failed",
};

// pushesWith says whose credentials a Setup entry was checked with (UI-25):
// the verdict is about a GitRepository's credentials, never about a branch,
// so the line names the GitRepository Flux deploys from, the one pushed with
// when that is another, and the secret, or that there is none.
export function pushesWith(src) {
  const secret = src.secret ? `secret ${src.secret}` : "no credentials";
  if (src.pushWith) {
    return `Flux deploys from GitRepository ${src.gitRepository}, which has no credentials; commits are pushed with GitRepository ${src.pushWith} (${secret}).`;
  }
  return `Flux deploys from GitRepository ${src.gitRepository}, and commits are pushed with its credentials (${secret}).`;
}

// repoShort is repoLabel cut down for a narrow place: the host and the last
// two path segments.
export function repoShort(url) {
  const parts = repoLabel(url).split("/");
  if (parts.length <= 4) return parts.join("/");
  return [parts[0], "…", ...parts.slice(-2)].filter((p, i) => i > 0 || p).join("/");
}

// ---- the Deploy table (UI-1) ----

// ---- kinds of row (UI-18) ----

// A row is a pod workload (a Deployment, StatefulSet, DaemonSet or CronJob,
// UI-31), or something with one version line: a chart (the OCIRepository a
// HelmRelease takes it from) or a FluxInstance.
const KIND_WORDS = {
  Deployment: "deployment",
  StatefulSet: "statefulset",
  DaemonSet: "daemonset",
  CronJob: "cronjob",
  OCIRepository: "chart",
  FluxInstance: "flux",
  HelmRelease: "helmrelease",
};
const POD_KINDS = new Set(["Deployment", "StatefulSet", "DaemonSet", "CronJob"]);

export function kindOf(w) {
  return (w && w.kind) || "Deployment";
}

// hasContainers says a row is a pod workload: its lines are the containers
// of its pod template, and a HelmRelease may render it.
export function hasContainers(w) {
  return POD_KINDS.has(kindOf(w));
}

// workloadId is how a workload is named in the table: the namespace and kind
// are context, the name is what the eye looks for.
export function workloadId(w) {
  const prefix = `${w.namespace}:${KIND_WORDS[kindOf(w)] || "deployment"}/`;
  return { prefix, name: w.name, text: prefix + w.name };
}

// workloadKey tells rows apart. A chart and the Deployment it renders often
// share a name, so other kinds carry theirs; a name holds no colon.
export function workloadKey(w) {
  const kind = kindOf(w);
  return kind === "Deployment" ? `${w.namespace}/${w.name}` : `${w.namespace}/${KIND_WORDS[kind]}:${w.name}`;
}

// workloadLabel names a workload in a sentence, the way commits do.
export function workloadLabel(w) {
  const name = `${w.namespace}/${w.name}`;
  const kind = kindOf(w);
  if (kind === "OCIRepository") return "chart " + name;
  if (kind === "FluxInstance") return "Flux " + name;
  // A Deployment goes by its name alone; another kind says which (UI-31).
  return kind !== "Deployment" && POD_KINDS.has(kind) ? `${KIND_WORDS[kind]} ${name}` : name;
}

// versionLine says what a row's version is and where Git keeps it.
function versionLine(w) {
  return (
    { OCIRepository: "the chart version (spec.ref.tag)", FluxInstance: "the Flux version (spec.distribution.version)" }[kindOf(w)] ||
    "the image line"
  );
}

// followsNote explains a row that follows a range by itself (UI-19). That is
// automation already, of a simpler kind: nothing to set up, and no commit
// per upgrade. flux-retro shows it and does not offer to replace it.
export function followsNote(w) {
  return (
    `Follows the range ${w.follows}: Flux installs each new version in it by itself, with no commit. ` +
    "That is automation in its simplest form. For a Git history of what ran when, pin one version in Git and automate it here."
  );
}

// imageShort drops the registry host, which is rarely what tells two images
// apart.
export function imageShort(image) {
  const parts = (image || "").split("/");
  if (parts.length > 1 && /[.:]|^localhost$/.test(parts[0])) parts.shift();
  return parts.join("/");
}

// tagState says how a container's running tag compares with the latest tag
// its policy selects: "current", "behind", or "plain" when that is unknown.
export function tagState(c) {
  if (!c.latest || !c.tag) return "plain";
  return c.latest === c.tag ? "current" : "behind";
}

// latestCell is what the "Latest tag" column shows for a container.
export function latestCell(w, c, setup) {
  if (!w.tracked) return { kind: "none", text: "" };
  if (!c.selected) return { kind: "note", text: "not selected" };
  // Nothing scans until the image controllers and flux-retro's own
  // controller run; "Scanning…" would be a promise nobody keeps.
  if (setup && setup.controllerRunning === false) return { kind: "note", text: "Waiting for setup", title: "Flux is not scanning images yet. See Setup." };
  if (c.needsCredentials) return { kind: "error", text: "Needs credentials", title: credentialsNote(c) };
  if (c.status === "error") return { kind: "error", text: "Scan failed", title: c.message || "" };
  if (!c.latest) return { kind: "note", text: "Scanning…" };
  if (c.latest === c.tag) return { kind: "none", text: "" };
  return { kind: "tag", text: c.latest };
}

// FLUX_IMAGE_GUIDE is where Flux explains scanning an image that needs
// credentials. flux-retro links there and does not restate it.
export const FLUX_IMAGE_GUIDE = "https://fluxcd.io/flux/guides/image-update/";

// credentialsNote says what to do about an image Flux may not list the tags
// of. flux-retro sets up scanning for public images; anything more is done
// with Flux itself (UI-16).
export function credentialsNote(c) {
  return (
    `Flux cannot list the tags of ${c.image} without credentials, so flux-retro cannot automate it. ` +
    "flux-retro sets up scanning for public images and passes on the workload's first imagePullSecret, nothing more. " +
    "To automate this one, write its ImageRepository with the credentials it needs, an ImagePolicy and the marker yourself: Flux's image update guide shows how."
  );
}

// newerNote is the hint that a later version exists than the policy selects
// (UI-15): the range holds the workload back, and that should be visible.
export function newerNote(w, c) {
  if (!w.tracked || !c.selected || !c.newest) return null;
  const policy = c.policy || "the policy";
  const cap = w.flux && w.flux.cap;
  if (kindOf(w) === "FluxInstance" && cap && laterVersion(c.newest, cap)) {
    // Not the range but the operator holds Flux back (UI-20).
    return {
      tag: c.newest,
      text: `newer: ${c.newest}`,
      title: `Flux ${c.newest} is out, and the Flux Operator that runs installs up to ${cap}. Upgrade the operator first.`,
    };
  }
  return {
    tag: c.newest,
    text: `newer: ${c.newest}`,
    title: `${c.newest} is a later version than ${policy} selects. Widen the policy to follow it, or release it by hand.`,
  };
}

// workloadKinds classifies a workload for the summary and the filter. A
// workload can be in more than one bucket.
export function workloadKinds(w) {
  if (isRelease(w)) return releaseKinds(w);
  const kinds = new Set();
  // A reason that only says how things are is no problem (FLX-21); a
  // release, chart or FluxInstance that has failed is one (DSC-16, DSC-22).
  const problems = (w.reasons || []).some((r) => !r.waiting && !r.info) || !!failure(w);
  if (w.invalid || problems || w.containers.some((c) => c.status === "error")) kinds.add("problems");
  // Following a range is automation too, done by Flux alone (UI-19).
  if (w.automated || w.follows) kinds.add("automated");
  if (w.locked) kinds.add("locked");
  // An update counts where it is offered: not for an image that comes with
  // its release's chart (UI-23).
  if (!w.follows && !chartLed(w) && w.containers.some((c) => c.status === "update-available" && !notByTag(c))) kinds.add("updates");
  if (!w.tracked && !w.invalid && !w.follows) kinds.add("untracked");
  return kinds;
}

export const KINDS = [
  ["all", "Workloads"],
  ["automated", "Automated"],
  ["locked", "Locked"],
  ["updates", "Updates available"],
  ["problems", "Problems"],
  ["untracked", "Not tracked"],
];

// summary counts the workloads in each bucket, for the tiles that head the
// Deploy view.
export function summary(workloads) {
  const counts = { all: workloads.length, automated: 0, locked: 0, updates: 0, problems: 0, untracked: 0 };
  for (const w of workloads) for (const k of workloadKinds(w)) counts[k]++;
  return counts;
}

// filterWorkloads narrows the list by free text and bucket. Every
// whitespace-separated term must match the namespace, name, a container
// name, an image or a tag.
export function filterWorkloads(workloads, { text = "", kind = "all" } = {}) {
  const terms = text.toLowerCase().split(/\s+/).filter(Boolean);
  return workloads.filter((w) => {
    if (kind !== "all" && !workloadKinds(w).has(kind)) return false;
    const hay = [w, ...(isRelease(w) ? members(w) : [])]
      .flatMap((m) => [m.namespace, m.name, KIND_WORDS[kindOf(m)], ...(m.containers || []).flatMap((c) => [c.name, c.image, c.tag])])
      .join(" ")
      .toLowerCase();
    return terms.every((t) => hay.includes(t));
  });
}

// ---- HelmReleases (UI-21, UI-22, UI-23) ----
//
// A HelmRelease has up to two lines in Git that move: its chart's version
// and an image tag in its values. They are one thing to the person looking
// at the table, so they are one row, and one of the two upgrades it.

const CHART_DEFAULT =
  "The values of the HelmRelease set no tag for this image: the chart decides it, and it comes with the chart's version.";

// notByTag says why the tag of a container's image is not changed in the
// values of its HelmRelease: they name the image in a shape flux-retro does
// not read (UI-30), with the way out, or they set no tag for it and the
// chart decides. "" when the values hold the tag, and for a container no
// chart renders.
export function notByTag(c) {
  return c.valuesHint || (c.chartDefault ? CHART_DEFAULT : "");
}

// allNotByTag is that for a whole workload: why none of its images can be
// automated by tag. A shape that is not read comes first, since it is the
// one that can be mended in the values.
function allNotByTag(containers) {
  if (containers.length === 0 || !containers.every(notByTag)) return "";
  const unread = containers.find((c) => c.valuesHint);
  return unread ? unread.valuesHint : CHART_DEFAULT;
}

// chartLed says, for a pod workload a HelmRelease renders, that the release
// is upgraded through its chart already, and how (WEB-19). "" when it is
// not: then an image tag may be what is automated.
export function chartLed(w) {
  const c = w && w.chart;
  if (!c || !hasContainers(w)) return "";
  const name = `${c.namespace}/${c.name}`;
  if (c.follows) return `Comes with the chart: ${name} follows the range ${c.follows}, and Flux upgrades the release with it.`;
  if (c.automated) return `Comes with the chart: ${name} is automated, and Flux upgrades the release with it.`;
  return "";
}

// isRelease tells a HelmRelease's row from a workload's.
export function isRelease(r) {
  return !!r && r.kind === "HelmRelease" && Array.isArray(r.images);
}

// members are the workloads a row is made of: itself, or for a HelmRelease
// its chart and the pod workloads it renders.
export function members(r) {
  return isRelease(r) ? [r.chart, ...r.images].filter(Boolean) : [r];
}

// rows turns the workloads into the table's rows (UI-21): a pod workload a
// HelmRelease renders, of any kind, and the chart it installs become lines of that
// release's row. A chart several releases install is a line of each.
export function rows(workloads) {
  const releases = new Map();
  const out = [];
  const releaseOf = (id) => {
    let r = releases.get(id);
    if (!r) {
      const cut = id.indexOf("/");
      r = { kind: "HelmRelease", namespace: id.slice(0, cut), name: id.slice(cut + 1), chart: null, images: [] };
      releases.set(id, r);
      out.push(r);
    }
    return r;
  };
  for (const w of workloads || []) {
    if (hasContainers(w) && w.source && w.source.helmRelease) releaseOf(w.source.helmRelease).images.push(w);
    else if (kindOf(w) === "OCIRepository" && (w.usedBy || []).length > 0) for (const id of w.usedBy) releaseOf(id).chart = w;
    else out.push(w);
  }
  const word = (r) => KIND_WORDS[kindOf(r)] || "";
  return out.sort(
    (a, b) => a.namespace.localeCompare(b.namespace) || a.name.localeCompare(b.name) || word(a).localeCompare(word(b)),
  );
}

// flatten is the workloads of some rows, each once.
export function flatten(list) {
  const seen = new Set();
  const out = [];
  for (const m of (list || []).flatMap(members)) {
    const key = workloadKey(m);
    if (!seen.has(key)) {
      seen.add(key);
      out.push(m);
    }
  }
  return out;
}

// findRow is the row an address leads to: its own, or for a HelmRelease
// that of any of its lines.
export function findRow(list, key) {
  return (list || []).find((r) => workloadKey(r) === key) || (list || []).find((r) => isRelease(r) && members(r).some((m) => workloadKey(m) === key)) || null;
}

// rowLines are the lines of a row, each with the workload it belongs to:
// for a HelmRelease the chart first, then each image.
export function rowLines(r) {
  if (!isRelease(r)) return r.containers.map((c) => ({ w: r, c, label: r.containers.length > 1 ? (c.init ? "init container " : "container ") + c.name : "" }));
  const several = r.images.reduce((n, w) => n + w.containers.length, 0) > 1;
  // Two workloads of one name and different kinds say which is which (UI-31).
  const named = (w) => (r.images.filter((x) => x.name === w.name).length > 1 ? `${KIND_WORDS[kindOf(w)]} ${w.name}` : w.name);
  return [
    ...(r.chart ? r.chart.containers.map((c) => ({ w: r.chart, c, label: "chart" })) : []),
    ...r.images.flatMap((w) =>
      // A line that shares its place in the values names the line it is
      // updated with (FLX-21).
      w.containers.map((c) => ({ w, c, label: (several ? `image · ${named(w)}/${c.name}` : "image") + (c.sharedWith ? ` · updated with ${c.sharedWith}` : "") })),
    ),
  ];
}

// releaseKinds classifies a HelmRelease for the summary and the filter: it
// counts once, whatever its lines are.
function releaseKinds(r) {
  const each = members(r).map(workloadKinds);
  const kinds = new Set();
  for (const k of ["problems", "automated", "locked", "updates"]) if (each.some((s) => s.has(k))) kinds.add(k);
  if (each.length > 0 && each.every((s) => s.has("untracked"))) kinds.add("untracked");
  return kinds;
}

// releaseWays are the two ways a HelmRelease can be automated, in the order
// they are offered (UI-22): the chart's version, which is the one to
// prefer, then the image tag. Each says what it does, whether it is on,
// whether it can be chosen and why not, and which workload carries it.
export function releaseWays(r) {
  const chart = r.chart;
  const pinned = r.images.flatMap((w) => w.containers.filter((c) => !notByTag(c)).map((c) => ({ w, c })));
  const imageOn = r.images.some((w) => w.automated);

  const byChart = {
    way: "chart",
    title: "The chart version",
    recommended: true,
    w: chart,
    on: !!chart && (!!chart.automated || !!chart.follows),
    enabled: false,
    reason: "",
    text:
      "Flux follows new versions of the chart and upgrades the release to each. " +
      "A chart version brings the image it was released with, so one line in Git moves the whole release.",
    caveats: [],
    // unpin is the offer to take image tags out of the values (UI-24).
    unpin: null,
  };
  if (!chart) {
    byChart.reason = "This release does not take its chart from an OCIRepository that flux-retro follows, so there is no chart version in Git to automate.";
  } else if (chart.follows) {
    byChart.reason = followsNote(chart);
  } else if (!chart.automated) {
    const ctl = controls(chart).automate;
    byChart.enabled = ctl.enabled;
    byChart.reason = ctl.enabled ? "" : ctl.reason;
  }
  if (chart && !chart.follows) {
    // A tag in a line of its own can go in the same commit (UI-24). Any
    // other is said, with why it has to be taken out by hand.
    const removable = pinned.filter(({ w, c }) => c.pin === "tag" && !w.locked);
    for (const { w, c } of pinned.filter((x) => !removable.includes(x))) {
      const why =
        c.pin === "tag"
          ? "The release is locked, and a lock holds its image where it is."
          : c.pin === "image"
            ? "It is written as one string with the image's name, so it has to be taken out by hand."
            : "It has to be taken out by hand.";
      byChart.caveats.push(
        `The values of this HelmRelease set the tag of ${imageShort(c.image)}${c.tag ? " to " + c.tag : ""}. ` +
          `That outranks the chart's own, so new chart versions will not change this image until it is taken out of the values. ${why}`,
      );
    }
    if (removable.length > 0) {
      const names = removable.map(({ c }) => `${imageShort(c.image)}${c.tag ? ` (${c.tag})` : ""}`);
      const one = removable.length === 1;
      byChart.unpin = {
        images: removable.map(({ w, c }) => ({ workload: `${w.namespace}/${w.name}`, container: c.name, image: c.image, tag: c.tag })),
        label: `Take the ${one ? "tag" : "tags"} of ${names.join(" and ")} out of the values, so the ${one ? "image comes" : "images come"} with the chart`,
        still:
          `The values still set the ${one ? "tag" : "tags"} of ${names.join(" and ")}. ` +
          `${one ? "That line outranks" : "Those lines outrank"} the chart's own, so new chart versions do not change ${one ? "this image" : "these images"}.`,
        offer: `Choosing this way offers to take the ${one ? "tag" : "tags"} of ${names.join(" and ")} out of the values in the same commit.`,
        kept:
          `Left in, ${one ? "that line outranks" : "those lines outrank"} the chart's own, ` +
          `and new chart versions will not change ${one ? "this image" : "these images"}.`,
        unknown: "Which version the chart brings is the chart's to decide. flux-retro does not read charts, so the review cannot name it.",
        // With every tag handed over, the release is untracked too (WEB-22).
        also:
          removable.length === pinned.length && r.images.some((w) => w.tracked)
            ? `The ${one ? "image's" : "images'"} own policy and scanning end in the same commit: no tag is left for them to follow.`
            : "",
      };
    }
    if (imageOn && !chart.automated) byChart.caveats.push("The image tag is automated now. The same commit ends that: a release is upgraded one way.");
  }

  const target = r.images.find((w) => w.automated) || (pinned[0] && pinned[0].w) || r.images[0] || null;
  const byImage = {
    way: "image",
    title: "The image tag",
    recommended: false,
    w: target,
    on: imageOn,
    enabled: false,
    reason: "",
    text:
      "Flux follows new tags of the image and writes each into the values of the HelmRelease. The chart stays at the version Git pins. " +
      "This fits when the chart cannot be followed, or when the image is released more often than its chart.",
    caveats: [],
  };
  if (!target) byImage.reason = "flux-retro sees no workload that this release renders.";
  else if (pinned.length === 0) byImage.reason = allNotByTag(r.images.flatMap((w) => w.containers)) || CHART_DEFAULT;
  else if (!imageOn) {
    const ctl = controls(target).automate;
    byImage.enabled = ctl.enabled;
    byImage.reason = ctl.enabled ? "" : ctl.reason;
  }
  return [byChart, byImage];
}

// releaseAutomateCell is what the "Automate" column shows for a HelmRelease
// (UI-22): one control for the release, and when it is automated, which
// way.
export function releaseAutomateCell(r) {
  const [byChart, byImage] = releaseWays(r);
  if (r.chart && r.chart.follows) return automateCell(r.chart);
  if (byChart.on) return { kind: "on", way: "chart", label: "Automated: Flux releases new versions of the chart" };
  if (byImage.on) {
    return { kind: "on", way: "image tag", label: "Automated: Flux releases new tags of the image. The chart version is not automated; the detail offers the move." };
  }
  if (!members(r).some((m) => m.source && m.source.writable)) return { kind: "none" };
  const enabled = byChart.enabled || byImage.enabled;
  return {
    kind: "button",
    label: "Automate",
    action: "automate",
    enabled,
    title: enabled ? "Choose how Flux upgrades this release: by its chart, or by an image tag" : (r.chart ? byChart.reason : "") || byImage.reason || byChart.reason,
  };
}

// releaseChoice is the one question "Automate" asks about a HelmRelease
// (UI-22): the two ways, and the one chosen to begin with, which is the
// chart whenever it can be.
export function releaseChoice(r, me) {
  const ways = releaseWays(r);
  const first = ways.find((w) => w.enabled) || null;
  const who = me && (me.name || me.username) ? ` as ${me.name || me.username}` : "";
  const m = first && first.w;
  return {
    title: `Automate HelmRelease ${r.namespace}/${r.name}?`,
    lines: [
      m ? `This commits to ${repoLabel(m.source.url)} (branch ${m.source.branch})${who}.` : "Nothing of this release can be automated from here.",
      "A release is upgraded one way. Choose which line in Git Flux moves, without asking, from now on.",
    ],
    ways,
    chosen: first ? first.way : "",
    confirm: "Commit and automate",
  };
}

// oneWayNote says, when a chart is about to be automated, that the commit
// also ends the image tag automation of the releases that install it
// (WEB-21).
export function oneWayNote(w, workloads = []) {
  if (kindOf(w) !== "OCIRepository") return "";
  const users = new Set(w.usedBy || []);
  const hit = [
    ...new Set(
      workloads.filter((x) => hasContainers(x) && x.automated && x.source && users.has(x.source.helmRelease)).map((x) => x.source.helmRelease),
    ),
  ];
  if (hit.length === 0) return "";
  return `The same commit ends the image tag automation of HelmRelease ${hit.join(", ")}: a release is upgraded one way.`;
}

// releaseDetail is what the detail of a HelmRelease shows (UI-21, UI-23):
// how it is upgraded, with what can be done about each way, then its
// lines, and the history of all of them.
export function releaseDetail(r, history = []) {
  const keys = new Set(members(r).map(workloadKey));
  const ways = releaseWays(r).map((w) => {
    let action = null;
    if (w.w && w.on && !w.w.follows) action = { label: "Stop automating", action: "deautomate", ...controls(w.w).automate };
    else if (w.enabled && w.way === "chart") action = { label: r.images.some((i) => i.automated) ? "Move to the chart" : "Automate the chart", action: "automate", enabled: true, reason: "" };
    else if (w.enabled) action = { label: "Automate the image tag", action: "automate", enabled: true, reason: "" };
    // A chart that is automated already, with a tag still in the values,
    // offers to take it out (UI-24).
    const more = w.way === "chart" && w.unpin && w.w && w.w.automated ? { label: "Let the chart decide the image", ...controls(w.w).automate, action: "unpin" } : null;
    const state = w.w && w.w.follows ? `Flux follows ${w.w.follows}` : w.on ? "On" : "";
    return { ...w, action, more, state };
  });
  return {
    id: workloadId(r),
    ways,
    members: members(r).map((m) => ({ w: m, what: kindOf(m) === "OCIRepository" ? "Chart" : "Image", name: `${m.namespace}/${m.name}`, view: detailView(m, []) })),
    history: history.filter((e) => (e.workloads || []).some((x) => keys.has(workloadKey(x)))),
  };
}

// ---- what may be done, and why not (UI-3, UI-4) ----

export function lockNote(w) {
  if (!w.locked) return "";
  const by = w.lockedBy ? ` by ${w.lockedBy}` : "";
  const why = w.lockedMessage ? `: ${w.lockedMessage}` : "";
  return `Locked${by}${why}`;
}

// PUSH_BLOCKS says what is wrong with a GitRepository's credentials, for the
// verdicts of Setup's push step that mean a commit would fail (WEB-26).
const PUSH_BLOCKS = {
  "no-credentials": "has no credentials",
  "no-access": "keeps its credentials in a secret flux-retro cannot read",
  denied: "has a read-only key",
};

// block says why nothing about a workload can be changed: `text` for the
// control that is disabled, and `label`, shorter, for a narrow place and to
// count rows by when a bulk action leaves them out (UI-27). null when it
// can be changed.
function block(w) {
  if (w.readOnly) return { label: "Read-only instance", text: READ_ONLY_BLOCK };
  if (w.blocked) return { label: "Setup is not finished", text: w.blocked };
  if (!w.source.writable) {
    // What an operator made names its maker (DSC-20): it may well carry
    // the labels of a Kustomization, copied from the operator's resource.
    // The label is the same for every maker, so a bulk action counts them
    // as one reason.
    const made = w.source.reason === "Unmanaged" && /^made by /.test(w.source.message || "");
    const text = made
      ? "M" + w.source.message.slice(1)
      : SOURCE_REASONS[w.source.reason] || w.source.message || "No writable Git source";
    return { label: made ? "Made by an operator, not declared in Git" : text, text };
  }
  if (w.follows) return { label: "Flux follows a range", text: followsNote(w) };
  if (!w.canWrite) return { label: "Read-only for you", text: `Read-only: you may not patch this ${kindOf(w)}` };
  // The key cannot push: the commit would fail, so nothing is offered that
  // ends in one (UI-28).
  const push = w.source.push;
  if (push && PUSH_BLOCKS[push.state]) {
    return {
      push: true,
      label: `Cannot push: ${SOURCE_STATES[push.state]}`,
      text: `Cannot push: GitRepository ${w.source.pushWith || w.source.gitRepository} ${PUSH_BLOCKS[push.state]}, so a commit would fail. Setup says how to put that right.`,
    };
  }
  // A change to a release that has failed may be waited for in vain, and
  // the next change is what repairs it (DSC-16, DSC-22).
  if (w.pending && !failure(w)) return { label: "A change is on its way", text: "A change is waiting for Flux to apply it" };
  return null;
}

// releaseFailure says that the HelmRelease that renders a workload has
// failed, with helm-controller's message, or "" (DSC-16).
export function releaseFailure(w) {
  const src = (w && w.source) || {};
  return src.releaseFailed ? `HelmRelease ${src.helmRelease} failed: ${src.releaseFailed}` : "";
}

// failure says that the HelmRelease that renders a workload, or the chart
// or FluxInstance that it is, has failed, with its controller's message, or
// "" (DSC-16, DSC-22).
export function failure(w) {
  const src = (w && w.source) || {};
  return releaseFailure(w) || (src.failed ? `${kindOf(w)} ${w.namespace}/${w.name} failed: ${src.failed}` : "");
}

// syncWord says whether what runs is what Git says. A release, chart or
// FluxInstance that has failed is not on its way there (DSC-16, DSC-22).
export function syncWord(w) {
  if (w.inSync) return "in sync";
  if (releaseFailure(w)) return "the release failed";
  return failure(w) ? "failed" : "not in sync yet";
}

// writeBlock explains why nothing about a workload can be changed, or
// returns "" when it can.
export function writeBlock(w) {
  const b = block(w);
  return b ? b.text : "";
}

// pushBlock is set for a row that cannot be changed because its repository
// cannot be pushed to (UI-28): `text` names the GitRepository that is pushed
// with and what is wrong with its credentials, `label` says it in a few
// words. null for every other row, one the user may not change included.
export function pushBlock(w) {
  const b = block(w);
  return b && b.push ? { label: b.label, text: b.text } : null;
}

// undoOnly says that a row whose source cannot be written to was tracked by
// an earlier release and can still be untracked (DSC-21): that only takes
// out what flux-retro put in Git.
function undoOnly(w) {
  return !!w.source.undoable && !!w.tracked && !!w.canWrite && !w.blocked && !w.pending;
}

// controls decides which controls are usable for a workload, and when one is
// not, why.
export function controls(w) {
  const block = writeBlock(w);
  const usable = (extra = "") => ({ enabled: !block && !extra, reason: block || extra });
  // Automating an image Flux may not scan would put a marker in Git that
  // nothing ever acts on (UI-16). Stopping automation stays possible.
  const unscannable = !w.automated && w.containers.some((c) => c.selected && c.needsCredentials)
    ? "Flux cannot scan its image without credentials"
    : "";
  // A release is upgraded one way (UI-23): with its chart automated, an
  // image tag of it is not offered. What is already on can be taken away.
  const led = chartLed(w);
  const own = allNotByTag(w.containers);
  const out = {
    automate: { ...usable(unscannable || (w.automated ? "" : led || own)), checked: !!w.automated || (w.pending && w.pending.action === "automate") },
    policy: usable(w.tracked ? "" : "Track the workload first"),
    track: usable(w.tracked ? "" : led),
    untrack: undoOnly(w) ? { enabled: true, reason: "" } : usable(),
    lock: usable(),
    update: {},
  };
  if (w.pending && (w.pending.action === "deautomate" || w.pending.action === "untrack")) out.automate.checked = false;
  const manual = w.locked
    ? lockNote(w) + ". Unlock it to change its images"
    : w.automated
      ? "Automation keeps this tag current; turn it off to pick a tag by hand"
      : "";
  for (const c of w.containers) out.update[c.name] = usable(manual || led || notByTag(c));
  return out;
}

// updateCell is what the "Update" column offers for a container.
export function updateCell(w, c) {
  const ctl = controls(w).update[c.name];
  if (w.follows && w.source.writable) return { kind: "text", label: "Upgraded by Flux", title: followsNote(w) };
  if (w.automated && !w.locked) {
    if (c.latest && c.latest !== c.tag) return { kind: "text", label: "Updating…", title: `Flux is moving this to ${c.latest}` };
    return { kind: "text", label: c.latest ? "Up to date" : "Automated" };
  }
  // The image of a release whose chart upgrades it, or one the chart alone
  // decides: nothing to release by hand here (UI-23).
  const led = chartLed(w) || notByTag(c);
  // Values in a shape that is not read are not the chart's doing (UI-30).
  if (led) return { kind: "text", label: !chartLed(w) && c.valuesHint ? "Values not read" : "With the chart", title: led };
  if (c.status === "up-to-date") return { kind: "text", label: "Up to date" };
  // A workload with no writable source can never be changed from here. Its
  // row says why once, under its name; a control that could only ever be
  // disabled would say it again on every row (UI-4).
  if (!w.source.writable) return { kind: "none", reason: ctl.reason };
  if (c.status === "update-available") {
    return { kind: "button", label: "Update", tag: c.latest, enabled: ctl.enabled, reason: ctl.reason };
  }
  return { kind: "choose", label: "Set tag…", enabled: ctl.enabled, reason: ctl.reason };
}

// automateCell is what the "Automate" column offers for a workload: the
// button that turns automation on, or the mark that it is on. Turning it off
// is in the detail, where it cannot be hit by accident (UI-14).
export function automateCell(w) {
  // A range in Git is automation that is already there: no button, and no
  // suggestion that something is missing (UI-19).
  // The range is kept apart from the words: a range can be any length, and
  // the cell shows it on a line of its own so that none of it is cut off.
  if (w.follows) return { kind: "follows", label: `Flux follows ${w.follows}`, words: "Flux follows", range: w.follows, title: followsNote(w) };
  if (w.automated) return { kind: "on", label: "Automated: Flux releases new tags that match the policy" };
  if (!w.source.writable) return { kind: "none" };
  const ctl = controls(w).automate;
  return {
    kind: "button",
    label: "Automate",
    action: "automate",
    enabled: ctl.enabled,
    title: ctl.enabled ? "Have Flux release new tags that match the policy" : ctl.reason,
  };
}

// canPick says whether a workload can be part of "Update selected": only
// one with an update that can be released by hand (UI-10).
export function canPick(w) {
  return releaseCandidates([w]).length > 0;
}

// rowPicks are the workloads a row's checkbox stands for (UI-10, UI-27):
// those of it with an update that can be released by hand, and the one that
// would be tracked. A row with neither has no checkbox.
export function rowPicks(r) {
  const keys = members(r).filter(canPick).map(workloadKey);
  const offer = trackOffer(r);
  if (offer && !offer.left && !keys.includes(workloadKey(offer.w))) keys.push(workloadKey(offer.w));
  return keys;
}

// beyondCap says a version of Flux is newer than the Flux Operator that runs
// installs: the operator would refuse it, so it is shown and not offered
// (UI-20).
export function beyondCap(w, tag) {
  const cap = w && w.flux && w.flux.cap;
  return kindOf(w) === "FluxInstance" && !!cap && laterVersion(tag, cap);
}

// tagChoices lists the tags offered by "update": Flux's candidates, without
// the tag already running, and for Flux without what its operator would
// refuse.
export function tagChoices(c, w) {
  return (c.candidates || []).filter((t) => t && t !== c.tag && !beyondCap(w, t));
}

// ---- workload detail (UI-7) ----

// detailView is everything the detail panel shows that needs deciding: the
// releases offered per container and the workload's own history.
export function detailView(w, history = []) {
  const ctl = controls(w);
  const key = workloadKey(w);
  return {
    id: workloadId(w),
    kind: kindOf(w),
    lineHeading: hasContainers(w) ? (w.containers.length === 1 ? "Container" : "Containers") : "Version",
    usedBy: w.usedBy || [],
    source: w.source.writable
      ? {
          repository: repoLabel(w.source.url),
          branch: w.source.branch,
          path: w.source.path || "",
          kustomization: w.source.kustomization,
          helmRelease: w.source.helmRelease || "",
          pushWith: w.source.pushWith || "",
          inSync: !!w.inSync,
        }
      : null,
    block: writeBlock(w),
    lock: lockNote(w),
    actions: {
      automate: { label: w.automated ? "Stop automating" : "Automate", action: w.automated ? "deautomate" : "automate", on: !!w.automated, ...ctl.automate },
      lock: { label: w.locked ? "Unlock" : "Lock", action: w.locked ? "unlock" : "lock", on: !!w.locked, ...ctl.lock },
      policy: { label: "Policy…", action: "policy", ...ctl.policy },
      track: w.tracked
        ? { label: "Untrack", action: "untrack", ...ctl.untrack }
        : { label: "Track only", action: "track", ...ctl.track },
    },
    containers: w.containers.map((c) => ({
      name: c.name,
      init: !!c.init,
      image: c.image,
      tag: c.tag,
      tagState: tagState(c),
      policy: c.policy || "",
      // The line this one shares its place in the values with (FLX-21).
      shared: c.sharedWith ? `Updated together with ${c.sharedWith}, by its policy` : "",
      status: c.status,
      message: c.message || "",
      lastScan: c.lastScan || null,
      update: ctl.update[c.name],
      // Why nothing is offered for this line at all (UI-23).
      led: (!w.automated && chartLed(w)) || notByTag(c),
      releases: [
        ...(c.tag ? [{ tag: c.tag, running: true, latest: c.tag === c.latest }] : []),
        ...tagChoices(c).map((t) => ({ tag: t, running: false, latest: t === c.latest, ...(beyondCap(w, t) ? { beyond: true } : {}) })),
      ],
    })),
    history: history.filter((e) => (e.workloads || []).some((x) => workloadKey(x) === key)),
  };
}

// pendingLabel describes a committed change that is not live yet (UI-5).
export function pendingLabel(p) {
  const verbs = {
    automate: "Automating",
    deautomate: "Stopping automation",
    unpin: "Handing the image to the chart",
    track: "Starting to track",
    untrack: "Untracking",
    update: "Updating",
    lock: "Locking",
    unlock: "Unlocking",
  };
  return `${verbs[p.action] || "Changing"} · ${shortSHA(p.commit)} · waiting for Flux`;
}

// ---- how a change went (UI-26) ----

// STEPS says each step of a change twice: done, and what is waited for.
const STEPS = {
  commit: ["Committed and pushed", "flux-retro to push the commit"],
  fetch: ["Flux fetched the commit", "Flux to fetch the commit"],
  apply: ["Flux applied it", "Flux to apply it"],
  scan: ["Flux scanned for versions", "Flux to scan for versions"],
  select: ["The policy selected a version", "the policy to select a version"],
  write: ["Flux's automation committed the version", "Flux's automation to commit the version"],
  rollout: ["The version is running", "the version to run"],
};
const COMMIT_PARTS = { clone: "fetched the branch", edit: "wrote the change", push: "pushed" };
const STEP_NOTES = {
  before: "done before this change",
  nothing: "nothing to commit: Git already has the version the policy selects",
  // On a part of the rollout (WEB-28). Neither says the version is running.
  "next-run": "the CronJob's next run uses the version; no run was waited for",
  manual: "it replaces no pod by itself: its pods take the version when they are replaced",
};
// What a finished rollout says where a part of it has such a note (UI-31).
const ROLLOUT_NOTED = {
  "next-run": "The version is set for the next run",
  manual: "The version is set; pods take it when they are replaced",
};

// took writes a length of time: tenths under ten seconds, since a step
// Flux reports to the second is often one or two, then whole seconds.
export function took(ms) {
  if (!(ms >= 0)) return "";
  if (ms < 1000) return "under 1 s";
  const s = ms / 1000;
  if (s < 9.95) return `${s.toFixed(1).replace(/\.0$/, "")} s`;
  if (s < 59.5) return `${Math.round(s)} s`;
  const whole = Math.round(s);
  return whole % 60 ? `${Math.floor(whole / 60)} min ${whole % 60} s` : `${whole / 60} min`;
}

const span = (step, now) => (step.end ? new Date(step.end) : now) - new Date(step.start);

// trailOpen says a workload's last change is still on its way.
export function trailOpen(w) {
  return !!(w && w.trail && !w.trail.end);
}

// trailView prepares the trail of a workload's last change (WEB-24): every
// step with how long it took, the one under way with how long it has been
// waited for, and their parts. now is the server's time when it answered,
// so that a clock that is off on this side does not show. failed is what
// failure says of the workload: a rollout under way says that instead of
// how long it has been waited for (UI-26).
export function trailView(trail, now = Date.now(), failed = "") {
  if (!trail || !(trail.steps || []).length) return null;
  now = new Date(now);
  const objectOf = (of) => (of || "").replace(/^(\S+) \S+\/(\S+)$/, "$1 $2");
  const part = (p, step) => ({
    label: COMMIT_PARTS[p.id] || objectOf(p.of) || p.id,
    title: p.of || "",
    open: !p.end,
    took: p.end ? took(span(p, now)) : trail.end ? "" : `waiting ${took(span(p, now))}`,
    note: p.detail || (step.id === "rollout" && STEP_NOTES[p.note]) || "",
  });
  const steps = trail.steps.map((st) => {
    const open = !st.end;
    const words = STEPS[st.id] || [st.id, st.id];
    const second = st.commit && st.commit !== trail.commit;
    let label = open ? `Waiting for ${words[1]}` : words[0];
    if (st.id === "fetch" && second) label = open ? "Waiting for Flux to fetch that commit" : "Flux fetched that commit";
    if (open && trail.end) label = `Not seen: ${words[1]}`;
    const stopped = open && !trail.end && st.id === "rollout" && failed;
    if (stopped) label = failed;
    if (open && st.id === "rollout" && st.detail) label = st.detail;
    // Running is said only of what was seen to run (UI-31).
    const noted = st.id === "rollout" && !open && (st.steps || []).map((p) => ROLLOUT_NOTED[p.note]).find(Boolean);
    if (noted) label = noted;
    return {
      id: st.id,
      label,
      open,
      of: st.of || "",
      sha: st.id === "apply" || (st.id === "fetch" && !second) ? "" : shortSHA(st.commit || ""),
      note: STEP_NOTES[st.note] || "",
      took: st.note || stopped ? "" : open ? (trail.end ? "" : took(span(st, now))) : took(span(st, now)),
      failed: !!stopped,
      parts: (st.steps || []).map((p) => part(p, st)),
    };
  });
  const verbs = { ...ACTION_LABELS, automation: "Change" };
  const state = !trail.end ? "open" : ["live", "failed", "superseded"].includes(trail.outcome) ? trail.outcome : "unseen";
  const total = took(span({ start: trail.start, end: trail.end }, now));
  return {
    title: `${verbs[trail.action] || "Change"} · ${shortSHA(trail.commit)}`,
    state,
    total:
      state === "open" ? `${total} so far` : state === "live" ? `${total} in all`
        : state === "failed" ? `rollout failed after ${total}`
        : state === "superseded" ? `superseded after ${total}`
        : `not seen to finish: flux-retro watched for ${total}`,
    steps,
  };
}

// changeLabel is the one line a row shows while a change is on its way
// (UI-5, UI-26): what was asked, the commit, and the step that is waited
// for with how long. A change stays on its way after it stops being
// pending, while Flux still has something to do for it.
export function changeLabel(w, now = Date.now()) {
  const p = w.pending;
  const open = trailOpen(w) && (!p || p.commit === w.trail.commit);
  if (!open) return p ? pendingLabel(p) : "";
  const v = trailView(w.trail, now, failure(w));
  const step = v.steps[v.steps.length - 1];
  const head = p ? pendingLabel(p).replace(/ · waiting for Flux$/, "") : v.title;
  if (step.failed) return `${head} · ${step.label}`;
  return `${head} · ${step.label.replace(/^W/, "w")} · ${step.took}`;
}

// refreshDelay is how long to wait before reloading (UI-5, UI-12): short
// while a commit is on its way to the cluster or setup is being worked on, a
// little longer while Flux is still scanning, relaxed otherwise.
export function refreshDelay(workloads, setup) {
  const waiting = (w) => w.pending || trailOpen(w) || (w.reasons || []).some((r) => r.waiting);
  if (workloads.some(waiting)) return 3000;
  if (setup && !setup.ready) return 5000;
  if (workloads.some((w) => w.containers.some((c) => c.status === "scanning"))) return 5000;
  return 15000;
}

// ---- confirmations (UI-2) ----

// confirmation builds the text of a confirmation dialog. It always names the
// repository and branch that will be committed to, and who commits.
export function confirmation(action, w, me, detail = {}) {
  const where = `${repoLabel(w.source.url)} (branch ${w.source.branch})`;
  const who = me && (me.name || me.username) ? ` as ${me.name || me.username}` : "";
  const target = workloadLabel(w);
  const commit = `This commits to ${where}${who}.`;
  const line = versionLine(w);
  const what = hasContainers(w) ? "tags" : "versions";
  switch (action) {
    case "automate": {
      const lines = [
        commit,
        `The commit adds the automation annotation and a setter marker on ${line}. ` +
          `Flux will then push new ${what} that match the policy to the same branch, without asking.`,
      ];
      const pair = detail.pair;
      if (pair) lines.push(pair);
      return { title: `Automate ${target}?`, lines, confirm: "Commit and automate" };
    }
    case "unpin": {
      const u = detail.unpin || { images: [] };
      const one = u.images.length <= 1;
      const what = u.images.map((i) => `${imageShort(i.image)}${i.tag ? ` (${i.tag})` : ""}`).join(" and ");
      return {
        title: `Let ${target} decide the ${one ? "image" : "images"}?`,
        lines: [
          commit,
          `The commit takes the ${one ? "tag" : "tags"} of ${what} out of the values of the HelmRelease. ` +
            `The ${one ? "image then comes" : "images then come"} with the chart's version, and ${one ? "moves" : "move"} when Flux upgrades the chart.`,
          u.also || "",
          u.unknown || "",
        ].filter(Boolean),
        confirm: "Commit and remove",
      };
    }
    case "deautomate":
      return {
        title: `Stop automating ${target}?`,
        lines: [commit, "The commit removes the setter marker. The image keeps being scanned, and stays on its current tag until you change it."],
        confirm: "Commit and stop",
      };
    case "track":
      return {
        title: `Track ${target}?`,
        lines: [commit, "The commit adds an annotation so Flux scans the registry for new tags. Nothing is updated automatically."],
        confirm: "Commit and track",
      };
    case "untrack":
      return {
        title: `Stop tracking ${target}?`,
        lines: [commit, "The commit removes flux-retro's annotations and any setter marker. Scanning stops."],
        confirm: "Commit and untrack",
      };
    case "policy":
      return {
        title: `Change the policy of ${target}`,
        lines: [commit],
        confirm: "Commit policy",
      };
    case "update":
      return {
        title: `Release ${target}`,
        lines: [
          commit,
          hasContainers(w)
            ? `The commit sets the tag of container ${detail.container}. Flux applies it on its next sync.`
            : `The commit sets ${line}. Flux applies it on its next sync.`,
        ],
        confirm: "Release",
      };
    case "lock":
      return {
        title: `Lock ${target}?`,
        lines: [
          commit,
          "A locked workload is not updated by automation, and its tags cannot be changed here, until someone unlocks it." +
            (w.automated ? " The commit also removes the setter marker; unlocking puts it back." : ""),
        ],
        confirm: "Commit and lock",
      };
    case "unlock":
      return {
        title: `Unlock ${target}?`,
        lines: [commit, w.automated ? "The commit removes the lock and restores the setter marker, so automation resumes." : "The commit removes the lock."],
        confirm: "Commit and unlock",
      };
  }
  throw new Error("unknown action " + action);
}

// releaseConfirmation is the confirmation for "Update all" (UI-2, UI-10).
// Workloads of different repositories are committed separately, and each
// repository is named.
export function releaseConfirmation(items, me, left = []) {
  const who = me && (me.name || me.username) ? ` as ${me.name || me.username}` : "";
  const repos = [...new Set(items.map(({ w }) => `${repoLabel(w.source.url)} (branch ${w.source.branch})`))];
  const n = items.length;
  return {
    title: n === 1 ? "Release 1 update?" : `Release ${n} updates?`,
    lines: [
      `This commits to ${repos.join(" and ")}${who}.`,
      repos.length === 1
        ? "Every update lands in a single commit. Flux applies it on its next sync."
        : "There is one commit per repository. Flux applies them on its next sync.",
    ],
    confirm: n === 1 ? "Release" : `Release ${n} updates`,
    // The updates that are there and are not released with these (UI-28).
    leftOut: leftOut(left, ["update", "updates"]),
  };
}

// ---- requests ----

// workloadPath is the API path of a workload. A row that is not a
// Deployment names its kind (WEB-17).
function workloadPath(w, leaf) {
  const kind = kindOf(w) === "Deployment" ? "" : `?kind=${encodeURIComponent(kindOf(w))}`;
  return `/api/v1/workloads/${encodeURIComponent(w.namespace)}/${encodeURIComponent(w.name)}/${leaf}${kind}`;
}

// currentPolicy is the workload-wide policy as the user would edit it.
export function currentPolicy(w) {
  const c = w.containers.find((c) => c.selected) || w.containers[0];
  return (c && c.policy) || DEFAULT_POLICY;
}

// automationRequest builds the request for automating, tracking and policy
// edits (UI-6). The policy is sent only when the user changed it, so toggling
// never rewrites a policy by accident.
export function automationRequest(w, automated, policyInput, { unpin = false } = {}) {
  const body = { automated };
  const edited = (policyInput ?? "").trim();
  if (edited && edited !== currentPolicy(w)) body.policy = edited;
  // With a chart: also take the image tags out of its releases' values (WEB-22).
  if (unpin && automated) body.unpin = true;
  return { method: "PUT", path: workloadPath(w, "automation"), body };
}

export function untrackRequest(w) {
  return { method: "DELETE", path: workloadPath(w, "automation") };
}

// updateRequest builds the request for "update" (UI-3).
export function updateRequest(w, container, tag) {
  return { method: "POST", path: workloadPath(w, "image"), body: { container, tag: (tag || "").trim() } };
}

// lockRequest builds the request for locking and unlocking (UI-8). A reason
// only makes sense when locking.
export function lockRequest(w, locked, message) {
  const body = { locked };
  const reason = (message || "").trim();
  if (locked && reason) body.message = reason;
  return { method: "PUT", path: workloadPath(w, "lock"), body };
}

export const MAX_LOCK_MESSAGE = 200;

export function validLockMessage(message) {
  const m = (message || "").trim();
  return m.length <= MAX_LOCK_MESSAGE && !/[\r\n]/.test(m);
}

// dryRun turns a request into its plan-only twin (UI-9).
export function dryRun(req) {
  return { ...req, path: req.path + (req.path.includes("?") ? "&" : "?") + "dryRun=true" };
}

const TAG = /^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$/;

export function validTag(tag) {
  return TAG.test((tag || "").trim());
}

// ---- plans (UI-9) ----

// planView prepares the plans of a dry run for display. `changed` decides
// whether there is anything to commit at all.
export function planView(res) {
  const plans = (res && res.plans) || [];
  return {
    changed: !!(res && res.changed),
    plans: plans.map((p) => ({
      where: `${repoLabel(p.repository)} (branch ${p.branch})`,
      subject: p.subject,
      author: p.author && p.author.name ? `${p.author.name} <${p.author.email}>` : "",
      changed: !!p.changed,
      notes: p.notes || [],
      rollout: rolloutLines(p.rollout),
      files: (p.files || []).map((f) => ({
        path: f.path,
        lines: (f.lines || []).map((l) => ({ op: l.op, line: l.line, text: l.text, cls: l.op === "+" ? "add" : "del" })),
      })),
    })),
  };
}

// rolloutLines says what a planned change will set running (UI-17, WEB-16):
// the commit's own lines do not show the version Flux writes once a marker
// is in place. Each line has the container, the change of version where
// there is one, a note on how it comes about, and `warn` for a step back.
export function rolloutLines(rollout) {
  const list = rollout || [];
  if (list.length === 0) {
    return [{ who: "", change: "", note: "This commit changes no running version.", warn: false }];
  }
  return list.map((r) => {
    const who = `${r.workload} (${r.container})`;
    const from = r.from || "(untagged)";
    const back = r.older ? " This is older than what runs now." : "";
    if (r.by === "chart") {
      return {
        who,
        change: `${from} → the chart's own`,
        note:
          "The commit takes this tag out of the values, and the image then comes with the chart's version. " +
          "Which tag that is, the chart decides: flux-retro does not read charts, so it cannot say.",
        warn: false,
      };
    }
    // A CronJob runs nothing now: its next run is the first with the version.
    const next = r.nextRun ? " Nothing rolls out now: the CronJob's next run uses it." : "";
    if (r.by !== "automation") {
      return { who, change: `${from} → ${r.to}`, note: (r.nextRun ? "This commit sets it." + next : "Rolls out with this commit.") + back, warn: !!r.older };
    }
    const policy = r.policy || "its policy";
    if (!r.to) {
      return {
        who,
        change: `${from} → ?`,
        note: r.nextRun
          ? `Flux will scan ${r.image} and write the newest version that ${policy} selects, without asking again. That version is not known yet.` + next
          : `Flux will scan ${r.image} and roll out the newest version that ${policy} selects, without asking again. That version is not known yet.`,
        warn: false,
      };
    }
    if (r.to === r.from) {
      return { who, change: "", note: `Stays at ${from}: it is already the newest version that ${policy} selects.`, warn: false };
    }
    return {
      who,
      change: `${from} → ${r.to}`,
      note: `Flux's automation writes it right after this commit, under ${policy}, without asking again.` + next + back,
      warn: !!r.older,
    };
  });
}

// ---- update all (UI-10) ----

// releaseCandidates lists the updates "Update all" would release: every
// container with an available update whose workload the user may change by
// hand. With a selection, only selected workloads count.
export function releaseCandidates(workloads, selected = new Set()) {
  const out = [];
  for (const w of workloads) {
    if (selected.size && !selected.has(workloadKey(w))) continue;
    const ctl = controls(w);
    for (const c of w.containers) {
      if (c.status === "update-available" && c.latest && ctl.update[c.name].enabled) {
        out.push({ w, c, tag: c.latest });
      }
    }
  }
  return out;
}

export function releaseLabel(workloads, selected = new Set()) {
  const n = releaseCandidates(workloads, selected).length;
  const what = selected.size ? "Update selected" : "Update all";
  return { label: n ? `${what}… (${n})` : `${what}…`, enabled: n > 0, count: n };
}

// releaseRequest builds the request that releases several updates together.
export function releaseRequest(items) {
  return {
    method: "POST",
    path: "/api/v1/releases",
    body: {
      updates: items.map(({ w, c, tag }) => ({
        ...(kindOf(w) === "Deployment" ? {} : { kind: kindOf(w) }),
        namespace: w.namespace,
        name: w.name,
        container: c.name,
        tag,
      })),
    },
  };
}

// releaseLeftOut lists the updates "Update all" leaves out (UI-28): those
// that are there to release and that the user cannot release by hand right
// now, each with why. An update that is not offered at all, because a chart
// brings the image, is not among them. Under a selection nothing is left
// out: a row that cannot be released cannot be selected.
export function releaseLeftOut(workloads, selected = new Set()) {
  const out = [];
  if (selected.size) return out;
  for (const w of workloads) {
    if (w.follows || chartLed(w)) continue;
    const ctl = controls(w);
    for (const c of w.containers) {
      if (c.status !== "update-available" || !c.latest || notByTag(c) || ctl.update[c.name].enabled) continue;
      const why = block(w) || (w.locked ? { label: "Locked", text: lockNote(w) } : { label: "Automated", text: ctl.update[c.name].reason });
      out.push({ w, c, label: why.label, text: why.text });
    }
  }
  return out;
}

// leftOut sums up what a bulk action leaves out (UI-27, UI-28): how many,
// counted by reason, and each by name with its reason in full. null when
// nothing is left out.
export function leftOut(left, [one, many] = ["workload", "workloads"]) {
  if (!left || left.length === 0) return null;
  const counts = new Map();
  for (const l of left) counts.set(l.label, (counts.get(l.label) || 0) + 1);
  const n = left.length;
  return {
    count: n,
    title: n === 1 ? `1 ${one} is left out` : `${n} ${many} are left out`,
    reasons: [...counts].map(([label, count]) => ({ label, count })),
    each: left.map((l) => ({ id: workloadId(l.row || l.w).text + (l.c ? ` (${l.c.name})` : ""), text: l.text })),
  };
}

// ---- track all (UI-27) ----

// MAX_TRACK is how many workloads one request takes (WEB-25).
export const MAX_TRACK = 200;

// trackOffer says what "Track all" does with a row. null: the row is not
// one to track, because something follows it already: a policy here, or
// Flux by a range. Otherwise `w` is the workload that would be tracked, and
// `left`, when it cannot be tracked from here, says why. A HelmRelease is
// tracked one way, the way its "Automate" recommends (UI-22): by its chart
// where it has one, otherwise by the image tag in its values.
export function trackOffer(r) {
  const parts = members(r);
  if (parts.some((m) => m.tracked || m.follows || chartLed(m))) return null;
  let w = r;
  let way = "";
  let nothing = false;
  if (isRelease(r)) {
    const named = r.images.find((i) => i.containers.some((c) => !notByTag(c)));
    w = r.chart || named || r.images[0];
    way = r.chart ? "by its chart" : "by the image tag in its values";
    nothing = !r.chart && !named;
  }
  const invalid = parts.find((m) => m.invalid);
  const locked = parts.find((m) => m.locked);
  let left = block(w);
  if (!left && nothing) left = { label: "No version in Git to follow", text: allNotByTag(r.images.flatMap((i) => i.containers)) || CHART_DEFAULT };
  if (!left && invalid) left = { label: "Invalid annotations", text: "Invalid annotations: " + invalid.invalid };
  if (!left && locked) left = { label: "Locked", text: lockNote(locked) + ". Track it by itself, from its detail" };
  return { row: r, w, way, left: left ? { label: left.label, text: left.text } : null };
}

// trackCandidates is what "Track all" would do among some rows: `items`,
// the rows it tracks, each with the workload that carries the tracking;
// `left`, the rows nobody tracks that cannot be tracked from here, each
// with why; and `more`, how many are over what one request takes. With a
// selection only the selected count, and nothing is left out: a row that
// cannot be tracked cannot be selected.
export function trackCandidates(rowList, selected = new Set()) {
  const items = [];
  const left = [];
  const seen = new Set();
  for (const r of rowList || []) {
    const offer = trackOffer(r);
    if (!offer) continue;
    if (offer.left) {
      if (!selected.size) left.push({ row: r, w: offer.w, ...offer.left });
      continue;
    }
    const key = workloadKey(offer.w);
    // A chart that several releases install is tracked once.
    if (seen.has(key) || (selected.size && !selected.has(key))) continue;
    seen.add(key);
    items.push({ row: r, w: offer.w, way: offer.way });
  }
  return { items: items.slice(0, MAX_TRACK), left, more: Math.max(0, items.length - MAX_TRACK) };
}

// trackLabel is the toolbar's "Track all": what it reads and whether it can
// be used, as releaseLabel is for "Update all".
export function trackLabel(rowList, selected = new Set()) {
  const n = trackCandidates(rowList, selected).items.length;
  const what = selected.size ? "Track selected" : "Track all";
  return { label: n ? `${what}… (${n})` : `${what}…`, enabled: n > 0, count: n };
}

// trackConfirmation is the confirmation for "Track all" (UI-2, UI-27):
// where it commits, that tracking is all it does, and what it leaves out.
export function trackConfirmation({ items, left = [], more = 0 }, me) {
  const who = me && (me.name || me.username) ? ` as ${me.name || me.username}` : "";
  const repos = [...new Set(items.map(({ w }) => `${repoLabel(w.source.url)} (branch ${w.source.branch})`))];
  const n = items.length;
  const lines = [
    `This commits to ${repos.join(" and ")}${who}.`,
    (repos.length === 1 ? "One commit adds" : "One commit per repository adds") +
      ` the annotation that makes Flux scan for new versions${n === 1 ? "" : ", to each of them"}. ` +
      "Tracking only starts the scanning: nothing is automated, and nothing is released.",
  ];
  if (more > 0) lines.push(`One request takes ${MAX_TRACK} workloads. ${more} more can be tracked after this one.`);
  return {
    title: n === 1 ? "Track 1 workload?" : `Track ${n} workloads?`,
    lines,
    confirm: n === 1 ? "Commit and track" : `Commit and track ${n}`,
    leftOut: leftOut(left),
  };
}

// trackRequest builds the request that tracks several workloads together.
export function trackRequest(items) {
  return {
    method: "POST",
    path: "/api/v1/tracks",
    body: {
      workloads: items.map(({ w }) => ({
        ...(kindOf(w) === "Deployment" ? {} : { kind: kindOf(w) }),
        namespace: w.namespace,
        name: w.name,
      })),
    },
  };
}

// ---- notices ----

// notices are the messages shown for a workload: what the controller found,
// and why the workload cannot be changed. A notice that is `quiet` says how
// things are and asks for nothing: the detail shows it, the row does not.
export function notices(w) {
  const out = [];
  if (w.invalid) out.push({ level: "error", text: "Invalid annotations: " + w.invalid });
  // What the list saw of the release is newer than what the controller
  // last reported, so the controller's own word for it is left out.
  const failed = failure(w);
  if (failed) out.push({ level: "error", text: failed });
  for (const r of w.reasons || []) {
    if (failed && (r.reason === "ReleaseFailed" || r.reason === "Failed")) continue;
    const who = r.container ? ` (${r.container})` : "";
    const text = `${r.reason}${who}: ${r.message}`;
    if (r.info) out.push({ level: "info", text, quiet: true });
    else out.push({ level: r.waiting ? "info" : "error", text });
  }
  for (const c of w.containers) {
    if (c.needsCredentials) out.push({ level: "error", text: `${c.name}: ${credentialsNote(c)}`, link: FLUX_IMAGE_GUIDE });
    else if (c.status === "error" && c.message) out.push({ level: "error", text: `${c.name}: ${c.message}` });
  }
  return out;
}

// ---- the Flux row (UI-20) ----

// Where the Flux Operator's own documentation explains what flux-retro only
// points at.
export const OPERATOR_INSTALL_DOCS = "https://fluxoperator.dev/docs/guides/install/";

// laterVersion reports whether version a is later than version b. A leading
// "v" does not count. Anything that is not two plain versions is not later.
export function laterVersion(a, b) {
  const parse = (v) => /^v?(\d+)\.(\d+)\.(\d+)$/.exec(v || "");
  const x = parse(a);
  const y = parse(b);
  if (!x || !y) return false;
  for (let i = 1; i <= 3; i++) {
    if (+x[i] !== +y[i]) return +x[i] > +y[i];
  }
  return false;
}

// operatorChart finds the row whose version is the Flux Operator's: the
// chart its HelmRelease installs.
export function operatorChart(w, workloads = []) {
  const ref = w.flux && w.flux.operator && w.flux.operator.chart;
  if (!ref) return null;
  return workloads.find((x) => kindOf(x) === "OCIRepository" && x.namespace === ref.namespace && x.name === ref.name) || null;
}

// pairNote is the line a confirmation adds when automating Flux also
// automates its operator's chart (UI-20). "" when it does not.
export function pairNote(w, workloads = []) {
  if (kindOf(w) !== "FluxInstance" || !w.flux || w.flux.install !== "paired") return "";
  const chart = operatorChart(w, workloads);
  if (!chart || chart.automated || chart.follows) return "";
  return (
    `The same commit automates the Flux Operator's chart, ${chart.namespace}/${chart.name}. ` +
    "Flux is upgraded only as far as the operator that runs installs, so the two go together: the operator first, then Flux."
  );
}

// fluxNotes is what the Flux row's detail says beyond its version: how Flux
// is upgraded here, and what stands in the way of automating it (UI-20).
// Each note has a level and text; some carry manifests to add to Git, and a
// link to where the Flux Operator's documentation takes over.
export function fluxNotes(w, workloads = []) {
  const f = w.flux;
  if (kindOf(w) !== "FluxInstance" || !f) return [];
  const out = [];
  const op = f.operator;
  const line = w.containers[0] || {};
  const chart = operatorChart(w, workloads);
  const where = f.path ? ` under ${f.path}` : "";

  if (f.cap && line.newest && laterVersion(line.newest, f.cap)) {
    const upgrade = chart && chart.containers[0] && chart.containers[0].status === "update-available"
      ? ` Its chart, ${chart.namespace}/${chart.name}, has ${chart.containers[0].latest} available.`
      : "";
    out.push({
      level: "warn",
      text:
        `Flux ${line.newest} is out. The Flux Operator that runs${op && op.version ? ` (${op.version})` : ""} installs up to ${f.cap}, ` +
        `and would refuse a newer one, so flux-retro does not offer it. Upgrade the operator first.${upgrade}`,
    });
  }

  switch (f.install) {
    case "paired":
      if (chart && chart.follows) {
        out.push({ level: "info", text: `The Flux Operator's chart, ${chart.namespace}/${chart.name}, follows the range ${chart.follows}: Flux keeps the operator current by itself.` });
      } else if (chart && w.automated && !chart.automated) {
        out.push({
          level: "warn",
          text: `Flux is automated and its operator is not. Flux will stop at ${f.cap || "what the operator installs"} until the operator's chart, ${chart.namespace}/${chart.name}, is upgraded: automate that row too.`,
        });
      } else if (chart && !w.automated) {
        out.push({
          level: "info",
          text: `Flux is upgraded by two versions: this one, and the Flux Operator's chart, ${chart.namespace}/${chart.name}. Automating this row automates both.`,
        });
      }
      break;
    case "chart-not-followed":
      out.push({
        level: "info",
        text: `The Flux Operator is installed by HelmRelease ${op.helmRelease}, which does not take its chart from an OCIRepository with a pinned tag, so flux-retro cannot follow the operator's version. Flux is upgraded only as far as the operator that runs installs.`,
      });
      break;
    case "operator-not-in-git":
      out.push({
        level: "warn",
        text:
          "The Flux Operator was installed by hand, so its version is not in Git and nothing can upgrade it there. " +
          `Flux is upgraded only as far as the operator that runs installs. To have Flux manage its own operator, add these manifests${where}, next to the FluxInstance. flux-retro does not add files; the operator's documentation covers the move.`,
        code: f.suggest,
        link: OPERATOR_INSTALL_DOCS,
      });
      break;
    case "instance-not-in-git":
      out.push({
        level: "warn",
        text:
          "This FluxInstance was applied by hand: no Flux Kustomization applies it, so there is no line in Git to change. " +
          "To manage Flux's version here, commit it to a path that a Kustomization applies.",
        code: f.suggest,
        link: OPERATOR_INSTALL_DOCS,
      });
      break;
    case "neither-in-git":
      out.push({
        level: "warn",
        text:
          "Neither this FluxInstance nor the Flux Operator is in Git: both were set up by hand, so there is nothing in Git to change. " +
          "To track them, commit these manifests to a path that a Flux Kustomization applies. flux-retro does not add files; the operator's documentation covers the move.",
        code: f.suggest,
        link: OPERATOR_INSTALL_DOCS,
      });
      break;
  }
  if ((f.components || []).length) {
    out.push({ level: "info", text: `Installs ${f.components.join(", ")}. They are upgraded together, by this one version, and are not rows of their own.` });
  }
  return out;
}

// ---- history (UI-11) ----

const ACTION_LABELS = {
  automation: "Automated release",
  update: "Release",
  automate: "Automated",
  deautomate: "Automation stopped",
  unpin: "Image left to the chart",
  track: "Tracked",
  untrack: "Untracked",
  lock: "Locked",
  unlock: "Unlocked",
  other: "Change",
};

export function ago(iso, now = Date.now()) {
  const s = Math.max(0, Math.round((now - new Date(iso).getTime()) / 1000));
  if (s < 90) return `${s}s ago`;
  if (s < 5400) return `${Math.round(s / 60)}m ago`;
  if (s < 129600) return `${Math.round(s / 3600)}h ago`;
  return `${Math.round(s / 86400)}d ago`;
}

// historyRows prepares history entries for display.
export function historyRows(entries, now = Date.now()) {
  return (entries || []).map((e) => ({
    when: ago(e.time, now),
    at: e.time,
    who: e.action === "automation" ? "Flux" : e.author || "",
    what: ACTION_LABELS[e.action] || ACTION_LABELS.other,
    action: e.action,
    workloads: (e.workloads || []).map((w) => (w.name ? workloadId(w).text : `${w.namespace} (${"workload no longer exists"})`)),
    changes: (e.changes || []).map((c) => ({
      label: c.container || c.setter || "",
      old: c.old,
      new: c.new,
    })),
    reason: e.reason || "",
    sha: shortSHA(e.commit),
    commit: e.commit,
    applied: !!e.applied,
    state: e.applied ? "Applied" : "Waiting for Flux",
    where: `${repoLabel(e.repository)} (branch ${e.branch})`,
  }));
}

// ---- setup (UI-12) ----

// setupView decides how the setup guide is presented: which step is
// current, how far along it is, and what Deploy should say about it.
export function setupView(setup) {
  if (!setup || !setup.steps) return { ready: true, done: 0, total: 0, current: -1, steps: [], cta: null, landing: false };
  const steps = setup.steps.map((s, i) => ({ ...s, number: i + 1, current: s.id === setup.next }));
  const current = steps.findIndex((s) => s.current);
  const done = steps.filter((s) => s.state === "done").length;
  let cta = null;
  if (!setup.ready && current >= 0) {
    const s = steps[current];
    cta = {
      title: "Finish setting up image automation",
      step: `Step ${s.number} of ${steps.length}: ${s.title}`,
      text: s.detail,
      button: "Continue setup",
    };
  }
  // Without the image controllers there is nothing to deploy with yet, so
  // the guide is where a visitor should land.
  const landing = !setup.ready && (setup.next === "flux" || setup.next === "image-controllers");
  return { ready: !!setup.ready, done, total: steps.length, current, steps, cta, landing };
}

// withSetup marks every workload as unchangeable while the cluster cannot
// take a change at all (UI-4, UI-12): without the image controllers the
// server refuses every write, so the controls say so instead of failing.
export function withSetup(workloads, setup) {
  if (!setupView(setup).landing) return workloads;
  return workloads.map((w) => ({ ...w, blocked: "Finish setup first: Flux's image controllers are not installed" }));
}

// ---- a read-only instance (UI-34) ----

const READ_ONLY_BLOCK = "This instance is read-only: nothing can be changed here";

// readOnlyNotice is what the page says, on every view and for as long as it
// is open, when the server is a read-only instance (UI-34): `label` beside
// the user's name, `text` under the header. null for any other server.
export function readOnlyNotice(me) {
  if (!me || !me.readOnly) return null;
  return {
    label: "read-only",
    text:
      "This is a read-only instance of flux-retro: it shows what runs and what is new, and nothing can be changed here. " +
      "The controller's reasons, the last commit, the push checks and the History are shown only by the instance that makes the changes.",
  };
}

// withReadOnly marks every workload of a read-only instance as unchangeable
// (UI-34), so that each control says why it is off. The server refuses the
// writes whether or not the page offers them.
export function withReadOnly(workloads, me) {
  if (!readOnlyNotice(me)) return workloads;
  return workloads.map((w) => ({ ...w, canWrite: false, readOnly: true }));
}

// historyEmpty is what the History says when it has no entries: why the
// server has none to give, when it says so (UI-34), and `otherwise` if not.
export function historyEmpty(unavailable, otherwise) {
  return unavailable || otherwise;
}

// ---- sign-in ----

// authBadge is what the page shows next to the user's name when there is no
// sign-in (UI-13): which mode the server is in, and what that means. With
// sign-in it shows nothing.
export function authBadge(me) {
  const mode = (me && me.authMode) || (me && me.authDisabled ? "none" : "oidc");
  if (mode === "lan") {
    return {
      mode,
      label: "LAN mode",
      title: `Started with --lan-mode: there is no sign-in. Everyone who can reach this address is this user, ${me.readOnly ? "and can change nothing here" : "with full access"}.`,
    };
  }
  if (mode === "none") {
    return { mode, label: "auth disabled", title: "Started with --insecure-no-auth: everyone is this user" };
  }
  return null;
}

// afterSignOut is where the page goes once it has signed out (AUTH-12): the
// address the server names, which is the issuer's, so that the session ends
// there too, and its own page otherwise. Only an http or https address is
// followed.
export function afterSignOut(answer) {
  const next = answer && answer.redirect;
  return typeof next === "string" && /^https?:\/\//i.test(next) ? next : "/";
}

// ---- routing ----

// parseRoute reads the location hash. An empty hash is the landing view,
// which depends on setup.
export function parseRoute(hash, setup) {
  const parts = (hash || "").replace(/^#\/?/, "").split("/").filter(Boolean).map(decodeURIComponent);
  const view = ["deploy", "history", "setup"].includes(parts[0]) ? parts[0] : "";
  if (!view) return { view: setupView(setup).landing ? "setup" : "deploy", workload: null };
  if (view === "deploy" && parts.length === 3) return { view, workload: `${parts[1]}/${parts[2]}` };
  return { view, workload: null };
}

export function routeTo(view, workload) {
  if (view === "deploy" && workload) return `#/deploy/${workload.split("/").map(encodeURIComponent).join("/")}`;
  return `#/${view}`;
}

// withFreshToken makes a change, and when flux-retro refuses it for its CSRF
// token asks for the current one and makes it once more (UI-32). A restart
// of flux-retro (an upgrade, a rollback, a pod moved) makes the token an
// open page holds out of date in LAN mode, where it lives in the process.
// The token is read from flux-retro's own address, which another site cannot
// do, so a second try is no weaker than the first.
export async function withFreshToken(call, refresh) {
  try {
    return await call();
  } catch (err) {
    if (!err || err.status !== 403 || err.code !== "CSRF") throw err;
    await refresh();
    return call();
  }
}

// askedAbout says, under an empty list, whom Kubernetes was asked about
// (UI-33): a binding that writes a group's name otherwise than the identity
// provider does shows nothing, and gives no other sign. Only for sign-in:
// in LAN mode and with login off there is one user, flux-retro's own.
export function askedAbout(me) {
  if (!me || me.authMode !== "oidc" || !me.username) return "";
  const groups = me.groups && me.groups.length ? `in the groups ${me.groups.join(", ")}` : "in no group";
  return `You are signed in as ${me.username}, ${groups}. Setup shows how to check what Kubernetes lets them see.`;
}
