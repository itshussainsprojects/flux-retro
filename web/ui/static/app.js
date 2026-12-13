// The page: fetches the inventory, renders it, and turns clicks into
// requests. Every decision it makes is delegated to logic.js.
import * as L from "./logic.js";

const $ = (id) => document.getElementById(id);

// h builds an element. No HTML strings anywhere: text is always text.
function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === "class") el.className = v;
    else if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (v === true) el.setAttribute(k, "");
    else el.setAttribute(k, v);
  }
  for (const c of children.flat()) {
    if (c === undefined || c === null || c === false) continue;
    el.append(c.nodeType ? c : document.createTextNode(String(c)));
  }
  return el;
}

const state = {
  me: null,
  workloads: [],
  loaded: false,
  fingerprint: "",
  filter: { text: "", kind: "all" },
  timer: 0,
};

const KINDS = [
  ["all", "All"],
  ["updates", "Updates"],
  ["automated", "Automated"],
  ["problems", "Problems"],
  ["untracked", "Not tracked"],
];

class ApiError extends Error {
  constructor(status, code, message, reasons) {
    super(message);
    this.status = status;
    this.code = code;
    this.reasons = reasons || [];
  }
}

async function api(method, path, body) {
  const headers = { Accept: "application/json" };
  if (method !== "GET") {
    headers["X-CSRF-Token"] = state.me ? state.me.csrfToken : "";
    headers["Content-Type"] = "application/json";
  }
  let res;
  try {
    res = await fetch(path, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
      credentials: "same-origin",
    });
  } catch (err) {
    throw new ApiError(0, "Network", "Cannot reach flux-retro: " + err.message);
  }
  if (res.status === 401) {
    // The session ended: sign in again and come back.
    location.assign("/auth/login?return_to=" + encodeURIComponent(location.pathname));
    throw new ApiError(401, "Unauthenticated", "Signing in…");
  }
  if (res.status === 204) return {};
  let data = {};
  try {
    data = await res.json();
  } catch {
    // Not JSON: fall through with the status alone.
  }
  if (!res.ok) {
    const e = data.error || {};
    throw new ApiError(res.status, e.code || "Error", e.message || `Request failed (${res.status})`, e.reasons);
  }
  return data;
}

// ---- loading ----

async function refresh() {
  clearTimeout(state.timer);
  try {
    const data = await api("GET", "/api/v1/workloads");
    banner("");
    const fingerprint = JSON.stringify(data.workloads);
    state.loaded = true;
    $("refreshed").textContent = "Updated " + new Date().toLocaleTimeString();
    if (fingerprint !== state.fingerprint) {
      state.fingerprint = fingerprint;
      state.workloads = data.workloads || [];
      render();
    }
  } catch (err) {
    if (err.status !== 401) banner(err.message);
  }
  schedule();
}

// The list refreshes on its own (UI-5): quickly while a change is on its
// way, slowly otherwise, and not at all in a hidden tab.
function schedule() {
  clearTimeout(state.timer);
  if (document.hidden) return;
  state.timer = setTimeout(refresh, L.refreshDelay(state.workloads));
}

function banner(text) {
  $("banner").textContent = text;
  $("banner").hidden = !text;
}

function toast(text, level) {
  const el = h("div", { class: "toast" + (level ? " " + level : "") }, text);
  $("toasts").append(el);
  setTimeout(() => el.remove(), level === "error" ? 9000 : 5000);
}

// ---- rendering ----

function render() {
  renderKinds();
  const list = $("list");
  const shown = L.filterWorkloads(state.workloads, state.filter);
  if (!state.workloads.length) {
    list.replaceChildren(
      h("p", { class: "empty" }, "No Deployments to show. Either none exist in the watched namespaces, or you may not list Deployments in any of them."),
    );
    return;
  }
  if (!shown.length) {
    list.replaceChildren(h("p", { class: "empty" }, "No workloads match the filter."));
    return;
  }
  list.replaceChildren(...L.groupByNamespace(shown).map(renderNamespace));
}

function renderKinds() {
  const counts = L.countKinds(state.workloads);
  $("kinds").replaceChildren(
    ...KINDS.map(([kind, label]) =>
      h(
        "button",
        {
          class: "chip",
          type: "button",
          "aria-pressed": String(state.filter.kind === kind),
          onclick: () => {
            state.filter.kind = kind;
            render();
          },
        },
        label,
        h("span", { class: "count" }, counts[kind]),
      ),
    ),
  );
}

const COLUMNS = [
  ["c-workload", "Workload"],
  ["c-automate", "Automation"],
  ["c-container", "Container"],
  ["c-image", "Image"],
  ["c-tag", "Running"],
  ["c-tag", "Latest"],
  ["c-status", "Status"],
  ["c-action", ""],
];

function renderNamespace(group) {
  const n = group.workloads.length;
  return h(
    "section",
    { class: "ns" },
    h("h2", {}, h("span", { class: "label" }, "Namespace"), group.namespace, h("span", { class: "count" }, `${n} workload${n === 1 ? "" : "s"}`)),
    h(
      "div",
      { class: "card" },
      h(
        "table",
        {},
        h("colgroup", {}, COLUMNS.map(([cls]) => h("col", { class: cls }))),
        h("thead", {}, h("tr", {}, COLUMNS.map(([, label]) => h("th", { scope: "col" }, label)))),
        group.workloads.map(renderWorkload),
      ),
    ),
  );
}

function renderWorkload(w) {
  const ctl = L.controls(w);
  const rows = w.containers.map((c, i) =>
    h(
      "tr",
      { class: "container" },
      i === 0 && workloadCell(w),
      i === 0 && automationCell(w, ctl),
      h("td", {}, c.name, c.init && h("span", { class: "init" }, "init")),
      h("td", { class: "image" }, c.image),
      h("td", {}, h("div", { class: "tag" }, c.tag || "—"), c.digest && h("div", { class: "sub mono", title: c.digest }, c.digest.slice(0, 19) + "…")),
      latestCell(w, c),
      h("td", {}, h("span", { class: "badge s-" + c.status, title: c.message || undefined }, L.STATUS_LABELS[c.status] || c.status)),
      actionCell(w, c, ctl),
    ),
  );
  const notes = L.notices(w);
  if (notes.length) {
    rows.push(
      h("tr", { class: "notes" }, h("td", { colspan: COLUMNS.length - 2 }, h("ul", { class: "notices" }, notes.map((n) => h("li", { class: n.level }, n.text))))),
    );
    // The first two cells span the note row as well.
  }
  const span = rows.length;
  for (const cell of rows[0].querySelectorAll("td[data-span]")) cell.rowSpan = span;
  return h("tbody", { class: "workload" }, rows);
}

function workloadCell(w) {
  const src = w.source;
  const block = L.writeBlock(w);
  return h(
    "td",
    { "data-span": "" },
    h("div", { class: "wname" }, w.name),
    src.writable &&
      h(
        "div",
        { class: "source", title: `${L.repoLabel(src.url)} · Kustomization ${src.kustomization} · GitRepository ${src.gitRepository}` },
        `${L.repoShort(src.url)} @ ${src.branch}`,
        src.path && src.path !== "./" ? ` · ${src.path}` : "",
      ),
    w.pending && h("div", { class: "pending", title: "Commit " + w.pending.commit }, L.pendingLabel(w.pending)),
    block && !w.pending && h("div", { class: "blocked" }, block),
  );
}

function automationCell(w, ctl) {
  const a = ctl.automate;
  const box = h("input", {
    type: "checkbox",
    checked: a.checked,
    disabled: !a.enabled,
    "aria-label": `Automate ${w.namespace}/${w.name}`,
    onclick: (ev) => {
      // The box only changes once Git has: ask first, then reload.
      ev.preventDefault();
      w.automated ? ask("deautomate", w) : ask("automate", w);
    },
  });
  box.checked = !!a.checked;
  const links = [];
  if (!w.tracked) links.push(linkButton("Track only", ctl.track, () => ask("track", w)));
  else links.push(linkButton("Untrack", ctl.untrack, () => ask("untrack", w)));
  return h(
    "td",
    { "data-span": "" },
    h("label", { class: "automate" + (a.enabled ? "" : " off"), title: a.reason || undefined }, box, "Automate"),
    w.tracked &&
      h(
        "div",
        { class: "policy" },
        h("code", { title: "Policy" }, L.currentPolicy(w)),
        linkButton("Edit", ctl.policy, () => ask("policy", w)),
      ),
    h("div", { class: "rowlinks" }, links),
  );
}

function latestCell(w, c) {
  if (!c.selected && w.tracked) return h("td", {}, h("div", { class: "sub" }, "not selected"));
  if (!w.tracked) return h("td", {}, h("div", { class: "tag muted" }, "—"));
  return h(
    "td",
    {},
    h("div", { class: "tag" + (c.latest && c.latest !== c.tag ? " newer" : "") }, c.latest || "—"),
    c.policy && c.policy !== L.currentPolicy(w) && h("div", { class: "sub mono" }, c.policy),
    c.lastScan && h("div", { class: "sub", title: new Date(c.lastScan).toLocaleString() }, "scanned " + ago(c.lastScan)),
  );
}

function actionCell(w, c, ctl) {
  const offer = L.updateOffer(w, c);
  if (!offer) return h("td", {});
  if (offer.passive) return h("td", {}, h("span", { class: "passive" }, offer.label));
  const u = ctl.update[c.name];
  return h(
    "td",
    {},
    h(
      "button",
      {
        class: "small" + (offer.emphasis ? " emphasis" : ""),
        type: "button",
        disabled: !u.enabled,
        title: u.reason || undefined,
        onclick: () => ask("update", w, { container: c.name, tag: offer.tag }),
      },
      offer.label,
    ),
  );
}

function linkButton(label, ctl, onclick) {
  return h("button", { class: "link", type: "button", disabled: !ctl.enabled, title: ctl.reason || undefined, onclick }, label);
}

function ago(iso) {
  const s = Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 1000));
  if (s < 90) return `${s}s ago`;
  if (s < 5400) return `${Math.round(s / 60)}m ago`;
  if (s < 129600) return `${Math.round(s / 3600)}h ago`;
  return `${Math.round(s / 86400)}d ago`;
}

// ---- dialogs ----

const POLICY_HINT =
  "semver:^1.2.0 · semver:* · glob:main-* · regexp:^v\\d+$ · numerical:asc · alphabetical:desc";

// ask opens the confirmation for an action; nothing is sent before the user
// confirms (UI-2).
function ask(action, w, detail = {}) {
  const text = L.confirmation(action, w, state.me, detail);
  const body = [h("p", { class: "where" }, text.lines[0]), ...text.lines.slice(1).map((l) => h("p", {}, l))];
  let build;

  if (action === "automate" || action === "track" || action === "policy") {
    const input = h("input", { id: "f-policy", type: "text", value: L.currentPolicy(w), autocomplete: "off", spellcheck: "false" });
    body.push(
      h("div", { class: "field" }, h("label", { for: "f-policy" }, "Policy"), input, h("div", { class: "hint" }, POLICY_HINT)),
    );
    build = () => {
      const automated = action === "automate" ? true : action === "track" ? false : !!w.automated;
      const req = L.automationRequest(w, automated, input.value);
      if (action === "policy" && !("policy" in req.body)) throw new Error("The policy is unchanged.");
      return req;
    };
  } else if (action === "update") {
    const c = w.containers.find((c) => c.name === detail.container);
    const choices = L.tagChoices(c);
    const input = h("input", { id: "f-tag", type: "text", value: detail.tag || "", autocomplete: "off", spellcheck: "false", placeholder: c.tag });
    const buttons = choices.map((t) =>
      h("button", { type: "button", class: "small", "aria-pressed": String(t === input.value), onclick: () => pick(t) }, t),
    );
    const pick = (t) => {
      input.value = t;
      mark();
    };
    const mark = () => buttons.forEach((b) => b.setAttribute("aria-pressed", String(b.textContent === input.value.trim())));
    input.addEventListener("input", mark);
    body.push(
      h(
        "div",
        { class: "field" },
        h("label", { for: "f-tag" }, `New tag for ${c.name} (running ${c.tag || "untagged"})`),
        input,
        choices.length
          ? h("div", { class: "hint" }, "Tags from Flux's last scan — or type any tag:")
          : h("div", { class: "hint" }, w.tracked ? "No other tags are known yet; type any tag." : "This workload is not scanned; type any tag."),
        choices.length ? h("div", { class: "choices" }, buttons) : null,
      ),
    );
    build = () => {
      if (!L.validTag(input.value)) throw new Error("That is not a valid image tag.");
      if (input.value.trim() === c.tag) throw new Error(`${c.name} already runs ${c.tag}.`);
      return L.updateRequest(w, c.name, input.value);
    };
  } else if (action === "untrack") {
    build = () => L.untrackRequest(w);
  } else {
    build = () => L.automationRequest(w, false);
  }

  openDialog(text.title, body, text.confirm, async () => {
    const req = build();
    const res = await api(req.method, req.path, req.body);
    if (res.changed) toast(`Committed ${L.shortSHA(res.commit)} to ${w.source.branch}. Waiting for Flux to apply it.`);
    else toast("Git already says so — nothing to commit.");
  });
}

let submit = null;

function openDialog(title, body, confirm, onConfirm) {
  $("dialog-title").textContent = title;
  $("dialog-body").replaceChildren(...body);
  $("dialog-confirm").textContent = confirm;
  showDialogError(null);
  setBusy(false);
  submit = onConfirm;
  $("dialog").showModal();
  const first = $("dialog-body").querySelector("input");
  (first || $("dialog-confirm")).focus();
  if (first) first.select();
}

function setBusy(busy) {
  $("dialog-confirm").disabled = busy;
  $("dialog-cancel").disabled = busy;
}

function showDialogError(err) {
  const box = $("dialog-error");
  box.hidden = !err;
  if (!err) return box.replaceChildren();
  const reasons = (err.reasons || []).map((r) => h("li", {}, `${r.reason}${r.container ? ` (${r.container})` : ""}: ${r.message}`));
  box.replaceChildren(err.message, reasons.length ? h("ul", {}, reasons) : null);
}

$("dialog-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  if (!submit) return;
  setBusy(true);
  showDialogError(null);
  try {
    await submit();
    $("dialog").close();
    refresh();
  } catch (err) {
    showDialogError(err);
    setBusy(false);
  }
});

$("dialog-cancel").addEventListener("click", () => $("dialog").close());
$("dialog").addEventListener("close", () => {
  submit = null;
});

// ---- start ----

$("filter").addEventListener("input", (ev) => {
  state.filter.text = ev.target.value;
  if (state.loaded) render();
});

$("logout").addEventListener("click", async () => {
  try {
    await api("POST", "/auth/logout");
  } finally {
    location.assign("/");
  }
});

document.addEventListener("visibilitychange", () => {
  if (!document.hidden) refresh();
});

async function start() {
  try {
    state.me = await api("GET", "/api/v1/me");
  } catch (err) {
    if (err.status !== 401) banner(err.message);
    return;
  }
  $("user").replaceChildren(
    state.me.name || state.me.username,
    state.me.authDisabled && h("span", { class: "dev", title: "Started with --insecure-no-auth: everyone is this user" }, "auth disabled"),
  );
  $("user").title = state.me.username;
  $("logout").hidden = !!state.me.authDisabled;
  renderKinds();
  refresh();
}

start();
