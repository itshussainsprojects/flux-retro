// Pure UI logic: no DOM, no network. Everything the page decides — what is
// listed, which controls are usable and why, what a confirmation says, what a
// request looks like — lives here so it can be tested with `node --test`.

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
  HelmManaged: "Rendered by a HelmRelease",
  UnsupportedSource: "Source is not a GitRepository",
  UnsupportedRef: "GitRepository does not track a branch",
  UnsupportedProvider: "Git provider is not supported",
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

// repoShort is repoLabel cut down for a table cell: the host and the last
// two path segments.
export function repoShort(url) {
  const parts = repoLabel(url).split("/");
  if (parts.length <= 4) return parts.join("/");
  return [parts[0], "…", ...parts.slice(-2)].filter((p, i) => i > 0 || p).join("/");
}

// workloadKind classifies a workload for the status filter (UI-1). A workload
// can be in more than one bucket.
export function workloadKinds(w) {
  const kinds = new Set();
  const problems = (w.reasons || []).some((r) => !r.waiting);
  if (w.invalid || problems || w.containers.some((c) => c.status === "error")) kinds.add("problems");
  if (w.automated) kinds.add("automated");
  if (w.containers.some((c) => c.status === "update-available")) kinds.add("updates");
  if (!w.tracked && !w.invalid) kinds.add("untracked");
  return kinds;
}

export function countKinds(workloads) {
  const counts = { all: workloads.length, updates: 0, automated: 0, problems: 0, untracked: 0 };
  for (const w of workloads) for (const k of workloadKinds(w)) counts[k]++;
  return counts;
}

// filterWorkloads narrows the list by free text and status bucket (UI-1).
// Every whitespace-separated term must match the namespace, name, a
// container name or an image.
export function filterWorkloads(workloads, { text = "", kind = "all" } = {}) {
  const terms = text.toLowerCase().split(/\s+/).filter(Boolean);
  return workloads.filter((w) => {
    if (kind !== "all" && !workloadKinds(w).has(kind)) return false;
    const hay = [w.namespace, w.name, ...w.containers.flatMap((c) => [c.name, c.image, c.tag])]
      .join(" ")
      .toLowerCase();
    return terms.every((t) => hay.includes(t));
  });
}

// groupByNamespace keeps the server's ordering within each namespace (UI-1).
export function groupByNamespace(workloads) {
  const groups = [];
  const index = new Map();
  for (const w of workloads) {
    if (!index.has(w.namespace)) {
      index.set(w.namespace, groups.length);
      groups.push({ namespace: w.namespace, workloads: [] });
    }
    groups[index.get(w.namespace)].workloads.push(w);
  }
  return groups;
}

// writeBlock explains why nothing about a workload can be changed, or
// returns "" when it can (UI-4).
export function writeBlock(w) {
  if (!w.source.writable) return SOURCE_REASONS[w.source.reason] || w.source.message || "No writable Git source";
  if (!w.canWrite) return "Read-only: you may not patch this Deployment";
  if (w.pending) return "A change is waiting for Flux to apply it";
  return "";
}

// controls decides which controls are usable for a workload, and when one is
// not, why (UI-3, UI-4).
export function controls(w) {
  const block = writeBlock(w);
  const usable = (extra = "") => ({ enabled: !block && !extra, reason: block || extra });
  const out = {
    automate: { ...usable(), checked: !!w.automated || (w.pending && w.pending.action === "automate") },
    policy: usable(w.tracked ? "" : "Track the workload first"),
    track: usable(),
    untrack: usable(),
    update: {},
  };
  if (w.pending && (w.pending.action === "deautomate" || w.pending.action === "untrack")) out.automate.checked = false;
  for (const c of w.containers) {
    out.update[c.name] = usable(
      w.automated ? "Automation keeps this tag current; turn it off to pick a tag by hand" : "",
    );
  }
  return out;
}

// primaryAction is what the row offers for a container.
export function updateOffer(w, c) {
  if (w.automated) return c.latest && c.latest !== c.tag ? { label: "Updating to " + c.latest, passive: true } : null;
  if (c.status === "update-available") return { label: "Update to " + c.latest, tag: c.latest, emphasis: true };
  return { label: "Change tag…" };
}

// tagChoices lists the tags offered by "update" (UI-3): Flux's candidates,
// without the tag already running.
export function tagChoices(c) {
  return (c.candidates || []).filter((t) => t && t !== c.tag);
}

// pendingLabel describes a committed change that is not live yet (UI-5).
export function pendingLabel(p) {
  const verbs = {
    automate: "Automating",
    deautomate: "Stopping automation",
    track: "Starting to track",
    untrack: "Untracking",
    update: "Updating",
  };
  return `${verbs[p.action] || "Changing"} · ${shortSHA(p.commit)} · waiting for Flux`;
}

// refreshDelay is how long to wait before reloading the list (UI-5): short
// while a commit is on its way to the cluster, a little longer while Flux is
// still scanning, relaxed otherwise.
export function refreshDelay(workloads) {
  const waiting = (w) => w.pending || (w.reasons || []).some((r) => r.waiting);
  if (workloads.some(waiting)) return 3000;
  if (workloads.some((w) => w.containers.some((c) => c.status === "scanning"))) return 5000;
  return 15000;
}

// confirmation builds the text of a confirmation dialog. It always names the
// repository and branch that will be committed to (UI-2).
export function confirmation(action, w, me, detail = {}) {
  const where = `${repoLabel(w.source.url)} (branch ${w.source.branch})`;
  const who = me && (me.name || me.username) ? ` as ${me.name || me.username}` : "";
  const target = `${w.namespace}/${w.name}`;
  const commit = `This commits to ${where}${who}.`;
  switch (action) {
    case "automate":
      return {
        title: `Automate ${target}?`,
        lines: [
          commit,
          "The commit adds the automation annotation and a setter marker on the image line. " +
            "Flux will then push new tags that match the policy to the same branch, without asking.",
        ],
        confirm: "Commit and automate",
      };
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
        title: `Update ${target}`,
        lines: [commit, `The commit sets the tag of container ${detail.container}. Flux applies it on its next sync.`],
        confirm: "Commit tag",
      };
  }
  throw new Error("unknown action " + action);
}

function workloadPath(w, leaf) {
  return `/api/v1/workloads/${encodeURIComponent(w.namespace)}/${encodeURIComponent(w.name)}/${leaf}`;
}

// currentPolicy is the workload-wide policy as the user would edit it.
export function currentPolicy(w) {
  const c = w.containers.find((c) => c.selected) || w.containers[0];
  return (c && c.policy) || DEFAULT_POLICY;
}

// automationRequest builds the request for ticking, unticking, tracking and
// policy edits (UI-2, UI-6). The policy is sent only when the user changed
// it, so toggling never rewrites a policy by accident.
export function automationRequest(w, automated, policyInput) {
  const body = { automated };
  const edited = (policyInput ?? "").trim();
  if (edited && edited !== currentPolicy(w)) body.policy = edited;
  return { method: "PUT", path: workloadPath(w, "automation"), body };
}

export function untrackRequest(w) {
  return { method: "DELETE", path: workloadPath(w, "automation") };
}

// updateRequest builds the request for "update" (UI-3).
export function updateRequest(w, container, tag) {
  return { method: "POST", path: workloadPath(w, "image"), body: { container, tag: (tag || "").trim() } };
}

const TAG = /^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$/;

export function validTag(tag) {
  return TAG.test((tag || "").trim());
}

// notices are the messages shown under a workload: what the controller
// found, and why the workload cannot be changed.
export function notices(w) {
  const out = [];
  if (w.invalid) out.push({ level: "error", text: "Invalid annotations: " + w.invalid });
  for (const r of w.reasons || []) {
    const who = r.container ? ` (${r.container})` : "";
    out.push({ level: r.waiting ? "info" : "error", text: `${r.reason}${who}: ${r.message}` });
  }
  for (const c of w.containers) {
    if (c.status === "error" && c.message) out.push({ level: "error", text: `${c.name}: ${c.message}` });
  }
  return out;
}
