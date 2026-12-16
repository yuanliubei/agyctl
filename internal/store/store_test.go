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

	// 验证智能推荐排序：pro2 (100%/92%) 应排在 pro1 (88%/26%) 之前
	ranked := RankBestAccounts(reloaded, base.Add(7*time.Minute))
	if len(ranked) != 2 || ranked[0].Account.Alias != "pro2" {
		t.Fatalf("expected pro2 ranked first, got %+v", ranked)
	}
}
