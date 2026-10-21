"use strict";

// papi gateway dashboard. No framework and no build step: the server serves
// these files as they are. Live data comes from the /ws feed (status + logs
// every 5 s) with HTTP polling as a fallback; actions go to /api/actions/*.

const $ = (id) => document.getElementById(id);

const ICONS = {
  server: '<rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/>',
  shield: '<path d="M12 3 20 6v6c0 4.5-3.2 8-8 9-4.8-1-8-4.5-8-9V6l8-3Z"/>',
  lock: '<rect x="4" y="10" width="16" height="11" rx="2"/><path d="M8 10V7a4 4 0 0 1 8 0v3"/>',
  bolt: '<path d="M13 2 4 14h7l-1 8 9-12h-7l1-8Z"/>',
  globe: '<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18"/>',
  chevron: '<path d="m9 6 6 6-6 6"/>',
};

const MODES = {
  vless: { group: "personal", title: "VLESS", icon: "server" },
  ikev2: { group: "surfshark", title: "IKEv2", icon: "shield" },
  "openvpn-tcp": { group: "surfshark", title: "OpenVPN TCP", icon: "lock" },
  wireguard: { group: "surfshark", title: "WireGuard", icon: "bolt" },
  direct: { group: "none", title: "Direct", icon: "globe" },
};

const VERDICTS = {
  WORKS: ["ok", "Works"],
  BLOCKED_DATA: ["warn", "Data blocked"],
  IKE_FAILED: ["bad", "Handshake failed"],
  NO_ANSWER: ["bad", "No answer"],
  NO_DNS: ["bad", "No DNS"],
};

const state = {
  status: null,
  statusAt: 0,
  previous: null,
  countries: [],
  byHost: new Map(),
  health: null,
  logs: [],
  filter: "all",
  openLogs: new Set(),
  op: null,
  searchSince: 0,
  sheet: null,
  testing: new Set(),
  testAll: false,
};

/* ---------- helpers ---------- */

function h(tag, props = {}, ...children) {
  const node = document.createElement(tag);
  for (const [key, value] of Object.entries(props)) {
    if (value === undefined || value === null || value === false) continue;
    if (key === "class") node.className = value;
    else if (key === "html") node.innerHTML = value;
    else if (key.startsWith("on")) node.addEventListener(key.slice(2), value);
    else node.setAttribute(key, value === true ? "" : value);
  }
  for (const child of children.flat()) {
    if (child === null || child === undefined || child === false) continue;
    node.append(child instanceof Node ? child : document.createTextNode(String(child)));
  }
  return node;
}

function icon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("aria-hidden", "true");
  svg.innerHTML = ICONS[name];
  return svg;
}

function text(id, value) {
  const node = $(id);
  if (node.textContent !== value) node.textContent = value;
}

function clock(seconds) {
  seconds = Math.max(0, Math.floor(seconds));
  const d = Math.floor(seconds / 86400);
  const hh = Math.floor((seconds % 86400) / 3600);
  const mm = String(Math.floor((seconds % 3600) / 60)).padStart(2, "0");
  const ss = String(seconds % 60).padStart(2, "0");
  if (d) return `${d}d ${hh}h ${mm}m`;
  return hh ? `${hh}:${mm}:${ss}` : `${Number(mm)}:${ss}`;
}

function ago(epochSeconds) {
  if (!epochSeconds) return "";
  const s = Math.max(0, Date.now() / 1000 - epochSeconds);
  if (s < 60) return "just now";
  if (s < 3600) return `${Math.round(s / 60)} min ago`;
  if (s < 86400) return `${Math.round(s / 3600)} h ago`;
  const days = Math.round(s / 86400);
  return days === 1 ? "yesterday" : `${days} days ago`;
}

function bytes(n) {
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1000 && i < units.length - 1) { n /= 1000; i += 1; }
  return `${n >= 100 || i === 0 ? Math.round(n) : n.toFixed(1)} ${units[i]}`;
}

function bits(perSecond) {
  const mbps = (perSecond * 8) / 1e6;
  if (mbps < 0.1) return `${Math.round(perSecond * 8 / 1000)} kb/s`;
  return `${mbps < 10 ? mbps.toFixed(1) : Math.round(mbps)} Mb/s`;
}

function place(host) {
  const c = state.byHost.get(host);
  return c ? `${c.location}, ${c.country}` : host ? host.replace(".prod.surfshark.com", "") : "";
}

function toast(message, tone = "") {
  const node = h("div", { class: `toast ${tone}`, role: "status" }, message);
  $("toasts").append(node);
  setTimeout(() => node.remove(), tone === "error" ? 9000 : 5000);
}

async function api(path, { method = "GET", body, timeout = 30000 } = {}) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeout);
  try {
    const response = await fetch(path, {
      method,
      headers: body ? { "content-type": "application/json" } : undefined,
      body: body ? JSON.stringify(body) : undefined,
      signal: controller.signal,
      cache: "no-store",
    });
    if (response.status === 401) { location.reload(); throw new Error("Sign in again"); }
    const raw = await response.text();
    if (!response.ok) throw new Error(raw || `Request failed (${response.status})`);
    return raw ? JSON.parse(raw) : {};
  } catch (error) {
    if (error.name === "AbortError") throw new Error("The gateway took too long to answer. Check the activity log.");
    throw error;
  } finally {
    clearTimeout(timer);
  }
}

/* ---------- connection state ---------- */

function describe(s) {
  if (!s) return { tone: "", title: "Loading…", route: "Reading gateway status" };
  const mode = MODES[s.mode] || { title: s.mode };
  const via = s.mode === "vless" ? `${mode.title} · ${s.location || "personal server"}`
    : s.mode === "direct" ? "" : `${mode.title} · ${place(s.server) || s.location}`;
  const temporaryDirect = s.mode !== "direct" && s.activeMode === "direct";

  switch (s.state) {
    case "connected":
      if (temporaryDirect) {
        return { tone: "warn", title: "Temporarily direct",
          route: `${mode.title} isn't working, so the household uses the ISP for now` };
      }
      if (s.mode === "direct") return { tone: "info", title: "Direct", route: "VPN is off · traffic uses the ISP" };
      return { tone: "ok", title: "Protected", route: `via ${via}` };
    case "starting":
    case "connecting":
      return { tone: "info", pulse: true, title: "Connecting…", route: via ? `to ${via}` : "" };
    case "degraded":
      return { tone: "warn", pulse: true, title: "Unstable", route: "Health checks are failing; the gateway reconnects if it continues" };
    case "reconnect-failed":
      return { tone: "danger", pulse: true, title: "Reconnecting", route: `Couldn't connect ${via ? `to ${via}` : ""}; retrying` };
    case "waiting-ethernet":
      return { tone: "danger", title: "Ethernet is down", route: "The Pi has no address on its LAN port" };
    case "stopping":
    case "stopped":
    case "blocked":
      return { tone: "danger", title: "Gateway stopped", route: "The VPN supervisor isn't running" };
    default:
      return { tone: "", title: "Unknown", route: s.state || "" };
  }
}

function renderHero() {
  const s = state.status;
  const d = describe(s);
  const dot = $("state-dot");
  dot.dataset.tone = d.tone;
  dot.dataset.pulse = d.pulse ? "true" : "false";
  text("state-title", d.title);
  text("state-route", d.route);

  const fallback = s && s.fallbackMessage;
  $("fallback").hidden = !fallback;
  if (fallback) text("fallback-text", fallback);

  const searching = state.health && state.health.searching;
  const progress = state.op || searching;
  $("progress").hidden = !progress;
  if (state.op) {
    text("progress-title", state.op.title);
    text("progress-detail", state.op.detail);
  } else if (searching) {
    const hosts = state.health.searchHosts || [];
    const current = state.health.searchCurrent;
    const index = current ? hosts.indexOf(current) + 1 : 0;
    text("progress-title", "Looking for a working Surfshark server");
    text("progress-detail", current
      ? `Testing ${place(current)}${index ? ` (${index} of ${hosts.length})` : ""} in isolation`
      : "Preparing isolated tests");
  }

  if (!s) return;
  text("fact-public", s.publicIp || "—");
  text("fact-tunnel", s.vpnIp || "—");
  text("fact-latency", s.latencyMs > 0 ? `${s.latencyMs} ms` : "—");
  $("reconnect").disabled = Boolean(state.op);
}

function tick() {
  // "Live" means fresh data, whether it came over the socket or by polling.
  const fresh = state.statusAt && Date.now() - state.statusAt < 20000;
  setLive(Boolean(fresh), fresh ? "Live" : state.statusAt ? "Offline" : "Connecting…");
  const s = state.status;
  if (s) text("fact-since", clock(s.connectedSeconds + (Date.now() - state.statusAt) / 1000));
  const started = state.op ? state.op.started : state.searchSince;
  if (started) text("progress-clock", clock((Date.now() - started) / 1000));
}

/* ---------- routes ---------- */

function routeSubtitle(mode, s) {
  const selected = (s && s.selected) || {};
  if (mode === "vless") return `${selected.vless || "riven"} · your own server`;
  if (mode === "direct") return "ISP only, no VPN";
  const where = place(selected[mode]) || "No location selected";
  if (mode === "wireguard") return `${where} · UDP is often blocked`;
  if (mode === "ikev2" && state.health) {
    const order = state.health.failoverOrder || [];
    const working = order.filter((host) => state.health.results[host]?.verdict === "WORKS").length;
    return `${where} · failover to ${order.length} servers, ${working} worked last test`;
  }
  return where;
}

function renderRoutes() {
  const s = state.status;
  const lists = { personal: $("routes-personal"), surfshark: $("routes-surfshark"), none: $("routes-none") };
  const items = { personal: [], surfshark: [], none: [] };
  for (const [mode, meta] of Object.entries(MODES)) {
    const current = s && s.mode === mode;
    const temporary = s && s.mode !== "direct" && s.activeMode === "direct" && mode === "direct";
    let badge = null;
    if (current && s.mode !== "direct" && s.activeMode === "direct") badge = h("span", { class: "badge temp" }, "Paused");
    else if (current) badge = h("span", { class: "badge active" }, "Active");
    else if (temporary) badge = h("span", { class: "badge temp" }, "In use now");
    items[meta.group].push(h("li", {},
      h("button", {
        class: "route", type: "button", "aria-current": current ? "true" : "false",
        onclick: () => openSwitch(mode),
      },
      h("span", { class: "route-icon" }, icon(meta.icon)),
      h("span", { class: "route-text" }, h("strong", {}, meta.title), h("small", {}, routeSubtitle(mode, s))),
      badge || h("span", { class: "chev" }, icon("chevron")))));
  }
  for (const group of Object.keys(lists)) lists[group].replaceChildren(...items[group]);
}

/* ---------- side cards ---------- */

function meter(id, percent, label, tone = "") {
  const node = $(id);
  node.dataset.tone = tone;
  node.querySelector("b").textContent = label;
  node.querySelector("u").style.width = `${Math.max(0, Math.min(100, percent))}%`;
}

function renderSide() {
  const s = state.status;
  if (!s) return;
  const smart = $("smart-toggle");
  if (smart.getAttribute("aria-busy") !== "true") smart.setAttribute("aria-checked", String(s.smartRouting));
  text("smart-detail", s.smartRouting
    ? `${Number(s.iranPrefixes).toLocaleString("en-US")} Iranian ranges use the ISP${s.iranUpdatedAt ? ` · updated ${ago(Date.parse(s.iranUpdatedAt) / 1000)}` : ""}`
    : "Off · Iranian sites also go through the VPN");

  const tone = (v, warn, danger) => (v >= danger ? "danger" : v >= warn ? "warn" : "");
  meter("m-cpu", s.cpuPercent, `${s.cpuPercent}%`, tone(s.cpuPercent, 70, 90));
  meter("m-mem", s.memoryPercent, `${s.memoryPercent}%`, tone(s.memoryPercent, 75, 90));
  meter("m-disk", s.diskPercent, `${s.diskPercent}%`, tone(s.diskPercent, 80, 92));
  meter("m-temp", (s.temperatureC / 85) * 100, `${Math.round(s.temperatureC)} °C`, tone(s.temperatureC, 70, 80));
  text("sys-uptime", `up ${clock(s.uptimeSeconds)}`);

  text("net-clients", String(s.clients));
  text("net-total", bytes((s.rxBytes + s.txBytes) / 2));
  const p = state.previous;
  if (p && state.statusAt > p.at && s.rxBytes >= p.rx) {
    const seconds = (state.statusAt - p.at) / 1000;
    text("net-rate", bits((s.rxBytes - p.rx + s.txBytes - p.tx) / 2 / seconds));
  }
}

/* ---------- activity ---------- */

function renderLogs() {
  const rows = state.logs
    .filter((line) => state.filter === "all" || line.level === state.filter ||
      (state.filter === "warn" && line.level === "error"))
    .slice(-80)
    .reverse()
    .map((line) => h("li", {
      "data-level": line.level,
      "data-open": state.openLogs.has(line.id) ? "true" : "false",
      title: "Show the full message",
      onclick: (event) => {
        const li = event.currentTarget;
        const open = li.dataset.open !== "true";
        li.dataset.open = String(open);
        if (open) state.openLogs.add(line.id); else state.openLogs.delete(line.id);
      },
    },
    h("time", {}, line.time),
    h("span", { class: "src" }, String(line.source || "").replace(/^rpi-vpn-/, "")),
    h("span", { class: "msg" }, line.message)));
  $("log").replaceChildren(...rows);
  $("log-empty").hidden = rows.length > 0;
}

/* ---------- switch sheet ---------- */

function verdictBadge(host) {
  if (state.testing.has(host)) {
    return h("span", { class: "verdict busy" }, h("span", { class: "spinner sm" }), "Testing…");
  }
  const r = state.health && state.health.results[host];
  if (!r) return h("span", { class: "verdict none" }, "Not tested");
  const [tone, label] = VERDICTS[r.verdict] || ["none", r.verdict];
  return h("span", { class: `verdict ${tone}` }, r.verdict === "WORKS" && r.kbps ? `${label} · ${r.kbps} KB/s` : label);
}

function locationRow(c, withHealth) {
  const selected = state.sheet.host === c.hostname;
  const r = state.health && state.health.results[c.hostname];
  return h("li", { class: "loc", "aria-selected": selected ? "true" : "false" },
    h("button", {
      class: "pick", type: "button", "aria-pressed": selected ? "true" : "false",
      onclick: () => { state.sheet.host = c.hostname; renderPicker(); },
    },
    h("span", { class: "cc" }, c.countryCode),
    h("span", { class: "name" }, `${c.country} `, h("small", {}, c.location)),
    h("span", { class: "meta" },
      withHealth ? verdictBadge(c.hostname) : h("span", {}, `${c.load}% load`),
      withHealth && r ? h("span", { class: "ago" }, ago(r.time)) : null)),
    withHealth
      ? h("button", {
        class: "test", type: "button", "aria-label": `Test ${c.country} ${c.location}`,
        disabled: state.testing.has(c.hostname),
        onclick: () => testServer(c.hostname),
      }, "Test")
      : null);
}

function renderPicker() {
  const sheet = state.sheet;
  if (!sheet || !MODES[sheet.mode] || MODES[sheet.mode].group !== "surfshark") return;
  const query = $("picker-search").value.trim().toLowerCase();
  const compatible = state.countries.filter((c) =>
    sheet.mode === "ikev2" || (sheet.mode === "wireguard" ? c.wireguard : c.openvpn));
  const matches = (c) => !query || `${c.country} ${c.location} ${c.hostname}`.toLowerCase().includes(query);
  const withHealth = sheet.mode === "ikev2";
  const order = withHealth && state.health ? state.health.failoverOrder : [];
  const verifiedSet = new Set(order);

  const verified = order.map((host) => state.byHost.get(host)).filter((c) => c && matches(c));
  $("verified-head").hidden = !withHealth || verified.length === 0;
  $("test-all").textContent = state.testAll ? "Stop" : "Test all";
  $("verified").replaceChildren(...verified.map((c) => locationRow(c, true)));

  const rest = compatible.filter((c) => !verifiedSet.has(c.hostname) && matches(c));
  $("all-head").hidden = rest.length === 0;
  $("locations").replaceChildren(...rest.map((c) => locationRow(c, withHealth)));
  if (!verified.length && !rest.length) {
    $("locations").replaceChildren(h("li", { class: "muted small empty" },
      state.countries.length ? "No location matches your search." : "Loading locations…"));
  }
  $("switch-confirm").textContent = sheet.mode === state.status?.mode ? "Change location" : "Switch";
}

async function openSwitch(mode) {
  if (state.op) { toast("Another change is still running. Wait for it to finish."); return; }
  const s = state.status;
  const meta = MODES[mode];
  const current = s && s.mode === mode;
  const currentName = s ? (MODES[s.mode] || {}).title : "the current route";
  if (current && meta.group !== "surfshark") {
    toast(`${meta.title} is already active. Use Reconnect to restart it.`);
    return;
  }
  state.sheet = { mode, host: (s && s.selected && s.selected[mode]) || null };
  $("switch-error").hidden = true;
  $("picker-search").value = "";
  text("switch-title", current ? `Change ${meta.title} location` : `Switch to ${meta.title}`);
  const rollback = current ? "the current location" : currentName;
  const copy = {
    vless: `Household traffic goes through your server ${s?.selected?.vless || "riven"}. If it doesn't come up, the gateway returns to ${rollback} on its own.`,
    direct: "Household traffic uses the ISP without a VPN. Use this only when every VPN route fails.",
    ikev2: `Tested servers carried real traffic, not just a handshake. Tests run in isolation and don't touch your connection. If the switch fails, the gateway returns to ${rollback}.`,
  };
  text("switch-text", copy[mode] || `Choose a location. If it doesn't come up, the gateway returns to ${rollback}.`);
  $("picker").hidden = meta.group !== "surfshark";
  $("switch-sheet").showModal();
  if (meta.group === "surfshark") {
    renderPicker();
    if (!state.countries.length) await loadCountries();
    if (mode === "ikev2") await loadHealth();
    renderPicker();
  }
}

async function confirmSwitch() {
  const sheet = state.sheet;
  const meta = MODES[sheet.mode];
  const s = state.status;
  let request;
  let title;
  if (meta.group === "surfshark") {
    if (!sheet.host) {
      $("switch-error").textContent = "Choose a location first.";
      $("switch-error").hidden = false;
      return;
    }
    title = `Switching to ${meta.title} · ${place(sheet.host)}…`;
    request = sheet.mode === s?.mode
      ? ["/api/actions/country", { hostname: sheet.host }]
      : ["/api/actions/apply", { mode: sheet.mode, hostname: sheet.host }];
  } else {
    title = sheet.mode === "direct" ? "Turning the VPN off…" : `Switching to ${meta.title}…`;
    request = ["/api/actions/mode", { mode: sheet.mode }];
  }
  closeSheet();
  await runOperation(title, "The gateway verifies the new route and rolls back automatically if it fails. This can take up to 4 minutes.",
    () => api(request[0], { method: "POST", body: request[1], timeout: 260000 }));
}

function closeSheet() {
  state.testAll = false;
  state.sheet = null;
  if ($("switch-sheet").open) $("switch-sheet").close();
}

async function testServer(host) {
  if (state.testing.has(host)) return;
  state.testing.add(host);
  renderPicker();
  try {
    const result = await api("/api/actions/test", { method: "POST", body: { hostname: host }, timeout: 190000 });
    if (state.health) state.health.results[host] = result;
  } catch (error) {
    toast(`Testing ${place(host)} failed: ${error.message}`, "error");
  } finally {
    state.testing.delete(host);
    renderPicker();
    renderRoutes();
  }
}

async function testAll() {
  if (state.testAll) { state.testAll = false; renderPicker(); return; }
  if (!state.health) await loadHealth();
  state.testAll = true;
  renderPicker();
  for (const host of state.health.failoverOrder) {
    if (!state.testAll) break;
    await testServer(host);
  }
  state.testAll = false;
  renderPicker();
}

/* ---------- actions ---------- */

async function runOperation(title, detail, work) {
  state.op = { title, detail, started: Date.now() };
  renderAll();
  try {
    const result = await work();
    toast(result.message || "Done", "ok");
  } catch (error) {
    toast(error.message, "error");
  } finally {
    state.op = null;
    await loadStatus();
    renderAll();
  }
}

async function toggleSmart() {
  const button = $("smart-toggle");
  const enabled = button.getAttribute("aria-checked") !== "true";
  button.setAttribute("aria-checked", String(enabled));
  button.setAttribute("aria-busy", "true");
  try {
    const result = await api("/api/actions/smart-routing", { method: "POST", body: { enabled }, timeout: 140000 });
    toast(result.message, "ok");
  } catch (error) {
    button.setAttribute("aria-checked", String(!enabled));
    toast(error.message, "error");
  } finally {
    button.removeAttribute("aria-busy");
    await loadStatus();
  }
}

async function savePassword() {
  const next = $("pw-new").value;
  const error = $("pw-error");
  const fail = (message) => { error.textContent = message; error.hidden = false; };
  if (!/^[A-Za-z0-9!@%+_=./-]{12,72}$/.test(next)) return fail("Use 12–72 characters: letters, numbers, or ! @ % + _ = . / -");
  if (next !== $("pw-repeat").value) return fail("The two passwords don't match.");
  const button = $("pw-save");
  button.setAttribute("aria-busy", "true");
  try {
    const result = await api("/api/actions/password", { method: "POST", body: { password: next } });
    $("password-sheet").close();
    toast(result.message, "ok");
    setTimeout(() => location.reload(), 1800);
  } catch (caught) {
    fail(caught.message);
  } finally {
    button.removeAttribute("aria-busy");
  }
}

/* ---------- data ---------- */

function applyStatus(status) {
  if (state.status) state.previous = { at: state.statusAt, rx: state.status.rxBytes, tx: state.status.txBytes };
  state.status = status;
  state.statusAt = Date.now();
  renderAll();
}

function applyLogs(logs) {
  if (!Array.isArray(logs)) return;
  state.logs = logs;
  renderLogs();
}

async function loadStatus() {
  try { applyStatus(await api("/api/status")); } catch { /* the live indicator shows the outage */ }
}

async function loadLogs() {
  try { applyLogs(await api("/api/logs?limit=80")); } catch { /* keep the last lines */ }
}

async function loadCountries() {
  try {
    state.countries = await api("/api/countries");
    state.byHost = new Map(state.countries.map((c) => [c.hostname, c]));
    renderAll();
  } catch { /* retried when the picker opens */ }
}

async function loadHealth() {
  try {
    const health = await api("/api/health");
    for (const host of state.testing) if (state.health?.results[host]) health.results[host] = state.health.results[host];
    if (health.searching && !state.health?.searching) state.searchSince = Date.now();
    if (!health.searching) state.searchSince = 0;
    state.health = health;
    renderAll();
  } catch { /* optional data */ }
}

function renderAll() {
  renderHero();
  renderRoutes();
  renderSide();
  renderPicker();
  tick();
}

/* ---------- live feed ---------- */

let socket = null;
let socketDelay = 2000;

function setLive(on, label) {
  $("live").dataset.on = String(on);
  if ($("live").lastElementChild.textContent !== label) $("live").lastElementChild.textContent = label;
}

function connectSocket() {
  socket = new WebSocket(`${location.protocol === "https:" ? "wss" : "ws"}://${location.host}/ws`);
  socket.addEventListener("open", () => { socketDelay = 2000; });
  socket.addEventListener("message", (event) => {
    try {
      const message = JSON.parse(event.data);
      if (message.type === "status") applyStatus(message.data);
      if (message.type === "logs") applyLogs(message.data);
    } catch { /* ignore malformed frames */ }
  });
  socket.addEventListener("close", (event) => {
    if (event.code === 1008) { location.reload(); return; }
    setTimeout(connectSocket, socketDelay);
    socketDelay = Math.min(socketDelay * 2, 30000);
  });
}

// Polling covers a missing feed; health has no push channel.
setInterval(() => {
  if (!socket || socket.readyState !== WebSocket.OPEN) { loadStatus(); loadLogs(); }
}, 8000);
setInterval(() => {
  if (document.hidden) return;
  const fast = state.health?.searching || state.status?.activeMode !== state.status?.mode;
  if (fast || Date.now() - (state.healthAt || 0) > 20000) { state.healthAt = Date.now(); loadHealth(); }
}, 4000);
setInterval(tick, 1000);

/* ---------- wiring ---------- */

$("reconnect").addEventListener("click", () => {
  if (state.op) return;
  runOperation("Reconnecting…", "Restarting the current route and checking that traffic flows.",
    () => api("/api/actions/restart", { method: "POST", timeout: 140000 }));
});
$("smart-toggle").addEventListener("click", toggleSmart);
$("picker-search").addEventListener("input", renderPicker);
$("test-all").addEventListener("click", testAll);
$("switch-form").addEventListener("submit", (event) => {
  event.preventDefault();
  if (event.submitter && event.submitter.value === "confirm") confirmSwitch();
  else closeSheet();
});
$("switch-sheet").addEventListener("close", () => { state.testAll = false; state.sheet = null; });
$("password-open").addEventListener("click", () => {
  $("pw-new").value = "";
  $("pw-repeat").value = "";
  $("pw-error").hidden = true;
  $("password-sheet").showModal();
});
$("password-form").addEventListener("submit", (event) => {
  event.preventDefault();
  if (event.submitter && event.submitter.value === "confirm") savePassword();
  else $("password-sheet").close();
});
for (const input of [$("pw-new"), $("pw-repeat")]) input.addEventListener("input", () => { $("pw-error").hidden = true; });
for (const chip of document.querySelectorAll(".chip")) {
  chip.addEventListener("click", () => {
    state.filter = chip.dataset.filter;
    for (const other of document.querySelectorAll(".chip")) other.setAttribute("aria-pressed", String(other === chip));
    renderLogs();
  });
}

renderAll();
loadStatus();
loadLogs();
loadCountries();
loadHealth().then(() => { state.healthAt = Date.now(); });
connectSocket();
