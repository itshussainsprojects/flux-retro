// Run with: node --test web/ui/
import assert from "node:assert/strict";
import { test } from "node:test";

import {
  withFreshToken,
  askedAbout,
  ago,
  authBadge,
  readOnlyNotice,
  withReadOnly,
  historyEmpty,
  automationRequest,
  confirmation,
  controls,
  currentPolicy,
  detailView,
  dryRun,
  filterWorkloads,
  historyRows,
  imageShort,
  latestCell,
  lockNote,
  lockRequest,
  notices,
  parseRoute,
  pendingLabel,
  changeLabel,
  trailView,
  trailOpen,
  took,
  planView,
  pushesWith,
  SOURCE_STATES,
  rolloutLines,
  refreshDelay,
  releaseCandidates,
  releaseConfirmation,
  releaseLabel,
  releaseRequest,
  repoLabel,
  repoShort,
  routeTo,
  setupView,
  withSetup,
  summary,
  tagChoices,
  tagState,
  untrackRequest,
  updateCell,
  canPick,
  updateRequest,
  validLockMessage,
  validTag,
  workloadId,
  workloadKinds,
  automateCell,
  credentialsNote,
  FLUX_IMAGE_GUIDE,
  newerNote,
  workloadKey,
  workloadLabel,
  kindOf,
  followsNote,
  fluxNotes,
  pairNote,
  laterVersion,
  beyondCap,
  OPERATOR_INSTALL_DOCS,
  rows,
  members,
  flatten,
  findRow,
  rowLines,
  isRelease,
  chartLed,
  releaseWays,
  releaseAutomateCell,
  releaseChoice,
  releaseDetail,
  oneWayNote,
  releaseFailure,
  failure,
  syncWord,
  writeBlock,
  MAX_TRACK,
  hasContainers,
  trackOffer,
  trackCandidates,
  trackLabel,
  trackConfirmation,
  trackRequest,
  rowPicks,
  leftOut,
  releaseLeftOut,
  pushBlock,
} from "./static/logic.js";

function workload(over = {}) {
  return {
    namespace: "default",
    name: "podinfo",
    source: { writable: true, url: "https://github.com/acme/fleet.git", branch: "main", path: "./apps", kustomization: "flux-system/apps" },
    tracked: true,
    automated: false,
    locked: false,
    canWrite: true,
    inSync: true,
    containers: [
      {
        name: "app",
        image: "ghcr.io/stefanprodan/podinfo",
        tag: "6.5.0",
        selected: true,
        policy: "semver:^6.0.0",
        latest: "6.7.1",
        candidates: ["6.7.1", "6.7.0", "6.5.0"],
        status: "update-available",
      },
    ],
    ...over,
  };
}

const current = (over = {}) =>
  workload({ containers: [{ name: "app", image: "redis", tag: "7.2.4", selected: true, latest: "7.2.4", status: "up-to-date" }], ...over });

const me = { name: "Jane Doe", username: "jane@example.com" };

// ---- UI-1 ----

test("UI-1 a workload is identified as namespace:deployment/name", () => {
  assert.deepEqual(workloadId(workload({ namespace: "sock-shop", name: "carts" })), {
    prefix: "sock-shop:deployment/",
    name: "carts",
    text: "sock-shop:deployment/carts",
  });
});

test("UI-1 the image is shown without its registry host", () => {
  assert.equal(imageShort("ghcr.io/stefanprodan/podinfo"), "stefanprodan/podinfo");
  assert.equal(imageShort("registry.example.com:5000/team/api"), "team/api");
  assert.equal(imageShort("localhost/api"), "api");
  assert.equal(imageShort("weaveworksdemos/carts"), "weaveworksdemos/carts");
  assert.equal(imageShort("redis"), "redis");
});

test("UI-1 a tag is current when it is the latest, behind otherwise", () => {
  assert.equal(tagState({ tag: "6.5.0", latest: "6.7.1" }), "behind");
  assert.equal(tagState({ tag: "6.7.1", latest: "6.7.1" }), "current");
  assert.equal(tagState({ tag: "6.7.1" }), "plain");
  assert.equal(tagState({ tag: "", latest: "1" }), "plain");
});

test("UI-1 the latest column shows a newer tag, or why there is none", () => {
  const w = workload();
  assert.deepEqual(latestCell(w, w.containers[0]), { kind: "tag", text: "6.7.1" });
  const c = current();
  assert.equal(latestCell(c, c.containers[0]).kind, "none");
  assert.equal(latestCell(workload({ tracked: false }), w.containers[0]).kind, "none");
  assert.deepEqual(latestCell(w, { selected: true, status: "scanning" }), { kind: "note", text: "Scanning…" });
  // In setup mode nothing scans, and the cell does not pretend otherwise.
  assert.equal(latestCell(w, { selected: true, status: "scanning" }, { controllerRunning: false }).text, "Waiting for setup");
  assert.equal(latestCell(w, { selected: true, status: "scanning" }, { controllerRunning: true }).text, "Scanning…");
  assert.deepEqual(latestCell(w, { selected: false }), { kind: "note", text: "not selected" });
  assert.deepEqual(latestCell(w, { selected: true, status: "error", message: "401" }), { kind: "error", text: "Scan failed", title: "401" });
});

test("UI-1 text filter matches namespace, name, container, image and tag", () => {
  const list = [
    workload(),
    workload({ namespace: "staging", name: "api", containers: [{ name: "srv", image: "acme/api", tag: "1.0", status: "untracked" }] }),
  ];
  const names = (text) => filterWorkloads(list, { text }).map((w) => w.name);
  assert.deepEqual(names(""), ["podinfo", "api"]);
  assert.deepEqual(names("STAGING"), ["api"]);
  assert.deepEqual(names("podinfo 6.5"), ["podinfo"]);
  assert.deepEqual(names("srv"), ["api"]);
  assert.deepEqual(names("acme default"), []);
});

test("UI-1 the summary counts each bucket, and the buckets filter", () => {
  const list = [
    workload(),
    workload({ name: "auto", automated: true, containers: [{ name: "a", image: "x", status: "automated" }] }),
    workload({ name: "frozen", automated: true, locked: true }),
    workload({ name: "plain", tracked: false, containers: [{ name: "a", image: "x", status: "untracked" }] }),
    workload({ name: "broken", containers: [{ name: "a", image: "x", status: "error", message: "401" }] }),
    workload({ name: "bad", tracked: false, invalid: "nope", containers: [{ name: "a", image: "x", status: "untracked" }] }),
    workload({ name: "waiting", reasons: [{ reason: "WaitingForSync", message: "…", waiting: true }] }),
  ];
  assert.deepEqual(summary(list), { all: 7, automated: 2, locked: 1, updates: 3, problems: 2, untracked: 1 });
  assert.deepEqual(filterWorkloads(list, { kind: "problems" }).map((w) => w.name), ["broken", "bad"]);
  assert.deepEqual(filterWorkloads(list, { kind: "locked" }).map((w) => w.name), ["frozen"]);
  assert.deepEqual([...workloadKinds(list[2])].sort(), ["automated", "locked", "updates"]);
});

// ---- UI-2 ----

test("UI-2 confirmations name the repository, the branch and the user", () => {
  for (const action of ["automate", "deautomate", "track", "untrack", "policy", "update", "lock", "unlock"]) {
    const c = confirmation(action, workload(), me, { container: "app" });
    assert.match(c.lines[0], /github\.com\/acme\/fleet \(branch main\)/, action);
    assert.match(c.lines[0], /as Jane Doe/, action);
    assert.ok(c.title.includes("default/podinfo"), action);
    assert.ok(c.confirm, action);
  }
  assert.throws(() => confirmation("explode", workload(), me));
});

test("UI-2 a repository URL is never shown with credentials", () => {
  assert.equal(repoLabel("https://user:hunter2@github.com/acme/fleet.git"), "github.com/acme/fleet");
  assert.equal(repoLabel("ssh://git@github.com/acme/fleet"), "github.com/acme/fleet");
  assert.equal(repoLabel("file:///tmp/remote.git"), "/tmp/remote");
  assert.equal(repoLabel(""), "");
  const c = confirmation("automate", workload({ source: { writable: true, url: "https://bot:s3cret@git.example.com/x.git", branch: "main" } }), me);
  assert.ok(!c.lines.join(" ").includes("s3cret"));
  assert.equal(repoShort("file:///var/folders/ab/cd/T/demo/remote.git"), "…/demo/remote");
  assert.equal(repoShort("https://github.com/acme/fleet"), "github.com/acme/fleet");
});

test("UI-2 names are escaped in request paths", () => {
  const w = workload({ namespace: "a/b", name: "c d" });
  assert.equal(untrackRequest(w).path, "/api/v1/workloads/a%2Fb/c%20d/automation");
});

// ---- UI-3 ----

test("UI-3 update offers Flux's candidates and accepts a free-text tag", () => {
  const w = workload();
  assert.deepEqual(tagChoices(w.containers[0]), ["6.7.1", "6.7.0"]);
  assert.deepEqual(tagChoices({ tag: "1" }), []);
  assert.deepEqual(updateRequest(w, "app", " 6.7.1 "), {
    method: "POST",
    path: "/api/v1/workloads/default/podinfo/image",
    body: { container: "app", tag: "6.7.1" },
  });
  assert.ok(validTag("v1.2.3-rc.1"));
  assert.ok(validTag(" main-abc123 "));
  for (const bad of ["", "a b", "-x", "x # y", "a/b", "x".repeat(129)]) assert.ok(!validTag(bad), bad);
});

test("UI-3 the update column offers what makes sense for the container", () => {
  const w = workload();
  assert.deepEqual(updateCell(w, w.containers[0]), { kind: "button", label: "Update", tag: "6.7.1", enabled: true, reason: "" });
  const c = current();
  assert.deepEqual(updateCell(c, c.containers[0]), { kind: "text", label: "Up to date" });
  const u = workload({ tracked: false, containers: [{ name: "app", image: "x", tag: "1", status: "untracked" }] });
  // "Set tag…" is a button, enabled where it can work.
  assert.deepEqual(updateCell(u, u.containers[0]), { kind: "choose", label: "Set tag…", enabled: true, reason: "" });
});

test("UI-4 a row that can never be changed offers no control, a row the user may not change a disabled one", () => {
  const container = { name: "app", image: "x", tag: "1", status: "untracked" };
  const helm = workload({ tracked: false, containers: [container], source: { writable: false, reason: "HelmManaged" } });
  const cell = updateCell(helm, helm.containers[0]);
  assert.equal(cell.kind, "none");
  assert.match(cell.reason, /HelmRelease/);
  // Even with an update known, there is nothing to press.
  const behind = workload({ source: { writable: false, reason: "Unmanaged" } });
  assert.equal(updateCell(behind, behind.containers[0]).kind, "none");
  // What is true of the tag is still said.
  const fine = workload({ ...current(), source: { writable: false, reason: "HelmManaged" } });
  assert.deepEqual(updateCell(fine, fine.containers[0]), { kind: "text", label: "Up to date" });

  const readOnly = workload({ tracked: false, canWrite: false, containers: [container] });
  const ro = updateCell(readOnly, readOnly.containers[0]);
  assert.equal(ro.kind, "choose");
  assert.equal(ro.enabled, false);
  assert.ok(ro.reason);
});

test("UI-10 a row with an update that can be released by hand can be selected for it", () => {
  assert.equal(canPick(workload()), true);
  assert.equal(canPick(current()), false);
  assert.equal(canPick(workload({ source: { writable: false, reason: "HelmManaged" } })), false);
  assert.equal(canPick(workload({ canWrite: false })), false);
  assert.equal(canPick(workload({ locked: true })), false);
  assert.equal(canPick(workload({ automated: true })), false);
});

test("UI-14 Automate is a button on the row until the workload is automated", () => {
  const off = automateCell(workload({ tracked: false }));
  assert.deepEqual([off.kind, off.label, off.action, off.enabled], ["button", "Automate", "automate", true]);
  // Tracked and not automated is offered it too.
  assert.equal(automateCell(workload({ tracked: true, automated: false })).kind, "button");

  // On: the mark, not a button. Stopping is in the detail.
  const on = automateCell(workload({ automated: true }));
  assert.equal(on.kind, "on");
  assert.match(on.label, /Automated/);

  // Disabled, with the reason, where the user may not or it cannot work now.
  const readOnly = automateCell(workload({ canWrite: false }));
  assert.deepEqual([readOnly.kind, readOnly.enabled], ["button", false]);
  assert.match(readOnly.title, /Read-only/);
  const busy = automateCell(workload({ pending: { action: "update", commit: "abc" } }));
  assert.equal(busy.enabled, false);
  assert.match(busy.title, /waiting for Flux/);

  // Nothing at all where it can never work.
  assert.equal(automateCell(workload({ source: { writable: false, reason: "Unmanaged" } })).kind, "none");
});

test("UI-15 a later version than the policy selects is hinted at, naming the policy", () => {
  const held = { name: "app", image: "ghcr.io/x/podinfo", tag: "6.7.1", latest: "6.7.1", newest: "7.0.0", selected: true, policy: "semver:^6.0.0", status: "up-to-date" };
  const note = newerNote(workload({ containers: [held] }), held);
  assert.equal(note.tag, "7.0.0");
  assert.match(note.text, /7\.0\.0/);
  assert.match(note.title, /semver:\^6\.0\.0/);
  // An automated workload is held back just the same.
  assert.ok(newerNote(workload({ automated: true, containers: [held] }), held));

  assert.equal(newerNote(workload({ containers: [{ ...held, newest: "" }] }), { ...held, newest: "" }), null);
  assert.equal(newerNote(workload({ tracked: false, containers: [held] }), held), null);
  assert.equal(newerNote(workload({ containers: [{ ...held, selected: false }] }), { ...held, selected: false }), null);
});

test("UI-16 an image that needs credentials says so, says what to do, and is not offered automation", () => {
  const priv = { name: "app", image: "registry.example.com/team/api", tag: "1", selected: true, status: "error", message: "401 Unauthorized", needsCredentials: true };
  const w = workload({ automated: false, containers: [priv] });

  const cell = latestCell(w, priv);
  assert.deepEqual([cell.kind, cell.text], ["error", "Needs credentials"]);
  assert.match(cell.title, /public images/);

  const [n] = notices(w);
  assert.equal(n.link, FLUX_IMAGE_GUIDE);
  assert.match(n.text, /registry\.example\.com\/team\/api/);
  assert.match(n.text, /ImageRepository/);
  assert.equal(n.text.includes("401"), false);
  assert.equal(credentialsNote(priv), n.text.replace(/^app: /, ""));

  const auto = automateCell(w);
  assert.deepEqual([auto.kind, auto.enabled], ["button", false]);
  assert.match(auto.title, /without credentials/);
  assert.equal(detailView(w).actions.automate.enabled, false);
  // Tracking and locking stay possible, and so does stopping.
  assert.equal(detailView(w).actions.track.enabled, true);
  assert.equal(controls(workload({ automated: true, containers: [priv] })).automate.enabled, true);

  // Any other scan failure reads as before.
  const down = { ...priv, needsCredentials: false, message: "no such host" };
  assert.equal(latestCell(workload({ containers: [down] }), down).text, "Scan failed");
  assert.equal(notices(workload({ containers: [down] }))[0].link, undefined);
  assert.equal(automateCell(workload({ automated: false, containers: [down] })).enabled, true);
});

test("UI-3 update is unavailable for automated and for locked workloads, and says why", () => {
  const auto = workload({ automated: true, containers: [{ name: "app", image: "x", tag: "1", latest: "2", selected: true, status: "automated" }] });
  assert.equal(controls(auto).update.app.enabled, false);
  assert.match(controls(auto).update.app.reason, /turn it off/);
  assert.deepEqual(updateCell(auto, auto.containers[0]), { kind: "text", label: "Updating…", title: "Flux is moving this to 2" });

  const locked = workload({ locked: true, lockedBy: "jane@example.com", lockedMessage: "release freeze" });
  const cell = updateCell(locked, locked.containers[0]);
  assert.equal(cell.kind, "button");
  assert.equal(cell.enabled, false);
  assert.match(cell.reason, /Locked by jane@example.com: release freeze/);

  // Locked wins over automated: the lock is what stops the update.
  const both = workload({ automated: true, locked: true });
  assert.match(updateCell(both, both.containers[0]).reason, /Locked/);
});

// ---- UI-4 ----

test("UI-4 controls that cannot work are disabled with the reason", () => {
  const cases = [
    [{ source: { writable: false, reason: "HelmManaged", message: "x" } }, /HelmRelease/],
    [{ source: { writable: false, reason: "Unmanaged" } }, /Kustomization/],
    [{ source: { writable: false, reason: "Weird", message: "odd source" } }, /odd source/],
    [{ canWrite: false }, /Read-only/],
    [{ pending: { action: "update", commit: "abc" } }, /waiting for Flux/],
  ];
  for (const [over, why] of cases) {
    const ctl = controls(workload(over));
    for (const c of [ctl.automate, ctl.track, ctl.untrack, ctl.policy, ctl.lock, ctl.update.app]) {
      assert.equal(c.enabled, false);
      assert.match(c.reason, why);
    }
  }
  const fine = controls(workload());
  assert.ok(fine.automate.enabled && fine.update.app.enabled && fine.policy.enabled && fine.lock.enabled);
  assert.equal(controls(workload({ tracked: false })).policy.enabled, false);
  // A locked workload can still be unlocked, automated and untracked.
  const locked = controls(workload({ locked: true }));
  assert.ok(locked.lock.enabled && locked.automate.enabled && !locked.update.app.enabled);
});

test("UI-4 notices carry the controller's reasons and scan failures", () => {
  const w = workload({
    invalid: "bad value",
    reasons: [
      { reason: "ForeignMarker", container: "app", message: "already marked" },
      { reason: "WaitingForSync", message: "not applied yet", waiting: true },
    ],
    containers: [{ name: "app", image: "x", status: "error", message: "401 Unauthorized" }],
  });
  assert.deepEqual(notices(w), [
    { level: "error", text: "Invalid annotations: bad value" },
    { level: "error", text: "ForeignMarker (app): already marked" },
    { level: "info", text: "WaitingForSync: not applied yet" },
    { level: "error", text: "app: 401 Unauthorized" },
  ]);
  assert.deepEqual(notices(workload()), []);
});

// ---- UI-26 ----

// The trail of a change as the server gives it (WEB-24): automating a chart,
// with times like those measured on a cluster.
function trail(upTo, over = {}) {
  const at = (s) => new Date(Date.UTC(2026, 11, 14, 0, 32, 57) + s * 1000).toISOString();
  const first = "0a1b2c3d4e5f60718293a4b5c6d7e8f901234567";
  const second = "89abcdef0123456789abcdef0123456789abcdef";
  const ks = (name, from, to) => ({ id: "apply", of: `Kustomization flux-system/${name}`, start: at(from), ...(to === undefined ? {} : { end: at(to) }) });
  const steps = [
    { id: "commit", commit: first, start: at(0), end: at(2), steps: [
      { id: "clone", start: at(0), end: at(1.1) }, { id: "edit", start: at(1.1), end: at(1.2) }, { id: "push", start: at(1.2), end: at(2) }] },
    { id: "fetch", of: "GitRepository flux-system/flux-system", commit: first, start: at(2), end: at(3) },
    { id: "apply", of: "Kustomization flux-system/apps", commit: first, start: at(3), end: at(18),
      steps: [ks("crds", 3, 3), ks("infra-controllers", 3, 8), ks("infra-configs", 8, 13), ks("apps", 13, 18)] },
    { id: "scan", start: at(18), end: at(19) },
    { id: "select", start: at(19), end: at(20) },
    { id: "write", of: "ImageUpdateAutomation flux-system/flux-retro-flux-system-flux-system", commit: second, start: at(20), end: at(23) },
    { id: "fetch", of: "GitRepository flux-system/flux-system", commit: second, start: at(23), end: at(24) },
    { id: "apply", of: "Kustomization flux-system/apps", commit: second, start: at(24), end: at(39),
      steps: [ks("crds", 24, 24), ks("infra-controllers", 24, 29), ks("infra-configs", 29, 34), ks("apps", 34, 39)] },
    { id: "rollout", start: at(39), end: at(41), steps: [
      { id: "rollout", of: "OCIRepository flux-system/engine", start: at(39), end: at(41) },
      { id: "rollout", of: "HelmRelease releases/engine", start: at(39), end: at(41) }] },
  ];
  const done = upTo === undefined || upTo >= steps.length;
  const shown = done ? steps : steps.slice(0, upTo + 1).map((s, i) => (i === upTo ? { ...s, end: undefined } : s));
  return { action: "automate", commit: first, start: at(0), steps: shown, ...(done ? { end: at(41), outcome: "live" } : {}), at, ...over };
}

test("UI-26 a length of time is written to the tenth while it is short", () => {
  assert.deepEqual([0, 400, 999, 1000, 1100, 2000, 9940, 9950, 15400, 59400, 60000, 95000, 600000].map(took),
    ["under 1 s", "under 1 s", "under 1 s", "1 s", "1.1 s", "2 s", "9.9 s", "10 s", "15 s", "59 s", "1 min", "1 min 35 s", "10 min"]);
  assert.equal(took(-5), "");
  assert.equal(took(NaN), "");
});

test("UI-26 the trail of a change lists each step with how long it took", () => {
  const v = trailView(trail());
  assert.equal(v.title, "Automated · 0a1b2c3");
  assert.equal(v.state, "live");
  assert.equal(v.total, "41 s in all");
  assert.deepEqual(v.steps.map((s) => `${s.label}: ${s.took}`), [
    "Committed and pushed: 2 s",
    "Flux fetched the commit: 1 s",
    "Flux applied it: 15 s",
    "Flux scanned for versions: 1 s",
    "The policy selected a version: 1 s",
    "Flux's automation committed the version: 3 s",
    "Flux fetched that commit: 1 s",
    "Flux applied it: 15 s",
    "The version is running: 2 s",
  ]);
  // The parts of a step: the commit's own, each Kustomization on the way
  // with how long it had to itself, and what takes the version up.
  assert.deepEqual(v.steps[0].parts.map((p) => `${p.label} ${p.took}`), ["fetched the branch 1.1 s", "wrote the change under 1 s", "pushed under 1 s"]);
  assert.deepEqual(v.steps[2].parts.map((p) => `${p.label} ${p.took}`),
    ["Kustomization crds under 1 s", "Kustomization infra-controllers 5 s", "Kustomization infra-configs 5 s", "Kustomization apps 5 s"]);
  assert.equal(v.steps[2].parts[3].title, "Kustomization flux-system/apps");
  assert.deepEqual(v.steps[8].parts.map((p) => p.label), ["OCIRepository engine", "HelmRelease engine"]);
  // The commit Flux wrote is named; the one the change began with is in the title.
  assert.deepEqual(v.steps.map((s) => s.sha), ["0a1b2c3", "", "", "", "", "89abcde", "89abcde", "", ""]);
  assert.equal(v.steps[1].of, "GitRepository flux-system/flux-system");
  assert.equal(trailView(null), null);
  assert.equal(trailView({ steps: [] }), null);
});

test("UI-26 the step under way says what is waited for and for how long", () => {
  const t = trail(2);
  // A part under way begins where the last of what it waits for ended, as
  // far as that is known: apps still waits for infra-configs.
  t.steps[2].steps = t.steps[2].steps.map((p, i) => (i < 2 ? p : { ...p, end: undefined, start: i === 3 ? t.steps[2].start : p.start }));
  const now = Date.parse(t.at(12));
  const v = trailView(t, now);
  assert.equal(v.state, "open");
  assert.equal(v.total, "12 s so far");
  const step = v.steps[2];
  assert.deepEqual([step.label, step.open, step.took], ["Waiting for Flux to apply it", true, "9 s"]);
  assert.deepEqual(step.parts.map((p) => `${p.label} ${p.took}`),
    ["Kustomization crds under 1 s", "Kustomization infra-controllers 5 s", "Kustomization infra-configs waiting 4 s", "Kustomization apps waiting 9 s"]);
  assert.equal(trailOpen({ trail: t }), true);
  assert.equal(trailOpen({ trail: trail() }), false);
  assert.equal(trailOpen({}), false);

  // The row says it in one line, pending or not: automating stops being
  // pending once the annotation is applied, and Flux still has work to do.
  const w = workload({ pending: { action: "automate", commit: t.commit }, trail: t });
  assert.equal(changeLabel(w, now), "Automating · 0a1b2c3 · waiting for Flux to apply it · 9 s");
  const later = trail(5);
  assert.equal(changeLabel(workload({ automated: true, trail: later }), Date.parse(later.at(21))),
    "Automated · 0a1b2c3 · waiting for Flux's automation to commit the version · 1 s");
  assert.equal(trailView(trail(6), Date.parse(t.at(23.5))).steps[6].label, "Waiting for Flux to fetch that commit");
  // A pending change with no trail, or with the trail of an earlier one, is said as before.
  assert.equal(changeLabel(workload({ pending: { action: "lock", commit: "0123456789abcdef" } })), "Locking · 0123456 · waiting for Flux");
  assert.equal(changeLabel(workload({ pending: { action: "lock", commit: "0123456789abcdef" }, trail: t }), now), "Locking · 0123456 · waiting for Flux");
  assert.equal(changeLabel(workload({ trail: trail() })), "");
  // While a change is on its way the page reloads often.
  assert.equal(refreshDelay([workload({ trail: t })]), 3000);
  assert.equal(refreshDelay([workload({ trail: trail() })]), 15000);
});

test("UI-26 steps that took no time say why, and a change nobody saw finish says so", () => {
  const t = trail();
  t.steps[3] = { ...t.steps[3], note: "before", end: t.steps[3].start };
  t.steps[4] = { ...t.steps[4], note: "before", end: t.steps[4].start };
  t.steps[5] = { id: "write", of: t.steps[5].of, start: t.at(20), end: t.at(20), note: "nothing" };
  t.steps = t.steps.slice(0, 6);
  const v = trailView(t);
  assert.deepEqual(v.steps.slice(3).map((s) => [s.took, s.note]), [
    ["", "done before this change"],
    ["", "done before this change"],
    ["", "nothing to commit: Git already has the version the policy selects"],
  ]);

  const lost = trail(1, { end: trail().at(600), outcome: "unseen" });
  const u = trailView(lost);
  assert.equal(u.state, "unseen");
  assert.equal(u.total, "not seen to finish: flux-retro watched for 10 min");
  assert.deepEqual([u.steps[1].label, u.steps[1].took], ["Not seen: Flux to fetch the commit", ""]);
});

// ---- UI-5 ----

test("UI-5 a pending change shows its action and short commit", () => {
  assert.equal(pendingLabel({ action: "automate", commit: "0123456789abcdef" }), "Automating · 0123456 · waiting for Flux");
  assert.equal(pendingLabel({ action: "lock", commit: "0123456789abcdef" }), "Locking · 0123456 · waiting for Flux");
  assert.match(pendingLabel({ action: "something", commit: "ab" }), /^Changing · ab/);
  assert.equal(controls(workload({ pending: { action: "automate", commit: "a" } })).automate.checked, true);
  assert.equal(controls(workload({ automated: true, pending: { action: "deautomate", commit: "a" } })).automate.checked, false);
});

test("UI-5 UI-12 the page reloads sooner while something is on its way", () => {
  assert.equal(refreshDelay([workload()]), 15000);
  assert.equal(refreshDelay([workload({ pending: { action: "update", commit: "a" } })]), 3000);
  assert.equal(refreshDelay([workload({ reasons: [{ reason: "WaitingForSync", message: "", waiting: true }] })]), 3000);
  assert.equal(refreshDelay([workload({ containers: [{ name: "a", image: "x", status: "scanning" }] })]), 5000);
  assert.equal(refreshDelay([workload()], { ready: false }), 5000);
  assert.equal(refreshDelay([workload()], { ready: true }), 15000);
});

// ---- UI-6 ----

test("UI-6 the policy is sent only when the user edited it", () => {
  const w = workload();
  assert.equal(currentPolicy(w), "semver:^6.0.0");
  assert.deepEqual(automationRequest(w, true, "semver:^6.0.0").body, { automated: true });
  assert.deepEqual(automationRequest(w, true, "  ").body, { automated: true });
  assert.deepEqual(automationRequest(w, false).body, { automated: false });
  assert.deepEqual(automationRequest(w, true, " glob:main-* ").body, { automated: true, policy: "glob:main-*" });
  assert.equal(currentPolicy(workload({ tracked: false, containers: [{ name: "a", image: "x" }] })), "semver:*");
  const req = automationRequest(w, true);
  assert.equal(req.method, "PUT");
  assert.equal(req.path, "/api/v1/workloads/default/podinfo/automation");
});

// ---- UI-7 ----

test("UI-7 the detail shows the source, the controls and each container's releases", () => {
  const d = detailView(workload());
  assert.equal(d.id.text, "default:deployment/podinfo");
  assert.deepEqual(d.source, { repository: "github.com/acme/fleet", branch: "main", path: "./apps", kustomization: "flux-system/apps", helmRelease: "", pushWith: "", inSync: true });
  assert.equal(d.block, "");
  assert.deepEqual(
    [d.actions.automate, d.actions.lock, d.actions.track].map((a) => [a.label, a.action, a.enabled]),
    [
      ["Automate", "automate", true],
      ["Lock", "lock", true],
      ["Untrack", "untrack", true],
    ],
  );
  assert.equal(d.containers.length, 1);
  assert.deepEqual(d.containers[0].releases, [
    { tag: "6.5.0", running: true, latest: false },
    { tag: "6.7.1", running: false, latest: true },
    { tag: "6.7.0", running: false, latest: false },
  ]);
  assert.equal(d.containers[0].tagState, "behind");
  assert.equal(d.containers[0].update.enabled, true);
});

test("UI-7 the detail's controls follow the workload's state", () => {
  const auto = detailView(workload({ automated: true }));
  assert.deepEqual([auto.actions.automate.label, auto.actions.automate.action, auto.actions.automate.on], ["Stop automating", "deautomate", true]);
  assert.equal(auto.containers[0].update.enabled, false);

  const untracked = detailView(workload({ tracked: false }));
  assert.deepEqual([untracked.actions.track.label, untracked.actions.track.action], ["Track only", "track"]);
  assert.equal(untracked.actions.policy.enabled, false);

  const helm = detailView(workload({ source: { writable: false, reason: "HelmManaged" } }));
  assert.equal(helm.source, null);
  assert.match(helm.block, /HelmRelease/);
  assert.equal(helm.actions.automate.enabled, false);

  // A chart's workload that can be changed says whose values hold its tag.
  const chart = detailView(workload({ source: { writable: true, url: "https://example.com/fleet.git", branch: "main", kustomization: "flux-system/apps", helmRelease: "releases/podinfo" } }));
  assert.equal(chart.source.helmRelease, "releases/podinfo");
  assert.equal(chart.actions.automate.enabled, true);
  assert.equal(detailView(workload({})).source.helmRelease, "");
});

test("UI-7 the detail lists the workload's own history only", () => {
  const history = [
    { commit: "a", workloads: [{ namespace: "default", name: "podinfo" }] },
    { commit: "b", workloads: [{ namespace: "default", name: "other" }] },
    { commit: "c", workloads: [{ namespace: "default", name: "other" }, { namespace: "default", name: "podinfo" }] },
    { commit: "d", workloads: [{ namespace: "prod", name: "podinfo" }] },
  ];
  assert.deepEqual(detailView(workload(), history).history.map((e) => e.commit), ["a", "c"]);
});

// ---- UI-8 ----

test("UI-8 lock and unlock requests", () => {
  const w = workload();
  assert.deepEqual(lockRequest(w, true, " release freeze "), {
    method: "PUT",
    path: "/api/v1/workloads/default/podinfo/lock",
    body: { locked: true, message: "release freeze" },
  });
  assert.deepEqual(lockRequest(w, true, "  ").body, { locked: true });
  assert.deepEqual(lockRequest(w, false, "ignored").body, { locked: false });
  assert.ok(validLockMessage("") && validLockMessage("x".repeat(200)));
  assert.ok(!validLockMessage("x".repeat(201)) && !validLockMessage("two\nlines"));
});

test("UI-8 a locked workload says who locked it and why", () => {
  assert.equal(lockNote(workload()), "");
  assert.equal(lockNote(workload({ locked: true })), "Locked");
  assert.equal(lockNote(workload({ locked: true, lockedBy: "jane@example.com" })), "Locked by jane@example.com");
  assert.equal(lockNote(workload({ locked: true, lockedBy: "jane", lockedMessage: "freeze" })), "Locked by jane: freeze");
  const d = detailView(workload({ locked: true, lockedBy: "jane", lockedMessage: "freeze" }));
  assert.equal(d.lock, "Locked by jane: freeze");
  assert.deepEqual([d.actions.lock.label, d.actions.lock.action, d.actions.lock.on], ["Unlock", "unlock", true]);
  assert.match(confirmation("lock", workload({ automated: true }), me).lines[1], /removes the setter marker/);
  assert.match(confirmation("unlock", workload({ automated: true }), me).lines[1], /automation resumes/);
});

// ---- UI-9 ----

test("UI-9 every request has a plan-only twin", () => {
  assert.equal(dryRun(updateRequest(workload(), "app", "1")).path, "/api/v1/workloads/default/podinfo/image?dryRun=true");
  assert.equal(dryRun({ method: "POST", path: "/x?a=1" }).path, "/x?a=1&dryRun=true");
  const req = updateRequest(workload(), "app", "1");
  assert.deepEqual(dryRun(req).body, req.body);
  assert.equal(dryRun(req).method, "POST");
});

test("UI-9 a plan shows the files and lines that will change", () => {
  const v = planView({
    dryRun: true,
    changed: true,
    plans: [
      {
        repository: "https://bot:s3cret@github.com/acme/fleet.git",
        branch: "main",
        subject: "flux-retro: update default/podinfo app to 6.7.1",
        author: { name: "Jane Doe", email: "jane@example.com" },
        changed: true,
        files: [
          {
            path: "apps/podinfo.yaml",
            lines: [
              { op: "-", line: 11, text: "  image: x:6.5.0" },
              { op: "+", line: 11, text: "  image: x:6.7.1" },
            ],
          },
        ],
      },
    ],
  });
  assert.equal(v.changed, true);
  assert.equal(v.plans.length, 1);
  assert.equal(v.plans[0].where, "github.com/acme/fleet (branch main)");
  assert.equal(v.plans[0].author, "Jane Doe <jane@example.com>");
  assert.deepEqual(v.plans[0].files[0].lines.map((l) => [l.cls, l.line, l.text]), [
    ["del", 11, "  image: x:6.5.0"],
    ["add", 11, "  image: x:6.7.1"],
  ]);
});

test("UI-9 a plan that changes nothing offers nothing to commit", () => {
  assert.equal(planView({ dryRun: true, changed: false, plans: [{ repository: "x", branch: "main", files: [] }] }).changed, false);
  assert.deepEqual(planView(undefined), { changed: false, plans: [] });
});

test("UI-17 the plan says what will roll out, and how", () => {
  const base = { workload: "podinfo/podinfo-chart", container: "podinfo", image: "ghcr.io/stefanprodan/podinfo", from: "6.14.0" };
  const [commit] = rolloutLines([{ ...base, to: "6.15.0", by: "commit" }]);
  assert.deepEqual(commit, { who: "podinfo/podinfo-chart (podinfo)", change: "6.14.0 → 6.15.0", note: "Rolls out with this commit.", warn: false });

  const [flux] = rolloutLines([{ ...base, to: "6.17.0", by: "automation", policy: "semver:^6.0.0" }]);
  assert.equal(flux.change, "6.14.0 → 6.17.0");
  assert.match(flux.note, /Flux's automation writes it right after this commit, under semver:\^6\.0\.0, without asking again\./);
  assert.equal(flux.warn, false);

  const v = planView({ changed: true, plans: [{ repository: "x", branch: "main", changed: true, files: [], rollout: [{ ...base, to: "6.17.0", by: "automation", policy: "semver:^6.0.0" }] }] });
  assert.deepEqual(v.plans[0].rollout, [flux]);
});

test("UI-17 it says when nothing rolls out, when the version is not known, and when it goes back", () => {
  const base = { workload: "default/api", container: "app", image: "ghcr.io/org/api", from: "7.0.0", by: "automation", policy: "semver:^6.0.0" };

  const [same] = rolloutLines([{ ...base, from: "6.17.0", to: "6.17.0" }]);
  assert.equal(same.change, "");
  assert.equal(same.note, "Stays at 6.17.0: it is already the newest version that semver:^6.0.0 selects.");

  const [unknown] = rolloutLines([{ ...base }]);
  assert.equal(unknown.change, "7.0.0 → ?");
  assert.match(unknown.note, /Flux will scan ghcr\.io\/org\/api and roll out the newest version that semver:\^6\.0\.0 selects, without asking again\. That version is not known yet\./);

  const [back] = rolloutLines([{ ...base, to: "6.17.0", older: true }]);
  assert.equal(back.change, "7.0.0 → 6.17.0");
  assert.equal(back.warn, true);
  assert.match(back.note, /This is older than what runs now\.$/);
  const [byHand] = rolloutLines([{ ...base, by: "commit", policy: undefined, to: "6.0.0", older: true }]);
  assert.equal(byHand.note, "Rolls out with this commit. This is older than what runs now.");
  assert.equal(byHand.warn, true);

  for (const none of [[], undefined, null]) {
    assert.deepEqual(rolloutLines(none), [{ who: "", change: "", note: "This commit changes no running version.", warn: false }]);
  }
  assert.equal(rolloutLines([{ ...base, from: "", by: "commit", to: "1.0.0" }])[0].change, "(untagged) → 1.0.0");
});

// ---- UI-10 ----

test("UI-10 update all offers every update the user may release", () => {
  const list = [
    workload(),
    current({ name: "redis" }),
    workload({ name: "auto", automated: true }),
    workload({ name: "frozen", locked: true }),
    workload({ name: "theirs", canWrite: false }),
    workload({ name: "busy", pending: { action: "update", commit: "a" } }),
    workload({ namespace: "prod", name: "api", containers: [{ name: "srv", image: "x", tag: "1", latest: "2", selected: true, status: "update-available" }] }),
  ];
  const got = releaseCandidates(list).map(({ w, c, tag }) => `${w.namespace}/${w.name}/${c.name}=${tag}`);
  assert.deepEqual(got, ["default/podinfo/app=6.7.1", "prod/api/srv=2"]);
  assert.deepEqual(releaseLabel(list), { label: "Update all… (2)", enabled: true, count: 2 });

  const selected = new Set(["prod/api", "default/redis"]);
  assert.deepEqual(releaseCandidates(list, selected).map(({ w }) => w.name), ["api"]);
  assert.deepEqual(releaseLabel(list, selected), { label: "Update selected… (1)", enabled: true, count: 1 });
  assert.deepEqual(releaseLabel(list, new Set(["default/redis"])), { label: "Update selected…", enabled: false, count: 0 });
  assert.deepEqual(releaseLabel([current()]), { label: "Update all…", enabled: false, count: 0 });
});

test("UI-10 the release request and its confirmation", () => {
  const a = workload();
  const b = workload({ namespace: "prod", name: "api", source: { writable: true, url: "https://github.com/acme/prod.git", branch: "release" } });
  const items = releaseCandidates([a, b]);
  assert.deepEqual(releaseRequest(items), {
    method: "POST",
    path: "/api/v1/releases",
    body: {
      updates: [
        { namespace: "default", name: "podinfo", container: "app", tag: "6.7.1" },
        { namespace: "prod", name: "api", container: "app", tag: "6.7.1" },
      ],
    },
  });
  const c = releaseConfirmation(items, me);
  assert.equal(c.title, "Release 2 updates?");
  assert.match(c.lines[0], /github\.com\/acme\/fleet \(branch main\) and github\.com\/acme\/prod \(branch release\) as Jane Doe/);
  assert.match(c.lines[1], /one commit per repository/);
  const single = releaseConfirmation(items.slice(0, 1), me);
  assert.equal(single.title, "Release 1 update?");
  assert.match(single.lines[1], /single commit/);
});

// ---- UI-11 ----

test("UI-11 history says when, who, what, which tags and whether Flux applied it", () => {
  const now = Date.parse("2026-12-12T12:00:00Z");
  const rows = historyRows(
    [
      {
        commit: "0123456789abcdef",
        time: "2026-12-12T11:58:00Z",
        author: "Jane Doe",
        action: "update",
        workloads: [{ namespace: "shop", name: "podinfo" }],
        changes: [{ namespace: "shop", name: "podinfo", container: "app", old: "6.5.0", new: "6.7.1" }],
        applied: false,
        repository: "https://github.com/acme/fleet.git",
        branch: "main",
      },
      {
        commit: "fedcba9876543210",
        time: "2026-12-12T09:00:00Z",
        author: "flux-retro",
        action: "automation",
        workloads: [{ namespace: "shop", name: "" }],
        changes: [{ namespace: "shop", setter: "shop:gone-app", old: "1", new: "2" }],
        applied: true,
        repository: "https://github.com/acme/fleet.git",
        branch: "main",
      },
      { commit: "aa", time: "2026-12-10T12:00:00Z", author: "Bob", action: "lock", reason: "freeze", workloads: [{ namespace: "shop", name: "cart" }], applied: true },
    ],
    now,
  );
  assert.deepEqual(
    rows.map((r) => [r.when, r.who, r.what, r.sha, r.state]),
    [
      ["2m ago", "Jane Doe", "Release", "0123456", "Waiting for Flux"],
      ["3h ago", "Flux", "Automated release", "fedcba9", "Applied"],
      ["2d ago", "Bob", "Locked", "aa", "Applied"],
    ],
  );
  assert.deepEqual(rows[0].workloads, ["shop:deployment/podinfo"]);
  assert.deepEqual(rows[0].changes, [{ label: "app", old: "6.5.0", new: "6.7.1" }]);
  assert.deepEqual(rows[1].changes, [{ label: "shop:gone-app", old: "1", new: "2" }]);
  assert.match(rows[1].workloads[0], /no longer exists/);
  assert.equal(rows[2].reason, "freeze");
  assert.equal(rows[0].where, "github.com/acme/fleet (branch main)");
  assert.deepEqual(historyRows(undefined), []);
  assert.equal(ago("2026-12-12T11:59:30Z", now), "30s ago");
});

// ---- UI-12 ----

const setup = (next, states) => ({
  ready: !next,
  next: next || "",
  steps: ["flux", "image-controllers", "git-write", "first-workload"].map((id, i) => ({
    id,
    title: `Title of ${id}`,
    state: states[i],
    detail: `Detail of ${id}`,
  })),
});

test("UI-12 the guide highlights the first step that is not done", () => {
  const v = setupView(setup("image-controllers", ["done", "todo", "blocked", "blocked"]));
  assert.deepEqual([v.ready, v.done, v.total, v.current], [false, 1, 4, 1]);
  assert.deepEqual(v.steps.map((s) => [s.number, s.current]), [
    [1, false],
    [2, true],
    [3, false],
    [4, false],
  ]);
  const done = setupView(setup("", ["done", "done", "done", "done"]));
  assert.deepEqual([done.ready, done.done, done.current, done.cta, done.landing], [true, 4, -1, null, false]);
});

test("UI-12 Deploy shows a call to action naming the step to do", () => {
  const v = setupView(setup("git-write", ["done", "done", "todo", "blocked"]));
  assert.deepEqual(v.cta, {
    title: "Finish setting up image automation",
    step: "Step 3 of 4: Title of git-write",
    text: "Detail of git-write",
    button: "Continue setup",
  });
  assert.equal(v.landing, false);
});

test("UI-12 Setup is the landing view while the image controllers are missing", () => {
  const missing = setup("image-controllers", ["done", "todo", "blocked", "blocked"]);
  assert.equal(setupView(missing).landing, true);
  assert.equal(setupView(setup("flux", ["todo", "blocked", "blocked", "blocked"])).landing, true);
  assert.deepEqual(parseRoute("", missing), { view: "setup", workload: null });
  assert.deepEqual(parseRoute("#/deploy", missing), { view: "deploy", workload: null });
  assert.deepEqual(parseRoute("", setup("", ["done", "done", "done", "done"])), { view: "deploy", workload: null });
  assert.deepEqual(parseRoute("", undefined), { view: "deploy", workload: null });
});

test("UI-4 UI-12 nothing can be changed until the image controllers are there, and the controls say so", () => {
  const w = workload();
  const missing = setup("image-controllers", ["done", "todo", "blocked", "blocked"]);
  const [held] = withSetup([w], missing);
  assert.match(controls(held).automate.reason, /Finish setup first/);
  assert.equal(controls(held).automate.enabled, false);
  assert.equal(releaseCandidates([held]).length, 0);
  // A read-only deploy key is a later step: the server still takes the
  // request and reports the push error itself.
  const later = setup("git-write", ["done", "done", "todo", "blocked"]);
  assert.equal(withSetup([w], later)[0], w);
  assert.equal(withSetup([w], undefined)[0], w);
});

test("UI-7 UI-11 UI-12 views and the open workload live in the address", () => {
  assert.deepEqual(parseRoute("#/history"), { view: "history", workload: null });
  assert.deepEqual(parseRoute("#/setup"), { view: "setup", workload: null });
  assert.deepEqual(parseRoute("#/deploy/shop/podinfo"), { view: "deploy", workload: "shop/podinfo" });
  assert.deepEqual(parseRoute("#/nonsense"), { view: "deploy", workload: null });
  assert.equal(routeTo("deploy", "shop/pod info"), "#/deploy/shop/pod%20info");
  assert.equal(routeTo("history"), "#/history");
  assert.deepEqual(parseRoute(routeTo("deploy", "a b/c")), { view: "deploy", workload: "a b/c" });
});

// An import of its own, so that the list at the top is not a place where
// every new test meets.
import { afterSignOut } from "./static/logic.js";

test("AUTH-12 after sign-out the page goes where the server says, and to itself otherwise", () => {
  const issuer = "https://id.example.com/api/oidc/end-session?client_id=flux-retro&id_token_hint=a.b.c";
  assert.equal(afterSignOut({ redirect: issuer }), issuer);
  // No end_session_endpoint: the server answers 204, which api() turns into {}.
  assert.equal(afterSignOut({}), "/");
  assert.equal(afterSignOut(undefined), "/");
  // Only a web address is followed.
  for (const bad of ["javascript:alert(1)", "data:text/html,x", "//id.example.com/x", "/auth/login", "", 7, null, {}]) {
    assert.equal(afterSignOut({ redirect: bad }), "/", String(bad));
  }
});

test("UI-13 with no sign-in the page says which mode it is in", () => {
  assert.equal(authBadge({ authMode: "oidc", authDisabled: false }), null);
  assert.equal(authBadge({ authDisabled: false }), null);
  const lan = authBadge({ authMode: "lan", authDisabled: true });
  assert.equal(lan.label, "LAN mode");
  assert.match(lan.title, /no sign-in/);
  assert.match(lan.title, /full access/);
  const none = authBadge({ authMode: "none", authDisabled: true });
  assert.equal(none.label, "auth disabled");
  // An older server says only that auth is disabled.
  assert.equal(authBadge({ authDisabled: true }).label, "auth disabled");
});

// ---- UI-18, UI-19, UI-20: rows that are not Deployments ----

const chart = (over = {}) =>
  workload({
    kind: "OCIRepository",
    usedBy: ["default/podinfo-release"],
    containers: [
      { name: "chart", image: "ghcr.io/stefanprodan/charts/podinfo", tag: "6.5.0", selected: true, policy: "semver:*", latest: "6.7.1", candidates: ["6.7.1"], status: "update-available" },
    ],
    ...over,
  });

const fluxRow = (over = {}, fluxOver = {}) =>
  workload({
    kind: "FluxInstance",
    namespace: "flux-system",
    name: "flux",
    containers: [
      { name: "flux", image: "ghcr.io/fluxcd/flux-manifests", tag: "2.6.1", selected: true, policy: "semver:*", latest: "2.6.1", newest: "2.7.0", candidates: ["2.7.0", "2.6.1"], status: "up-to-date" },
    ],
    flux: {
      running: "v2.6.1",
      cap: "2.6.1",
      components: ["helm-controller", "source-controller"],
      inGit: true,
      install: "paired",
      path: "./clusters/prod",
      operator: { deployment: "flux-system/flux-operator", version: "0.20.0", helmRelease: "flux-system/flux-operator", inGit: true, chart: { kind: "OCIRepository", namespace: "flux-system", name: "flux-operator" } },
      ...fluxOver,
    },
    ...over,
  });

const operatorRow = (over = {}) =>
  chart({
    namespace: "flux-system",
    name: "flux-operator",
    tracked: false,
    containers: [{ name: "chart", image: "ghcr.io/controlplaneio-fluxcd/charts/flux-operator", tag: "0.20.0", selected: false, status: "untracked" }],
    ...over,
  });

test("UI-18 a chart and a FluxInstance are rows with their own names, keys and paths", () => {
  assert.equal(kindOf(workload()), "Deployment");
  assert.equal(workloadId(chart()).text, "default:chart/podinfo");
  assert.equal(workloadId(fluxRow()).text, "flux-system:flux/flux");
  // A chart and the Deployment it renders share a name and are two rows.
  assert.equal(workloadKey(workload()), "default/podinfo");
  assert.equal(workloadKey(chart()), "default/chart:podinfo");
  assert.notEqual(workloadKey(chart()), workloadKey(workload()));
  assert.deepEqual(parseRoute(routeTo("deploy", workloadKey(chart()))), { view: "deploy", workload: "default/chart:podinfo" });
  assert.equal(workloadLabel(chart()), "chart default/podinfo");
  assert.equal(workloadLabel(fluxRow()), "Flux flux-system/flux");

  // Requests name the kind; a Deployment's do not change.
  assert.equal(automationRequest(chart(), true).path, "/api/v1/workloads/default/podinfo/automation?kind=OCIRepository");
  assert.equal(updateRequest(fluxRow(), "flux", "2.6.2").path, "/api/v1/workloads/flux-system/flux/image?kind=FluxInstance");
  assert.equal(dryRun(lockRequest(chart(), true)).path, "/api/v1/workloads/default/podinfo/lock?kind=OCIRepository&dryRun=true");
  assert.equal(automationRequest(workload(), true).path, "/api/v1/workloads/default/podinfo/automation");
  const release = releaseRequest([
    { w: chart(), c: chart().containers[0], tag: "6.7.1" },
    { w: workload(), c: workload().containers[0], tag: "6.7.1" },
  ]);
  assert.deepEqual(release.body.updates, [
    { kind: "OCIRepository", namespace: "default", name: "podinfo", container: "chart", tag: "6.7.1" },
    { namespace: "default", name: "podinfo", container: "app", tag: "6.7.1" },
  ]);
});

test("UI-18 a chart is updated and automated like any row, in words that fit it", () => {
  const cell = updateCell(chart(), chart().containers[0]);
  assert.equal(cell.kind, "button");
  assert.equal(cell.tag, "6.7.1");
  assert.equal(automateCell(chart()).kind, "button");
  assert.ok(canPick(chart()));

  const auto = confirmation("automate", chart(), me);
  assert.equal(auto.title, "Automate chart default/podinfo?");
  assert.match(auto.lines[1], /marker on the chart version \(spec\.ref\.tag\)/);
  assert.match(confirmation("update", fluxRow(), me, { container: "flux" }).lines[1], /sets the Flux version \(spec\.distribution\.version\)/);
  assert.match(controls(chart({ canWrite: false })).automate.reason, /may not patch this OCIRepository/);

  const d = detailView(chart(), [
    { workloads: [{ kind: "OCIRepository", namespace: "default", name: "podinfo" }], commit: "a" },
    { workloads: [{ namespace: "default", name: "podinfo" }], commit: "b" },
  ]);
  assert.equal(d.lineHeading, "Version");
  assert.deepEqual(d.usedBy, ["default/podinfo-release"]);
  assert.deepEqual(d.history.map((e) => e.commit), ["a"], "the Deployment of the same name has its own history");
  assert.equal(detailView(workload(), []).lineHeading, "Container");
  assert.equal(historyRows([{ time: new Date().toISOString(), action: "automate", workloads: [{ kind: "OCIRepository", namespace: "default", name: "podinfo" }] }])[0].workloads[0], "default:chart/podinfo");
  assert.equal(filterWorkloads([chart(), workload()], { text: "chart" }).length, 1);
});

test("UI-19 a range in Git is shown as automation that is already there", () => {
  const range = chart({ follows: "6.x", tracked: false, containers: [{ name: "chart", image: "ghcr.io/stefanprodan/charts/podinfo", tag: "6.7.1", selected: false, status: "untracked" }] });
  const cell = automateCell(range);
  assert.equal(cell.kind, "follows");
  assert.equal(cell.label, "Flux follows 6.x");
  // The range is its own part, so the row can show all of it.
  assert.equal(cell.words, "Flux follows");
  assert.equal(cell.range, "6.x");
  assert.match(cell.title, /automation in its simplest form/);
  assert.match(cell.title, /pin one version in Git and automate it here/);
  assert.equal(cell.action, undefined, "no Automate button is offered");
  assert.equal(followsNote(range), cell.title);

  // Counted as automated, never as untracked or as an update to release.
  const kinds = workloadKinds(range);
  assert.ok(kinds.has("automated"));
  assert.ok(!kinds.has("untracked"));
  const behind = chart({ follows: "6.x" });
  assert.ok(!workloadKinds(behind).has("updates"));
  assert.equal(releaseCandidates([behind]).length, 0);
  assert.ok(!canPick(behind));

  // Nothing about it can be changed from here, and the reason is the range.
  const up = updateCell(range, range.containers[0]);
  assert.equal(up.kind, "text");
  assert.equal(up.label, "Upgraded by Flux");
  const ctl = controls(range);
  assert.ok(!ctl.automate.enabled && !ctl.lock.enabled && !ctl.track.enabled);
  assert.match(ctl.automate.reason, /Follows the range 6\.x/);
});

test("UI-20 the Flux row says how far its operator lets Flux go", () => {
  assert.ok(laterVersion("v2.7.0", "2.6.1"));
  assert.ok(!laterVersion("2.6.1", "v2.6.1"));
  assert.ok(!laterVersion("2.6.0", "2.6.1"));
  assert.ok(!laterVersion("main", "2.6.1"));

  const w = fluxRow();
  const newer = newerNote(w, w.containers[0]);
  assert.equal(newer.tag, "2.7.0");
  assert.match(newer.title, /Flux Operator that runs installs up to 2\.6\.1/);
  assert.match(newer.title, /Upgrade the operator first/);

  const op = operatorRow({ tracked: true, containers: [{ name: "chart", image: "x", tag: "0.20.0", selected: true, latest: "0.21.0", status: "update-available" }] });
  const notes = fluxNotes(w, [w, op]);
  assert.equal(notes[0].level, "warn");
  assert.match(notes[0].text, /Flux 2\.7\.0 is out/);
  assert.match(notes[0].text, /\(0\.20\.0\) installs up to 2\.6\.1/);
  assert.match(notes[0].text, /flux-system\/flux-operator, has 0\.21\.0 available/);
  assert.match(notes.at(-1).text, /Installs helm-controller, source-controller/);

  // A version beyond the cap is shown and not offered.
  assert.deepEqual(tagChoices(w.containers[0], w), ["2.6.1"].filter((t) => t !== w.containers[0].tag));
  const shown = detailView(w, []).containers[0].releases;
  assert.deepEqual(shown.map((r) => [r.tag, !!r.beyond]), [["2.6.1", false], ["2.7.0", true]]);
  assert.ok(!beyondCap(workload(), "9.9.9"), "only Flux has a cap");

  // Within the cap there is nothing to warn about, and a Deployment has no such notes.
  const within = fluxRow({ containers: [{ ...w.containers[0], newest: undefined }] });
  assert.ok(!fluxNotes(within, [within, op]).some((n) => /is out/.test(n.text)));
  assert.deepEqual(fluxNotes(workload(), []), []);
});

test("UI-20 automating Flux brings its operator along, and says so", () => {
  const w = fluxRow();
  const op = operatorRow();
  assert.match(pairNote(w, [w, op]), /same commit automates the Flux Operator's chart, flux-system\/flux-operator/);
  const text = confirmation("automate", w, me, { pair: pairNote(w, [w, op]) });
  assert.equal(text.title, "Automate Flux flux-system/flux?");
  assert.equal(text.lines.length, 3);
  assert.match(text.lines[2], /the operator first, then Flux/);
  assert.match(fluxNotes(w, [w, op]).find((n) => n.level === "info").text, /Automating this row automates both/);

  // Nothing to add when the chart is automated already, follows a range, or is no pair.
  assert.equal(pairNote(w, [w, operatorRow({ automated: true })]), "");
  assert.equal(pairNote(w, [w, operatorRow({ follows: "0.x" })]), "");
  assert.equal(pairNote(fluxRow({}, { install: "operator-not-in-git" }), [w, op]), "");
  assert.equal(pairNote(chart(), [w, op]), "");
  assert.equal(confirmation("automate", chart(), me, { pair: "" }).lines.length, 2);
  assert.match(fluxNotes(w, [w, operatorRow({ follows: "0.x" })])[1].text, /follows the range 0\.x/);

  // Flux automated alone is a state worth a warning.
  const alone = fluxNotes(fluxRow({ automated: true }), [w, op]).find((n) => /its operator is not/.test(n.text));
  assert.equal(alone.level, "warn");
  assert.match(alone.text, /automate that row too/);

  // What the server leaves out of a paired change reaches the review.
  const view = planView({ changed: true, plans: [{ repository: "https://github.com/acme/fleet.git", branch: "main", changed: true, notes: ["The Flux Operator's chart is not automated with it."], rollout: [], files: [] }] });
  assert.deepEqual(view.plans[0].notes, ["The Flux Operator's chart is not automated with it."]);
  assert.deepEqual(planView({ plans: [{ repository: "x", branch: "main" }] }).plans[0].notes, []);
});

test("UI-20 what is not in Git is named, with the manifests that would bring it in", () => {
  const manifests = "kind: OCIRepository\n---\nkind: HelmRelease\n";
  const byHand = fluxRow({}, { install: "operator-not-in-git", suggest: manifests, operator: { deployment: "flux-system/flux-operator", version: "0.20.0", inGit: false } });
  let note = fluxNotes(byHand, [byHand]).find((n) => n.code);
  assert.equal(note.level, "warn");
  assert.match(note.text, /installed by hand/);
  assert.match(note.text, /add these manifests under \.\/clusters\/prod, next to the FluxInstance/);
  assert.match(note.text, /flux-retro does not add files/);
  assert.equal(note.code, manifests);
  assert.equal(note.link, OPERATOR_INSTALL_DOCS);

  const loose = fluxRow({ source: { writable: false, reason: "Unmanaged" } }, { install: "instance-not-in-git", inGit: false, path: "", suggest: "kind: FluxInstance\n" });
  note = fluxNotes(loose, [loose]).find((n) => n.code);
  assert.match(note.text, /applied by hand/);
  assert.equal(note.code, "kind: FluxInstance\n");
  assert.equal(automateCell(loose).kind, "none");

  const neither = fluxRow({ source: { writable: false, reason: "Unmanaged" } }, { install: "neither-in-git", inGit: false, suggest: manifests + "---\nkind: FluxInstance\n" });
  note = fluxNotes(neither, [neither]).find((n) => n.code);
  assert.match(note.text, /Neither this FluxInstance nor the Flux Operator is in Git/);
  assert.match(note.code, /kind: FluxInstance/);

  const other = fluxRow({}, { install: "chart-not-followed", operator: { deployment: "flux-system/flux-operator", helmRelease: "flux-system/flux-operator", inGit: true } });
  assert.match(fluxNotes(other, [other]).find((n) => /HelmRelease/.test(n.text)).text, /does not take its chart from an OCIRepository/);

  // No operator found: nothing is claimed about it.
  const unknown = fluxRow({ containers: [{ ...fluxRow().containers[0], newest: undefined }] }, { install: "operator-not-found", operator: undefined, components: [] });
  assert.deepEqual(fluxNotes(unknown, [unknown]), []);
});

// ---- HelmReleases: UI-21, UI-22, UI-23 ----

// The chart of HelmRelease default/podinfo-release, untracked unless said
// otherwise, and the Deployment that release renders.
const relChart = (over = {}) =>
  chart({
    name: "podinfo-chart",
    tracked: false,
    containers: [{ name: "chart", image: "ghcr.io/stefanprodan/charts/podinfo", tag: "6.5.0", selected: false, status: "untracked" }],
    ...over,
  });
const rendered = (over = {}, chartOver = {}) =>
  workload({
    name: "podinfo-app",
    tracked: false,
    source: { ...workload().source, helmRelease: "default/podinfo-release" },
    chart: { namespace: "default", name: "podinfo-chart", ...chartOver },
    containers: [{ name: "app", image: "ghcr.io/stefanprodan/podinfo", tag: "6.5.0", selected: false, status: "untracked", pin: "tag" }],
    ...over,
  });
const tracked = (c) => ({ ...c, selected: true, policy: "semver:*", latest: "6.7.1", candidates: ["6.7.1"], status: "update-available" });

test("UI-21 a HelmRelease is one row; its chart and its images are lines of it", () => {
  const plain = workload({ name: "plain" });
  const lone = chart({ name: "lone", usedBy: [] });
  const list = rows([relChart(), plain, rendered(), lone]);
  assert.deepEqual(list.map((r) => workloadId(r).text), [
    "default:chart/lone",
    "default:deployment/plain",
    "default:helmrelease/podinfo-release",
  ], "a chart nobody installs and a Deployment no chart renders stay rows");

  const rel = list[2];
  assert.ok(isRelease(rel) && !isRelease(plain));
  assert.equal(workloadKey(rel), "default/helmrelease:podinfo-release");
  assert.deepEqual(members(rel).map(workloadKey), ["default/chart:podinfo-chart", "default/podinfo-app"]);
  assert.deepEqual(rowLines(rel).map((l) => [l.label, l.c.image]), [
    ["chart", "ghcr.io/stefanprodan/charts/podinfo"],
    ["image", "ghcr.io/stefanprodan/podinfo"],
  ], "the chart first, then each image");

  // One place in the address, which the address of any line leads to.
  assert.equal(findRow(list, "default/helmrelease:podinfo-release"), rel);
  assert.equal(findRow(list, "default/chart:podinfo-chart"), rel);
  assert.equal(findRow(list, "default/podinfo-app"), rel);
  assert.equal(findRow(list, "default/plain"), plain);
  assert.equal(findRow(list, "default/gone"), null);
  assert.deepEqual(parseRoute(routeTo("deploy", workloadKey(rel)), null), { view: "deploy", workload: "default/helmrelease:podinfo-release" });

  // A chart that two releases install is a line of each, and one workload.
  const shared = rows([
    relChart({ usedBy: ["default/a", "default/b"] }),
    rendered({ name: "a", source: { ...workload().source, helmRelease: "default/a" } }),
  ]);
  assert.deepEqual(shared.map((r) => [r.name, members(r).length]), [["a", 2], ["b", 1]]);
  assert.equal(flatten(shared).length, 2);

  // Several images are told apart by the Deployment and container.
  const two = rows([relChart(), rendered(), rendered({ name: "worker" })])[0];
  assert.deepEqual(rowLines(two).map((l) => l.label), ["chart", "image · podinfo-app/app", "image · worker/app"]);

  // One history, made of its lines'.
  const d = releaseDetail(rel, [
    { workloads: [{ kind: "OCIRepository", namespace: "default", name: "podinfo-chart" }], commit: "a" },
    { workloads: [{ namespace: "default", name: "podinfo-app" }], commit: "b" },
    { workloads: [{ namespace: "default", name: "plain" }], commit: "c" },
  ]);
  assert.deepEqual(d.history.map((e) => e.commit), ["a", "b"]);
  assert.deepEqual(d.members.map((m) => `${m.what} ${m.name}`), ["Chart default/podinfo-chart", "Image default/podinfo-app"]);
});

test("UI-21 the summary and the filter count a release once", () => {
  const untouched = rows([relChart(), rendered(), workload({ name: "plain" })]);
  assert.deepEqual(summary(untouched), { all: 2, automated: 0, locked: 0, updates: 1, problems: 0, untracked: 1 });

  // Automated when either line is; not "untracked" while anything is tracked.
  const byChart = rows([relChart({ tracked: true, automated: true }), rendered({}, { automated: true })])[0];
  assert.deepEqual([...workloadKinds(byChart)], ["automated"]);
  const byRange = rows([relChart({ follows: "6.x" }), rendered({}, { follows: "6.x" })])[0];
  assert.deepEqual([...workloadKinds(byRange)], ["automated"]);
  const byImage = rows([relChart(), rendered({ tracked: true, automated: true })])[0];
  assert.deepEqual([...workloadKinds(byImage)], ["automated"]);

  // The filter finds a release by its own name, its kind, or a line's image.
  for (const text of ["podinfo-release", "helmrelease", "charts/podinfo", "podinfo-app"]) {
    assert.equal(filterWorkloads(untouched, { text }).length, 1, text);
  }
  assert.equal(filterWorkloads(untouched, { kind: "untracked" })[0].name, "podinfo-release");
});

test("UI-22 one Automate, and one choice: the chart, recommended, before the image tag", () => {
  const rel = rows([relChart(), rendered()])[0];
  const cell = releaseAutomateCell(rel);
  assert.equal(cell.kind, "button");
  assert.equal(cell.label, "Automate");
  assert.ok(cell.enabled);

  const choice = releaseChoice(rel, me);
  assert.deepEqual(choice.ways.map((w) => [w.way, w.recommended, w.enabled]), [["chart", true, true], ["image", false, true]]);
  assert.equal(choice.chosen, "chart", "the chart is chosen to begin with");
  assert.match(choice.title, /HelmRelease default\/podinfo-release/);
  assert.match(choice.lines[0], /github\.com\/acme\/fleet \(branch main\) as Jane Doe/);
  assert.match(choice.lines[1], /upgraded one way/);
  assert.match(choice.ways[0].text, /one line in Git moves the whole release/);
  assert.match(choice.ways[1].text, /chart cannot be followed/);
  // The values set the image's tag: the chart's way says what that means,
  // and offers to take it out (UI-24).
  assert.match(choice.ways[0].unpin.kept, /outranks the chart's own/);
  assert.equal(choice.ways[1].unpin, undefined, "the image tag's way has nothing to take out");
  // Each way is carried by its own workload.
  assert.equal(workloadKey(choice.ways[0].w), "default/chart:podinfo-chart");
  assert.equal(workloadKey(choice.ways[1].w), "default/podinfo-app");
  assert.equal(automationRequest(choice.ways[0].w, true).path, "/api/v1/workloads/default/podinfo-chart/automation?kind=OCIRepository");
});

test("UI-22 a way that cannot be chosen says why, and the other is chosen", () => {
  // The image is the chart's own: only the chart can be automated.
  const own = rows([relChart(), rendered({ containers: [{ name: "app", image: "ghcr.io/acme/search", tag: "2.3.1", selected: false, status: "untracked", chartDefault: true }] })])[0];
  let [byChart, byImage] = releaseWays(own);
  assert.ok(byChart.enabled);
  assert.ok(!byImage.enabled);
  assert.match(byImage.reason, /values of the HelmRelease set no tag for this image/);
  assert.equal(byChart.caveats.length, 0, "nothing in the values holds the image back");
  assert.equal(byChart.unpin, null, "and there is nothing to take out of them");
  assert.equal(releaseChoice(own, me).chosen, "chart");

  // No chart that flux-retro follows: only the image tag.
  const noChart = rows([rendered({ chart: undefined })])[0];
  [byChart, byImage] = releaseWays(noChart);
  assert.ok(!byChart.enabled);
  assert.match(byChart.reason, /does not take its chart from an OCIRepository/);
  assert.ok(byImage.enabled);
  assert.equal(releaseChoice(noChart, me).chosen, "image");
  assert.ok(releaseAutomateCell(noChart).enabled);

  // The chart cannot be changed: its reason is the chart's own.
  const readonly = rows([relChart({ canWrite: false }), rendered()])[0];
  [byChart, byImage] = releaseWays(readonly);
  assert.ok(!byChart.enabled);
  assert.match(byChart.reason, /you may not patch this OCIRepository/);
  assert.equal(releaseChoice(readonly, me).chosen, "image");

  // Neither: the button is there, disabled, and says why.
  const stuck = rows([relChart({ canWrite: false }), rendered({ canWrite: false })])[0];
  const cell = releaseAutomateCell(stuck);
  assert.equal(cell.kind, "button");
  assert.ok(!cell.enabled);
  assert.match(cell.title, /may not patch/);
  assert.equal(releaseChoice(stuck, me).chosen, "");
  // Nothing in Git to write to at all: no control.
  const unwritable = { writable: false, reason: "UnsupportedRef" };
  assert.equal(releaseAutomateCell(rows([relChart({ source: unwritable }), rendered({ source: { ...unwritable, helmRelease: "default/podinfo-release" } })])[0]).kind, "none");
});

test("UI-22 the row is automated when either way is, and says which", () => {
  const byChart = rows([relChart({ tracked: true, automated: true }), rendered({}, { automated: true })])[0];
  assert.deepEqual([releaseAutomateCell(byChart).kind, releaseAutomateCell(byChart).way], ["on", "chart"]);
  const byImage = rows([relChart(), rendered({ tracked: true, automated: true })])[0];
  assert.deepEqual([releaseAutomateCell(byImage).kind, releaseAutomateCell(byImage).way], ["on", "image tag"]);
  const byRange = rows([relChart({ follows: "6.x" }), rendered({}, { follows: "6.x" })])[0];
  assert.equal(releaseAutomateCell(byRange).kind, "follows");
  assert.equal(releaseAutomateCell(byRange).range, "6.x");
});

test("UI-23 with the chart automated or following a range, the image tag is not offered", () => {
  for (const [how, chartOver, rowChart] of [
    ["is automated", { automated: true }, relChart({ tracked: true, automated: true })],
    ["follows the range 6.x", { follows: "6.x" }, relChart({ follows: "6.x" })],
  ]) {
    const image = rendered({ tracked: true, containers: [tracked(rendered().containers[0])] }, chartOver);
    assert.match(chartLed(image), new RegExp(`default/podinfo-chart ${how.replace(".", "\\.")}`));

    // No Update, no Set tag, no checkbox, no update counted.
    const cell = updateCell(image, image.containers[0]);
    assert.deepEqual([cell.kind, cell.label], ["text", "With the chart"]);
    assert.match(cell.title, /Comes with the chart/);
    assert.equal(releaseCandidates([image]).length, 0);
    assert.ok(!canPick(image));
    assert.ok(!workloadKinds(image).has("updates"));
    const ctl = controls(image);
    assert.ok(!ctl.automate.enabled && !ctl.update.app.enabled);
    assert.match(ctl.automate.reason, /Comes with the chart/);

    // Not in the choice either, nor in the detail.
    const rel = rows([rowChart, image])[0];
    const [, byImage] = releaseWays(rel);
    assert.ok(!byImage.enabled);
    assert.match(byImage.reason, /Comes with the chart/);
    const d = releaseDetail(rel, []);
    assert.equal(d.ways[1].action, null);
    assert.match(d.members[1].view.containers[0].led, /Comes with the chart/);
  }
  assert.equal(chartLed(rendered()), "", "a chart that is only pinned leads nothing");
  assert.equal(chartLed(workload()), "");
});

test("UI-23 an image the chart alone decides has nothing to release by hand", () => {
  const own = rendered({ containers: [{ name: "app", image: "ghcr.io/acme/search", tag: "2.3.1", selected: false, status: "untracked", chartDefault: true }] });
  const cell = updateCell(own, own.containers[0]);
  assert.deepEqual([cell.kind, cell.label], ["text", "With the chart"]);
  assert.match(cell.title, /values of the HelmRelease set no tag for this image/);
  assert.ok(!controls(own).automate.enabled);
});

test("UI-23 an image tag automation that is on can be stopped, and the detail offers the move to the chart", () => {
  const image = rendered({ tracked: true, automated: true, containers: [tracked(rendered().containers[0])] });
  const rel = rows([relChart(), image])[0];
  const d = releaseDetail(rel, []);
  const [byChart, byImage] = d.ways;
  assert.deepEqual([byChart.action.label, byChart.action.action, byChart.action.enabled], ["Move to the chart", "automate", true]);
  assert.ok(byChart.caveats.some((c) => /same commit ends that/.test(c)));
  assert.deepEqual([byImage.state, byImage.action.label, byImage.action.action, byImage.action.enabled], ["On", "Stop automating", "deautomate", true]);
  assert.equal(workloadKey(byImage.w), "default/podinfo-app");

  // The confirmation of the move repeats it.
  const note = oneWayNote(rel.chart, [rel.chart, image]);
  assert.match(note, /ends the image tag automation of HelmRelease default\/podinfo-release/);
  assert.ok(confirmation("automate", rel.chart, me, { pair: note }).lines.includes(note));
  assert.equal(oneWayNote(rel.chart, [rel.chart, rendered()]), "");

  // Both on, as Git may have it by hand: the image's can still be stopped.
  const both = rows([relChart({ tracked: true, automated: true }), rendered({ tracked: true, automated: true }, { automated: true })])[0];
  const ways = releaseDetail(both, []).ways;
  assert.deepEqual(ways.map((w) => w.action && w.action.label), ["Stop automating", "Stop automating"]);
  assert.ok(ways[1].action.enabled);
  assert.equal(releaseAutomateCell(both).way, "chart");
});

test("UI-24 choosing the chart offers to take the image's tag out of the values, in the same commit", () => {
  const rel = rows([relChart(), rendered()])[0];
  const [byChart] = releaseWays(rel);
  assert.equal(byChart.caveats.length, 0, "the offer says it; there is no second warning");
  assert.deepEqual(byChart.unpin.images, [{ workload: "default/podinfo-app", container: "app", image: "ghcr.io/stefanprodan/podinfo", tag: "6.5.0" }]);
  assert.match(byChart.unpin.label, /^Take the tag of stefanprodan\/podinfo \(6\.5\.0\) out of the values, so the image comes with the chart$/);
  assert.match(byChart.unpin.kept, /Left in, that line outranks the chart's own, and new chart versions will not change this image/);
  assert.match(byChart.unpin.unknown, /does not read charts/);
  assert.equal(byChart.unpin.also, "", "an image that is not tracked has no policy to end");
  // A tracked image's policy has nothing left to follow, and the offer says so.
  const followed = releaseWays(rows([relChart(), rendered({ tracked: true, containers: [{ ...tracked(rendered().containers[0]) }] })])[0])[0];
  assert.match(followed.unpin.also, /image's own policy and scanning end in the same commit/);

  // Taken, the request says so; left, it is the request it always was.
  assert.deepEqual(automationRequest(byChart.w, true, undefined, { unpin: true }).body, { automated: true, unpin: true });
  assert.deepEqual(automationRequest(byChart.w, true, undefined, { unpin: false }).body, { automated: true });
  assert.deepEqual(automationRequest(byChart.w, false, undefined, { unpin: true }).body, { automated: false }, "it goes with automating only");

  // Asked in the detail as well, where the chart's way is chosen by a button.
  const way = releaseDetail(rel).ways[0];
  assert.equal(way.action.label, "Automate the chart");
  assert.match(way.unpin.offer, /offers to take the tag of stefanprodan\/podinfo \(6\.5\.0\) out of the values in the same commit/);
  assert.equal(way.more, null, "nothing is automated yet, so there is no second button");

  // Two images of one release are named together.
  const two = rows([
    relChart(),
    rendered(),
    rendered({ name: "podinfo-proxy", containers: [{ name: "proxy", image: "ghcr.io/acme/proxy", tag: "1.0.0", selected: false, status: "untracked", pin: "tag" }] }),
  ])[0];
  const u = releaseWays(two)[0].unpin;
  assert.match(u.label, /^Take the tags of stefanprodan\/podinfo \(6\.5\.0\) and acme\/proxy \(1\.0\.0\) out of the values, so the images come with the chart$/);
  assert.match(u.kept, /those lines outrank/);
});

test("UI-24 a tag that cannot be taken out here is said, with why", () => {
  const pinned = (pin, over = {}) =>
    releaseWays(rows([relChart(), rendered({ containers: [{ name: "app", image: "ghcr.io/stefanprodan/podinfo", tag: "6.5.0", selected: false, status: "untracked", pin }], ...over })])[0])[0];
  let byChart = pinned("image");
  assert.equal(byChart.unpin, null);
  assert.match(byChart.caveats[0], /set the tag of stefanprodan\/podinfo to 6\.5\.0/);
  assert.match(byChart.caveats[0], /one string with the image's name, so it has to be taken out by hand/);
  byChart = pinned("other");
  assert.equal(byChart.unpin, null);
  assert.match(byChart.caveats[0], /has to be taken out by hand/);
  byChart = pinned("tag", { locked: true, tracked: true });
  assert.equal(byChart.unpin, null);
  assert.match(byChart.caveats[0], /locked, and a lock holds its image/);
  // A chart that follows a range is not flux-retro's to change at all.
  const ranged = releaseWays(rows([relChart({ follows: "6.x" }), rendered({}, { follows: "6.x" })])[0])[0];
  assert.equal(ranged.unpin, null);
});

test("UI-24 a chart that is automated already offers to remove a tag still in the values", () => {
  const rel = rows([relChart({ tracked: true, automated: true }), rendered({}, { automated: true })])[0];
  const way = releaseDetail(rel).ways[0];
  assert.equal(way.action.label, "Stop automating");
  assert.deepEqual([way.more.label, way.more.action, way.more.enabled], ["Let the chart decide the image", "unpin", true]);
  assert.match(way.unpin.still, /values still set the tag of stefanprodan\/podinfo \(6\.5\.0\)\. That line outranks the chart's own/);
  const text = confirmation("unpin", way.w, me, { unpin: way.unpin });
  assert.equal(text.title, "Let chart default/podinfo-chart decide the image?");
  assert.match(text.lines[0], /github\.com\/acme\/fleet \(branch main\) as Jane Doe/);
  assert.match(text.lines[1], /takes the tag of stefanprodan\/podinfo \(6\.5\.0\) out of the values of the HelmRelease/);
  assert.match(text.lines[2], /does not read charts/);
  assert.equal(text.confirm, "Commit and remove");
  // Once nothing is left in the values, there is nothing to offer.
  const done = rows([relChart({ tracked: true, automated: true }), rendered({ containers: [{ name: "app", image: "ghcr.io/stefanprodan/podinfo", tag: "6.5.0", selected: false, status: "untracked", chartDefault: true }] }, { automated: true })])[0];
  assert.equal(releaseDetail(done).ways[0].more, null);
});

test("UI-24 the review says the image will come from the chart, and that its version is not known here", () => {
  const [line] = rolloutLines([{ workload: "default/podinfo-app", container: "app", image: "ghcr.io/stefanprodan/podinfo", from: "6.5.0", by: "chart" }]);
  assert.equal(line.who, "default/podinfo-app (app)");
  assert.equal(line.change, "6.5.0 → the chart's own");
  assert.match(line.note, /takes this tag out of the values/);
  assert.match(line.note, /does not read charts, so it cannot say/);
  assert.ok(!line.warn);
  assert.match(pendingLabel({ action: "unpin", commit: "0123456789abcdef" }), /^Handing the image to the chart · 0123456/);
  assert.equal(historyRows([{ commit: "0123456789abcdef", time: "2026-01-01T00:00:00Z", action: "unpin", workloads: [], changes: [] }])[0].what, "Image left to the chart");
});

test("UI-25 Setup says whose credentials were checked, not which branch", () => {
  const reader = { gitRepository: "flux-system/flux-system", url: "ssh://git@github.com/acme/fleet.git", branch: "main" };
  // Flux reads without a key, and a GitRepository beside it holds the one that pushes.
  const both = pushesWith({ ...reader, pushWith: "flux-system/fleet-push", secret: "flux-system/fleet-push-auth", state: "ok" });
  assert.match(both, /Flux deploys from GitRepository flux-system\/flux-system, which has no credentials/);
  assert.match(both, /pushed with GitRepository flux-system\/fleet-push \(secret flux-system\/fleet-push-auth\)/);
  // One GitRepository for both, with a secret or with none.
  assert.match(pushesWith({ ...reader, secret: "flux-system/flux-system", state: "denied" }), /pushed with its credentials \(secret flux-system\/flux-system\)/);
  assert.match(pushesWith({ ...reader, state: "no-credentials" }), /pushed with its credentials \(no credentials\)/);
  for (const text of [both, pushesWith(reader)]) assert.ok(!/branch/.test(text), text);

  assert.deepEqual(SOURCE_STATES, {
    ok: "can push",
    "no-credentials": "no credentials",
  "no-access": "secret not readable",
    denied: "read-only key",
    refused: "last commit refused",
    error: "check failed",
  });

  // The detail names the GitRepository pushed with, when it is another one.
  const d = detailView(workload({ source: { ...workload().source, pushWith: "flux-system/fleet-push" } }));
  assert.equal(d.source.pushWith, "flux-system/fleet-push");
  assert.equal(detailView(workload()).source.pushWith, "");
});

// ---- UI-27: track all ----

// A workload nobody tracks.
const untracked = (over = {}) =>
  workload({ tracked: false, containers: [{ name: "app", image: "ghcr.io/acme/api", tag: "1.0.0", selected: false, status: "untracked" }], ...over });

// The verdict of Setup's push step on a row's repository (WEB-26).
const verdict = (state, over = {}) => ({
  ...workload().source,
  gitRepository: "flux-system/fleet",
  push: { state, ...(state === "ok" ? {} : { message: "said by the Git host" }), checkedAt: "2026-01-01T00:00:00Z" },
  ...over,
});

test("UI-27 track all offers every row nobody tracks that the user may change", () => {
  const list = rows([
    untracked({ name: "a" }),
    untracked({ name: "b", namespace: "prod", source: { ...workload().source, url: "https://github.com/acme/prod.git", branch: "release" } }),
    workload({ name: "followed" }),
    chart({ name: "ranged", usedBy: [], tracked: false, follows: "6.x" }),
    chart({ name: "lone", usedBy: [], tracked: false }),
    untracked({ name: "theirs", canWrite: false }),
    untracked({ name: "helm", source: { writable: false, reason: "HelmManaged" } }),
    untracked({ name: "busy", pending: { action: "lock", commit: "a" } }),
    untracked({ name: "wrong", invalid: "policy: unknown kind" }),
    untracked({ name: "frozen", locked: true, lockedBy: "jane" }),
  ]);
  const got = trackCandidates(list);
  assert.deepEqual(got.items.map(({ w }) => workloadId(w).text), ["default:deployment/a", "default:chart/lone", "prod:deployment/b"]);
  assert.equal(got.more, 0);
  // A row that something follows is neither tracked nor counted as left out.
  assert.deepEqual(got.left.map((l) => [l.w.name, l.label]), [
    ["busy", "A change is on its way"],
    ["frozen", "Locked"],
    ["helm", "Rendered by a Helm release that is not a HelmRelease on this cluster"],
    ["theirs", "Read-only for you"],
    ["wrong", "Invalid annotations"],
  ]);
  assert.equal(trackOffer(workload({ name: "followed" })), null);
  assert.equal(trackOffer(chart({ usedBy: [], tracked: false, follows: "6.x" })), null);

  assert.deepEqual(trackLabel(list), { label: "Track all… (3)", enabled: true, count: 3 });
  assert.deepEqual(trackLabel([workload()]), { label: "Track all…", enabled: false, count: 0 });
  // The button follows what is selected, and only the selected count.
  const selected = new Set(["prod/b", "default/followed"]);
  assert.deepEqual(trackCandidates(list, selected).items.map(({ w }) => w.name), ["b"]);
  assert.deepEqual(trackCandidates(list, selected).left, [], "a row that cannot be tracked cannot be selected");
  assert.deepEqual(trackLabel(list, selected), { label: "Track selected… (1)", enabled: true, count: 1 });
  assert.deepEqual(trackLabel(list, new Set(["default/followed"])), { label: "Track selected…", enabled: false, count: 0 });

  // One request for all of them, a row that is not a Deployment by its kind.
  assert.deepEqual(trackRequest(got.items), {
    method: "POST",
    path: "/api/v1/tracks",
    body: {
      workloads: [
        { namespace: "default", name: "a" },
        { kind: "OCIRepository", namespace: "default", name: "lone" },
        { namespace: "prod", name: "b" },
      ],
    },
  });
  assert.deepEqual(dryRun(trackRequest(got.items)).path, "/api/v1/tracks?dryRun=true");
});

test("UI-27 UI-4 DSC-20 a row an operator made is left out as made by it, not as unapplied", () => {
  const made = untracked({
    kind: "StatefulSet",
    name: "prometheus-k8s",
    source: { writable: false, reason: "Unmanaged", message: "made by Prometheus k8s, not declared in Git" },
  });
  const other = untracked({
    kind: "StatefulSet",
    name: "alertmanager-main",
    source: { writable: false, reason: "Unmanaged", message: "made by Alertmanager main, not declared in Git" },
  });
  const loose = untracked({ name: "loose", source: { writable: false, reason: "Unmanaged", message: "not applied by a Flux Kustomization" } });
  const { left } = trackCandidates(rows([made, other, loose]));
  assert.deepEqual(left.map((l) => [l.w.name, l.label, l.text]), [
    ["alertmanager-main", "Made by an operator, not declared in Git", "Made by Alertmanager main, not declared in Git"],
    ["loose", "Not applied by a Flux Kustomization", "Not applied by a Flux Kustomization"],
    ["prometheus-k8s", "Made by an operator, not declared in Git", "Made by Prometheus k8s, not declared in Git"],
  ]);
  // Counted by reason: two makers are one reason.
  assert.deepEqual(leftOut(left).reasons, [
    { label: "Made by an operator, not declared in Git", count: 2 },
    { label: "Not applied by a Flux Kustomization", count: 1 },
  ]);
  // The row says the same under its name.
  assert.equal(writeBlock(made), "Made by Prometheus k8s, not declared in Git");
});

test("UI-27 UI-4 DSC-21 Flux's bootstrapped controllers are left out as one reason", () => {
  const boot = (name) =>
    untracked({
      name,
      namespace: "flux-system",
      source: { writable: false, reason: "FluxBootstrap", message: "part of Flux, installed by flux bootstrap" },
    });
  const { items, left } = trackCandidates(rows([boot("source-controller"), boot("kustomize-controller"), untracked()]));
  assert.deepEqual(items.map((i) => i.w.name), ["podinfo"]);
  assert.deepEqual(leftOut(left).reasons, [
    { label: "Part of Flux, installed by flux bootstrap: run flux bootstrap again to upgrade it", count: 2 },
  ]);
  assert.equal(writeBlock(boot("source-controller")), "Part of Flux, installed by flux bootstrap: run flux bootstrap again to upgrade it");
  assert.equal(automateCell(boot("source-controller")).kind, "none");
});

test("UI-4 DSC-21 a controller of a bootstrapped Flux that an earlier release tracked can be untracked, and nothing else", () => {
  const source = { writable: false, reason: "FluxBootstrap", message: "part of Flux, installed by flux bootstrap", undoable: true };
  const old = workload({ name: "source-controller", namespace: "flux-system", automated: true, source });
  const a = detailView(old).actions;
  assert.equal(a.track.label, "Untrack");
  assert.equal(a.track.enabled, true);
  for (const k of ["automate", "lock", "policy"]) assert.equal(a[k].enabled, false, k);
  assert.equal(controls({ ...old, canWrite: false }).untrack.enabled, false, "read-only for the user");
  assert.equal(controls({ ...old, source: { ...source, undoable: false } }).untrack.enabled, false, "no source to push to");
  assert.equal(controls({ ...old, tracked: false }).untrack.enabled, false, "nothing to take out");
});

test("UI-27 a row that can be tracked gets a checkbox, as a row with an update has", () => {
  assert.deepEqual(rowPicks(untracked()), ["default/podinfo"]);
  assert.deepEqual(rowPicks(workload()), ["default/podinfo"], "UI-10: an update to release by hand");
  assert.deepEqual(rowPicks(current()), []);
  assert.deepEqual(rowPicks(untracked({ canWrite: false })), []);
  assert.deepEqual(rowPicks(untracked({ locked: true })), []);
  assert.deepEqual(rowPicks(untracked({ invalid: "policy: unknown kind" })), []);
  assert.deepEqual(rowPicks(untracked({ source: { writable: false, reason: "Unmanaged" } })), []);
  // A HelmRelease is selected by the one line that would be tracked.
  const [rel] = rows([relChart(), rendered()]);
  assert.deepEqual(rowPicks(rel), ["default/chart:podinfo-chart"]);
  // With its chart tracked, the row is selected for the chart's update only.
  const [led] = rows([relChart({ tracked: true, containers: chart().containers }), rendered()]);
  assert.deepEqual(rowPicks(led), ["default/chart:podinfo-chart"]);
  assert.equal(trackOffer(led), null);
});

test("UI-27 a HelmRelease is tracked one way: by its chart, otherwise by the image tag in its values", () => {
  const [byChart] = rows([relChart(), rendered()]);
  const offer = trackOffer(byChart);
  assert.equal(workloadKey(offer.w), "default/chart:podinfo-chart");
  assert.equal(offer.way, "by its chart");
  assert.equal(offer.left, null);
  // That is the way "Automate" recommends (UI-22).
  assert.equal(releaseWays(byChart).find((w) => w.recommended).w, offer.w);

  // No chart from an OCIRepository: the image tag in the values.
  const [byImage] = rows([rendered({}, undefined)].map((w) => ({ ...w, chart: undefined })));
  const image = trackOffer(byImage);
  assert.equal(workloadKey(image.w), "default/podinfo-app");
  assert.equal(image.way, "by the image tag in its values");
  assert.equal(image.left, null);
  assert.deepEqual(trackRequest(trackCandidates([byImage]).items).body, { workloads: [{ namespace: "default", name: "podinfo-app" }] });

  // Neither a chart nor a tag in the values: nothing in Git to follow.
  const bare = rendered({ containers: [{ ...rendered().containers[0], pin: undefined, chartDefault: true }] });
  const [nothing] = rows([{ ...bare, chart: undefined }]);
  assert.equal(trackOffer(nothing).left.label, "No version in Git to follow");
  assert.deepEqual(rowPicks(nothing), []);

  // Something follows the release already: its chart follows a range, or a
  // line of it is tracked.
  const [ranged] = rows([relChart({ follows: "6.x" }), rendered({}, { follows: "6.x" })]);
  assert.equal(trackOffer(ranged), null);
  const [half] = rows([relChart(), rendered({ tracked: true, containers: [tracked(rendered().containers[0])] })]);
  assert.equal(trackOffer(half), null);
  assert.deepEqual(trackCandidates([ranged, half]), { items: [], left: [], more: 0 });

  // A chart the user may not change leaves the release out; the image is
  // not tracked in its place.
  const [denied] = rows([relChart({ canWrite: false }), rendered()]);
  assert.equal(trackOffer(denied).left.label, "Read-only for you");
  // A lock on any line is for a person to look at.
  const [frozen] = rows([relChart(), rendered({ locked: true })]);
  assert.equal(trackOffer(frozen).left.label, "Locked");

  // A chart two releases install is tracked once.
  const shared = rows([
    relChart({ usedBy: ["default/a", "default/b"] }),
    rendered({ name: "a", source: { ...workload().source, helmRelease: "default/a" } }),
  ]);
  assert.equal(shared.length, 2);
  assert.deepEqual(trackCandidates(shared).items.map(({ w }) => workloadKey(w)), ["default/chart:podinfo-chart"]);
});

test("UI-27 the dialog says what tracking does, where it commits and what is left out", () => {
  const list = rows([
    untracked({ name: "a" }),
    untracked({ name: "b", source: { ...workload().source, url: "https://github.com/acme/prod.git", branch: "release" } }),
    untracked({ name: "theirs", canWrite: false }),
    untracked({ name: "also-theirs", canWrite: false }),
    untracked({ name: "frozen", locked: true, lockedBy: "jane", lockedMessage: "incident 42" }),
    relChart({ source: verdict("denied") }),
    rendered(),
  ]);
  const c = trackConfirmation(trackCandidates(list), me);
  assert.equal(c.title, "Track 2 workloads?");
  assert.match(c.lines[0], /github\.com\/acme\/fleet \(branch main\) and github\.com\/acme\/prod \(branch release\) as Jane Doe/);
  assert.match(c.lines[1], /^One commit per repository adds the annotation that makes Flux scan/);
  assert.match(c.lines[1], /Tracking only starts the scanning: nothing is automated, and nothing is released\.$/);
  assert.equal(c.lines.length, 2);
  assert.equal(c.confirm, "Commit and track 2");

  // How many are left out, counted by reason, and each with its reason.
  assert.equal(c.leftOut.count, 4);
  assert.equal(c.leftOut.title, "4 workloads are left out");
  assert.deepEqual(c.leftOut.reasons, [
    { label: "Read-only for you", count: 2 },
    { label: "Locked", count: 1 },
    { label: "Cannot push: read-only key", count: 1 },
  ]);
  assert.deepEqual(c.leftOut.each.map((e) => e.id), [
    "default:deployment/also-theirs",
    "default:deployment/frozen",
    "default:helmrelease/podinfo-release",
    "default:deployment/theirs",
  ]);
  assert.match(c.leftOut.each[1].text, /^Locked by jane: incident 42\. Track it by itself/);
  assert.match(c.leftOut.each[2].text, /GitRepository flux-system\/fleet has a read-only key/);

  const one = trackConfirmation(trackCandidates([untracked()]), null);
  assert.equal(one.title, "Track 1 workload?");
  assert.match(one.lines[0], /^This commits to github\.com\/acme\/fleet \(branch main\)\.$/);
  assert.match(one.lines[1], /^One commit adds the annotation that makes Flux scan for new versions\. Tracking only/);
  assert.equal(one.confirm, "Commit and track");
  assert.equal(one.leftOut, null);
  assert.equal(leftOut([]), null);
  assert.equal(leftOut([{ w: untracked(), label: "Locked", text: "Locked" }]).title, "1 workload is left out");
});

test("UI-27 one request takes 200 workloads, and the dialog says how many are left", () => {
  const many = Array.from({ length: MAX_TRACK + 7 }, (_, i) => untracked({ name: "app-" + String(i).padStart(3, "0") }));
  const got = trackCandidates(rows(many));
  assert.equal(MAX_TRACK, 200);
  assert.equal(got.items.length, 200);
  assert.equal(got.more, 7);
  assert.deepEqual(trackLabel(rows(many)), { label: "Track all… (200)", enabled: true, count: 200 });
  assert.equal(trackRequest(got.items).body.workloads.length, 200);
  const c = trackConfirmation(got, me);
  assert.equal(c.title, "Track 200 workloads?");
  assert.equal(c.lines[2], "One request takes 200 workloads. 7 more can be tracked after this one.");
});

// ---- UI-28: a repository that cannot be pushed to ----

test("UI-28 a row whose repository cannot be pushed to offers nothing that would fail", () => {
  const cases = [
    ["no-credentials", /^Cannot push: GitRepository flux-system\/fleet has no credentials, so a commit would fail\. Setup says how to put that right\.$/],
    ["no-access", /GitRepository flux-system\/fleet keeps its credentials in a secret flux-retro cannot read/],
    ["denied", /GitRepository flux-system\/fleet has a read-only key/],
  ];
  for (const [state, text] of cases) {
    const w = workload({ source: verdict(state) });
    const ctl = controls(w);
    for (const c of [ctl.automate, ctl.policy, ctl.track, ctl.untrack, ctl.lock, ctl.update.app]) {
      assert.equal(c.enabled, false, state);
      assert.match(c.reason, text, state);
    }
    assert.match(pushBlock(w).text, text);
    assert.equal(pushBlock(w).label, "Cannot push: " + SOURCE_STATES[state]);
    // The row's own controls, and the detail's.
    assert.deepEqual([automateCell(w).enabled, updateCell(w, w.containers[0]).enabled], [false, false]);
    assert.match(automateCell(w).title, text);
    assert.match(updateCell(w, w.containers[0]).reason, text);
    const unset = workload({ tracked: false, source: verdict(state), containers: untracked().containers });
    assert.deepEqual([updateCell(unset, unset.containers[0]).kind, updateCell(unset, unset.containers[0]).enabled], ["choose", false]);
    const d = detailView(w);
    assert.match(d.block, text);
    for (const a of Object.values(d.actions)) assert.equal(a.enabled, false, state);
    assert.equal(d.containers[0].update.enabled, false);
    // No checkbox: neither an update nor tracking can be asked for.
    assert.equal(canPick(w), false);
    assert.deepEqual(rowPicks(w), []);
    assert.deepEqual(rowPicks(unset), []);
  }

  // The GitRepository named is the one that is pushed with (DSC-15).
  const sibling = workload({ source: verdict("denied", { pushWith: "flux-system/fleet-push" }) });
  assert.match(pushBlock(sibling).text, /GitRepository flux-system\/fleet-push has a read-only key/);

  // A check that failed, a verdict of ok and no verdict disable nothing.
  for (const source of [verdict("error"), verdict("ok"), workload().source]) {
    const w = workload({ source });
    assert.equal(pushBlock(w), null);
    assert.equal(controls(w).update.app.enabled, true);
    assert.equal(canPick(w), true);
  }
  // What the user may not do anyway is said as that, not as the key's fault.
  assert.equal(pushBlock(workload({ canWrite: false, source: verdict("denied") })), null);
  assert.equal(pushBlock(workload({ source: { writable: false, reason: "Unmanaged", push: { state: "denied" } } })), null);

  // A HelmRelease: neither way of automating it can be chosen.
  const [rel] = rows([relChart({ source: verdict("denied") }), rendered({ source: { ...verdict("denied"), helmRelease: "default/podinfo-release" } })]);
  assert.deepEqual(releaseWays(rel).map((w) => w.enabled), [false, false]);
  assert.match(releaseWays(rel)[0].reason, /has a read-only key/);
  assert.equal(releaseAutomateCell(rel).enabled, false);
  assert.match(releaseAutomateCell(rel).title, /has a read-only key/);
});

test("UI-28 update all and track all leave such rows out, and count them", () => {
  const list = [
    workload(),
    workload({ name: "no-key", source: verdict("no-credentials") }),
    workload({ name: "read-only", source: verdict("denied") }),
    workload({ name: "unreachable", source: verdict("error") }),
    workload({ name: "theirs", canWrite: false }),
    workload({ name: "frozen", locked: true }),
    workload({ name: "auto", automated: true }),
    current({ name: "redis", source: verdict("denied") }),
    untracked({ name: "new", source: verdict("denied") }),
    untracked({ name: "newer" }),
  ];
  assert.deepEqual(releaseCandidates(list).map(({ w }) => w.name), ["podinfo", "unreachable"]);
  const left = releaseLeftOut(list);
  assert.deepEqual(left.map((l) => [l.w.name, l.label]), [
    ["no-key", "Cannot push: no credentials"],
    ["read-only", "Cannot push: read-only key"],
    ["theirs", "Read-only for you"],
    ["frozen", "Locked"],
    ["auto", "Automated"],
  ]);
  assert.deepEqual(releaseLeftOut(list, new Set(["default/podinfo"])), [], "a selection leaves nothing out");

  const c = releaseConfirmation(releaseCandidates(list), me, left);
  assert.equal(c.title, "Release 2 updates?");
  assert.equal(c.leftOut.title, "5 updates are left out");
  assert.deepEqual(c.leftOut.reasons.map((r) => `${r.count} ${r.label}`), [
    "1 Cannot push: no credentials",
    "1 Cannot push: read-only key",
    "1 Read-only for you",
    "1 Locked",
    "1 Automated",
  ]);
  assert.equal(c.leftOut.each[0].id, "default:deployment/no-key (app)");
  assert.match(c.leftOut.each[0].text, /GitRepository flux-system\/fleet has no credentials/);
  assert.equal(releaseConfirmation(releaseCandidates([workload()]), me).leftOut, null);

  // An image that comes with its chart has no update of its own to leave out.
  assert.deepEqual(releaseLeftOut([rendered({ tracked: true, containers: [tracked(rendered().containers[0])] }, { automated: true })]), []);

  // Track all: the row is left out and counted, with the verdict as the reason.
  const t = trackCandidates(rows(list));
  assert.deepEqual(t.items.map(({ w }) => w.name), ["newer"]);
  assert.deepEqual(t.left.map((l) => [l.w.name, l.label]), [["new", "Cannot push: read-only key"]]);
  assert.match(trackConfirmation(t, me).leftOut.each[0].text, /Setup says how to put that right\.$/);
});

// ---- DSC-16, FLX-21 ----

test("DSC-16 a release that has failed says so, and a pending change does not disable its controls", () => {
  const source = { ...workload().source, helmRelease: "releases/podinfo" };
  const failed = (over = {}) =>
    workload({ inSync: false, source: { ...source, releaseFailed: "Helm upgrade failed for release default/podinfo: context deadline exceeded" }, ...over });
  const w = failed({
    pending: { action: "update", commit: "abc" },
    reasons: [{ reason: "ReleaseFailed", message: "HelmRelease releases/podinfo failed: what the controller saw before" }],
  });
  assert.equal(releaseFailure(w), "HelmRelease releases/podinfo failed: Helm upgrade failed for release default/podinfo: context deadline exceeded");
  // Said once, as the list saw it.
  assert.deepEqual(notices(w), [{ level: "error", text: releaseFailure(w) }]);
  assert.ok(workloadKinds(failed()).has("problems"));
  // The change that is waited for may be the one that failed.
  assert.equal(writeBlock(w), "");
  const ctl = controls(w);
  assert.ok(ctl.update.app.enabled && ctl.automate.enabled && ctl.lock.enabled);
  assert.equal(updateCell(w, w.containers[0]).enabled, true);

  // A release that is still being upgraded waits as before, and is no problem.
  const busy = workload({ inSync: false, source, pending: { action: "update", commit: "abc" } });
  assert.equal(releaseFailure(busy), "");
  assert.deepEqual([syncWord(w), syncWord(busy), syncWord(workload({ source }))], ["the release failed", "not in sync yet", "in sync"]);
  assert.match(writeBlock(busy), /waiting for Flux/);
  assert.equal(updateCell(busy, busy.containers[0]).enabled, false);
  assert.ok(!workloadKinds(busy).has("problems"));
  assert.equal(releaseFailure(workload()), "");
});

test("DSC-22 UI-26 a chart or FluxInstance that has failed says so, on the row and in the trail", () => {
  const chart = (over = {}) =>
    workload({ kind: "OCIRepository", name: "podinfo", inSync: false, source: { ...workload().source, failed: "MANIFEST_UNKNOWN: 9.9.9" }, ...over });
  const t = trail(8);
  const now = Date.parse(t.at(40));
  const w = chart({
    pending: { action: "update", commit: t.commit },
    trail: t,
    reasons: [{ reason: "Failed", message: "OCIRepository default/podinfo failed: what the controller saw before" }],
  });
  assert.equal(failure(w), "OCIRepository default/podinfo failed: MANIFEST_UNKNOWN: 9.9.9");
  assert.equal(releaseFailure(w), "");
  // Said once, as the list saw it.
  assert.deepEqual(notices(w), [{ level: "error", text: failure(w) }]);
  assert.ok(workloadKinds(chart()).has("problems"));
  assert.equal(syncWord(w), "failed");
  assert.equal(writeBlock(w), "");
  // The rollout under way says that it failed, and not how long it waits.
  const step = trailView(t, now, failure(w)).steps[8];
  assert.deepEqual([step.label, step.took, step.failed], [failure(w), "", true]);
  assert.equal(changeLabel(w, now), `Updating · 0a1b2c3 · ${failure(w)}`);
  const instance = workload({ kind: "FluxInstance", name: "flux", inSync: false, source: { ...workload().source, failed: "no match found for 2.99.x" } });
  assert.equal(failure(instance), "FluxInstance default/flux failed: no match found for 2.99.x");

  // One still on its way waits as before, and is no problem.
  const busy = chart({ source: workload().source, pending: { action: "update", commit: t.commit }, trail: t });
  assert.equal(failure(busy), "");
  assert.equal(syncWord(busy), "not in sync yet");
  assert.match(writeBlock(busy), /waiting for Flux/);
  assert.ok(!workloadKinds(busy).has("problems"));
  assert.equal(trailView(t, now, failure(busy)).steps[8].label, "Waiting for the version to run");
  // A failure is said only of the rollout: an earlier step is waited for as before.
  assert.equal(trailView(trail(2), now, failure(w)).steps[2].label, "Waiting for Flux to apply it");
});

test("FLX-21 a line that shares its place in the values names the line it is updated with, and is no problem", () => {
  const source = { ...workload().source, helmRelease: "releases/podinfo" };
  const message = "updated together with container app of Deployment default/podinfo: both run ghcr.io/stefanprodan/podinfo:6.5.0";
  const holder = workload({ source });
  const sharer = workload({
    name: "podinfo-worker",
    source,
    reasons: [{ reason: "SharedLine", container: "app", message, info: true }],
    containers: [{ ...workload().containers[0], sharedWith: "podinfo/app" }],
  });
  // The detail shows the reason; it is not an error, and the row keeps quiet about it.
  assert.deepEqual(notices(sharer), [{ level: "info", text: `SharedLine (app): ${message}`, quiet: true }]);
  assert.ok(!workloadKinds(sharer).has("problems"));
  const [row] = rows([holder, sharer]);
  assert.ok(!workloadKinds(row).has("problems"));
  assert.deepEqual(
    rowLines(row).map((l) => l.label),
    ["image · podinfo/app", "image · podinfo-worker/app · updated with podinfo/app"],
  );
  assert.equal(detailView(sharer).containers[0].shared, "Updated together with podinfo/app, by its policy");
  assert.equal(detailView(holder).containers[0].shared, "");
  // What waits still shows on the row; what is refused is still a problem.
  assert.equal(notices(workload({ reasons: [{ reason: "WaitingForSync", message: "not applied yet", waiting: true }] }))[0].quiet, undefined);
  assert.ok(workloadKinds(workload({ reasons: [{ reason: "ForeignMarker", container: "app", message: "already marked" }] })).has("problems"));
});

test("UI-30 values in a shape that is not read are not said to come with the chart", () => {
  const hint =
    "The values of the HelmRelease name this image at spec.values.image.tag, in a shape flux-retro does not read, so it cannot change the tag there. " +
    "To automate or update it here, write `repository: ghcr.io/stefanprodan/podinfo` and `tag: 6.5.0` into the values to hand it over.";
  const unread = { name: "app", image: "ghcr.io/stefanprodan/podinfo", tag: "6.5.0", latest: "6.7.1", selected: false, status: "update-available", valuesHint: hint };
  const w = rendered({ containers: [unread] });

  // On the row: its own words, with the way out, and nothing to click.
  const cell = updateCell(w, unread);
  assert.deepEqual([cell.kind, cell.label, cell.title], ["text", "Values not read", hint]);
  assert.ok(!workloadKinds(w).has("updates"), "an update that cannot be made here is not counted");
  const ctl = controls(w);
  assert.ok(!ctl.automate.enabled);
  assert.equal(ctl.automate.reason, hint);
  assert.equal(ctl.update.app.reason, hint);

  // The image tag's way of the release says the same, and the chart's is chosen.
  const rel = rows([relChart(), w])[0];
  const [byChart, byImage] = releaseWays(rel);
  assert.ok(byChart.enabled);
  assert.ok(!byImage.enabled);
  assert.equal(byImage.reason, hint);
  assert.doesNotMatch(byImage.reason, /set no tag for this image/);

  // In the detail.
  const d = releaseDetail(rel, []);
  const line = d.members.map((m) => m.view.containers[0]).find((c) => c.name === "app");
  assert.equal(line.led, hint);

  // The other side: values that say nothing about the image keep "With the chart".
  const own = rendered({ containers: [{ ...unread, valuesHint: undefined, chartDefault: true }] });
  assert.equal(updateCell(own, own.containers[0]).label, "With the chart");
  assert.match(controls(own).automate.reason, /set no tag for this image/);

  // A release whose chart already upgrades it says that first: it is why nothing is offered.
  const led = rendered({ containers: [unread] }, { automated: true });
  assert.equal(updateCell(led, unread).label, "With the chart");

  // One image unread and one the chart's own: the one that can be mended is named.
  const mixed = rendered({ containers: [{ ...unread, name: "side", valuesHint: undefined, chartDefault: true }, unread] });
  assert.equal(controls(mixed).automate.reason, hint);
});

test("UI-27 UI-30 an image the values name in a shape that is not read is no tag to follow, and no update left out", () => {
  const hint = "The values of the HelmRelease name this image at spec.values.image.tag, in a shape flux-retro does not read.";
  const unread = { name: "app", image: "ghcr.io/stefanprodan/podinfo", tag: "6.5.0", latest: "6.7.1", selected: false, status: "update-available", valuesHint: hint };
  const w = rendered({ tracked: false, containers: [unread] });

  // A release with no chart and no tag that can be followed is left out of
  // "Track all", with the hint as the reason.
  const rel = rows([w])[0];
  const offer = trackOffer(rel);
  assert.ok(offer.left, "offered although nothing in Git can be followed");
  assert.equal(offer.left.text, hint);
  assert.deepEqual(trackCandidates([rel]).items, []);

  // An update that is not offered at all is not among those "Update all" leaves out.
  assert.deepEqual(releaseLeftOut([w]), []);
});

// ---- UI-29: what this is ----

import { ABOUT } from "./static/logic.js";

test("UI-29 the page says what flux-retro is, and links to doing it without", () => {
  assert.equal(ABOUT.label, "vibe coded");
  // What the label means is on it: a prop, not a product, for what Flux has.
  for (const said of [/theatrical prop/, /training wheels/, /ships inside Flux/, /not offered as a product/, /best effort/, /maintained/]) {
    assert.match(ABOUT.title, said);
  }
  assert.equal(ABOUT.link, "https://github.com/kingdonb/flux-retro/blob/main/docs/without-flux-retro.md");
  // It is the same whoever is signed in, and before anyone is: it takes nothing.
  assert.ok(Object.isFrozen(ABOUT));
});

// ---- UI-31: StatefulSets, DaemonSets and CronJobs ----

const ofKind = (kind, over = {}) => workload({ kind, tracked: false, containers: [{ ...workload().containers[0], selected: false, policy: "", latest: "", candidates: [], status: "untracked" }], ...over });

test("UI-31 a StatefulSet, a DaemonSet and a CronJob have a name, a key and an address of their own", () => {
  const words = { StatefulSet: "statefulset", DaemonSet: "daemonset", CronJob: "cronjob" };
  const keys = new Set([workloadKey(workload())]);
  for (const [kind, word] of Object.entries(words)) {
    const w = ofKind(kind);
    assert.equal(workloadId(w).text, `default:${word}/podinfo`);
    assert.equal(workloadKey(w), `default/${word}:podinfo`);
    assert.equal(workloadLabel(w), `${word} default/podinfo`);
    assert.deepEqual(parseRoute(routeTo("deploy", workloadKey(w))), { view: "deploy", workload: `default/${word}:podinfo` });
    assert.ok(hasContainers(w));
    keys.add(workloadKey(w));
  }
  // A Deployment keeps the bare key, so addresses saved before still lead to it.
  assert.equal(workloadKey(workload()), "default/podinfo");
  assert.equal(workloadLabel(workload()), "default/podinfo");
  assert.equal(keys.size, 4, "four kinds of one name are four rows");
  assert.ok(hasContainers(workload()) && !hasContainers(chart()) && !hasContainers(fluxRow()));
  // Each is a row of its own, found by its own address.
  const list = rows([workload(), ofKind("StatefulSet"), ofKind("CronJob")]);
  assert.deepEqual(list.map((r) => workloadId(r).text), ["default:cronjob/podinfo", "default:deployment/podinfo", "default:statefulset/podinfo"]);
  assert.equal(kindOf(findRow(list, "default/statefulset:podinfo")), "StatefulSet");
  assert.equal(kindOf(findRow(list, "default/podinfo")), "Deployment");
  assert.ok(filterWorkloads(list, { text: "statefulset" }).length === 1);
});

test("UI-31 it reads as a Deployment does, and every request names its kind", () => {
  const sts = ofKind("StatefulSet");
  assert.equal(detailView(sts).lineHeading, "Container");
  assert.equal(automateCell(sts).kind, automateCell(ofKind("Deployment")).kind);
  assert.equal(controls(sts).automate.enabled, true);
  assert.equal(automationRequest(sts, true, "").path, "/api/v1/workloads/default/podinfo/automation?kind=StatefulSet");
  assert.equal(untrackRequest(ofKind("DaemonSet")).path, "/api/v1/workloads/default/podinfo/automation?kind=DaemonSet");
  assert.equal(updateRequest(ofKind("CronJob"), "app", "6.7.1").path, "/api/v1/workloads/default/podinfo/image?kind=CronJob");
  assert.equal(automationRequest(workload(), true, "").path, "/api/v1/workloads/default/podinfo/automation");
  const c = confirmation("update", ofKind("CronJob"), me, { container: "app", tag: "6.7.1" });
  assert.equal(c.title, "Release cronjob default/podinfo");
  assert.match(c.lines[1], /sets the tag of container app/);
  // "Update all" and "Track all" take them, and say the kind (UI-10, UI-27).
  const behind = workload({ kind: "DaemonSet" });
  assert.deepEqual(releaseRequest(releaseCandidates([behind])).body.updates, [
    { kind: "DaemonSet", namespace: "default", name: "podinfo", container: "app", tag: "6.7.1" },
  ]);
  const got = trackCandidates(rows([ofKind("StatefulSet"), ofKind("CronJob"), ofKind("Deployment")]));
  assert.deepEqual(trackRequest(got.items).body.workloads, [
    { kind: "CronJob", namespace: "default", name: "podinfo" },
    { namespace: "default", name: "podinfo" },
    { kind: "StatefulSet", namespace: "default", name: "podinfo" },
  ]);
});

test("UI-21 UI-31 a HelmRelease's rendered workloads of any kind are lines of its one row", () => {
  const db = rendered({ kind: "StatefulSet", name: "podinfo-db" });
  const list = rows([relChart(), rendered(), db]);
  assert.deepEqual(list.map((r) => workloadId(r).text), ["default:helmrelease/podinfo-release"]);
  const [rel] = list;
  assert.deepEqual(members(rel).map(workloadKey), ["default/chart:podinfo-chart", "default/podinfo-app", "default/statefulset:podinfo-db"]);
  assert.deepEqual(rowLines(rel).map((l) => l.label), ["chart", "image · podinfo-app/app", "image · podinfo-db/app"]);
  assert.equal(workloadKey(findRow(list, "default/statefulset:podinfo-db")), "default/helmrelease:podinfo-release");
  // Two of one name say which is which.
  const [pair] = rows([relChart(), rendered(), rendered({ kind: "StatefulSet" })]);
  assert.deepEqual(rowLines(pair).map((l) => l.label), ["chart", "image · deployment podinfo-app/app", "image · statefulset podinfo-app/app"]);
  // A release that renders a StatefulSet alone is still one row with two ways (UI-22).
  const [alone] = rows([relChart(), db]);
  assert.ok(isRelease(alone));
  const choice = releaseChoice(alone);
  assert.equal(workloadKey(choice.ways[1].w), "default/statefulset:podinfo-db");
  assert.equal(choice.ways[1].enabled, true);
  // Once the chart leads, its image is not offered (UI-23), whatever renders it.
  const led = rendered({ kind: "StatefulSet", name: "podinfo-db" }, { automated: true });
  assert.match(chartLed(led), /^Comes with the chart: default\/podinfo-chart is automated/);
  // Automating the chart says it ends the image tag automation of a StatefulSet's release too (WEB-21).
  const automated = rendered({ kind: "StatefulSet", name: "podinfo-db", tracked: true, automated: true });
  assert.match(oneWayNote(relChart(), [automated]), /default\/podinfo-release/);
});

test("UI-31 UI-26 a CronJob's rollout says the next run, and OnDelete says replaced: neither says running", () => {
  const at = (s) => new Date(Date.parse("2026-01-01T00:00:00Z") + s * 1000).toISOString();
  const withPart = (of, note) => ({
    action: "update", commit: "0a1b2c3d4e5f", start: at(0), end: at(9), outcome: "live",
    steps: [
      { id: "commit", commit: "0a1b2c3d4e5f", start: at(0), end: at(2) },
      { id: "rollout", start: at(2), end: at(9), steps: [{ id: "rollout", of, note, start: at(2), end: at(9) }] },
    ],
  });
  const next = trailView(withPart("CronJob default/nightly", "next-run")).steps[1];
  assert.equal(next.label, "The version is set for the next run");
  assert.deepEqual(next.parts.map((p) => [p.label, p.note]), [["CronJob nightly", "the CronJob's next run uses the version; no run was waited for"]]);
  const manual = trailView(withPart("StatefulSet default/store", "manual")).steps[1];
  assert.equal(manual.label, "The version is set; pods take it when they are replaced");
  assert.match(manual.parts[0].note, /takes? the version when they are replaced/);
  for (const s of [next, manual]) assert.doesNotMatch(`${s.label} ${s.parts[0].note}`, /is running/);
  // A StatefulSet that rolled out says so, as a Deployment does.
  const plain = trailView(withPart("StatefulSet default/store")).steps[1];
  assert.equal(plain.label, "The version is running");
  assert.deepEqual(plain.parts.map((p) => [p.label, p.note]), [["StatefulSet store", ""]]);
});

test("UI-31 UI-17 the review says a CronJob's version runs from its next run", () => {
  const base = { workload: "cronjob default/nightly", container: "app", image: "ghcr.io/acme/job", from: "1.0.0", nextRun: true };
  const [byHand] = rolloutLines([{ ...base, to: "1.2.0", by: "commit" }]);
  assert.equal(byHand.change, "1.0.0 → 1.2.0");
  assert.equal(byHand.note, "This commit sets it. Nothing rolls out now: the CronJob's next run uses it.");
  const [flux] = rolloutLines([{ ...base, to: "1.2.0", by: "automation", policy: "semver:^1.0.0" }]);
  assert.match(flux.note, /^Flux's automation writes it right after this commit, under semver:\^1\.0\.0, without asking again\. Nothing rolls out now: the CronJob's next run uses it\.$/);
  const [unknown] = rolloutLines([{ ...base, by: "automation", policy: "semver:^1.0.0" }]);
  assert.match(unknown.note, /write the newest version .* not known yet\. Nothing rolls out now/);
  assert.doesNotMatch(unknown.note, /roll out the newest/);
});

test("UI-32 a change refused for its CSRF token is sent again once, with the current token", async () => {
  const refused = Object.assign(new Error("missing or wrong X-CSRF-Token"), { status: 403, code: "CSRF" });
  let token = "old";
  const calls = [];
  const call = async () => {
    calls.push(token);
    if (token === "old") throw refused;
    return { ok: true };
  };
  assert.deepEqual(await withFreshToken(call, async () => { token = "new"; }), { ok: true });
  assert.deepEqual(calls, ["old", "new"]);

  // Refused again: shown, not tried a third time.
  let tries = 0;
  await assert.rejects(withFreshToken(async () => { tries++; throw refused; }, async () => {}), /X-CSRF-Token/);
  assert.equal(tries, 2);

  // Any other refusal is not retried, and the token is not fetched.
  let refreshed = false;
  for (const err of [{ status: 403, code: "Forbidden" }, { status: 409, code: "CSRF" }, { status: 500, code: "Error" }]) {
    tries = 0;
    await assert.rejects(withFreshToken(async () => { tries++; throw Object.assign(new Error("no"), err); }, async () => { refreshed = true; }));
    assert.equal(tries, 1);
  }
  assert.equal(refreshed, false);
});

test("UI-33 an empty list under sign-in names whom Kubernetes was asked about", () => {
  assert.equal(
    askedAbout({ authMode: "oidc", username: "kim", groups: ["flux_retro_admins", "ops"] }),
    "You are signed in as kim, in the groups flux_retro_admins, ops. Setup shows how to check what Kubernetes lets them see.",
  );
  assert.match(askedAbout({ authMode: "oidc", username: "kim", groups: null }), /signed in as kim, in no group\./);
  // One user in LAN mode and with login off: nothing to say.
  assert.equal(askedAbout({ authMode: "lan", username: "lan@localhost", groups: [] }), "");
  assert.equal(askedAbout({ authMode: "none", username: "admin" }), "");
  assert.equal(askedAbout(null), "");
});

// ---- UI-34: a read-only instance ----

test("UI-34 a read-only instance says so, and what it does not show", () => {
  assert.equal(readOnlyNotice({ authMode: "oidc" }), null);
  assert.equal(readOnlyNotice({ readOnly: false }), null);
  assert.equal(readOnlyNotice(null), null);
  const n = readOnlyNotice({ authMode: "none", authDisabled: true, readOnly: true });
  assert.equal(n.label, "read-only");
  assert.match(n.text, /read-only instance/);
  assert.match(n.text, /nothing can be changed here/);
  for (const missing of [/reasons/, /last commit/, /push checks/, /History/]) assert.match(n.text, missing);
  assert.match(n.text, /only by the instance that makes the changes/);
  // With no sign-in the badge beside it does not promise full access.
  assert.doesNotMatch(authBadge({ authMode: "lan", readOnly: true }).title, /full access/);
  assert.match(authBadge({ authMode: "lan", readOnly: true }).title, /is this user, and can change nothing here\.$/);
});

test("UI-34 a read-only instance offers no control, whatever the rows say", () => {
  const me = { readOnly: true };
  const list = [workload(), untracked({ name: "new" }), workload({ name: "auto", automated: true }), workload({ name: "theirs", canWrite: false })];
  // Any other server leaves the rows as they are.
  assert.equal(withReadOnly(list, { readOnly: false }), list);
  assert.equal(withReadOnly(list, null), list);
  const rows = withReadOnly(list, me);
  for (const w of rows) {
    assert.equal(w.canWrite, false, w.name);
    const ctl = controls(w);
    for (const c of [ctl.automate, ctl.policy, ctl.track, ctl.untrack, ctl.lock, ...Object.values(ctl.update)]) {
      assert.equal(c.enabled, false, w.name);
      assert.match(c.reason, /^This instance is read-only: nothing can be changed here$/, w.name);
    }
    assert.equal(pushBlock(w), null);
  }
  assert.deepEqual(releaseCandidates(rows), []);
  assert.deepEqual(trackCandidates(rows).items, []);
});

test("UI-34 the History of a read-only instance says why it is empty", () => {
  assert.equal(historyEmpty("History is not available on a read-only instance.", "No changes yet."), "History is not available on a read-only instance.");
  assert.equal(historyEmpty("", "No changes yet."), "No changes yet.");
  assert.equal(historyEmpty(undefined, "No changes yet."), "No changes yet.");
});


// Spec: UI-26, WEB-24 — showing a Flagger gate is not showing a live release.
test("UI-26 displays Flagger gating and distinct terminal outcomes", () => {
  const start = "2026-05-01T10:00:00Z";
  const end = "2026-05-01T10:12:05Z";
  const pending = {
    action: "tag", commit: "a1b2c3d4", start,
    steps: [{ id: "rollout", start, detail: "Flagger: WaitingPromotion · held by a Flagger gate",
      steps: [{ id: "rollout", start, of: "Deployment default/example-primary", detail: "canary weight 50" }] }],
  };
  const view = trailView(pending, Date.parse(end));
  assert.equal(view.state, "open");
  assert.match(view.steps[0].label, /held by a Flagger gate/);
  assert.match(view.steps[0].parts[0].note, /canary weight 50/);

  const failed = trailView({...pending, end, outcome: "failed",
    steps: [{...pending.steps[0], detail: "Flagger promotion failed; traffic remains on the canary"}]});
  assert.equal(failed.state, "failed");
  assert.match(failed.total, /rollout failed/);
  assert.match(failed.steps[0].label, /traffic remains on the canary/);
  const superseded = trailView({...pending, end, outcome: "superseded"});
  assert.equal(superseded.state, "superseded");
  assert.match(superseded.total, /superseded after/);
});
