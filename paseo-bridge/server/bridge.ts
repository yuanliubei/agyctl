import type { PluginHandlerContext } from "@getpaseo/plugin/server";
import fs from "node:fs/promises";
import http from "node:http";
import os from "node:os";
import path from "node:path";

export const PLUGIN_VERSION = "0.1.0";
const FAKE_SSH_CONNECTION = "127.0.0.1 0 127.0.0.1 0";

export interface ActivePointer {
  account_id: string;
  alias: string;
  email?: string;
  plan?: string;
  switched_at?: string;
  profile_home: string;
  profile_cli_dir: string;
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

export function buildSessionEnv(
  active: ActivePointer,
  currentEnv: Readonly<Record<string, string>> | undefined,
): Record<string, string> {
  return {
    HOME: active.profile_home,
    AGY_CLI_FORCE_FILE_TOKEN_STORAGE: "1",
    SSH_CONNECTION: currentEnv?.SSH_CONNECTION || FAKE_SSH_CONNECTION,
    ANTIGRAVITY_HOME: active.profile_cli_dir,
  };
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
