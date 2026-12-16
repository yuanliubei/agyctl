package cli

import (
	"testing"

	"agyctl/internal/store"
)

func TestResolveRefreshTargets(t *testing.T) {
	st := &store.State{
		ActiveAccountID: "a1",
		Accounts: []store.Account{
			{ID: "a1", Alias: "pro1", Email: "a@example.com", SignedIn: true},
			{ID: "a2", Alias: "pro2", Email: "b@example.com", SignedIn: true},
		},
	}

	// 无参数默认只刷当前激活账号（最小范围原则）
	gotDefault, err := resolveRefreshTargets(st, nil, false)
	if err != nil || len(gotDefault) != 1 || gotDefault[0].Alias != "pro1" {
		t.Fatalf("default targets: %+v, err=%v", gotDefault, err)
	}

	// 指定账号去重
	gotNamed, err := resolveRefreshTargets(st, []string{"pro2", "b@example.com"}, false)
	if err != nil || len(gotNamed) != 1 || gotNamed[0].Alias != "pro2" {
		t.Fatalf("named targets: %+v, err=%v", gotNamed, err)
	}

	// --all 选中全部
	gotAll, err := resolveRefreshTargets(st, nil, true)
	if err != nil || len(gotAll) != 2 {
		t.Fatalf("all targets: %+v, err=%v", gotAll, err)
	}

	// 同时传账号和 --all 报错
	if _, err := resolveRefreshTargets(st, []string{"pro1"}, true); err == nil {
		t.Fatal("expected error when both args and --all provided")
	}
}

func TestIsRiskOrRateLimitError(t *testing.T) {
	if !isRiskOrRateLimitError("HTTP 429 Too Many Requests") {
		t.Fatal("expected 429 detected")
	}
	if !isRiskOrRateLimitError("rpc error: code = PermissionDenied PERMISSION_DENIED") {
		t.Fatal("expected PERMISSION_DENIED detected")
	}
	if isRiskOrRateLimitError("context deadline exceeded") {
		t.Fatal("timeout should not match risk keyword")
	}
}
