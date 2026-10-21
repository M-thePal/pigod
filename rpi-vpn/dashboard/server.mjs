// server/main.ts
import fastifyStatic from "@fastify/static";
import Fastify from "fastify";
import { execFile, spawn } from "node:child_process";
import crypto from "node:crypto";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { WebSocketServer, WebSocket } from "ws";
var execute = promisify(execFile);
var root = path.dirname(fileURLToPath(import.meta.url));
var publicRoot = path.join(root, "public");
var allowedModes = /* @__PURE__ */ new Set(["ikev2", "openvpn-tcp", "wireguard", "vless", "direct"]);
var statusCache;
var countryCache;
var dashboardPassword = "";
var closeAuthenticatedSockets = () => void 0;
async function action(command, args = [], timeout = 12e4) {
  const result = await execute(
    "/usr/bin/sudo",
    ["-n", "/usr/local/libexec/rpi-vpn/dashboard-action", command, ...args],
    { timeout, maxBuffer: 15e5, encoding: "utf8" }
  );
  return result.stdout.trim();
}
async function jsonAction(command, args = [], timeout) {
  const output = await action(command, args, timeout);
  return output ? JSON.parse(output) : {};
}
async function persistDashboardPassword(password) {
  await new Promise((resolve, reject) => {
    const child = spawn(
      "/usr/bin/sudo",
      ["-n", "/usr/local/libexec/rpi-vpn/dashboard-action", "password"],
      { stdio: ["pipe", "ignore", "pipe"] }
    );
    let error = "";
    const timer = setTimeout(() => child.kill("SIGKILL"), 1e4);
    child.stderr.on("data", (chunk) => {
      error += String(chunk).slice(0, 2e3);
    });
    child.on("error", (cause) => {
      clearTimeout(timer);
      reject(cause);
    });
    child.on("close", (code) => {
      clearTimeout(timer);
      if (code === 0) resolve();
      else reject(new Error(error.trim() || "Unable to save the new password"));
    });
    child.stdin.end(`${password}
`);
  });
}
function invalidate() {
  statusCache = void 0;
}
// One status run is shared by the HTTP API and every WebSocket client.
async function cachedStatus() {
  if (statusCache && statusCache.expires > Date.now()) return statusCache.value;
  const value = await jsonAction("status");
  statusCache = { expires: Date.now() + 4e3, value };
  return value;
}
function safeEqual(actual, expected) {
  const a = Buffer.from(actual);
  const b = Buffer.from(expected);
  return a.length === b.length && crypto.timingSafeEqual(a, b);
}
function validBasicAuth(header, username, password) {
  if (!header?.startsWith("Basic ") || !password) return false;
  const decoded = Buffer.from(header.slice(6), "base64").toString("utf8");
  const separator = decoded.indexOf(":");
  return separator >= 0 && safeEqual(decoded.slice(0, separator), username) && safeEqual(decoded.slice(separator + 1), password);
}
async function bootstrap() {
  const app = Fastify({ logger: false, trustProxy: false, bodyLimit: 32768 });
  const username = process.env.DASHBOARD_USER || "admin";
  dashboardPassword = process.env.DASHBOARD_PASSWORD || "";
  app.addHook("onRequest", async (request, reply) => {
    reply.header("x-content-type-options", "nosniff");
    reply.header("x-frame-options", "DENY");
    reply.header("referrer-policy", "no-referrer");
    reply.header("content-security-policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self' ws:; img-src 'self' data:; font-src 'self'");
    if (request.url === "/healthz" || request.url === "/favicon.svg") return;
    if (!validBasicAuth(request.headers.authorization, username, dashboardPassword)) {
      reply.header("www-authenticate", 'Basic realm="Raspberry Pi VPN"');
      return reply.code(401).send("Invalid credentials");
    }
  });
  app.setErrorHandler((error, _request, reply) => {
    const candidate = typeof error === "object" && error !== null && "statusCode" in error ? Number(error.statusCode) : 500;
    const statusCode = Number.isInteger(candidate) && candidate >= 400 && candidate < 500 ? candidate : 500;
    const message = error instanceof Error ? error.message : "Invalid request";
    reply.code(statusCode).send(statusCode === 500 ? "The operation failed; the previous configuration was preserved." : message);
  });
  app.get("/healthz", async () => ({ ok: true }));
  app.get("/api/status", () => cachedStatus());
  app.get("/api/countries", async () => {
    if (countryCache && countryCache.expires > Date.now()) return countryCache.value;
    const value = await jsonAction("countries");
    countryCache = { expires: Date.now() + 3e5, value };
    return value;
  });
  app.get("/api/health", () => jsonAction("health"));
  app.post("/api/actions/test", async (request, reply) => {
    const hostname = request.body?.hostname;
    if (!hostname || !/^[a-z0-9-]+\.prod\.surfshark\.com$/.test(hostname)) {
      return reply.code(400).send("Invalid server hostname");
    }
    // ike-netns-test may wait up to 120 s for a running failover search.
    return jsonAction("test", [hostname], 18e4);
  });
  app.get("/api/logs", async (request) => {
    const limit = request.query.limit || "80";
    const safe = /^\d+$/.test(limit) ? String(Math.min(Number(limit), 200)) : "80";
    return jsonAction("logs", [safe]);
  });
  app.post("/api/actions/mode", async (request, reply) => {
    const mode = request.body?.mode;
    if (!mode || !allowedModes.has(mode)) return reply.code(400).send("Invalid VPN mode");
    const output = await action("mode", [mode], 125e3);
    invalidate();
    return { ok: true, message: `${mode} is connected and healthy.`, output };
  });
  app.post("/api/actions/restart", async () => {
    const output = await action("restart", [], 125e3);
    invalidate();
    return { ok: true, message: "The connection was restarted and verified.", output };
  });
  app.post("/api/actions/country", async (request, reply) => {
    const hostname = request.body?.hostname;
    if (!hostname || !/^[a-z0-9-]+\.prod\.surfshark\.com$/.test(hostname)) {
      return reply.code(400).send("Invalid server hostname");
    }
    const output = await action("country", [hostname], 135e3);
    invalidate();
    return { ok: true, message: "The new server was selected and verified.", output };
  });
  app.post("/api/actions/apply", async (request, reply) => {
    const mode = request.body?.mode;
    const hostname = request.body?.hostname || "";
    if (!mode || !allowedModes.has(mode)) return reply.code(400).send("Invalid VPN mode");
    if (mode !== "direct" && mode !== "vless" && !/^[a-z0-9-]+\.prod\.surfshark\.com$/.test(hostname)) {
      return reply.code(400).send("Select a server for the chosen protocol");
    }
    const output = await action("apply", [mode, hostname], 23e4);
    invalidate();
    return { ok: true, message: mode === "direct" ? "Direct mode is active." : "Protocol and server were applied together and verified.", output };
  });
  app.post("/api/actions/smart-routing", async (request) => {
    const enabled = Boolean(request.body?.enabled);
    const output = await action("smart", [enabled ? "on" : "off"], 13e4);
    invalidate();
    return { ok: true, message: enabled ? "Iran smart routing is enabled." : "Smart routing is disabled.", output };
  });
  app.post("/api/actions/password", async (request, reply) => {
    const next = request.body?.password || "";
    if (!/^[A-Za-z0-9!@%+_=./-]{12,72}$/.test(next)) {
      return reply.code(400).send("Use 12\u201372 characters: letters, numbers, or ! @ % + _ = . / -");
    }
    await persistDashboardPassword(next);
    dashboardPassword = next;
    closeAuthenticatedSockets();
    return { ok: true, message: "Password changed. Sign in again with the new password." };
  });
  await app.register(fastifyStatic, { root: publicRoot, wildcard: false, index: "index.html" });
  const webSockets = new WebSocketServer({ noServer: true, maxPayload: 1024 });
  app.server.on("upgrade", (request, socket, head) => {
    if (request.url !== "/ws" || !validBasicAuth(request.headers.authorization, username, dashboardPassword)) {
      socket.write('HTTP/1.1 401 Unauthorized\r\nWWW-Authenticate: Basic realm="Raspberry Pi VPN"\r\nConnection: close\r\n\r\n');
      socket.destroy();
      return;
    }
    webSockets.handleUpgrade(request, socket, head, (client) => webSockets.emit("connection", client, request));
  });
  webSockets.on("connection", (socket) => {
    const send = async () => {
      if (socket.readyState !== WebSocket.OPEN) return;
      try {
        const [status, logs] = await Promise.all([cachedStatus(), jsonAction("logs", ["80"])]);
        socket.send(JSON.stringify({ type: "status", data: status }));
        socket.send(JSON.stringify({ type: "logs", data: logs }));
      } catch {
      }
    };
    void send();
    const timer = setInterval(send, 5e3);
    socket.on("close", () => clearInterval(timer));
  });
  closeAuthenticatedSockets = () => {
    for (const client of webSockets.clients) client.close(1008, "Credentials changed");
  };
  const host = process.env.DASHBOARD_HOST || "192.168.31.82";
  const port = Number(process.env.DASHBOARD_PORT || 9090);
  await app.listen({ port, host });
}
void bootstrap();
