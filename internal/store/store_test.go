package store

import (
	"testing"
	"time"
)

func TestStoreSwitchHistoryAndActivePointer(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	state, err := st.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	a1, err := UpsertAccount(state, Account{
		Alias:    "pro1",
		Email:    "a@example.com",
		Plan:     "Pro",
		SignedIn: true,
		Quota: &QuotaSnapshot{
			FetchedAt: time.Now().UTC(),
			Groups: []QuotaGroup{{
				Name: "Gemini Models",
				Buckets: []QuotaBucket{
					{Window: "5h", RemainingFraction: 0.88, ResetTime: time.Now().Add(4 * time.Hour).UTC().Format(time.RFC3339)},
					{Window: "weekly", RemainingFraction: 0.26, ResetTime: time.Now().Add(96 * time.Hour).UTC().Format(time.RFC3339)},
				},
			}},
		},
	})
	if err != nil {
		t.Fatalf("UpsertAccount a1: %v", err)
	}
	a2, err := UpsertAccount(state, Account{
		Alias:    "pro2",
		Email:    "b@example.com",
		Plan:     "Pro",
		SignedIn: true,
		Quota: &QuotaSnapshot{
			FetchedAt: time.Now().UTC(),
			Groups: []QuotaGroup{{
				Name: "Gemini Models",
				Buckets: []QuotaBucket{
					{Window: "5h", RemainingFraction: 1.0},
					{Window: "weekly", RemainingFraction: 0.92},
				},
			}},
		},
	})
	if err != nil {
		t.Fatalf("UpsertAccount a2: %v", err)
	}

	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	_, _ = RecordSwitch(state, a1.ID, "manual", base)
	_, _ = RecordSwitch(state, a2.ID, "manual", base.Add(2*time.Minute))
	_, _ = RecordSwitch(state, a1.ID, "manual", base.Add(4*time.Minute))
	_, _ = RecordSwitch(state, a1.ID, "manual", base.Add(5*time.Minute))
	_, _ = RecordSwitch(state, a1.ID, "manual", base.Add(6*time.Minute))

	if err := st.Save(state); err != nil {
		t.Fatalf("Save: %v", err)
	}

	reloaded, err := st.Load()
	if err != nil {
		t.Fatalf("Load reloaded: %v", err)
	}
	gotA1 := FindByAlias(reloaded, "pro1")
	if gotA1 == nil {
		t.Fatal("expected pro1")
	}
	last3 := gotA1.LastNSwitches(3)
	if len(last3) != 3 {
		t.Fatalf("expected 3 switches, got %d", len(last3))
	}
	if !last3[0].Equal(base.Add(6*time.Minute)) || !last3[2].Equal(base.Add(4*time.Minute)) {
		t.Fatalf("unexpected switch order: %v", last3)
	}

	// 高频切换计数：a1->a2 (2m), a2->a1 (4m) 共 2 次跨账号切换
	if cnt := RecentSwitchCount(reloaded, 10*time.Minute, base.Add(7*time.Minute)); cnt != 2 {
		t.Fatalf("expected 2 recent distinct switches, got %d", cnt)
	}

	// 验证 active.json 指针
	ptr, err := st.ReadActivePointer()
	if err != nil || ptr == nil {
		t.Fatalf("ReadActivePointer: %v", err)
	}
	if ptr.Alias != "pro1" || ptr.FiveHourPct == nil || *ptr.FiveHourPct != 88 || ptr.WeeklyPct == nil || *ptr.WeeklyPct != 26 {
		t.Fatalf("unexpected active pointer: %+v", ptr)
	}

	// 验证默认策略（reset）：pro1 有未来 5h 倒计时，应排在未开始倒计时的 pro2 之前
	rankedReset := RankBestAccounts(reloaded, base.Add(7*time.Minute))
	if len(rankedReset) != 2 || rankedReset[0].Account.Alias != "pro1" {
		t.Fatalf("expected pro1 ranked first under default reset strategy, got %+v", rankedReset)
	}

	// 验证 most 策略：pro2 (100%/92%) 应排在 pro1 (88%/26%) 之前
	rankedMost := RankBestAccountsWithStrategy(reloaded, StrategyMost, base.Add(7*time.Minute))
	if len(rankedMost) != 2 || rankedMost[0].Account.Alias != "pro2" {
		t.Fatalf("expected pro2 ranked first under most strategy, got %+v", rankedMost)
	}

	// 验证 weekly 策略：pro2 (7d 92%) 应排在 pro1 (7d 26%) 之前
	rankedWeekly := RankBestAccountsWithStrategy(reloaded, StrategyWeekly, base.Add(7*time.Minute))
	if len(rankedWeekly) != 2 || rankedWeekly[0].Account.Alias != "pro2" {
		t.Fatalf("expected pro2 ranked first under weekly strategy, got %+v", rankedWeekly)
	}
}

func TestBestStrategyResetPriority(t *testing.T) {
	now := time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	st := &State{
		Settings: DefaultSettings(),
		Accounts: []Account{
			{
				ID: "a1", Alias: "exhausted-soon", SignedIn: true,
				Quota: &QuotaSnapshot{Groups: []QuotaGroup{{Name: "Gemini Models", Buckets: []QuotaBucket{
					{Window: "5h", RemainingFraction: 0.0, ResetTime: now.Add(10 * time.Minute).Format(time.RFC3339)},
					{Window: "weekly", RemainingFraction: 0.8, ResetTime: now.Add(2 * time.Hour).Format(time.RFC3339)},
				}}}},
			},
			{
				ID: "a2", Alias: "week-soon-12h", SignedIn: true,
				Quota: &QuotaSnapshot{Groups: []QuotaGroup{{Name: "Gemini Models", Buckets: []QuotaBucket{
					{Window: "5h", RemainingFraction: 0.7, ResetTime: now.Add(4 * time.Hour).Format(time.RFC3339)},
					{Window: "weekly", RemainingFraction: 0.4, ResetTime: now.Add(12 * time.Hour).Format(time.RFC3339)},
				}}}},
			},
			{
				ID: "a3", Alias: "week-later-5d", SignedIn: true,
				Quota: &QuotaSnapshot{Groups: []QuotaGroup{{Name: "Gemini Models", Buckets: []QuotaBucket{
					{Window: "5h", RemainingFraction: 0.4, ResetTime: now.Add(35 * time.Minute).Format(time.RFC3339)},
					{Window: "weekly", RemainingFraction: 0.9, ResetTime: now.Add(120 * time.Hour).Format(time.RFC3339)},
				}}}},
			},
			{
				ID: "a4", Alias: "fresh-idle", SignedIn: true,
				Quota: &QuotaSnapshot{Groups: []QuotaGroup{{Name: "Gemini Models", Buckets: []QuotaBucket{
					{Window: "5h", RemainingFraction: 1.0},
					{Window: "weekly", RemainingFraction: 1.0},
				}}}},
			},
		},
	}

	// 默认 reset 策略：可用前提下，最快周重置（12h）排第 1，5 天后周重置排第 2，未开倒计时排第 3，耗尽排最后
	got := RankBestAccounts(st, now)
	want := []string{"week-soon-12h", "week-later-5d", "fresh-idle", "exhausted-soon"}
	for i, alias := range want {
		if got[i].Account.Alias != alias {
			t.Fatalf("reset rank %d: got %s, want %s", i, got[i].Account.Alias, alias)
		}
	}

	// reset-5h 策略：5h 最快重置（35m）排第 1
	got5h := RankBestAccountsWithStrategy(st, StrategyReset5h, now)
	want5h := []string{"week-later-5d", "week-soon-12h", "fresh-idle", "exhausted-soon"}
	for i, alias := range want5h {
		if got5h[i].Account.Alias != alias {
			t.Fatalf("reset-5h rank %d: got %s, want %s", i, got5h[i].Account.Alias, alias)
		}
	}
}
