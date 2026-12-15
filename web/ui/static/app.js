// The page: fetches the inventory, the setup report and the history, renders
// them, and turns clicks into requests. Every decision it makes is delegated
// to logic.js; this file only builds DOM nodes and talks to the API.
import * as L from "./logic.js";

const $ = (id) => document.getElementById(id);
const SVG = "http://www.w3.org/2000/svg";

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
    if (c === undefined || c === null || c === false || c === "") continue;
    el.append(c.nodeType ? c : document.createTextNode(String(c)));
  }
  return el;
}

// fill replaces an element's children, skipping the same empty values h does.
function fill(el, ...children) {
  el.replaceChildren(...children.flat().filter((c) => c !== undefined && c !== null && c !== false && c !== ""));
}

// icon draws a symbol of the sprite. With a label it is announced and has a
// tooltip; without one it is decoration.
function icon(name, { label = "", cls = "" } = {}) {
  const svg = document.createElementNS(SVG, "svg");
  svg.setAttribute("class", "icon" + (cls ? " " + cls : ""));
  const use = document.createElementNS(SVG, "use");
  use.setAttribute("href", `/static/icons.svg#${name}`);
  svg.append(use);
  if (!label) {
    svg.setAttribute("aria-hidden", "true");
    return svg;
  }
  svg.setAttribute("role", "img");
  svg.setAttribute("aria-label", label);
  const title = document.createElementNS(SVG, "title");
  title.textContent = label;
  svg.prepend(title);
  return svg;
}

// What flux-retro is, beside its name on every view (UI-29). It is filled in
// here, before anything is asked of the API, so it is there whatever follows.
$("about").textContent = L.ABOUT.label;
$("about").title = L.ABOUT.title;
$("about").href = L.ABOUT.link;

const state = {
  me: null,
  workloads: [],
  // rows is what the table shows: workloads, with each HelmRelease's chart
  // and images drawn together as one row (UI-21).
  rows: [],
  setup: null,
  history: [],
  historyErrors: [],
  historyUnavailable: "",
  historyLoaded: false,
  loaded: false,
  fingerprint: "",
  filter: { text: "", kind: "all" },
  selected: new Set(),
  route: { view: "deploy", workload: null },
  fixTab: {},
  drafts: {},
  timer: 0,
};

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

// A change is sent with the page's CSRF token. If flux-retro restarted since
// the page loaded and refuses that token, the page takes the current one and
// sends the change again, once (UI-32).
async function change(method, path, body) {
  return L.withFreshToken(
    () => api(method, path, body),
    async () => {
      state.me = await api("GET", "/api/v1/me");
    },
  );
}

const send = (req) => (req.method === "GET" ? api : change)(req.method, req.path, req.body);

// ---- loading ----

function wantsHistory() {
  return state.route.view === "history" || !!state.route.workload;
}

async function refresh() {
  clearTimeout(state.timer);
  try {
    // The setup report and the history are extras: a failure of either must
    // not hide the workloads.
    const [list, setup, history] = await Promise.all([
      api("GET", "/api/v1/workloads"),
      api("GET", "/api/v1/setup").catch(() => null),
      wantsHistory() ? api("GET", "/api/v1/history?limit=100").catch((err) => ({ failed: err.message })) : null,
    ]);
    banner("");
    state.loaded = true;
    if (setup) state.setup = setup;
    state.workloads = L.withReadOnly(L.withSetup(list.workloads || [], state.setup), state.me);
    state.generatedAt = list.generatedAt || "";
    state.rows = L.rows(state.workloads);
    if (history) {
      state.historyLoaded = true;
      if (history.failed) {
        state.historyErrors = [{ repository: "", branch: "", message: history.failed }];
      } else {
        state.history = history.entries || [];
        state.historyErrors = history.errors || [];
        state.historyUnavailable = history.unavailable || "";
      }
    }
    const present = new Set(state.workloads.map(L.workloadKey));
    for (const key of [...state.selected]) if (!present.has(key)) state.selected.delete(key);
    $("refreshed").textContent = "Updated " + new Date().toLocaleTimeString();
    render();
  } catch (err) {
    if (err.status !== 401) banner(err.message);
  }
  schedule();
}

// The page refreshes on its own (UI-5, UI-12): quickly while a change is on
// its way or setup is being worked on, slowly otherwise, and not at all in a
// hidden tab.
function schedule() {
  clearTimeout(state.timer);
  if (document.hidden) return;
  state.timer = setTimeout(refresh, L.refreshDelay(state.workloads, state.setup));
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

// render redraws the current view, but only when what it shows has changed,
// so that a refresh does not disturb someone who is reading or typing.
function render(force) {
  state.route = L.parseRoute(location.hash, state.setup);
  const minute = wantsHistory() ? Math.floor(Date.now() / 60000) : 0;
  // When a push verdict was checked is shown nowhere, and moves with every
  // check of a repository that cannot be pushed to (WEB-26): it is left out,
  // or such a repository would redraw the page every twenty seconds.
  const fingerprint = JSON.stringify(
    [
      state.route,
      state.loaded,
      state.workloads,
      state.setup,
      wantsHistory() && [state.historyLoaded, state.history, state.historyErrors, state.historyUnavailable, minute],
      state.filter,
      [...state.selected],
      state.fixTab,
    ],
    (key, value) => (key === "checkedAt" ? undefined : value),
  );
  if (!force && fingerprint === state.fingerprint) return;
  state.fingerprint = fingerprint;

  const { view } = state.route;
  for (const name of ["deploy", "history", "setup"]) $("view-" + name).hidden = name !== view;
  for (const a of $("nav").querySelectorAll("a")) {
    if (a.dataset.view === view) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
  }
  const sv = L.setupView(state.setup);
  $("setup-badge").hidden = sv.ready || !sv.total;
  $("setup-badge").textContent = `${sv.done}/${sv.total}`;
  $("setup-badge").title = `${sv.done} of ${sv.total} setup steps done`;

  if (!state.loaded) return;
  if (view === "deploy") renderDeploy(sv);
  if (view === "history") renderHistory();
  if (view === "setup") renderSetup(sv);
  renderDrawer();
}

// ---- Deploy ----

function renderDeploy(sv) {
  fill($("cta"),
    sv.cta
      ? h(
          "div",
          { class: "cta" },
          h("div", {}, h("h2", {}, sv.cta.title), h("span", { class: "at" }, sv.cta.step), h("p", {}, sv.cta.text)),
          h("a", { class: "primary go", href: L.routeTo("setup") }, sv.cta.button),
        )
      : "",
  );

  const counts = L.summary(state.rows);
  fill($("tiles"),
    ...L.KINDS.map(([kind, label]) =>
      h(
        "button",
        {
          type: "button",
          class: "tile" + (counts[kind] ? "" : " zero") + (kind === "problems" ? " alarm" : ""),
          "aria-pressed": String(state.filter.kind === kind),
          title: kind === "all" ? "Show every workload" : `Show only: ${label.toLowerCase()}`,
          onclick: () => setKind(state.filter.kind === kind ? "all" : kind),
        },
        h("span", { class: "n" }, counts[kind]),
        h("span", { class: "l" }, label),
      ),
    ),
  );
  $("kind").value = state.filter.kind;

  const shown = L.filterWorkloads(state.rows, state.filter);
  $("shown").textContent = state.rows.length ? `${shown.length} of ${state.rows.length}` : "";

  const release = L.releaseLabel(L.flatten(shown), state.selected);
  $("release-all").textContent = release.label;
  $("release-all").disabled = !release.enabled;
  $("release-all").title = release.enabled ? "" : "No updates can be released by hand right now";
  const track = L.trackLabel(shown, state.selected);
  $("track-all").textContent = track.label;
  $("track-all").disabled = !track.enabled;
  $("track-all").title = track.enabled
    ? "Have Flux scan for new versions of these. Nothing is automated or released."
    : state.selected.size
      ? "None of the selected rows can be tracked"
      : "No row is left that can be tracked from here";

  const list = $("list");
  if (!state.workloads.length) {
    fill(list,
      h(
        "p",
        { class: "empty" },
        sv.cta
          ? "Nothing to deploy yet. The setup guide says what is missing."
          : ["No workloads to show. Either none exist in the watched namespaces, or you may not list them in any.", L.askedAbout(state.me)].filter(Boolean).join(" "),
      ),
    );
    return;
  }
  if (!shown.length) {
    fill(list, h("p", { class: "empty" }, "No workloads match the search and filter."));
    return;
  }
  fill(list, h("div", { class: "card" }, deployTable(shown)));
}

function setKind(kind) {
  state.filter.kind = kind;
  render();
}

function deployTable(shown) {
  const pickable = [...new Set(shown.flatMap(L.rowPicks))];
  // With nothing to select there is no column: a gutter of dead checkboxes
  // only raises the question of what they are for (UI-10).
  const picking = pickable.length > 0;
  const allPicked = pickable.length > 0 && pickable.every((k) => state.selected.has(k));
  const pickAll = h("input", {
    type: "checkbox",
    "aria-label": "Select every row that can be updated or tracked",
    title: "Select every row that can be updated or tracked",
    onchange: (e) => {
      for (const k of pickable) e.target.checked ? state.selected.add(k) : state.selected.delete(k);
      render();
    },
  });
  pickAll.checked = allPicked;
  pickAll.indeterminate = !allPicked && pickable.some((k) => state.selected.has(k));

  return h(
    "table",
    {},
    h(
      "colgroup",
      {},
      ...[picking && "c-check", "c-workload", "c-image", "c-tag", "c-tag", "c-policy", "c-flag", "c-auto", "c-update"]
        .filter(Boolean)
        .map((c) => h("col", { class: c })),
    ),
    h(
      "thead",
      {},
      h(
        "tr",
        {},
        picking && h("th", { class: "check" }, pickAll),
        h("th", { class: picking ? "" : "first" }, "Workload"),
        h("th", {}, "Image"),
        h("th", {}, "Current tag"),
        h("th", {}, "Latest tag"),
        h("th", {}, "Policy"),
        h("th", { class: "flag" }, icon("lock", { label: "Locked" })),
        h("th", { class: "auto" }, "Automate"),
        h("th", { class: "update" }, "Update"),
      ),
    ),
    ...shown.map((r) => tableRows(r, picking)),
  );
}

// subLine is the one line of context under a workload's name: a change on
// its way, a problem, or why it cannot be changed.
function subLine(w) {
  // A release, chart or FluxInstance that has failed says so first: the
  // change that is waited for may be the one that failed (DSC-16, DSC-22).
  // The key cannot push: said first, with the way to Setup, since it is why
  // every control on the row is off (UI-28).
  const push = L.pushBlock(w);
  if (push) return h("div", { class: "sub problem", title: push.text }, push.label, " · ", h("a", { href: L.routeTo("setup") }, "Setup"));
  const failed = L.failure(w);
  if (failed) return h("div", { class: "sub problem", title: failed }, failed);
  const change = L.changeLabel(w, serverNow());
  if (change) return h("div", { class: "sub pending" }, change);
  const notes = L.notices(w);
  const worst = notes.find((n) => n.level === "error") || notes.find((n) => !n.quiet);
  if (worst) return h("div", { class: "sub" + (worst.level === "error" ? " problem" : ""), title: worst.text }, worst.text);
  if (!w.source.writable || !w.canWrite) return h("div", { class: "sub" }, L.writeBlock(w));
  return "";
}

function tagChip(tag, cls, title) {
  if (!tag) return h("span", { class: "notag" }, "No tag specified");
  return h("span", { class: "tag " + cls, title: title || tag }, tag);
}

// tableRows draws one row of the table: a workload, or a HelmRelease with
// its chart and its images as lines (UI-21).
function tableRows(r, picking) {
  const key = L.workloadKey(r);
  const id = L.workloadId(r);
  const parts = L.members(r);
  const lines = L.rowLines(r);
  const span = lines.length || 1;
  // A checkbox only where it does something: a row with nothing to update
  // by hand and nothing to track has an empty cell (UI-10, UI-27).
  const picks = L.rowPicks(r);
  let pick = "";
  if (picks.length > 0) {
    const offer = L.trackOffer(r);
    pick = h("input", {
      type: "checkbox",
      "aria-label": `Select ${id.text}`,
      title: offer && !offer.left ? "Include in “Track selected”" : "Include in “Update selected”",
      onchange: (e) => {
        for (const k of picks) e.target.checked ? state.selected.add(k) : state.selected.delete(k);
        render();
      },
    });
    pick.checked = picks.every((k) => state.selected.has(k));
  }

  // One line of context under the name: the first of its lines that has
  // something to say. A release or chart that has failed says so whichever
  // line was changed (DSC-16, DSC-22).
  const failed = parts.find((m) => L.failure(m));
  let sub = failed ? subLine(failed) : "";
  for (const m of parts) if (!sub) sub = subLine(m);
  const locked = parts.find((m) => m.locked);

  const lead = [
    picking && h("td", { class: "check lead", rowspan: span }, pick),
    h(
      "td",
      { rowspan: span, class: picking ? "" : "first" },
      h("a", { class: "wid", href: L.routeTo("deploy", key), title: id.text }, id.prefix, h("strong", {}, id.name)),
      sub,
    ),
  ];
  const flags = [
    h("td", { class: "flag", rowspan: span }, locked ? icon("lock", { label: L.lockNote(locked) }) : ""),
    h("td", { class: "auto", rowspan: span }, L.isRelease(r) ? releaseAutomateControl(r) : automateControl(r)),
  ];

  const trs = lines.map(({ w, c, label }, i) => {
    const latest = L.latestCell(w, c, state.setup);
    const newer = L.newerNote(w, c);
    const fresh = L.tagState(c);
    return h(
      "tr",
      {},
      i === 0 && lead,
      h("td", {}, h("span", { class: "image", title: c.image }, L.imageShort(c.image)), label && h("div", { class: "cname" }, label)),
      h("td", {}, tagChip(c.tag, fresh, fresh === "behind" ? `${c.tag} — the policy selects ${c.latest}` : c.tag)),
      h(
        "td",
        {},
        latest.kind === "tag" && tagChip(latest.text, "latest"),
        latest.kind === "note" && h("span", { class: "note", title: latest.title }, latest.text),
        latest.kind === "error" && h("span", { class: "scanfail", title: latest.title }, latest.text),
        newer && h("div", { class: "newer", title: newer.title }, newer.text),
      ),
      h("td", {}, w.tracked && c.selected && c.policy ? h("span", { class: "policy", title: c.policy }, c.policy) : ""),
      i === 0 && flags,
      h("td", { class: "update" }, updateControl(w, c)),
    );
  });

  return h(
    "tbody",
    {
      class: "workload" + (L.findRow(state.rows, state.route.workload) === r ? " open" : ""),
      onclick: (e) => {
        if (e.target.closest("button, input, a, label, select")) return;
        location.hash = L.routeTo("deploy", key);
      },
    },
    trs,
  );
}

// releaseAutomateControl is the one "Automate" of a HelmRelease (UI-22).
function releaseAutomateControl(r) {
  const cell = L.releaseAutomateCell(r);
  if (cell.kind === "none") return "";
  if (cell.kind === "follows") return automateControl(r.chart);
  if (cell.kind === "on") {
    return h("span", { class: "follows", title: cell.label, "aria-label": cell.label }, h("span", { class: "words" }, icon("auto")), h("span", { class: "range" }, cell.way));
  }
  return h("button", { type: "button", class: "btn", disabled: !cell.enabled, title: cell.title, onclick: () => askAutomateRelease(r) }, cell.label);
}

// automateControl is the row's way to turn automation on (UI-14).
function automateControl(w) {
  const cell = L.automateCell(w);
  if (cell.kind === "none") return "";
  if (cell.kind === "on") return icon("auto", { label: cell.label });
  // A range in Git: automation that is already there (UI-19).
  if (cell.kind === "follows")
    return h(
      "span",
      { class: "follows", title: cell.title, "aria-label": cell.label },
      h("span", { class: "words" }, icon("auto"), cell.words),
      h("span", { class: "range mono" }, cell.range),
    );
  return h(
    "button",
    { type: "button", class: "btn", disabled: !cell.enabled, title: cell.title, onclick: () => askAction(cell.action, w) },
    cell.label,
  );
}

function updateControl(w, c) {
  const cell = L.updateCell(w, c);
  if (cell.kind === "text") return h("span", { class: "uptodate", title: cell.title }, cell.label);
  if (cell.kind === "none") return "";
  if (cell.kind === "button") {
    return h(
      "button",
      { type: "button", class: "btn", disabled: !cell.enabled, title: cell.enabled ? `Release ${cell.tag}` : cell.reason, onclick: () => askRelease(w, c, cell.tag) },
      cell.label,
    );
  }
  return h(
    "button",
    { type: "button", class: "btn quiet", disabled: !cell.enabled, title: cell.enabled ? "Choose a tag to release" : cell.reason, onclick: () => askTag(w, c) },
    cell.label,
  );
}

// ---- workload detail (UI-7) ----

function closeDrawer() {
  if (state.route.workload) location.hash = L.routeTo("deploy");
}

function renderDrawer() {
  const drawer = $("detail");
  const key = state.route.workload;
  if (!key) {
    drawer.hidden = true;
    fill(drawer);
    return;
  }
  const close = h("button", { type: "button", class: "x", "aria-label": "Close", title: "Close (Esc)", onclick: closeDrawer }, icon("close"));
  const w = L.findRow(state.rows, key);
  drawer.hidden = false;
  if (!w) {
    fill(drawer,
      h("div", { class: "drawer-head" }, h("h2", {}, key), close),
      h("p", { class: "source" }, "This workload is not in the list. It may have been deleted, or you may not view its namespace."),
    );
    return;
  }

  if (L.isRelease(w)) return releaseDrawer(drawer, w, close);

  const d = L.detailView(w, state.history);
  const scroll = drawer.scrollTop;
  const action = (a, iconName) =>
    h(
      "button",
      { type: "button", class: "btn", disabled: !a.enabled, title: a.enabled ? "" : a.reason, onclick: () => askAction(a.action, w) },
      iconName && icon(iconName),
      a.label,
    );

  const src = d.source;
  fill(drawer,
    h("div", { class: "drawer-head" }, h("h2", {}, d.id.prefix, h("strong", {}, d.id.name)), close),
    src
      ? h(
          "p",
          { class: "source" },
          h("span", { class: "mono" }, src.repository),
          ` · branch ${src.branch}`,
          src.path && ` · ${src.path}`,
          ` · Kustomization ${src.kustomization}`,
          src.helmRelease && ` · values of HelmRelease ${src.helmRelease}`,
          src.pushWith && ` · pushed with GitRepository ${src.pushWith}`,
          ` · ${L.syncWord(w)}`,
        )
      : h("p", { class: "source" }, d.block),
    h("div", { class: "actions" }, action(d.actions.automate, "auto"), action(d.actions.lock, "lock"), action(d.actions.policy), action(d.actions.track)),
    changeBox(w),
    d.lock && h("div", { class: "note-box lock" }, icon("lock"), d.lock),
    src && d.block && (!w.pending || L.pushBlock(w)) && h("div", { class: "note-box" }, h("span", {}, d.block, setupLink(w))),
    d.usedBy.length > 0 && h("p", { class: "source" }, `Installed by HelmRelease ${d.usedBy.join(", ")}`),
    noticeList(w),
    fluxNoteList(w),
    trailBox(w),
    h("h3", {}, d.lineHeading),
    ...d.containers.map((c) => containerCard(w, c)),
    h("h3", {}, "History"),
    drawerHistory(d.history),
  );
  drawer.scrollTop = scroll;
}

// releaseDrawer is the detail of a HelmRelease (UI-21 to UI-23): first how
// it is upgraded, the chart's way before the image's, then each of its
// lines with what can be done to that line, then one history.
function releaseDrawer(drawer, r, close) {
  const d = L.releaseDetail(r, state.history);
  const scroll = drawer.scrollTop;
  const button = (a, w, iconName) =>
    h(
      "button",
      { type: "button", class: "btn", disabled: !a.enabled, title: a.enabled ? "" : a.reason, onclick: () => askAction(a.action, w) },
      iconName && icon(iconName),
      a.label,
    );

  const way = (x) =>
    h(
      "div",
      { class: "way" + (x.on ? " on" : "") + (x.recommended ? " recommended" : "") },
      h(
        "div",
        { class: "way-head" },
        h("span", { class: "name" }, x.title),
        x.recommended && h("span", { class: "badge" }, "Recommended"),
        x.state && h("span", { class: "mark" }, x.state),
      ),
      h("p", {}, x.text),
      ...x.caveats.map((c) => h("p", { class: "caveat" }, c)),
      !x.on && !x.enabled && x.reason && h("p", { class: "why" }, x.reason),
      x.unpin && !x.on && x.enabled && h("p", { class: "hint" }, x.unpin.offer),
      x.unpin && x.on && h("p", { class: "caveat" }, x.unpin.still),
      (x.action || x.more) &&
        h(
          "div",
          { class: "actions" },
          x.action && x.action.action === "automate" && x.unpin
            ? h("button", { type: "button", class: "btn", onclick: () => askChartWay(x) }, icon("auto"), x.action.label)
            : x.action && button(x.action, x.w, x.action.action === "automate" && "auto"),
          x.more &&
            h("button", { type: "button", class: "btn", disabled: !x.more.enabled, title: x.more.enabled ? "" : x.more.reason, onclick: () => askUnpin(x) }, x.more.label),
        ),
    );

  const member = (m) => {
    const v = m.view;
    const w = m.w;
    // A line that comes with the chart and was never tracked has nothing
    // to offer of its own (UI-23).
    const quiet = v.containers.every((c) => c.led) && !w.tracked;
    const src = v.source;
    return [
      h("h3", {}, `${m.what} ${m.name}`),
      src
        ? h(
            "p",
            { class: "source" },
            h("span", { class: "mono" }, src.repository),
            ` · branch ${src.branch}`,
            src.helmRelease ? " · in the values of the HelmRelease" : ` · Kustomization ${src.kustomization}`,
            ` · ${L.syncWord(w)}`,
          )
        : h("p", { class: "source" }, v.block),
      !quiet && src && h("div", { class: "actions" }, button(v.actions.lock, w, "lock"), button(v.actions.policy, w), button(v.actions.track, w)),
      changeBox(w),
      v.lock && h("div", { class: "note-box lock" }, icon("lock"), v.lock),
      src && L.pushBlock(w) && h("div", { class: "note-box" }, h("span", {}, v.block, setupLink(w))),
      noticeList(w),
      trailBox(w),
      ...v.containers.map((c) => containerCard(w, c)),
    ];
  };

  fill(drawer,
    h("div", { class: "drawer-head" }, h("h2", {}, d.id.prefix, h("strong", {}, d.id.name)), close),
    h("p", { class: "source" }, "A HelmRelease is upgraded one way: by its chart's version, or by an image tag in its values."),
    h("h3", {}, "How it is upgraded"),
    ...d.ways.map(way),
    ...d.members.flatMap(member),
    h("h3", {}, "History"),
    drawerHistory(d.history),
  );
  drawer.scrollTop = scroll;
}

// setupLink is the way to Setup from a workload whose repository cannot be
// pushed to (UI-28). Nothing for any other workload.
function setupLink(w) {
  return L.pushBlock(w) ? [" ", h("a", { href: L.routeTo("setup") }, "Open Setup")] : "";
}

// serverNow is the server's time when it last answered: the times of a
// change are its own, and are measured against its clock.
function serverNow() {
  return state.generatedAt ? Date.parse(state.generatedAt) : Date.now();
}

// changeBox says in one line that a change is on its way, and what it is
// waiting for (UI-5, UI-26).
function changeBox(w) {
  const line = L.changeLabel(w, serverNow());
  return line && h("div", { class: "note-box pending" }, icon("clock"), line);
}

// trailBox shows how the workload's last change went: each step and how
// long it took, with its parts (UI-26).
function trailBox(w) {
  const v = L.trailView(w.trail, serverNow(), L.failure(w));
  if (!v) return "";
  const time = (x) => h("span", { class: "took" }, x.took);
  return h(
    "div",
    { class: "trail " + v.state },
    h("h3", {}, "Last change"),
    h("p", { class: "source" }, v.title, " · ", v.total),
    h(
      "ol",
      { class: "steps" },
      ...v.steps.map((s) =>
        h(
          "li",
          { class: s.open ? "open" : "" },
          h("div", { class: "went" }, h("span", { class: "what", title: s.of }, s.label, s.sha && h("span", { class: "mono" }, " " + s.sha)), time(s)),
          s.note && h("div", { class: "why" }, s.note),
          s.parts.length > 0 &&
            h("ul", { class: "parts" }, ...s.parts.map((p) => h("li", { class: p.open ? "open" : "", title: p.title }, h("span", {}, p.label), time(p), p.note && h("div", { class: "why" }, p.note)))),
        ),
      ),
    ),
  );
}

function noticeList(w) {
  const notes = L.notices(w);
  if (!notes.length) return "";
  return h(
    "ul",
    { class: "notices" },
    ...notes.map((n) => h("li", { class: n.level }, n.text, n.link && " ", n.link && h("a", { href: n.link, target: "_blank", rel: "noopener" }, "Flux's guide"))),
  );
}

// fluxNoteList is what the Flux row says about how Flux is upgraded here
// (UI-20). Manifests it suggests are shown to copy; flux-retro adds no files.
function fluxNoteList(w) {
  const notes = L.fluxNotes(w, state.workloads);
  if (!notes.length) return "";
  return h(
    "ul",
    { class: "notices" },
    ...notes.map((n) =>
      h(
        "li",
        { class: n.level },
        n.text,
        n.link && " ",
        n.link && h("a", { href: n.link, target: "_blank", rel: "noopener" }, "The Flux Operator's install guide"),
        n.code && codeBlock(n.code, "yaml"),
      ),
    ),
  );
}

function containerCard(w, c) {
  const raw = w.containers.find((x) => x.name === c.name);
  const draftKey = `${L.workloadKey(w)}/${c.name}`;
  const other = h("input", {
    type: "text",
    placeholder: "another tag",
    "aria-label": `Another tag for ${c.name}`,
    autocomplete: "off",
    spellcheck: "false",
    value: state.drafts[draftKey] || "",
    oninput: (e) => {
      state.drafts[draftKey] = e.target.value;
    },
    onkeydown: (e) => {
      if (e.key === "Enter") releaseOther();
    },
  });
  const releaseOther = () => {
    const tag = other.value.trim();
    if (!L.validTag(tag)) {
      toast("That is not a valid image tag.", "error");
      other.focus();
      return;
    }
    askRelease(w, raw, tag);
  };
  const releaseButton = (onclick, title) =>
    h("button", { type: "button", class: "btn", disabled: !c.update.enabled, title: c.update.enabled ? title : c.update.reason, onclick }, "Release");

  // A row that follows a range says so once, above (UI-19): it is neither
  // "not tracked" nor in need of the reason again here.
  const meta = w.follows
    ? `Flux follows ${w.follows}`
    : c.led
      ? [c.policy && `Policy ${c.policy}`, c.shared, c.led].filter(Boolean).join(" · ")
    : [c.policy && `Policy ${c.policy}`, c.shared, c.lastScan && `scanned ${L.ago(c.lastScan)}`, !c.policy && !w.tracked && "Not tracked: Flux is not scanning this image"]
        .filter(Boolean)
        .join(" · ");

  return h(
    "div",
    { class: "container" },
    h(
      "div",
      { class: "container-head" },
      h("span", { class: "name" }, c.name),
      c.init && h("span", { class: "init" }, "init"),
      h("div", { class: "img mono" }, c.image),
      meta && h("div", { class: "meta" }, meta),
      !w.follows && !c.led && !c.update.enabled && c.update.reason && h("div", { class: "meta" }, c.update.reason),
    ),
    h(
      "ul",
      { class: "releases" },
      ...c.releases.map((r) =>
        h(
          "li",
          {},
          h(
            "span",
            { class: "what" },
            tagChip(r.tag, r.running ? c.tagState : r.latest ? "latest" : "plain"),
            r.running && h("span", { class: "mark" }, "running"),
            r.latest && h("span", { class: "mark" }, "latest"),
          ),
          r.beyond && h("span", { class: "mark", title: "The Flux Operator that runs would refuse this version. Upgrade the operator first." }, "needs a newer operator"),
          !r.running && !r.beyond && !c.led && releaseButton(() => askRelease(w, raw, r.tag), `Release ${r.tag}`),
        ),
      ),
      !c.tag && !c.releases.length && h("li", {}, h("span", { class: "notag" }, "No tag specified")),
      c.update.enabled && h("li", {}, other, releaseButton(releaseOther, "Release the tag typed here")),
    ),
  );
}

function timelineItem(r) {
  return h(
    "li",
    {},
    r.applied ? icon("check", { label: "Applied", cls: "dot" }) : icon("clock", { label: "Waiting for Flux", cls: "dot waiting" }),
    h(
      "div",
      {},
      h("div", {}, r.what, r.reason && `: ${r.reason}`),
      ...r.changes.map(changeLine),
      h("div", { class: "when", title: new Date(r.at).toLocaleString() }, [r.who, r.when, r.sha].filter(Boolean).join(" · ")),
    ),
  );
}

function drawerHistory(entries) {
  if (!state.historyLoaded) return h("p", { class: "muted" }, "Loading…");
  if (!entries.length) return h("p", { class: "muted" }, L.historyEmpty(state.historyUnavailable, "No changes to this workload in the recent Git history."));
  return h("ul", { class: "timeline" }, ...L.historyRows(entries.slice(0, 12)).map(timelineItem));
}

function changeLine(c) {
  return h(
    "div",
    { class: "change" },
    c.label && h("span", { class: "label" }, c.label),
    c.old ? h("span", { class: "tag plain" }, c.old) : h("span", { class: "note" }, "none"),
    h("span", { class: "arrow" }, "→"),
    h("span", { class: "tag latest" }, c.new),
  );
}

// ---- History (UI-11) ----

function renderHistory() {
  const head = h(
    "div",
    { class: "page-head" },
    h("h1", {}, "History"),
    h("span", { class: "lede" }, "Every change made here or by Flux's automation, read from the Git log."),
  );
  const errors = state.historyErrors.map((e) =>
    h("div", { class: "banner" }, e.repository ? `Cannot read ${L.repoLabel(e.repository)} (branch ${e.branch}): ${e.message}` : e.message),
  );
  if (!state.historyLoaded) {
    fill($("history"), head, h("p", { class: "empty" }, "Loading history…"));
    return;
  }
  const rows = L.historyRows(state.history);
  if (!rows.length) {
    fill($("history"), head, ...errors, h("p", { class: "empty" }, L.historyEmpty(state.historyUnavailable, "No changes yet. Automate a workload or release an update, and it shows up here.")));
    return;
  }
  fill($("history"),
    head,
    ...errors,
    h(
      "div",
      { class: "card" },
      h(
        "table",
        { class: "history" },
        h("colgroup", {}, ...["h-when", "h-who", "h-what", "h-changes", "h-sha", "h-state"].map((c) => h("col", { class: c }))),
        h("thead", {}, h("tr", {}, ...["When", "Who", "What", "Changes", "Commit", "Flux"].map((t) => h("th", {}, t)))),
        h(
          "tbody",
          {},
          ...rows.map((r) =>
            h(
              "tr",
              {},
              h("td", { title: new Date(r.at).toLocaleString() }, r.when),
              h("td", {}, r.who),
              h("td", {}, h("div", {}, r.what, r.reason && `: ${r.reason}`), ...r.workloads.map((w) => h("div", { class: "sub" }, w))),
              h("td", {}, ...r.changes.map(changeLine)),
              h("td", { title: `${r.commit}\n${r.where}` }, h("span", { class: "mono" }, r.sha)),
              h(
                "td",
                {},
                h("span", { class: "state " + (r.applied ? "applied" : "waiting") }, icon(r.applied ? "check" : "clock"), r.state),
              ),
            ),
          ),
        ),
      ),
    ),
  );
}

// ---- Setup (UI-12) ----

function renderSetup(sv) {
  const root = $("setup");
  if (!sv.total) {
    fill(root, h("p", { class: "empty" }, "Checking the cluster…"));
    return;
  }
  fill(root,
    h(
      "div",
      { class: "page-head" },
      h("h1", {}, sv.ready ? "Image automation is set up" : "Set up image automation"),
      h("span", { class: "lede" }, `${sv.done} of ${sv.total} steps done`),
    ),
    sv.ready &&
      h(
        "div",
        { class: "allset" },
        icon("check"),
        h("div", {}, h("strong", {}, "Everything is in place."), " Pick a workload on the Deploy page and automate it, or release an update by hand."),
        h("a", { class: "primary", href: L.routeTo("deploy") }, "Go to Deploy"),
      ),
    h(
      "ol",
      { class: "stepbar", "aria-label": "Progress" },
      ...sv.steps.map((s) =>
        h("li", { class: s.state === "done" ? "done" : s.current ? "current" : "", "aria-current": s.current ? "step" : null }, s.state === "done" && icon("check"), s.title),
      ),
    ),
    ...sv.steps.map(stepCard),
  );
}

function stepCard(s) {
  const open = s.state !== "blocked";
  return h(
    "section",
    { class: `step ${s.state}` + (s.current ? " current" : "") },
    h("div", { class: "num" }, s.state === "done" ? icon("check", { label: "Done" }) : s.number),
    h(
      "div",
      { class: "body" },
      h("h2", {}, s.title),
      h("p", {}, s.detail),
      open && (s.sources || []).length > 0 && h("ul", { class: "sources" }, ...s.sources.map((src) => sourceCheck(s, src))),
      open && fixes(s.id, s.fixes || []),
      open && s.waiting && s.state !== "done" && h("div", { class: "waiting-line" }, h("span", { class: "pulse" }), s.waiting),
    ),
  );
}


function sourceCheck(step, src) {
  return h(
    "li",
    {},
    h(
      "div",
      { class: "row" },
      h("span", { class: "pill " + src.state }, L.SOURCE_STATES[src.state] || src.state),
      h("span", { class: "mono" }, L.repoLabel(src.url)),
      h("span", { class: "muted" }, `branch ${src.branch}`),
    ),
    h("div", { class: "how" }, L.pushesWith(src)),
    src.message && src.state !== "ok" && h("div", { class: "msg" }, src.message),
    fixes(`${step.id}:${src.gitRepository}`, src.fixes || []),
  );
}

// fixes shows the ways out of a step. Several ways are tabs, like the
// "Standard | Helm" choice of an install command.
function fixes(id, list) {
  if (!list.length) return "";
  if (list.length === 1) return h("div", { class: "fix alone" }, ...fixBody(list[0]));
  const picked = list.find((f) => f.label === state.fixTab[id]) || list[0];
  return h(
    "div",
    {},
    h(
      "div",
      { class: "tabs", role: "tablist" },
      ...list.map((f) =>
        h(
          "button",
          {
            type: "button",
            role: "tab",
            "aria-selected": String(f === picked),
            onclick: () => {
              state.fixTab[id] = f.label;
              render();
            },
          },
          f.label,
        ),
      ),
    ),
    h("div", { class: "fix", role: "tabpanel" }, ...fixBody(picked)),
  );
}

function fixBody(f) {
  return [f.intro && h("p", {}, f.intro), f.text && codeBlock(f.text, f.kind), f.outro && h("p", {}, f.outro)];
}

function codeBlock(text, kind) {
  const pre = h("pre", { tabindex: "0" }, text);
  const label = h("span", {}, "Copy");
  const button = h(
    "button",
    {
      type: "button",
      class: "copy",
      title: kind === "key" ? "Copy the public key" : kind === "yaml" ? "Copy the manifest" : "Copy the command",
      onclick: async () => {
        try {
          await navigator.clipboard.writeText(text);
          label.textContent = "Copied";
        } catch {
          // No clipboard access: select the text so it can be copied by hand.
          const range = document.createRange();
          range.selectNodeContents(pre);
          const sel = getSelection();
          sel.removeAllRanges();
          sel.addRange(range);
          label.textContent = "Selected";
        }
        setTimeout(() => {
          label.textContent = "Copy";
        }, 2000);
      },
    },
    icon("copy"),
    label,
  );
  return h("div", { class: "code" }, pre, button);
}

// ---- the dialog: say what will happen, show the plan, then commit ----
//
// Every write goes through two looks (UI-2, UI-9): what the action means and
// where it commits, then the dry run's plan — the exact lines Git will get.
// Nothing is committed before the second confirmation.

const dlg = { spec: null, stage: "", req: null, read: null, token: 0, busy: false };

function ask(spec) {
  dlg.spec = spec;
  dlg.req = null;
  dlg.busy = false;
  $("dialog-title").textContent = spec.title;
  if (spec.form) stageForm();
  else {
    dlg.req = spec.request();
    stagePlan();
  }
  if (!$("dialog").open) $("dialog").showModal();
}

function dialogError(err) {
  const box = $("dialog-error");
  if (!err) {
    box.hidden = true;
    fill(box);
    return;
  }
  const reasons = (err.reasons || []).filter((r) => r.message && r.message !== err.message);
  fill(box,
    typeof err === "string" ? err : err.message,
    reasons.length > 0 &&
      h("ul", {}, ...reasons.map((r) => h("li", {}, [r.workload, r.container].filter(Boolean).join(" "), r.workload || r.container ? ": " : "", r.message))),
  );
  box.hidden = false;
}

function dialogLines() {
  const { lines, extra } = dlg.spec;
  return [...lines.map((line, i) => h("p", { class: i === 0 ? "where" : "" }, line)), extra ? extra() : ""];
}

function stageForm() {
  dlg.stage = "form";
  dlg.token++;
  dialogError(null);
  const body = $("dialog-body");
  fill(body, ...dialogLines());
  dlg.read = dlg.spec.form(body);
  $("dialog-plan").hidden = true;
  $("dialog-back").hidden = true;
  $("dialog-cancel").textContent = "Cancel";
  const confirm = $("dialog-confirm");
  confirm.hidden = false;
  confirm.disabled = false;
  confirm.textContent = "Review the change";
  const first = body.querySelector("input");
  if (first) setTimeout(() => first.focus(), 0);
}

async function stagePlan() {
  dlg.stage = "plan";
  const token = ++dlg.token;
  dialogError(null);
  fill($("dialog-body"), ...dialogLines());
  const plan = $("dialog-plan");
  plan.hidden = false;
  fill(plan, h("p", { class: "muted" }, "Working out what the commit would change…"));
  $("dialog-back").hidden = !dlg.spec.form;
  $("dialog-cancel").textContent = "Cancel";
  const confirm = $("dialog-confirm");
  confirm.hidden = false;
  confirm.disabled = true;
  confirm.textContent = dlg.spec.confirm;

  let view;
  try {
    view = L.planView(await send(L.dryRun(dlg.req)));
  } catch (err) {
    if (token !== dlg.token) return;
    plan.hidden = true;
    confirm.hidden = true;
    dialogError(err);
    return;
  }
  if (token !== dlg.token) return;
  if (!view.changed) {
    fill(plan, h("div", { class: "nothing" }, "Git already says this. There is nothing to commit."));
    confirm.hidden = true;
    $("dialog-cancel").textContent = "Close";
    return;
  }
  fill(plan, ...view.plans.filter((p) => p.changed).map(planBlock));
  confirm.disabled = false;
  confirm.focus();
}

function planBlock(p) {
  return h(
    "div",
    {},
    h("h3", {}, `Commit to ${p.where}`),
    h(
      "div",
      { class: "rollout" },
      h("div", { class: "rollout-title" }, "What will roll out"),
      ...p.rollout.map((r) =>
        h(
          "div",
          { class: "rollout-line" + (r.warn ? " warn" : "") },
          r.who && h("span", { class: "who" }, r.who),
          r.change && h("span", { class: "change" }, r.change),
          h("span", { class: "note" }, r.note),
        ),
      ),
    ),
    ...p.notes.map((n) => h("div", { class: "plan-note" }, n)),
    h("div", { class: "subject" }, p.subject, p.author && h("span", { class: "muted" }, ` — ${p.author}`)),
    ...p.files.map((f) =>
      h(
        "div",
        { class: "file" },
        h("div", { class: "path" }, f.path),
        h(
          "div",
          { class: "diff" },
          ...f.lines.map((l) => h("div", { class: "line " + l.cls }, h("span", { class: "no" }, l.line), h("span", { class: "op" }, l.op), h("span", {}, l.text))),
        ),
      ),
    ),
  );
}

async function submitDialog(e) {
  e.preventDefault();
  if (dlg.busy || !dlg.spec) return;
  if (dlg.stage === "form") {
    const got = dlg.read();
    if (got.error) {
      dialogError(got.error);
      return;
    }
    dlg.req = got.req;
    stagePlan();
    return;
  }
  const confirm = $("dialog-confirm");
  dlg.busy = true;
  confirm.disabled = true;
  confirm.textContent = "Committing…";
  try {
    const res = await send(dlg.req);
    $("dialog").close();
    toast(res.changed === false ? "Nothing to commit: Git already says so." : `Committed ${L.shortSHA(res.commit)}. Waiting for Flux to apply it.`);
    state.selected.clear();
    refresh();
  } catch (err) {
    confirm.disabled = false;
    confirm.textContent = dlg.spec.confirm;
    dialogError(err);
  } finally {
    dlg.busy = false;
  }
}

function field(label, input, hint) {
  return h("div", { class: "field" }, h("label", { for: input.id }, label), input, hint && h("div", { class: "hint" }, hint));
}

// askAutomateRelease is the one question "Automate" asks about a
// HelmRelease (UI-22): by its chart, which is recommended, or by an image
// tag. The answer leads to the review of that one change.
function askAutomateRelease(r) {
  const choice = L.releaseChoice(r, state.me);
  ask({
    title: choice.title,
    lines: choice.lines,
    confirm: choice.confirm,
    form: (body) => {
      const inputs = choice.ways.map((x) => {
        const input = h("input", { type: "radio", name: "f-way", id: "f-way-" + x.way, value: x.way, disabled: !x.enabled });
        input.checked = x.way === choice.chosen;
        return input;
      });
      const boxes = choice.ways.map((x) => x.unpin && unpinBox(x.unpin, "f-unpin-" + x.way));
      body.append(
        h(
          "div",
          { class: "ways" },
          ...choice.ways.map((x, i) =>
            h(
              "div",
              { class: "way" + (x.enabled ? "" : " off") + (x.recommended ? " recommended" : "") },
              inputs[i],
              h(
                "div",
                {},
                h(
                  "label",
                  { for: inputs[i].id },
                  h("div", { class: "way-head" }, h("span", { class: "name" }, x.title), x.recommended && h("span", { class: "badge" }, "Recommended"), x.on && h("span", { class: "mark" }, "on")),
                  h("p", {}, x.text),
                ),
                x.enabled && boxes[i] && boxes[i].el,
                ...x.caveats.map((c) => h("p", { class: "caveat" }, c)),
                !x.enabled && x.reason && h("p", { class: "why" }, x.reason),
              ),
            ),
          ),
        ),
      );
      return () => {
        const at = choice.ways.findIndex((x, i) => inputs[i].checked && x.enabled);
        if (at < 0) return { error: "Neither way can be chosen for this release." };
        return { req: L.automationRequest(choice.ways[at].w, true, undefined, { unpin: !!boxes[at] && boxes[at].input.checked }) };
      };
    },
  });
}

// unpinBox is the offer, taken to begin with, to take an image's tag out of
// a release's values when its chart is chosen (UI-24).
function unpinBox(unpin, id) {
  const input = h("input", { type: "checkbox", id });
  input.checked = true;
  const kept = h("p", { class: "caveat" }, unpin.kept);
  kept.hidden = true;
  input.addEventListener("change", () => (kept.hidden = input.checked));
  return {
    input,
    el: h("div", { class: "unpin" }, h("label", { for: id }, input, h("span", {}, unpin.label)), h("p", { class: "hint" }, [unpin.also, unpin.unknown].filter(Boolean).join(" ")), kept),
  };
}

// askChartWay asks the same of a chart chosen in the detail (UI-24).
function askChartWay(x) {
  const text = L.confirmation("automate", x.w, state.me, { pair: L.oneWayNote(x.w, state.workloads) });
  ask({
    ...text,
    form: (body) => {
      const box = unpinBox(x.unpin, "f-unpin");
      body.append(box.el);
      return () => ({ req: L.automationRequest(x.w, true, undefined, { unpin: box.input.checked }) });
    },
  });
}

// askUnpin takes a tag left in the values out, under a chart that is
// automated already (UI-24).
function askUnpin(x) {
  ask({ ...L.confirmation("unpin", x.w, state.me, { unpin: x.unpin }), request: () => L.automationRequest(x.w, true, undefined, { unpin: true }) });
}

function askAction(action, w) {
  const text = L.confirmation(action, w, state.me, { pair: L.pairNote(w, state.workloads) || L.oneWayNote(w, state.workloads) });
  switch (action) {
    case "automate":
      return ask({ ...text, request: () => L.automationRequest(w, true) });
    case "deautomate":
    case "track":
      return ask({ ...text, request: () => L.automationRequest(w, false) });
    case "untrack":
      return ask({ ...text, request: () => L.untrackRequest(w) });
    case "unlock":
      return ask({ ...text, request: () => L.lockRequest(w, false) });
    case "lock":
      return ask({
        ...text,
        form: (body) => {
          const input = h("input", { id: "f-reason", type: "text", maxlength: L.MAX_LOCK_MESSAGE, autocomplete: "off", placeholder: "for example: holding 1.4 until the migration is done" });
          body.append(field("Why? (optional)", input, "Shown to everyone who looks at this workload, and recorded in the commit."));
          return () => (L.validLockMessage(input.value) ? { req: L.lockRequest(w, true, input.value) } : { error: `Keep the reason on one line, ${L.MAX_LOCK_MESSAGE} characters at most.` });
        },
      });
    case "policy":
      return ask({
        ...text,
        form: (body) => {
          const current = L.currentPolicy(w);
          const input = h("input", { id: "f-policy", type: "text", value: current, autocomplete: "off", spellcheck: "false" });
          const pick = (p) => h("button", { type: "button", class: "btn", onclick: () => ((input.value = p), input.focus()) }, p);
          body.append(
            field("Policy", input, "Which tags count as newer: semver:<range>, glob:<pattern>, regexp:<pattern>, numerical or alphabetical."),
            h("div", { class: "choices" }, ...["semver:*", "semver:^1.0.0", "semver:~1.4", "glob:main-*", "numerical"].map(pick)),
          );
          return () => {
            const req = L.automationRequest(w, !!w.automated, input.value);
            if (!input.value.trim()) return { error: "Type a policy." };
            if (!req.body.policy) return { error: `${current} is already the policy.` };
            return { req };
          };
        },
      });
  }
  throw new Error("unknown action " + action);
}

function tagChange(c, tag) {
  return h(
    "div",
    { class: "change" },
    h("span", { class: "label" }, c.name),
    c.tag ? h("span", { class: "tag plain" }, c.tag) : h("span", { class: "note" }, "no tag"),
    h("span", { class: "arrow" }, "→"),
    h("span", { class: "tag latest" }, tag),
  );
}

// askRelease releases one known tag: straight to the plan.
function askRelease(w, c, tag) {
  ask({
    ...L.confirmation("update", w, state.me, { container: c.name }),
    extra: () => tagChange(c, tag),
    request: () => L.updateRequest(w, c.name, tag),
  });
}

// askTag asks which tag to release first.
function askTag(w, c) {
  ask({
    ...L.confirmation("update", w, state.me, { container: c.name }),
    form: (body) => {
      const input = h("input", { id: "f-tag", type: "text", autocomplete: "off", spellcheck: "false", placeholder: c.tag || "tag" });
      const choices = L.tagChoices(c, w);
      body.append(field(`Tag for ${L.imageShort(c.image)}`, input, c.tag ? `Running now: ${c.tag}` : "No tag is set in Git yet."));
      // Element.append prints a bare `false`, unlike h() and fill().
      if (choices.length > 0) {
        body.append(
          h("div", { class: "choices" }, ...choices.map((t) => h("button", { type: "button", class: "btn", onclick: () => ((input.value = t), input.focus()) }, t))),
        );
      }
      return () => {
        const tag = input.value.trim();
        if (!L.validTag(tag)) return { error: "That is not a valid image tag." };
        if (tag === c.tag) return { error: `${tag} is the tag already running.` };
        return { req: L.updateRequest(w, c.name, tag) };
      };
    },
  });
}

// askReleaseAll releases every available update, or the selected ones, in
// one commit per repository (UI-10).
function askReleaseAll() {
  // What is hidden by the search or the filter is left alone.
  const shown = L.flatten(L.filterWorkloads(state.rows, state.filter));
  const items = L.releaseCandidates(shown, state.selected);
  if (!items.length) return;
  const spec = L.releaseConfirmation(items, state.me, L.releaseLeftOut(shown, state.selected));
  ask({
    ...spec,
    extra: () => [
      h(
        "ul",
        { class: "updates" },
        ...items.map(({ w, c, tag }) => h("li", {}, h("span", {}, L.workloadId(w).text), tagChange(c, tag))),
      ),
      leftOutBox(spec.leftOut),
    ],
    request: () => L.releaseRequest(items),
  });
}

// askTrackAll tracks every row nobody tracks, or the selected ones, in one
// commit per repository (UI-27). It only starts the scanning.
function askTrackAll() {
  // What is hidden by the search or the filter is left alone.
  const found = L.trackCandidates(L.filterWorkloads(state.rows, state.filter), state.selected);
  if (!found.items.length) return;
  const spec = L.trackConfirmation(found, state.me);
  ask({
    ...spec,
    extra: () => [
      h(
        "ul",
        { class: "updates" },
        ...found.items.map(({ row, way }) => h("li", {}, h("span", {}, L.workloadId(row).text), way && h("span", { class: "muted" }, way))),
      ),
      leftOutBox(spec.leftOut),
    ],
    request: () => L.trackRequest(found.items),
  });
}

// leftOutBox says what a bulk action leaves out (UI-27, UI-28): how many,
// counted by reason, and behind that each one with its reason.
function leftOutBox(left) {
  if (!left) return "";
  return h(
    "details",
    { class: "left-out" },
    h("summary", {}, `${left.title}: `, left.reasons.map((r) => `${r.count} ${r.label}`).join(", ")),
    h("ul", {}, ...left.each.map((e) => h("li", {}, h("span", { class: "mono" }, e.id), " ", e.text))),
  );
}

// ---- wiring ----

$("dialog-form").addEventListener("submit", submitDialog);
$("dialog-cancel").addEventListener("click", () => $("dialog").close());
$("dialog-back").addEventListener("click", stageForm);
$("dialog").addEventListener("close", () => {
  dlg.token++;
  dlg.spec = null;
});

$("filter").addEventListener("input", (e) => {
  state.filter.text = e.target.value;
  render();
});
$("kind").append(...L.KINDS.map(([kind, label]) => h("option", { value: kind }, kind === "all" ? "All workloads" : label)));
$("kind").addEventListener("change", (e) => setKind(e.target.value));
$("release-all").addEventListener("click", askReleaseAll);
$("track-all").addEventListener("click", askTrackAll);

addEventListener("hashchange", () => {
  const had = wantsHistory();
  render();
  // History is only fetched for the views that show it.
  if (wantsHistory() && (!had || !state.historyLoaded)) refresh();
});
addEventListener("keydown", (e) => {
  if (e.key === "Escape" && !$("dialog").open && state.route.workload) closeDrawer();
});
document.addEventListener("visibilitychange", () => {
  if (!document.hidden) refresh();
});

$("logout").addEventListener("click", async () => {
  let next = "/";
  try {
    next = L.afterSignOut(await api("POST", "/auth/logout"));
  } finally {
    location.assign(next);
  }
});

async function start() {
  try {
    state.me = await api("GET", "/api/v1/me");
  } catch (err) {
    if (err.status !== 401) banner(err.message);
    return;
  }
  const badge = L.authBadge(state.me);
  const readOnly = L.readOnlyNotice(state.me);
  fill($("user"),
    state.me.name || state.me.username,
    badge ? h("span", { class: "dev", title: badge.title }, badge.label) : "",
    readOnly ? h("span", { class: "dev", title: readOnly.text }, readOnly.label) : "",
  );
  // UI-34: said once in the header and in full under it, on every view.
  $("read-only").textContent = readOnly ? readOnly.text : "";
  $("read-only").hidden = !readOnly;
  $("logout").hidden = !!badge;
  state.route = L.parseRoute(location.hash, null);
  refresh();
}

start();
