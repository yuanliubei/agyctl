import type { PluginHandlerContext } from "@getpaseo/plugin/server";
import { execFile } from "node:child_process";
import fs from "node:fs/promises";
import http from "node:http";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { promisify } from "node:util";

const execFileAsync = promisify(execFile);

export const PLUGIN_VERSION = "0.2.0";
const FAKE_SSH_CONNECTION = "127.0.0.1 0 127.0.0.1 0";
export const PROXY_ENV_KEYS = [
  "HTTP_PROXY",
  "HTTPS_PROXY",
  "ALL_PROXY",
  "http_proxy",
  "https_proxy",
  "all_proxy",
] as const;

export interface ActiveProxy {
  mode: "inherit" | "direct" | "node" | string;
  node_id?: string;
  node_name?: string;
  proxy_url?: string;
  local_port?: number;
  no_proxy?: string[];
}

export interface ActivePointer {
  account_id: string;
  alias: string;
  email?: string;
  plan?: string;
  switched_at?: string;
  profile_home: string;
  profile_cli_dir: string;
  proxy?: ActiveProxy;
}

export type PaseoApiLike = PluginHandlerContext["paseo"];
type AgentSummary = Awaited<ReturnType<PaseoApiLike["agents"]["list"]>>["entries"][number]["agent"];

export function isAntigravityProvider(provider: string | null | undefined): boolean {
  if (!provider) return false;
  const p = provider.trim().toLowerCase();
  return p === "antigravity" || p === "better-paseo-antigravity";
}

export function agyctlHome(): string {
  const custom = process.env.AGYCTL_HOME?.trim();
  if (custom) return path.resolve(custom);
  return path.join(os.homedir(), ".config", "agyctl");
}

export function activePointerPath(): string {
  return path.join(agyctlHome(), "active.json");
}

export function socketPath(): string {
  return path.join(agyctlHome(), "paseo-bridge.sock");
}

export async function readActivePointer(): Promise<ActivePointer | null> {
  try {
    const raw = await fs.readFile(activePointerPath(), "utf8");
    const parsed = JSON.parse(raw) as Partial<ActivePointer>;
    if (!parsed.account_id || !parsed.profile_home || !parsed.profile_cli_dir) {
      return null;
    }
    const stat = await fs.stat(parsed.profile_home).catch(() => null);
    if (!stat?.isDirectory()) return null;
    return parsed as ActivePointer;
  } catch {
    return null;
  }
}

export function mergeNoProxyList(...groups: Array<string | string[] | undefined>): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  const add = (raw: string) => {
    for (const part of raw.split(",")) {
      const item = part.trim();
      if (!item) continue;
      const key = item.toLowerCase();
      if (seen.has(key)) continue;
      seen.add(key);
      out.push(item);
    }
  };
  add("127.0.0.1,localhost,::1");
  for (const g of groups) {
    if (!g) continue;
    if (Array.isArray(g)) {
      for (const item of g) add(item);
    } else {
      add(g);
    }
  }
  return out;
}

export function applySessionEnv(
  active: ActivePointer,
  currentEnv: Readonly<Record<string, string>> | undefined,
): Record<string, string> {
  const next: Record<string, string> = {
    ...(currentEnv ?? {}),
    HOME: active.profile_home,
    AGY_CLI_FORCE_FILE_TOKEN_STORAGE: "1",
    SSH_CONNECTION: currentEnv?.SSH_CONNECTION || FAKE_SSH_CONNECTION,
    ANTIGRAVITY_HOME: active.profile_cli_dir,
  };
  const proxy = active.proxy;
  if (proxy?.mode === "direct") {
    for (const key of PROXY_ENV_KEYS) {
      delete next[key];
    }
  } else if (proxy?.mode === "node" && proxy.proxy_url?.trim()) {
    const url = proxy.proxy_url.trim();
    for (const key of PROXY_ENV_KEYS) {
      next[key] = url;
    }
    const merged = mergeNoProxyList(next.NO_PROXY, next.no_proxy, proxy.no_proxy).join(",");
    next.NO_PROXY = merged;
    next.no_proxy = merged;
  }
  return next;
}

export function buildSessionEnv(
  active: ActivePointer,
  currentEnv: Readonly<Record<string, string>> | undefined,
): Record<string, string> {
  return applySessionEnv(active, currentEnv);
}

export async function probeTcpEndpoint(host: string, port: number, timeoutMs = 400): Promise<boolean> {
  if (!host || !Number.isInteger(port) || port <= 0) return false;
  return new Promise((resolve) => {
    const socket = net.createConnection({ host, port });
    let settled = false;
    const finish = (ok: boolean) => {
      if (settled) return;
      settled = true;
      socket.destroy();
      resolve(ok);
    };
    socket.setTimeout(timeoutMs, () => finish(false));
    socket.once("connect", () => finish(true));
    socket.once("error", () => finish(false));
  });
}

function parseProxyHostPort(proxy: ActiveProxy): { host: string; port: number } | null {
  if (proxy.proxy_url) {
    try {
      const u = new URL(proxy.proxy_url);
      const port = Number(u.port || (u.protocol === "https:" ? 443 : u.protocol.startsWith("socks") ? 1080 : 80));
      if (u.hostname && port > 0) return { host: u.hostname, port };
    } catch {
      return null;
    }
  }
  if (proxy.local_port && proxy.local_port > 0) {
    return { host: "127.0.0.1", port: proxy.local_port };
  }
  return null;
}

async function tryStartManagedProxy(): Promise<void> {
  const candidates = [
    process.env.AGYCTL_BIN?.trim(),
    path.join(os.homedir(), ".local", "bin", "agyctl"),
    "agyctl",
  ].filter((v): v is string => Boolean(v));
  for (const bin of candidates) {
    try {
      await execFileAsync(bin, ["proxy", "up"], {
        timeout: 10_000,
        env: { ...process.env, AGYCTL_HOME: agyctlHome() },
      });
      return;
    } catch {
      // 尝试下一个候选路径
    }
  }
}

export async function ensureSessionProxyReady(active: ActivePointer): Promise<void> {
  const proxy = active.proxy;
  if (!proxy || proxy.mode !== "node") return;
  const target = parseProxyHostPort(proxy);
  if (!target) {
    throw new Error(`账号 ${active.alias} 的固定代理配置无效（Fail-Closed 已阻止启动）`);
  }
  if (await probeTcpEndpoint(target.host, target.port)) return;
  if (proxy.local_port && proxy.local_port > 0) {
    await tryStartManagedProxy();
    if (await probeTcpEndpoint(target.host, target.port, 600)) return;
  }
  const label = proxy.node_name || proxy.proxy_url || `127.0.0.1:${proxy.local_port}`;
  throw new Error(
    `账号 ${active.alias} 绑定的代理节点 ${label} 未就绪（Fail-Closed 已拦截启动以防泄露本机 IP，请运行 agyctl proxy up）`,
  );
}

function isBusy(agent: AgentSummary): boolean {
  return Boolean(agent.activeTurn) || agent.status === "running" || agent.status === "initializing";
}

async function listLiveAntigravityAgents(paseo: PaseoApiLike): Promise<AgentSummary[]> {
  const agents = new Map<string, AgentSummary>();
  let cursor: string | undefined;
  do {
    const { entries, pageInfo } = await paseo.agents.list({
      page: { limit: 100, cursor },
      filter: { statuses: ["idle", "running", "initializing", "error"] },
    });
    for (const { agent } of entries) {
      if (!agent.archivedAt && agent.status !== "closed" && isAntigravityProvider(agent.provider)) {
        agents.set(agent.id, agent);
      }
    }
    cursor = pageInfo.nextCursor ?? undefined;
  } while (cursor);
  return Array.from(agents.values());
}

function sendJson(res: http.ServerResponse, statusCode: number, body: unknown): void {
  const payload = JSON.stringify(body);
  res.writeHead(statusCode, {
    "Content-Type": "application/json; charset=utf-8",
    "Content-Length": Buffer.byteLength(payload),
  });
  res.end(payload);
}

async function readJsonBody<T>(req: http.IncomingMessage): Promise<T> {
  const chunks: Buffer[] = [];
  let total = 0;
  for await (const chunk of req) {
    const buf = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk);
    total += buf.length;
    if (total > 256 * 1024) {
      throw new Error("request body too large");
    }
    chunks.push(buf);
  }
  if (chunks.length === 0) return {} as T;
  return JSON.parse(Buffer.concat(chunks).toString("utf8")) as T;
}

export interface BridgeHandle {
  close: () => Promise<void>;
}

export async function startBridgeServer(
  getPaseo: () => PaseoApiLike | null,
  agentAccountMap: Map<string, string>,
): Promise<BridgeHandle> {
  const dir = agyctlHome();
  await fs.mkdir(dir, { recursive: true, mode: 0o700 });
  const sock = socketPath();
  await fs.rm(sock, { force: true }).catch(() => undefined);

  const server = http.createServer(async (req, res) => {
    try {
      const url = new URL(req.url ?? "/", "http://unix");
      const paseo = getPaseo();

      if (req.method === "GET" && url.pathname === "/status") {
        const active = await readActivePointer();
        sendJson(res, 200, {
          ok: true,
          plugin_version: PLUGIN_VERSION,
          active_alias: active?.alias ?? "",
          active_account_id: active?.account_id ?? "",
          paseo_ready: Boolean(paseo),
        });
        return;
      }

      if (!paseo) {
        sendJson(res, 503, { error: "paseo api not ready yet" });
        return;
      }

      if (req.method === "GET" && url.pathname === "/agents") {
        const agents = await listLiveAntigravityAgents(paseo);
        sendJson(res, 200, {
          agents: agents.map((a) => ({
            id: a.id,
            title: a.title ?? "",
            provider: a.provider ?? "",
            status: a.status ?? "",
            busy: isBusy(a),
            active_account: agentAccountMap.get(a.id) ?? "",
          })),
        });
        return;
      }

      if (req.method === "POST" && url.pathname === "/reload") {
        const body = await readJsonBody<{ agent_id?: string; reason?: string }>(req);
        const targetId = body.agent_id?.trim() ?? "";
        const live = await listLiveAntigravityAgents(paseo);
        const targets = targetId ? live.filter((a) => a.id === targetId) : live;

        let reloaded = 0;
        let skippedBusy = 0;
        let failed = 0;
        const items: Array<{ id: string; title: string; action: string; error?: string }> = [];

        for (const agent of targets) {
          const title = agent.title ?? "";
          if (isBusy(agent)) {
            skippedBusy++;
            items.push({ id: agent.id, title, action: "skipped_busy" });
            continue;
          }
          try {
            const ref = paseo.agents.ref(agent.id);
            const current = (await ref.refresh())?.agent;
            if (!current || current.archivedAt || !isAntigravityProvider(current.provider)) {
              throw new Error("会话已不可用");
            }
            if (isBusy(current) || current.status !== "idle") {
              skippedBusy++;
              items.push({ id: agent.id, title, action: "skipped_busy" });
              continue;
            }
            const result = await ref.reload();
            if (!result || result.agent.status === "error") throw new Error("会话重载失败");
            reloaded++;
            items.push({ id: agent.id, title, action: "reloaded" });
          } catch (err) {
            failed++;
            items.push({
              id: agent.id,
              title,
              action: "error",
              error: err instanceof Error ? err.message : String(err),
            });
          }
        }

        sendJson(res, 200, {
          reloaded,
          skipped_busy: skippedBusy,
          failed,
          items,
        });
        return;
      }

      sendJson(res, 404, { error: "not found" });
    } catch (err) {
      sendJson(res, 500, { error: err instanceof Error ? err.message : String(err) });
    }
  });

  await new Promise<void>((resolve, reject) => {
    server.once("error", reject);
    server.listen(sock, () => {
      server.off("error", reject);
      resolve();
    });
  });
  await fs.chmod(sock, 0o600).catch(() => undefined);

  return {
    close: async () => {
      await new Promise<void>((resolve) => server.close(() => resolve()));
      await fs.rm(sock, { force: true }).catch(() => undefined);
    },
  };
}
