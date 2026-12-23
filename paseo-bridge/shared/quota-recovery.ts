import { defineRpc } from "@getpaseo/plugin";
import { z } from "zod";

export const quotaCardKind = "individual-quota-recovery";
export const quotaCard = z.object({
  offerId: z.string(),
  account: z.string(),
  resetAt: z.number().nullable(),
});

const offerInput = z.object({ agentId: z.string().min(1), offerId: z.string().min(1) });
const candidate = z.object({
  id: z.string(),
  alias: z.string(),
  fiveHour: z.number(),
  weekly: z.number(),
  checkedAt: z.string(),
});

export const quotaOptionsRpc = defineRpc({
  name: "quota-recovery.options",
  input: offerInput,
  output: z.object({ accounts: z.array(candidate) }),
});

export const switchQuotaAccountRpc = defineRpc({
  name: "quota-recovery.switch",
  input: offerInput.extend({ accountId: z.string().min(1) }),
  output: z.object({ alias: z.string() }),
});
