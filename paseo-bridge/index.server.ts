import type { PluginServerContext } from "@getpaseo/plugin/server";
import {
  buildSessionEnv,
  isAntigravityProvider,
  readActivePointer,
  startBridgeServer,
  type BridgeHandle,
  type PaseoApiLike,
} from "./server/bridge";

export default function contribute(server: PluginServerContext) {
  let hostPaseo: PaseoApiLike | null =
    ((server as unknown as { paseo?: PaseoApiLike }).paseo ?? null);
  const agentAccountMap = new Map<string, string>();

  let bridgeHandle: BridgeHandle | null = null;
  let closed = false;

  void startBridgeServer(() => hostPaseo, agentAccountMap)
    .then(async (handle) => {
      if (closed) {
        await handle.close();
        return;
      }
      bridgeHandle = handle;
    })
    .catch((err: unknown) => {
      console.error("agyctl-bridge: failed to start unix socket server", err);
    });

  const stopOpenHook = server.addHook("agent.open.before", async ({ request }, ctx) => {
    if (ctx?.paseo && !hostPaseo) {
      hostPaseo = ctx.paseo as unknown as PaseoApiLike;
    }
    if (!isAntigravityProvider(request.provider)) {
      return undefined;
    }
    const active = await readActivePointer();
    if (!active) {
      return undefined;
    }
    if (request.agentId) {
      agentAccountMap.set(request.agentId, active.account_id);
    }
    return {
      ...request,
      env: {
        ...request.env,
        ...buildSessionEnv(active, request.env),
      },
    };
  });

  const stopCloseHook = server.addHook("agent.close.after", async ({ agent }) => {
    if (agent?.id) {
      agentAccountMap.delete(agent.id);
    }
  });

  return async () => {
    closed = true;
    stopOpenHook();
    stopCloseHook();
    if (bridgeHandle) {
      await bridgeHandle.close();
      bridgeHandle = null;
    }
  };
}
