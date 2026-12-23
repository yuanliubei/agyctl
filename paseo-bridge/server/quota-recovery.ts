import { randomUUID } from "node:crypto";
import fs from "node:fs/promises";
import path from "node:path";
import type { PluginServerContext } from "@getpaseo/plugin/server";
import { quotaCardKind, quotaOptionsRpc, switchQuotaAccountRpc } from "../shared/quota-recovery";
import {
  agyctlHome,
  isAntigravityProvider,
  mergeNoProxyList,
  readActivePointer,
  type ActivePointer,
  type ActiveProxy,
  type PaseoApiLike,
} from "./bridge";

const accountMetadataKey = "agyctl-bridge.session-account";

type Bucket = { window: string; remaining_fraction?: number };
type ProxyBinding = {
  mode?: string;
  node_id?: string;
  node_name?: string;
  local_port?: number;
  passthrough_url?: string;
};
type Account = {
  id: string;
  alias: string;
  signed_in: boolean;
  last_quota_at?: string;
  quota?: { groups?: { name: string; buckets?: Bucket[] }[] };
  proxy?: ProxyBinding;
};
type StateDoc = {
  accounts?: Account[];
  settings?: { no_proxy_extra?: string[] };
};

async function readState(): Promise<StateDoc> {
  return JSON.parse(await fs.readFile(path.join(agyctlHome(), "state.json"), "utf8")) as StateDoc;
}

async function accounts(): Promise<Account[]> {
  return (await readState()).accounts ?? [];
}

function resolveAccountProxy(binding: ProxyBinding | undefined, noProxyExtra?: string[]): ActiveProxy | undefined {
  if (!binding || !binding.mode || binding.mode === "inherit") return undefined;
  if (binding.mode === "direct") return { mode: "direct" };
  if (binding.mode === "node") {
    const proxyUrl = binding.passthrough_url?.trim() || (binding.local_port && binding.local_port > 0 ? `http://127.0.0.1:${binding.local_port}` : "");
    if (!proxyUrl) return undefined;
    return {
      mode: "node",
      node_id: binding.node_id,
      node_name: binding.node_name,
      proxy_url: proxyUrl,
      local_port: binding.local_port,
      no_proxy: mergeNoProxyList(noProxyExtra),
    };
  }
  return undefined;
}

// 只匹配明确的个人额度提示。通用 429、模型限流和授权错误不触发。
export function quotaExhaustion(message: string, now = Date.now()): { resetAt: number | null } | null {
  if (!/\bIndividual quota reached\b/i.test(message)) return null;
  const countdown = /\bResets in\s+((?:\d+\s*[dhms]\s*)+)/i.exec(message)?.[1];
  let seconds = 0;
  for (const [, value, unit] of countdown?.matchAll(/(\d+)\s*([dhms])/gi) ?? []) {
    seconds += Number(value) * ({ d: 86400, h: 3600, m: 60, s: 1 }[unit.toLowerCase()] ?? 0);
  }
  const resetAt = now + seconds * 1000;
  return { resetAt: seconds > 0 && Number.isSafeInteger(resetAt) ? resetAt : null };
}

type Timeline = Awaited<ReturnType<ReturnType<PaseoApiLike["agents"]["ref"]>["timeline"]["refetch"]>>;

function quotaFromTimeline(timeline: Timeline, turnId: string): { resetAt: number | null } | null {
  for (const { item, turnId: entryTurn } of timeline.entries) {
    if (entryTurn !== turnId) continue;
    if (item.type === "error" || (item.type === "notification" && item.level !== "info")) {
      const limit = quotaExhaustion(item.message);
      if (limit) return limit;
    }
    // 有些 ACP 版本把官方额度提示作为一条独立的警告文本输出。
    if (item.type === "assistant_message" &&
        /^⚠\uFE0F?\s*Individual quota reached\. Please upgrade your subscription to increase your limits\.(?:\s+Resets in\s+(?:\d+\s*[dhms]\s*)+\.)?$/i.test(item.text.trim())) {
      return quotaExhaustion(item.text);
    }
  }
  return null;
}

export function cachedCandidates(list: Account[], current: string, model: string | null) {
  const id = model?.toLowerCase() ?? "";
  const pool = id.startsWith("gemini")
    ? "gemini models"
    : /^(claude|gpt)-/.test(id) ? "claude and gpt models" : null;
  if (!pool) return [];
  return list.flatMap((account) => {
    if (!account.signed_in || account.id === current || !account.last_quota_at) return [];
    const group = account.quota?.groups?.find((item) => item.name.toLowerCase() === pool);
    const buckets = group?.buckets ?? [];
    const fiveHour = buckets.find((bucket) => bucket.window === "5h")?.remaining_fraction ?? 0;
    const weekly = buckets.find((bucket) => bucket.window === "weekly")?.remaining_fraction ?? 0;
    if (!(fiveHour > 0 && fiveHour <= 1 && weekly > 0 && weekly <= 1)) return [];
    return [{ id: account.id, alias: account.alias, fiveHour, weekly, checkedAt: account.last_quota_at }];
  }).sort((a, b) => b.checkedAt.localeCompare(a.checkedAt));
}

async function profileOf(id: string): Promise<ActivePointer> {
  const state = await readState();
  const account = (state.accounts ?? []).find((item) => item.id === id && item.signed_in);
  if (!account || !/^[a-zA-Z0-9_-]+$/.test(id)) throw new Error("备用账号已退出登录或被移除");
  const home = path.join(agyctlHome(), "profiles", id, "home");
  if (!(await fs.stat(home).catch(() => null))?.isDirectory()) throw new Error("备用账号的隔离目录不存在");
  return {
    account_id: id,
    alias: account.alias,
    profile_home: home,
    profile_cli_dir: path.join(home, ".gemini", "antigravity-cli"),
    proxy: resolveAccountProxy(account.proxy, state.settings?.no_proxy_extra),
  };
}

function selectionGeneration(active: ActivePointer): string {
  return JSON.stringify([active.account_id, active.switched_at ?? ""]);
}

export async function sessionProfile(active: ActivePointer, metadata: unknown): Promise<ActivePointer> {
  if (!metadata || typeof metadata !== "object" ||
      !("accountId" in metadata) || typeof metadata.accountId !== "string" ||
      !("generation" in metadata) || metadata.generation !== selectionGeneration(active)) return active;
  return profileOf(metadata.accountId);
}

type Offer = { id: string; from: string; generation: string; idOfTurn: string };

export function registerQuotaRecovery(server: PluginServerContext, accountByAgent: Map<string, string>) {
  const offers = new Map<string, Offer>();
  const latestTurn = new Map<string, string | null>();
  const switching = new Set<string>();

  const stopBefore = server.addHook("agent.turn.before", async ({ agent, turnId }) => {
    latestTurn.set(agent.id, turnId);
    offers.delete(agent.id);
  });
  const stopArchive = server.addHook("agent.archive.after", async ({ agent }) => {
    latestTurn.delete(agent.id);
    offers.delete(agent.id);
  });
  const stopAfter = server.addHook("agent.turn.after", async ({ agent, turnId, outcome }, { paseo }) => {
    if (!turnId || (latestTurn.has(agent.id) && latestTurn.get(agent.id) !== turnId) || agent.background || !isAntigravityProvider(agent.provider)) return;
    const from = accountByAgent.get(agent.id);
    if (!from || offers.get(agent.id)?.idOfTurn === turnId) return;

    let limit = outcome.kind === "failed" ? quotaExhaustion(outcome.error.message) : null;
    if (!limit && outcome.kind !== "canceled") {
      const timeline = await paseo.agents.ref(agent.id).timeline.refetch({
        direction: "tail", limit: 1, wholeTurns: true,
      });
      limit = quotaFromTimeline(timeline, turnId);
    }
    if (!limit) return;

    const active = await readActivePointer();
    if (!active || accountByAgent.get(agent.id) !== from || offers.get(agent.id)?.idOfTurn === turnId ||
        (latestTurn.has(agent.id) && latestTurn.get(agent.id) !== turnId)) return;
    const offer = { id: randomUUID(), from, generation: selectionGeneration(active), idOfTurn: turnId };
    offers.set(agent.id, offer);
    try {
      const account = (await accounts()).find((item) => item.id === from);
      if (!account) throw new Error("找不到耗尽额度的托管账号");
      await paseo.agents.ref(agent.id).timeline.append({
        type: "plugin",
        id: offer.id,
        kind: quotaCardKind,
        version: 1,
        data: { offerId: offer.id, account: account.alias, resetAt: limit.resetAt },
      });
    } catch (err) {
      if (offers.get(agent.id) === offer) offers.delete(agent.id);
      throw err;
    }
  });

  function currentOffer(agentId: string, offerId: string, active: ActivePointer | null): Offer {
    const offer = offers.get(agentId);
    if (!offer || offer.id !== offerId || accountByAgent.get(agentId) !== offer.from ||
        !active || offer.generation !== selectionGeneration(active)) {
      throw new Error("这条切换提示已失效");
    }
    return offer;
  }

  server.handle(quotaOptionsRpc, async ({ agentId, offerId }, { paseo }) => {
    const offer = currentOffer(agentId, offerId, await readActivePointer());
    const agent = (await paseo.agents.ref(agentId).refresh())?.agent;
    if (!agent || agent.archivedAt || !isAntigravityProvider(agent.provider)) throw new Error("会话已不可用");
    return { accounts: cachedCandidates(await accounts(), offer.from, agent.model) };
  });

  server.handle(switchQuotaAccountRpc, async ({ agentId, offerId, accountId }, { paseo }) => {
    if (switching.has(agentId)) throw new Error("会话正在切换，请稍候");
    switching.add(agentId);
    const ref = paseo.agents.ref(agentId);
    try {
      const active = await readActivePointer();
      const offer = currentOffer(agentId, offerId, active);
      const target = await profileOf(accountId);
      const list = await accounts();
      const agent = (await ref.refresh())?.agent;
      if (!agent || agent.archivedAt || !isAntigravityProvider(agent.provider) ||
          agent.activeTurn || (agent.status !== "idle" && agent.status !== "error")) {
        throw new Error("请等当前回合结束后再切换");
      }
      if (!cachedCandidates(list, offer.from, agent.model).some((item) => item.id === accountId)) {
        throw new Error("该账号的缓存额度已变化，请重新选择");
      }
      currentOffer(agentId, offerId, await readActivePointer());
      const previous = agent.metadata?.[accountMetadataKey] ?? null;
      await ref.setMetadata({ [accountMetadataKey]: { accountId, generation: offer.generation } });
      try {
        const latest = (await ref.refresh())?.agent;
        if (!latest || latest.activeTurn || (latest.status !== "idle" && latest.status !== "error")) {
          throw new Error("会话刚开始了新回合，请稍后再试");
        }
        currentOffer(agentId, offerId, await readActivePointer());
        const result = await ref.reload();
        if (!result || result.agent.status === "error" || accountByAgent.get(agentId) !== target.account_id) {
          throw new Error("未能确认会话已用备用账号重新打开");
        }
      } catch (err) {
        await ref.setMetadata({ [accountMetadataKey]: previous });
        throw err;
      }
      offers.delete(agentId);
      return { alias: target.alias };
    } finally {
      switching.delete(agentId);
    }
  });

  return () => {
    stopBefore();
    stopArchive();
    stopAfter();
  };
}

export { accountMetadataKey };
