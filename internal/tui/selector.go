package tui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"agyctl/internal/store"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var (
	titleStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("86"))
	subtitleStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	selectedStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("229")).Background(lipgloss.Color("57"))
	normalStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	activeBadge   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
	dimStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("242"))
	barGoodStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	barWarnStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	barLowStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
)

type selectorModel struct {
	accounts  []store.Account
	activeID  string
	cursor    int
	chosen    *store.Account
	cancelled bool
	now       time.Time
}

func (m selectorModel) Init() tea.Cmd { return nil }

func (m selectorModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "q", "esc":
			m.cancelled = true
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
			}
		case "down", "j":
			if m.cursor < len(m.accounts)-1 {
				m.cursor++
			}
		case "enter":
			if len(m.accounts) > 0 {
				acc := m.accounts[m.cursor]
				m.chosen = &acc
			}
			return m, tea.Quit
		}
	}
	return m, nil
}

func (m selectorModel) View() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("agyctl 交互式切换账号（仅读本地缓存，零网络请求）"))
	b.WriteString("\n")
	b.WriteString(subtitleStyle.Render("↑/↓ 或 j/k 选择 · Enter 切换并热重载 Paseo 空闲会话 · q/Esc 取消"))
	b.WriteString("\n\n")

	for i, acc := range m.accounts {
		cursor := "  "
		if i == m.cursor {
			cursor = "▸ "
		}
		mark := " "
		if acc.ID == m.activeID {
			mark = activeBadge.Render("*")
		}
		plan := acc.Plan
		if plan == "" {
			plan = "-"
		}
		email := acc.Email
		if email == "" {
			email = "(未识别邮箱)"
		}
		header := fmt.Sprintf("%s%s %-14s %-28s [%s]", cursor, mark, acc.Alias, email, plan)
		if i == m.cursor {
			b.WriteString(selectedStyle.Render(header))
		} else {
			b.WriteString(normalStyle.Render(header))
		}
		b.WriteString("\n")

		// 第二行：5h / 7d 进度条与重置倒计时 + 上次查额度时间
		fiveH, weekly, isShared := acc.PrimaryBuckets()
		var quotaLine string
		if isShared {
			quotaLine = "     额度: Workspace / Shared（无 5h 限额）"
		} else if fiveH != nil || weekly != nil {
			quotaLine = fmt.Sprintf("     5h %s  |  7d %s",
				renderBucketBar(fiveH, m.now),
				renderBucketBar(weekly, m.now),
			)
		} else {
			quotaLine = "     额度: 尚未查询（运行 agyctl quota --refresh 获取）"
		}
		lastQ := "never"
		if acc.LastQuotaAt != nil {
			lastQ = relativeAgo(*acc.LastQuotaAt, m.now)
		}
		b.WriteString(dimStyle.Render(quotaLine + "  · 上次查额: " + lastQ))
		b.WriteString("\n")

		// 第三行：最近 3 次切换时间
		switches := acc.LastNSwitches(3)
		if len(switches) > 0 {
			parts := make([]string, 0, len(switches))
			for _, ts := range switches {
				parts = append(parts, ts.Local().Format("01-02 15:04"))
			}
			b.WriteString(dimStyle.Render("     最近切换: " + strings.Join(parts, ", ")))
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// SelectAccount 启动 Bubble Tea 交互式选号界面，返回被选中的账号；用户取消时返回 (nil, nil)。
func SelectAccount(accounts []store.Account, activeID string) (*store.Account, error) {
	if len(accounts) == 0 {
		return nil, nil
	}
	initialCursor := 0
	for i, acc := range accounts {
		if acc.ID == activeID {
			initialCursor = i
			break
		}
	}
	m := selectorModel{
		accounts: accounts,
		activeID: activeID,
		cursor:   initialCursor,
		now:      time.Now(),
	}
	p := tea.NewProgram(m)
	finalModel, err := p.Run()
	if err != nil {
		return nil, err
	}
	res := finalModel.(selectorModel)
	if res.cancelled {
		return nil, nil
	}
	return res.chosen, nil
}

func renderBucketBar(b *store.QuotaBucket, now time.Time) string {
	if b == nil {
		return "-[--------]"
	}
	pct := int(math.Round(b.RemainingFraction * 100))
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	const width = 10
	filled := int(math.Round(float64(pct) / 100.0 * width))
	bar := strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
	styled := barGoodStyle.Render(bar)
	if pct <= 15 {
		styled = barLowStyle.Render(bar)
	} else if pct <= 40 {
		styled = barWarnStyle.Render(bar)
	}
	reset := ""
	if b.ResetTime != "" {
		if t, err := time.Parse(time.RFC3339, b.ResetTime); err == nil {
			d := t.Sub(now)
			if d <= 0 {
				reset = " (已重置)"
			} else if d.Hours() >= 24 {
				days := int(d.Hours()) / 24
				hrs := int(d.Hours()) % 24
				reset = fmt.Sprintf(" (%dd%dh)", days, hrs)
			} else {
				hrs := int(d.Hours())
				mins := int(d.Minutes()) % 60
				reset = fmt.Sprintf(" (%dh%dm)", hrs, mins)
			}
		}
	}
	return fmt.Sprintf("[%s] %3d%%%s", styled, pct, reset)
}

func relativeAgo(t, now time.Time) string {
	d := now.Sub(t)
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
