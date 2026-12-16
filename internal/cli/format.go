package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"agyctl/internal/store"
)

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func maskEmail(email string, full bool) string {
	if email == "" {
		return "-"
	}
	if full {
		return email
	}
	at := strings.IndexByte(email, '@')
	if at <= 1 {
		return email
	}
	local := email[:at]
	domain := email[at:]
	if len(local) <= 2 {
		return local[:1] + "*" + domain
	}
	return local[:2] + "***" + domain
}

func formatRelativeAgo(t *time.Time, now time.Time) string {
	if t == nil || t.IsZero() {
		return "never"
	}
	d := now.Sub(*t)
	if d < 0 {
		return "just now"
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

func formatResetCountdown(resetTime string, now time.Time) string {
	if strings.TrimSpace(resetTime) == "" {
		return "-"
	}
	t, err := time.Parse(time.RFC3339, resetTime)
	if err != nil {
		return resetTime
	}
	d := t.Sub(now)
	if d <= 0 {
		return "ready"
	}
	if d.Hours() >= 24 {
		days := int(d.Hours()) / 24
		hrs := int(d.Hours()) % 24
		return fmt.Sprintf("%dd%dh", days, hrs)
	}
	hrs := int(d.Hours())
	mins := int(d.Minutes()) % 60
	if hrs > 0 {
		return fmt.Sprintf("%dh%dm", hrs, mins)
	}
	return fmt.Sprintf("%dm", mins)
}

func formatBucketCompact(b *store.QuotaBucket, now time.Time) string {
	if b == nil {
		return "-"
	}
	pct := int(math.Round(b.RemainingFraction * 100))
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	if b.ResetTime == "" {
		return fmt.Sprintf("%d%%", pct)
	}
	return fmt.Sprintf("%d%% (%s)", pct, formatResetCountdown(b.ResetTime, now))
}

func formatLastNSwitches(acc *store.Account, n int) string {
	list := acc.LastNSwitches(n)
	if len(list) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(list))
	for _, ts := range list {
		parts = append(parts, ts.Local().Format("01-02 15:04"))
	}
	return strings.Join(parts, ", ")
}

func confirmPrompt(question string, defaultYes bool) (bool, error) {
	suffix := "[y/N]"
	if defaultYes {
		suffix = "[Y/n]"
	}
	fmt.Printf("%s %s ", question, suffix)
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && len(line) == 0 {
		return false, err
	}
	ans := strings.ToLower(strings.TrimSpace(line))
	if ans == "" {
		return defaultYes, nil
	}
	return ans == "y" || ans == "yes", nil
}
