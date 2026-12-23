import type { PluginClientContext } from "@getpaseo/plugin/client";
import { QuotaRecoveryCard } from "./client/quota-recovery";
import { quotaCard, quotaCardKind } from "./shared/quota-recovery";

export default function contribute(client: PluginClientContext) {
  return client.addTimelineRenderer({ kind: quotaCardKind, version: 1, schema: quotaCard, Component: QuotaRecoveryCard });
}
