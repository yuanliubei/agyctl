import { useState } from "react";
import { useMutation } from "@tanstack/react-query";
import { Pressable, Text, View } from "react-native";
import { useRpc, type PluginTimelineItemProps } from "@getpaseo/plugin/client";
import { quotaCard, quotaOptionsRpc, switchQuotaAccountRpc } from "../shared/quota-recovery";
import type { z } from "zod";

export function QuotaRecoveryCard({ agentId, item, theme }: PluginTimelineItemProps<z.infer<typeof quotaCard>>) {
  const { offerId, account, resetAt } = item.data;
  const options = useRpc(quotaOptionsRpc);
  const switchAccount = useRpc(switchQuotaAccountRpc);
  const [success, setSuccess] = useState<string>();
  const choices = useMutation({ mutationFn: () => options({ agentId, offerId }) });
  const recover = useMutation({
    mutationFn: (accountId: string) => switchAccount({ agentId, offerId, accountId }),
    onSuccess: ({ alias }) => setSuccess(alias),
  });
  const fg = theme.colors.foreground;
  const muted = theme.colors.foregroundMuted;
  const action = { paddingVertical: 8, paddingHorizontal: 12, borderWidth: 1, borderColor: muted, borderRadius: 6 };

  return (
    <View style={{ gap: 8, padding: 12, borderRadius: 8, backgroundColor: theme.colors.surface1 }}>
      <Text style={{ color: fg, fontWeight: "600" }}>个人额度已耗尽 · {account}</Text>
      {resetAt !== null && <Text style={{ color: muted }}>预计重置时间 {new Date(resetAt).toLocaleString()}</Text>}
      {success ? (
        <Text style={{ color: fg }}>已用 {success} 恢复此会话。可以继续输入。</Text>
      ) : (
        <>
          <Pressable accessibilityRole="button" disabled={choices.isPending || recover.isPending} style={action} onPress={() => choices.mutate()}>
            <Text style={{ color: fg }}>{choices.isPending ? "正在读取缓存…" : "查看备用账号"}</Text>
          </Pressable>
          {choices.data && (
            <Text style={{ color: muted }}>
              {choices.data.accounts.length
                ? "下列余量来自缓存。确认后重开此会话，你可以接着输入。"
                : "缓存里没有当前模型额度池仍有余量的备用账号。"}
            </Text>
          )}
          {choices.data?.accounts.map((option) => (
            <Pressable key={option.id} accessibilityRole="button" disabled={recover.isPending} style={action} onPress={() => recover.mutate(option.id)}>
              <Text style={{ color: fg }}>{recover.isPending && recover.variables === option.id ? "正在切换…" : `切换到 ${option.alias} 并恢复`}</Text>
              <Text style={{ color: muted }}>5 小时 {Math.round(option.fiveHour * 100)}% · 每周 {Math.round(option.weekly * 100)}% · {new Date(option.checkedAt).toLocaleString()}</Text>
            </Pressable>
          ))}
          {(recover.error || choices.error) && <Text accessibilityLiveRegion="polite" style={{ color: fg }}>{(recover.error ?? choices.error)?.message}</Text>}
        </>
      )}
    </View>
  );
}
