// Run with: node --test web/ui/
import assert from "node:assert/strict";
import { test } from "node:test";

import {
  automationRequest,
  confirmation,
  controls,
  countKinds,
  currentPolicy,
  filterWorkloads,
  groupByNamespace,
  notices,
  pendingLabel,
  refreshDelay,
  repoLabel,
  repoShort,
  tagChoices,
  untrackRequest,
  updateOffer,
  updateRequest,
  validTag,
  workloadKinds,
} from "./static/logic.js";

function workload(over = {}) {
  return {
    namespace: "default",
    name: "podinfo",
    source: { writable: true, url: "https://github.com/acme/fleet.git", branch: "main", path: "./apps" },
    tracked: true,
    automated: false,
    canWrite: true,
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

const me = { name: "Jane Doe", username: "jane@example.com" };

test("UI-1 workloads are grouped by namespace in server order", () => {
  const groups = groupByNamespace([
    workload({ namespace: "a", name: "x" }),
    workload({ namespace: "b", name: "y" }),
    workload({ namespace: "a", name: "z" }),
  ]);
  assert.deepEqual(
    groups.map((g) => [g.namespace, g.workloads.map((w) => w.name)]),
    [
      ["a", ["x", "z"]],
      ["b", ["y"]],
    ],
  );
});

test("UI-1 text filter matches namespace, name, container, image and tag", () => {
  const list = [
    workload(),
    workload({ namespace: "staging", name: "api", containers: [{ name: "srv", image: "acme/api", tag: "1.0", status: "untracked" }] }),
  ];
  const names = (text) => filterWorkloads(list, { text }).map((w) => w.name);
  assert.deepEqual(names(""), ["podinfo", "api"]);
  assert.deepEqual(names("STAGING"), ["api"]);
  assert.deepEqual(names("stefanprodan"), ["podinfo"]);
  assert.deepEqual(names("srv"), ["api"]);
  assert.deepEqual(names("6.5"), ["podinfo"]);
  assert.deepEqual(names("default podinfo"), ["podinfo"]);
  assert.deepEqual(names("default api"), []);
});

test("UI-1 status filter and its counters", () => {
  const list = [
    workload(),
    workload({ name: "auto", automated: true, containers: [{ name: "app", status: "automated" }] }),
    workload({ name: "plain", tracked: false, containers: [{ name: "app", status: "untracked" }] }),
    workload({ name: "broken", containers: [{ name: "app", status: "error", message: "401" }] }),
    workload({ name: "refused", reasons: [{ reason: "ImageMismatch", message: "x" }] }),
    workload({ name: "waiting", reasons: [{ reason: "WaitingForSync", message: "x", waiting: true }], containers: [{ name: "app", status: "up-to-date" }] }),
    workload({ name: "invalid", tracked: false, invalid: "bad value", containers: [{ name: "app", status: "untracked" }] }),
  ];
  const names = (kind) => filterWorkloads(list, { kind }).map((w) => w.name);
  assert.deepEqual(names("updates"), ["podinfo", "refused"]);
  assert.deepEqual(names("automated"), ["auto"]);
  assert.deepEqual(names("untracked"), ["plain"]);
  assert.deepEqual(names("problems"), ["broken", "refused", "invalid"]);
  assert.deepEqual(countKinds(list), { all: 7, updates: 2, automated: 1, problems: 3, untracked: 1 });
  // Waiting for Flux is not a problem.
  assert.equal(workloadKinds(list[5]).has("problems"), false);
});

test("UI-2 confirmations name the repository, the branch and the user", () => {
  for (const action of ["automate", "deautomate", "track", "untrack", "policy", "update"]) {
    const c = confirmation(action, workload(), me, { container: "app" });
    const text = c.lines.join(" ");
    assert.match(text, /github\.com\/acme\/fleet/, action);
    assert.match(text, /branch main/, action);
    assert.match(text, /as Jane Doe/, action);
    assert.match(c.title, /default\/podinfo/, action);
    assert.ok(c.confirm.startsWith("Commit"), action);
  }
  // Automating must say that updates will be pushed without asking.
  assert.match(confirmation("automate", workload(), me).lines.join(" "), /without asking/);
  assert.throws(() => confirmation("nope", workload(), me));
});

test("UI-2 a repository URL is never shown with credentials", () => {
  assert.equal(repoLabel("https://user:hunter2@github.com/acme/fleet.git"), "github.com/acme/fleet");
  assert.equal(repoLabel("ssh://git@github.com/acme/fleet"), "github.com/acme/fleet");
  assert.equal(repoLabel("https://gitlab.example.com/group/sub/repo.git"), "gitlab.example.com/group/sub/repo");
  assert.equal(repoLabel(""), "");
  assert.equal(repoShort("https://user:hunter2@github.com/acme/fleet.git"), "github.com/acme/fleet");
  assert.equal(repoShort("https://gitlab.example.com/a/b/c/d/repo.git"), "gitlab.example.com/…/d/repo");
  assert.equal(repoShort("file:///var/tmp/x/y/remote.git"), "…/y/remote");
  const text = confirmation("automate", workload({ source: { writable: true, url: "https://u:hunter2@h/r.git", branch: "main" } }), me).lines.join(" ");
  assert.doesNotMatch(text, /hunter2/);
});

test("UI-2 UI-6 toggling does not send a policy unless the user edited it", () => {
  const w = workload();
  assert.deepEqual(automationRequest(w, true, "semver:^6.0.0"), {
    method: "PUT",
    path: "/api/v1/workloads/default/podinfo/automation",
    body: { automated: true },
  });
  assert.deepEqual(automationRequest(w, true, undefined).body, { automated: true });
  assert.deepEqual(automationRequest(w, true, "  ").body, { automated: true });
  assert.deepEqual(automationRequest(w, false, " semver:~6.5 ").body, { automated: false, policy: "semver:~6.5" });
  // Resetting to the default is an edit, and is sent.
  assert.deepEqual(automationRequest(w, true, "semver:*").body, { automated: true, policy: "semver:*" });
  assert.equal(currentPolicy(workload({ containers: [{ name: "a" }] })), "semver:*");
  assert.deepEqual(untrackRequest(w), { method: "DELETE", path: "/api/v1/workloads/default/podinfo/automation" });
});

test("UI-2 names are escaped in request paths", () => {
  const w = workload({ namespace: "a/b", name: "c d" });
  assert.equal(automationRequest(w, true).path, "/api/v1/workloads/a%2Fb/c%20d/automation");
});

test("UI-3 update offers Flux's candidates and accepts a free-text tag", () => {
  const w = workload();
  assert.deepEqual(tagChoices(w.containers[0]), ["6.7.1", "6.7.0"]);
  assert.deepEqual(tagChoices({ tag: "1" }), []);
  assert.deepEqual(updateRequest(w, "app", " 6.7.1 "), {
    method: "POST",
    path: "/api/v1/workloads/default/podinfo/image",
    body: { container: "app", tag: "6.7.1" },
  });
  assert.equal(validTag("6.7.1"), true);
  assert.equal(validTag("main-abc123"), true);
  for (const bad of ["", " ", "a b", "x # y", "-x", "a/b", "a:b"]) assert.equal(validTag(bad), false, bad);
  assert.deepEqual(updateOffer(w, w.containers[0]), { label: "Update to 6.7.1", tag: "6.7.1", emphasis: true });
  assert.deepEqual(updateOffer(w, { ...w.containers[0], status: "up-to-date" }), { label: "Change tag…" });
});

test("UI-3 update is unavailable for automated workloads, and says why", () => {
  const w = workload({ automated: true });
  const c = controls(w);
  assert.equal(c.update.app.enabled, false);
  assert.match(c.update.app.reason, /turn it off/);
  assert.equal(c.automate.enabled, true);
  assert.equal(c.automate.checked, true);
  assert.deepEqual(updateOffer(w, w.containers[0]), { label: "Updating to 6.7.1", passive: true });
  assert.equal(updateOffer(w, { ...w.containers[0], latest: "6.5.0" }), null);
});

test("UI-4 controls that cannot work are disabled with the reason", () => {
  const cases = [
    [workload({ source: { writable: false, reason: "HelmManaged", message: "rendered by HelmRelease" } }), /HelmRelease/],
    [workload({ source: { writable: false, reason: "Unmanaged" } }), /Flux Kustomization/],
    [workload({ source: { writable: false, reason: "SomethingNew", message: "the server's explanation" } }), /server's explanation/],
    [workload({ canWrite: false }), /Read-only/],
    [workload({ pending: { action: "update", commit: "abc" } }), /waiting for Flux/],
  ];
  for (const [w, why] of cases) {
    const c = controls(w);
    for (const ctl of [c.automate, c.policy, c.track, c.untrack, c.update.app]) {
      assert.equal(ctl.enabled, false);
      assert.match(ctl.reason, why);
    }
  }
  const ok = controls(workload());
  for (const ctl of [ok.automate, ok.policy, ok.track, ok.untrack, ok.update.app]) {
    assert.deepEqual([ctl.enabled, ctl.reason], [true, ""]);
  }
  const untracked = controls(workload({ tracked: false }));
  assert.equal(untracked.policy.enabled, false);
  assert.equal(untracked.automate.enabled, true);
});

test("UI-5 a pending change shows its action and short commit, and the box reflects it", () => {
  assert.equal(
    pendingLabel({ action: "automate", commit: "1a2b3c4d5e6f7a8b9c0d" }),
    "Automating · 1a2b3c4 · waiting for Flux",
  );
  assert.match(pendingLabel({ action: "update", commit: "abcdef012345" }), /^Updating · abcdef0 /);
  assert.match(pendingLabel({ action: "mystery", commit: "abcdef012345" }), /^Changing · abcdef0 /);
  // The checkbox shows where the workload is heading, not where it was.
  assert.equal(controls(workload({ pending: { action: "automate", commit: "a" } })).automate.checked, true);
  assert.equal(controls(workload({ automated: true, pending: { action: "deautomate", commit: "a" } })).automate.checked, false);
  assert.equal(controls(workload({ automated: true, pending: { action: "untrack", commit: "a" } })).automate.checked, false);
});

test("UI-4 notices carry the controller's reasons and scan failures", () => {
  const w = workload({
    invalid: 'automated must be "true" or "false"',
    reasons: [
      { container: "app", reason: "ImageMismatch", message: "cluster runs x" },
      { reason: "WaitingForSync", message: "not applied yet", waiting: true },
    ],
    containers: [{ name: "app", status: "error", message: "401 Unauthorized" }],
  });
  assert.deepEqual(notices(w), [
    { level: "error", text: 'Invalid annotations: automated must be "true" or "false"' },
    { level: "error", text: "ImageMismatch (app): cluster runs x" },
    { level: "info", text: "WaitingForSync: not applied yet" },
    { level: "error", text: "app: 401 Unauthorized" },
  ]);
  assert.deepEqual(notices(workload()), []);
});

test("UI-5 the list reloads sooner while something is on its way", () => {
  const settled = workload({ containers: [{ name: "app", status: "up-to-date" }] });
  assert.equal(refreshDelay([settled]), 15000);
  assert.equal(refreshDelay([]), 15000);
  assert.equal(refreshDelay([settled, workload({ containers: [{ name: "app", status: "scanning" }] })]), 5000);
  assert.equal(refreshDelay([settled, workload({ pending: { action: "update", commit: "a" } })]), 3000);
  assert.equal(refreshDelay([workload({ reasons: [{ reason: "WaitingForSync", message: "x", waiting: true }] })]), 3000);
  assert.equal(refreshDelay([workload({ reasons: [{ reason: "ImageMismatch", message: "x" }] })]), 15000);
});
