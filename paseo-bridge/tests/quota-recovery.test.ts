import assert from "node:assert/strict";
import fs from "node:fs/promises";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import type { PluginServerContext } from "@getpaseo/plugin/server";
import { applySessionEnv, ensureSessionProxyReady, readActivePointer } from "../server/bridge";
import { accountMetadataKey, cachedCandidates, quotaExhaustion, registerQuotaRecovery, sessionProfile } from "../server/quota-recovery";
import { quotaOptionsRpc, switchQuotaAccountRpc } from "../shared/quota-recovery";

const exhausted = "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 3h1m36s.";
const knownQuota = {
  groups: [{ name: "Gemini Models", buckets: [
    { window: "5h", remaining_fraction: 0.8 },
    { window: "weekly", remaining_fraction: 0.5 },
  ] }],
};

test("只识别个人额度耗尽并解析倒计时", () => {
  assert.deepEqual(quotaExhaustion(exhausted, 1000), { resetAt: 10_897_000 });
  assert.deepEqual(quotaExhaustion("Individual quota reached"), { resetAt: null });
  assert.equal(quotaExhaustion("HTTP 429 Too Many Requests"), null);
  assert.equal(quotaExhaustion("403 Permission denied"), null);
});

test("候选只使用当前模型对应额度池的已登录账号", () => {
  const spare = { id: "spare", alias: "Spare", signed_in: true, last_quota_at: "2026-12-22T10:00:00Z", quota: knownQuota };
  const list = [spare, { ...spare, id: "signed-out", signed_in: false }, { ...spare, id: "current" }];
  assert.deepEqual(cachedCandidates(list, "current", "gemini-4-neon").map(({ id }) => id), ["spare"]);
  assert.deepEqual(cachedCandidates(list, "current", "claude-opus-5-5"), []);
});

test("确认后仅重载目标会话，失败恢复原配置，全局 use 作废会话覆盖", async (t) => {
  const home = await fs.mkdtemp(path.join(os.tmpdir(), "agyctl-recovery-"));
  const previousHome = process.env.AGYCTL_HOME;
  process.env.AGYCTL_HOME = home;
  t.after(async () => {
    if (previousHome === undefined) delete process.env.AGYCTL_HOME;
    else process.env.AGYCTL_HOME = previousHome;
    await fs.rm(home, { recursive: true, force: true });
  });

  const active = {
    account_id: "primary", alias: "Primary",
    profile_home: path.join(home, "profiles", "primary", "home"),
    profile_cli_dir: path.join(home, "profiles", "primary", "home", ".gemini", "antigravity-cli"),
    switched_at: "2026-12-22T10:00:00Z",
  };
  const activePath = path.join(home, "active.json");
  await fs.writeFile(activePath, JSON.stringify(active));
  await fs.mkdir(active.profile_home, { recursive: true });
  await fs.mkdir(path.join(home, "profiles", "spare", "home"), { recursive: true });
  await fs.writeFile(path.join(home, "state.json"), JSON.stringify({ accounts: [
    { id: "primary", alias: "Primary", signed_in: true },
    { id: "spare", alias: "Spare", signed_in: true, last_quota_at: active.switched_at, quota: knownQuota },
  ] }));

  type Callback = (...args: any[]) => Promise<any>;
  const hooks = new Map<string, Callback>();
  const rpcs = new Map<string, Callback>();
  const accountByAgent = new Map([["agent", "primary"], ["other", "primary"]]);
  const server = {
    addHook(name: string, handler: Callback) { hooks.set(name, handler); return () => hooks.delete(name); },
    handle(contract: { name: string }, handler: Callback) { rpcs.set(contract.name, handler); },
  } as unknown as PluginServerContext;
  const agent = {
    id: "agent", provider: "better-paseo-antigravity", status: "idle", activeTurn: null,
    model: "gemini-4-neon", metadata: {} as Record<string, unknown>,
  };
  const cards: { data: { offerId: string; resetAt: number } }[] = [];
  let reloads = 0;
  let fail = false;
  const ref = {
    refresh: async () => ({ agent }),
    setMetadata: async (patch: Record<string, unknown>) => { Object.assign(agent.metadata, patch); },
    reload: async () => {
      reloads++;
      if (fail) throw new Error("模拟重载失败");
      const selected = await sessionProfile((await readActivePointer())!, agent.metadata[accountMetadataKey]);
      accountByAgent.set(agent.id, selected.account_id);
      return { agent };
    },
    timeline: {
      append: async (item: (typeof cards)[number]) => { cards.push(item); },
      refetch: async () => ({ entries: [{ turnId: "turn", item: { type: "assistant_message", text: exhausted } }] }),
    },
  };
  const context = { paseo: { agents: { ref(id: string) { assert.equal(id, "agent"); return ref; } } } };
  registerQuotaRecovery(server, accountByAgent);
  await hooks.get("agent.turn.before")!({ agent, turnId: "turn" }, context);
  await hooks.get("agent.turn.after")!({ agent, turnId: "turn", outcome: { kind: "completed" } }, context);
  assert.equal(cards.length, 1);
  assert.ok(cards[0].data.resetAt > Date.now());
  assert.equal(reloads, 0);
  const input = { agentId: "agent", offerId: cards[0].data.offerId };
  const switchAccount = rpcs.get(switchQuotaAccountRpc.name)!;
  assert.deepEqual((await rpcs.get(quotaOptionsRpc.name)!(input, context)).accounts.map((item: { id: string }) => item.id), ["spare"]);
  await assert.rejects(switchAccount({ ...input, accountId: "primary" }, context), /额度已变化/);
  agent.status = "running";
  await assert.rejects(switchAccount({ ...input, accountId: "spare" }, context), /当前回合/);
  assert.equal(reloads, 0);
  agent.status = "idle";
  fail = true;
  await assert.rejects(switchAccount({ ...input, accountId: "spare" }, context), /模拟重载失败/);
  assert.equal(agent.metadata[accountMetadataKey], null);
  fail = false;
  assert.deepEqual(await switchAccount({ ...input, accountId: "spare" }, context), { alias: "Spare" });
  assert.equal(reloads, 2);
  assert.deepEqual([...accountByAgent], [["agent", "spare"], ["other", "primary"]]);
  assert.deepEqual(JSON.parse(await fs.readFile(activePath, "utf8")), active);
  await assert.rejects(switchAccount({ ...input, accountId: "spare" }, context), /已失效/);

  const effective = await sessionProfile(active, agent.metadata[accountMetadataKey]);
  assert.equal(effective.account_id, "spare");
  const changed = await sessionProfile({ ...active, switched_at: "2026-12-22T11:00:00Z" }, agent.metadata[accountMetadataKey]);
  assert.equal(changed.account_id, "primary");
});

test("账号级代理注入、direct 清理、NO_PROXY 放行及 Fail-Closed 校验", async (t) => {
  const server = net.createServer();
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", () => resolve()));
  const livePort = (server.address() as net.AddressInfo).port;
  t.after(() => new Promise<void>((resolve) => server.close(() => resolve())));

  const deadServer = net.createServer();
  await new Promise<void>((resolve) => deadServer.listen(0, "127.0.0.1", () => resolve()));
  const deadPort = (deadServer.address() as net.AddressInfo).port;
  await new Promise<void>((resolve) => deadServer.close(() => resolve()));

  const baseProfile = {
    account_id: "work",
    alias: "Work",
    profile_home: "/tmp/work-home",
    profile_cli_dir: "/tmp/work-home/.gemini/antigravity-cli",
  };

  // node 模式：覆写 6 个代理变量并强放行本机回环
  const nodeProfile = {
    ...baseProfile,
    proxy: {
      mode: "node",
      node_name: "US-01",
      proxy_url: `http://127.0.0.1:${livePort}`,
      local_port: livePort,
      no_proxy: ["127.0.0.1", "localhost", "::1", ".corp.local"],
    },
  };
  await ensureSessionProxyReady(nodeProfile);
  const nodeEnv = applySessionEnv(nodeProfile, { http_proxy: "http://127.0.0.1:7897", NO_PROXY: "internal.lan" });
  assert.equal(nodeEnv.HTTP_PROXY, `http://127.0.0.1:${livePort}`);
  assert.equal(nodeEnv.https_proxy, `http://127.0.0.1:${livePort}`);
  assert.equal(nodeEnv.ALL_PROXY, `http://127.0.0.1:${livePort}`);
  assert.match(nodeEnv.NO_PROXY, /127\.0\.0\.1/);
  assert.match(nodeEnv.NO_PROXY, /localhost/);
  assert.match(nodeEnv.NO_PROXY, /internal\.lan/);
  assert.match(nodeEnv.no_proxy, /\.corp\.local/);

  // direct 模式：清空宿主机所有代理变量
  const directEnv = applySessionEnv(
    { ...baseProfile, proxy: { mode: "direct" } },
    { HTTP_PROXY: "http://127.0.0.1:7897", https_proxy: "http://127.0.0.1:7897", KEEP: "yes" },
  );
  assert.equal("HTTP_PROXY" in directEnv, false);
  assert.equal("https_proxy" in directEnv, false);
  assert.equal(directEnv.KEEP, "yes");

  // Fail-Closed：端口未监听且无可用 agyctl 拉起时必须抛错阻断
  const prevBin = process.env.AGYCTL_BIN;
  process.env.AGYCTL_BIN = "/nonexistent/agyctl";
  t.after(() => {
    if (prevBin === undefined) delete process.env.AGYCTL_BIN;
    else process.env.AGYCTL_BIN = prevBin;
  });
  await assert.rejects(
    ensureSessionProxyReady({
      ...baseProfile,
      proxy: { mode: "node", node_name: "DeadNode", proxy_url: `http://127.0.0.1:${deadPort}` },
    }),
    /Fail-Closed/,
  );

  // 额度切换备用账号时应同步读取备用账号自己的代理端口
  const home = await fs.mkdtemp(path.join(os.tmpdir(), "agyctl-spare-proxy-"));
  const prevHome = process.env.AGYCTL_HOME;
  process.env.AGYCTL_HOME = home;
  t.after(async () => {
    if (prevHome === undefined) delete process.env.AGYCTL_HOME;
    else process.env.AGYCTL_HOME = prevHome;
    await fs.rm(home, { recursive: true, force: true });
  });
  await fs.mkdir(path.join(home, "profiles", "spare", "home"), { recursive: true });
  await fs.writeFile(
    path.join(home, "state.json"),
    JSON.stringify({
      accounts: [
        {
          id: "spare",
          alias: "Spare",
          signed_in: true,
          proxy: { mode: "node", node_id: "n2", node_name: "JP-02", local_port: 28102 },
        },
      ],
      settings: { no_proxy_extra: [".private.lan"] },
    }),
  );
  const active = { ...baseProfile, switched_at: "2026-12-23T00:00:00Z" };
  const resolved = await sessionProfile(active, {
    accountId: "spare",
    generation: JSON.stringify([active.account_id, active.switched_at]),
  });
  assert.equal(resolved.account_id, "spare");
  assert.equal(resolved.proxy?.proxy_url, "http://127.0.0.1:28102");
  assert.ok(resolved.proxy?.no_proxy?.includes(".private.lan"));
});
