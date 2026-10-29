"use strict";

const $ = (s, el = document) => el.querySelector(s);
const el = (tag, cls, text) => {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text != null) e.textContent = text;
  return e;
};

const MODES = {
  repath: { name: "RePath", group: "repath" },
  vless: { name: "Personal server", group: "personal" },
  ikev2: { name: "IKEv2", group: "surfshark" },
  "openvpn-tcp": { name: "OpenVPN TCP", group: "surfshark" },
  wireguard: { name: "WireGuard", group: "surfshark" },
  direct: { name: "Direct", group: "direct" },
};
const SURFSHARK = ["ikev2", "openvpn-tcp", "wireguard"];

const app = {
  status: null,
  statusAt: 0,
  logs: [],
  logLevel: "all",
  countries: null,
  health: null,
  busy: null, // {mode, host} while a switch runs
  sheet: null,
};

// ---------- helpers ----------

const short = (h) => (h || "").replace(/\.prod\.surfshark\.com$/, "");
function locName(host) {
  const c = (app.countries || []).find((l) => l.host === host);
  return c ? `${c.country} — ${c.city}` : short(host);
}
function fmtDur(sec) {
  if (!(sec >= 0)) return "–";
  if (sec < 60) return `${Math.floor(sec)}s`;
  if (sec < 3600) return `${Math.floor(sec / 60)}m`;
  if (sec < 86400) return `${Math.floor(sec / 3600)}h ${Math.floor((sec % 3600) / 60)}m`;
  return `${Math.floor(sec / 86400)}d ${Math.floor((sec % 86400) / 3600)}h`;
}
function fmtBps(b) {
  if (!b) return "0";
  const u = ["bit/s", "kbit/s", "Mbit/s", "Gbit/s"];
  let i = 0;
  while (b >= 1000 && i < u.length - 1) { b /= 1000; i++; }
  return `${b.toFixed(b < 10 && i ? 1 : 0)} ${u[i]}`;
}
function fmtAgo(unix) {
  if (!unix) return "never";
  const s = Date.now() / 1000 - unix;
  if (s < 90) return "just now";
  if (s < 3600) return `${Math.round(s / 60)} min ago`;
  if (s < 86400) return `${Math.round(s / 3600)} h ago`;
  return `${Math.round(s / 86400)} d ago`;
}
function toast(msg, bad) {
  const t = $("#toast");
  t.textContent = msg;
  t.className = bad ? "toast bad" : "toast";
  t.hidden = false;
  clearTimeout(toast.t);
  toast.t = setTimeout(() => (t.hidden = true), bad ? 7000 : 3500);
}

async function api(method, path, body) {
  const opt = { method, headers: {}, credentials: "same-origin" };
  if (body !== undefined) {
    opt.headers["Content-Type"] = "application/json";
    opt.body = JSON.stringify(body);
  }
  const r = await fetch(path, opt);
  if (r.status === 401) { location.reload(); throw new Error("Please sign in again."); }
  let j;
  try { j = await r.json(); } catch { throw new Error(`Unexpected reply (${r.status})`); }
  if (!j.ok) { const e = new Error(j.error || "Request failed"); e.data = j.data; throw e; }
  return j.data;
}

// ---------- status ----------

function heroState(s) {
  const rt = s.runtime || {};
  const mode = rt.active_mode || s.desired_mode;
  const via = mode === "repath" ? `RePath${s.repath ? " · " + s.repath : ""}`
    : mode === "vless" ? `personal server${s.vless ? " · " + s.vless : ""}`
    : SURFSHARK.includes(mode) ? `${MODES[mode].name} · ${locName(rt.host)}` : "";
  switch (rt.phase) {
    case "connected":
      if (mode === "direct") return { tone: "warn", title: "Direct — not protected", sub: "Traffic uses the ISP without a VPN." };
      return { tone: "ok", title: "Protected", sub: `Through ${via}.` + (rt.message ? " " + rt.message : "") };
    case "degraded": return { tone: "warn", title: "Unstable", sub: `Health checks are failing on ${via}. Recovering automatically.` };
    case "temporary-direct": return { tone: "warn", title: "Temporarily direct", sub: rt.message || "The VPN is unavailable; using the ISP until it recovers." };
    case "waiting-lan": return { tone: "bad", title: "Waiting for network", sub: rt.message || "The Ethernet address is missing." };
    case "stopped": return { tone: "bad", title: "Stopped", sub: "The gateway agent is not running. LAN clients are blocked (fail closed)." };
    case "connecting": return { tone: "wait", title: "Connecting…", sub: rt.last_error ? `Last attempt: ${rt.last_error}` : `Starting ${MODES[s.desired_mode]?.name || ""}.` };
    default: return { tone: "wait", title: "Starting…", sub: "" };
  }
}

function render() {
  const s = app.status;
  if (!s) return;
  const rt = s.runtime || {};
  const m = s.metrics || {};
  const h = heroState(s);
  $("#hero").dataset.tone = h.tone;
  $("#hero-title").textContent = h.title;
  $("#hero-sub").textContent = h.sub;
  $("#st-ip").textContent = m.public_ip || "–";
  $("#st-vip").textContent = rt.tunnel_ip || (rt.dev ? rt.dev : "–");
  $("#st-lat").textContent = m.latency_ms ? `${m.latency_ms} ms` : "–";
  const since = rt.since ? Date.parse(rt.since) / 1000 : 0;
  $("#st-since").textContent = since > 0 ? fmtDur(s.server_time - since) : "–";
  $("#btn-reconnect").disabled = !!app.busy;

  renderBanner(s);
  renderRoutes(s);

  $("#smart").checked = !!s.smart_routing;
  $("#smart-sub").textContent = s.smart_routing
    ? "Iranian sites use the ISP directly; everything else uses the VPN."
    : "Off: Iranian sites also go through the VPN.";
  const ir = s.iran || {};
  $("#smart-meta").textContent = ir.count
    ? `${ir.count.toLocaleString()} Iranian IPv4 ranges · ${ir.source || "RIPE NCC"} · updated ${fmtAgo(Date.parse(ir.updated_at) / 1000)}`
    : "Iranian range list not downloaded yet.";

  renderPi(m);
  renderNet(s, m);
  $("#use-gw").textContent = s.address || "–";
  $("#use-dns").textContent = s.address || "–";
  $("#use-note").textContent = s.dhcp
    ? "DHCP is on: devices on this network get these settings automatically."
    : `Devices that keep the router (${s.router}) as gateway are not affected.`;
}

function renderBanner(s) {
  const b = $("#banner");
  const sr = s.search || {};
  b.replaceChildren();
  let text = "", warn = false;
  if (app.busy) {
    const where = app.busy.host ? ` · ${locName(app.busy.host)}` : "";
    text = `Switching to ${MODES[app.busy.mode].name}${where}… this can take up to 100 seconds; the previous route is restored if it fails.`;
  } else if (sr.running) {
    text = sr.kind === "test-all"
      ? `Testing servers ${sr.index}/${sr.total}: ${locName(sr.host)}`
      : `Searching for a working server ${sr.index}/${sr.total}: ${locName(sr.host)}`;
    warn = sr.kind !== "test-all";
  }
  if (!text) { b.hidden = true; return; }
  b.className = warn ? "banner warn" : "banner";
  b.append(el("span", "spin"), el("span", "", text));
  b.hidden = false;
}

function renderRoutes(s) {
  const rt = s.runtime || {};
  const box = $("#routes");
  box.replaceChildren();
  const groups = [
    ["repath", "RePath", ["repath"]],
    ["personal", "Personal server", ["vless"]],
    ["surfshark", "Surfshark", SURFSHARK],
    ["direct", "No VPN", ["direct"]],
  ];
  for (const [, title, modes] of groups) {
    const g = el("div", "route-group");
    g.append(el("h3", "", title));
    const list = el("div", "route-list");
    for (const mode of modes) {
      const b = el("button", "route");
      b.type = "button";
      const desired = s.desired_mode === mode;
      const active = rt.active_mode === mode && (rt.phase === "connected" || rt.phase === "degraded" || rt.phase === "temporary-direct");
      let badge = null;
      if (desired && active && rt.phase !== "temporary-direct") { b.classList.add("active"); badge = ["Active", "ok"]; }
      else if (desired && rt.phase === "connecting") badge = ["Connecting", ""];
      else if (desired) { b.classList.add("fallback"); badge = ["Selected", "warn"]; }
      else if (mode === "direct" && rt.phase === "temporary-direct") { b.classList.add("fallback"); badge = ["Temporary", "warn"]; }
      let detail;
      if (mode === "repath") detail = s.repath ? `Own protocol · ${s.repath}` : "Not configured";
      else if (mode === "vless") detail = s.vless ? `VLESS + Reality · ${s.vless}` : "Not configured";
      else if (mode === "direct") detail = "ISP without VPN";
      else {
        const host = s.selected[mode];
        detail = host ? locName(host) : "Choose a location";
        if (desired && rt.host && rt.host !== host && mode === "ikev2") detail += ` → now ${locName(rt.host)}`;
      }
      const txt = el("span", "txt");
      txt.append(el("span", "name", MODES[mode].name), el("span", "detail", detail));
      b.append(el("span", "dot"), txt);
      if (badge) b.append(el("span", "badge " + badge[1], badge[0]));
      b.append(el("span", "chev", "›"));
      b.disabled = !!app.busy || (mode === "vless" && !s.vless) || (mode === "repath" && !s.repath);
      b.addEventListener("click", () => openSheet(mode));
      list.append(b);
    }
    g.append(list);
    box.append(g);
  }
}

function meter(label, value, pct, warnAt, badAt) {
  const d = el("div", "meter");
  const l = el("div", "lbl");
  l.append(el("span", "", label), el("b", "", value));
  const bar = el("div", "bar");
  const i = el("i");
  i.style.width = `${Math.max(0, Math.min(100, pct))}%`;
  if (pct >= badAt) i.className = "bad"; else if (pct >= warnAt) i.className = "warn";
  bar.append(i);
  d.append(l, bar);
  return d;
}

function renderPi(m) {
  const box = $("#pi");
  box.replaceChildren(
    meter("CPU", `${(m.cpu_percent || 0).toFixed(0)}%`, m.cpu_percent || 0, 70, 90),
    meter("Memory", `${m.mem_used_mb || 0} / ${m.mem_total_mb || 0} MB`, m.mem_total_mb ? (100 * m.mem_used_mb) / m.mem_total_mb : 0, 75, 90),
    meter("Temperature", m.temp_c ? `${m.temp_c.toFixed(1)} °C` : "–", ((m.temp_c || 0) / 85) * 100, 70, 88),
    meter("Storage", `${m.disk_percent || 0}%`, m.disk_percent || 0, 80, 92),
  );
  const up = el("p", "small muted", `Up ${fmtDur(m.uptime_sec)} · load ${m.load || "–"}`);
  box.append(up);
  const w = $("#pi-warn");
  const t = parseInt(m.throttled || "0", 16);
  if (t & 0x5) { w.textContent = "Under-voltage or throttling right now. Use a stable 5 V / 2.5 A power supply."; w.hidden = false; }
  else if (t & 0x50000) { w.textContent = "Under-voltage happened since boot. Check the power supply and cable."; w.hidden = false; }
  else w.hidden = true;
}

function renderNet(s, m) {
  const rt = s.runtime || {};
  const kv = $("#net");
  const rows = [
    ["LAN in / out", `${fmtBps(m.lan_rx_bps)} / ${fmtBps(m.lan_tx_bps)}`],
  ];
  if (rt.dev) rows.push([`Tunnel ${rt.dev} in / out`, `${fmtBps(m.tun_rx_bps)} / ${fmtBps(m.tun_tx_bps)}`]);
  if (rt.endpoint) rows.push(["Server endpoint", rt.endpoint]);
  rows.push(["Gateway address", `${s.address} (${s.lan})`]);
  rows.push(["Blocked packets", (m.dropped_packets || 0).toLocaleString()]);
  kv.replaceChildren(...rows.map(([k, v]) => {
    const d = el("div");
    d.append(el("dt", "", k), el("dd", "", v));
    return d;
  }));
  const cl = m.clients || [];
  $("#clients-sum").textContent = `Devices using the gateway (${cl.length})`;
  $("#clients").replaceChildren(...(cl.length ? cl.map((c) => {
    const li = el("li");
    li.append(el("span", "mono", c.ip), el("span", "mono muted", c.mac || ""));
    return li;
  }) : [el("li", "muted", "None in the last 10 minutes.")]));
}

// ---------- logs ----------

function renderLogs() {
  const q = $("#log-q").value.trim().toLowerCase();
  const list = $("#logs");
  const items = app.logs.slice().reverse().filter((l) =>
    (app.logLevel === "all" || l.level === app.logLevel || (app.logLevel === "warn" && l.level === "error")) &&
    (!q || l.msg.toLowerCase().includes(q)));
  list.replaceChildren(...(items.length ? items.slice(0, 200).map((l) => {
    const li = el("li", l.level);
    const d = new Date(l.t);
    const t = el("time", "", d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false }));
    t.title = d.toLocaleString();
    li.append(t, el("span", "msg", l.msg));
    return li;
  }) : [el("li", "empty", "No matching events.")]));
}

// ---------- live data ----------

function onStatus(env) {
  if (!env.ok) { setLive("stale"); return; }
  app.status = env.data;
  app.statusAt = Date.now();
  setLive("on");
  render();
}
function setLive(state) {
  const l = $("#live");
  l.className = `live ${state}`;
  $("b", l).textContent = state === "on" ? "Live" : state === "stale" ? "Stale" : "Offline";
}
setInterval(() => {
  if (app.statusAt && Date.now() - app.statusAt > 15000) setLive(Date.now() - app.statusAt > 40000 ? "off" : "stale");
}, 3000);

let pollTimer = null;
function startPolling() {
  if (pollTimer) return;
  const tick = async () => {
    try { onStatus({ ok: true, data: await api("GET", "/api/status") }); } catch { setLive("off"); }
    try { app.logs = await api("GET", "/api/logs?limit=80"); renderLogs(); } catch { /* ignore */ }
  };
  tick();
  pollTimer = setInterval(tick, 5000);
}

function connectEvents() {
  if (!window.EventSource) { startPolling(); return; }
  const es = new EventSource("/api/events");
  let opened = false;
  es.addEventListener("status", (e) => { opened = true; onStatus(JSON.parse(e.data)); });
  es.addEventListener("logs", (e) => {
    const j = JSON.parse(e.data);
    if (j.ok) { app.logs = j.data || []; renderLogs(); }
  });
  es.addEventListener("reauth", () => { es.close(); location.reload(); });
  es.onerror = () => {
    if (!opened) { es.close(); startPolling(); return; }
    setLive("stale");
  };
}

// ---------- switch sheet ----------

async function loadCountries() {
  if (!app.countries) app.countries = await api("GET", "/api/countries");
  return app.countries;
}
async function loadHealth() {
  app.health = await api("GET", "/api/health");
  return app.health;
}

function verdictBadge(r) {
  if (!r || !r.verdict) return el("span", "badge", "untested");
  const map = { WORKS: ["works", "ok"], BLOCKED_DATA: ["no data", "bad"], IKE_FAILED: ["no answer", "bad"], NO_DNS: ["no DNS", "bad"] };
  const [t, c] = map[r.verdict] || [r.verdict, ""];
  const b = el("span", "badge " + c, r.verdict === "WORKS" && r.kbps ? `${t} · ${r.kbps} KB/s` : t);
  b.title = `${r.ip || ""} · ${fmtAgo(r.at)}`;
  return b;
}

async function openSheet(mode) {
  const s = app.status;
  const dlg = $("#sheet");
  app.sheet = { mode, host: s.selected[mode] || "" };
  $("#sheet-title").textContent = mode === "direct" ? "Use Direct (no VPN)?" : `Connect with ${MODES[mode].name}`;
  $("#sheet-sub").textContent = mode === "direct"
    ? "All traffic will use the ISP without protection until you choose a VPN again."
    : mode === "repath" ? `Your RePath tunnel${s.repath ? " (" + s.repath + ")" : ""}: one session over UDP and Reality at once, surviving path changes. DNS goes through the tunnel.`
    : mode === "vless" ? `VLESS + Reality to your own server${s.vless ? " (" + s.vless + ")" : ""}. DNS goes through the tunnel.`
    : "Choose a location. If it does not connect, the current route is restored automatically.";
  $("#sheet-error").hidden = true;
  $("#sheet-ok").textContent = s.desired_mode === mode ? "Reconnect" : "Connect";
  $("#sheet-locations").hidden = !SURFSHARK.includes(mode);
  $("#sheet-failover").hidden = mode !== "ikev2";
  $("#loc-q").value = "";
  dlg.showModal();
  if (SURFSHARK.includes(mode)) {
    $("#loc-list").replaceChildren(el("li", "muted", "Loading…"));
    try {
      await loadCountries();
      if (mode === "ikev2") await loadHealth();
      renderLocations();
      if (mode === "ikev2") renderFailover();
    } catch (e) { showSheetError(e.message); }
  }
}

function renderLocations() {
  const { mode, host } = app.sheet;
  const q = $("#loc-q").value.trim().toLowerCase();
  const key = mode === "wireguard" ? "wireguard" : mode === "openvpn-tcp" ? "openvpn" : "ikev2";
  const results = (app.health && app.health.results) || {};
  let locs = app.countries.filter((l) => l[key]);
  if (q) locs = locs.filter((l) => `${l.country} ${l.city} ${l.host}`.toLowerCase().includes(q));
  const list = $("#loc-list");
  list.replaceChildren(...locs.slice(0, 250).map((l) => {
    const li = el("li");
    li.setAttribute("role", "option");
    li.setAttribute("aria-selected", String(l.host === host));
    const where = el("span", "where", `${l.country} — ${l.city}`);
    where.append(el("small", "", short(l.host)));
    li.append(el("span", "cc", l.code), where);
    if (mode === "ikev2" && results[l.host]) li.append(verdictBadge(results[l.host]));
    li.append(el("span", "load", `${l.load}%`));
    li.addEventListener("click", () => {
      app.sheet.host = l.host;
      list.querySelectorAll("li").forEach((x) => x.setAttribute("aria-selected", "false"));
      li.setAttribute("aria-selected", "true");
    });
    return li;
  }));
  if (!locs.length) list.append(el("li", "muted", "No locations match."));
  const sel = list.querySelector('[aria-selected="true"]');
  if (sel && !q) sel.scrollIntoView({ block: "nearest" });
}

function renderFailover() {
  const h = app.health || {};
  const results = h.results || {};
  const running = h.search && h.search.running;
  $("#btn-test-all").disabled = !!running;
  const list = $("#fo-list");
  list.replaceChildren(...(h.order || []).map((host, i) => {
    const li = el("li");
    const name = el("span", "h", locName(host));
    name.append(el("small", "", `${short(host)} · tested ${fmtAgo(results[host]?.at)}`));
    const btn = el("button", "ghost small", "Test");
    btn.type = "button";
    btn.disabled = !!running;
    btn.addEventListener("click", () => testOne(host, btn));
    li.append(el("span", "n", String(i + 1)), name, verdictBadge(results[host]), btn);
    return li;
  }));
}

async function testOne(host, btn) {
  btn.disabled = true;
  btn.textContent = "Testing…";
  try {
    const r = await api("POST", "/api/test", { host });
    toast(`${locName(host)}: ${r.verdict === "WORKS" ? `works (${r.kbps} KB/s)` : r.verdict.toLowerCase().replace("_", " ")}`, r.verdict !== "WORKS");
  } catch (e) { toast(e.message, true); }
  await loadHealth().catch(() => {});
  renderFailover();
  renderLocations();
}

function showSheetError(msg) {
  const e = $("#sheet-error");
  e.textContent = msg;
  e.hidden = false;
}

async function confirmSheet() {
  const { mode, host } = app.sheet;
  if (SURFSHARK.includes(mode) && !host) { showSheetError("Choose a location first."); return; }
  $("#sheet").close();
  app.busy = { mode, host: SURFSHARK.includes(mode) ? host : "" };
  render();
  try {
    await api("POST", "/api/apply", { mode, host: app.busy.host });
    toast(mode === "direct" ? "Direct mode is on." : `Connected with ${MODES[mode].name}.`);
  } catch (e) {
    toast(e.message, true);
  } finally {
    app.busy = null;
    render();
  }
}

// ---------- wiring ----------

function wire() {
  $("#sheet-ok").addEventListener("click", confirmSheet);
  $("#loc-q").addEventListener("input", renderLocations);
  $("#btn-test-all").addEventListener("click", async () => {
    try {
      await api("POST", "/api/test-all", {});
      toast("Testing all failover servers in the background.");
      await loadHealth();
      renderFailover();
    } catch (e) { toast(e.message, true); }
  });
  $("#btn-reconnect").addEventListener("click", async (ev) => {
    const b = ev.currentTarget;
    b.disabled = true;
    app.busy = { mode: app.status.desired_mode, host: app.status.selected[app.status.desired_mode] || "" };
    render();
    try { await api("POST", "/api/restart", {}); toast("Reconnected."); }
    catch (e) { toast(e.message, true); }
    finally { app.busy = null; render(); }
  });
  $("#smart").addEventListener("change", async (ev) => {
    const on = ev.currentTarget.checked;
    try { await api("POST", "/api/smart", { enabled: on }); toast(on ? "Iran smart routing on." : "Iran smart routing off."); }
    catch (e) { ev.currentTarget.checked = !on; toast(e.message, true); }
  });
  document.querySelectorAll(".filters .chip").forEach((c) => c.addEventListener("click", () => {
    document.querySelectorAll(".filters .chip").forEach((x) => x.classList.toggle("active", x === c));
    app.logLevel = c.dataset.level;
    renderLogs();
  }));
  $("#log-q").addEventListener("input", renderLogs);

  const pw = $("#pw");
  $("#btn-password").addEventListener("click", () => {
    $("#pw-form").reset();
    $("#pw-error").hidden = true;
    pw.showModal();
  });
  $("#pw-cancel").addEventListener("click", () => pw.close());
  $("#pw-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    const err = $("#pw-error");
    const cur = $("#pw-cur").value, nw = $("#pw-new").value, rep = $("#pw-rep").value;
    err.hidden = true;
    if (nw !== rep) { err.textContent = "The new passwords do not match."; err.hidden = false; return; }
    try {
      await api("POST", "/api/password", { current: cur, new: nw });
      pw.close();
      toast("Password changed. Sign in again with the new password.");
      setTimeout(() => location.reload(), 1500);
    } catch (e) { err.textContent = e.message; err.hidden = false; }
  });

  // Refresh failover results while the sheet is open and a test runs.
  setInterval(async () => {
    if (!$("#sheet").open || app.sheet?.mode !== "ikev2") return;
    if (!(app.health?.search?.running) && !(app.status?.search?.running)) return;
    await loadHealth().catch(() => {});
    renderFailover();
  }, 5000);
}

wire();
loadCountries().then(render).catch(() => {});
connectEvents();
