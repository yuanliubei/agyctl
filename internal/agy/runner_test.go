package agy

import (
	"testing"
	"time"
)

func TestParseUsageJSON(t *testing.T) {
	raw := []byte(`{"status":"SUCCESS","response":"Gemini Models\tWeekly\t26%","command":{"name":"usage","data":{"description":"desc","groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.2575,"reset_time":"2026-12-21T02:15:15Z"},{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.8805,"reset_time":"2026-12-16T12:26:09Z"}]},{"name":"Claude and GPT models","buckets":[{"id":"3p-weekly","window":"weekly","remaining_fraction":1}]}]}}}`)
	snap, plan, err := ParseUsageJSON(raw, time.Now().UTC())
	if err != nil {
		t.Fatalf("ParseUsageJSON: %v", err)
	}
	if plan != "Pro/Ultra" {
		t.Fatalf("expected Pro/Ultra, got %q", plan)
	}
	if len(snap.Groups) != 2 || len(snap.Groups[0].Buckets) != 2 {
		t.Fatalf("unexpected groups: %+v", snap.Groups)
	}
}
