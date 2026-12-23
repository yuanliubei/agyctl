package tui

import (
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"agyctl/internal/store"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var (
	titleStyle    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("86"))
	subtitleStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("244"))
	headerStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("246"))
	selectedStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("229")).Background(lipgloss.Color("57"))
	normalStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	activeBadge   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("42"))
	bestBadge     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("214"))
	dimStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("242"))
	barGoodStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("42"))
	barWarnStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("214"))
	barLowStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	previewBox    = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(lipgloss.Color("63")).
			Padding(0, 1)
	previewLabel = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("81"))
)

type selectorModel struct {
	action     string
	accounts   []store.Account
	activeID   string
	bestID     string
	bestReason map[string]string
	cursor     int
	offset     int
	width      int
	height     int
	chosen     *store.Account
	cancelled  bool
	now        time.Time
}

func (m selectorModel) Init() tea.Cmd { return nil }

func (m selectorModel) visibleRows() int {
	// 预留标题(3行) + 表头(1行) + 详情预览卡片(约13行)
	if m.height <= 0 {
		return 8
	}
	avail := m.height - 17
	if avail < 4 {
		avail = 4
	}
	if avail > 14 {
		avail = 14
	}
	return avail
}

func (m *selectorModel) adjustScroll() {
	rows := m.visibleRows()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+rows {
		m.offset = m.cursor - rows + 1
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func (m selectorModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.adjustScroll()
	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "q", "esc":
			m.cancelled = true
			return m, tea.Quit
		case "up", "k":
			if m.cursor > 0 {
				m.cursor--
				m.adjustScroll()
			}
		case "down", "j":
			if m.cursor < len(m.accounts)-1 {
				m.cursor++
				m.adjustScroll()
			}
		case "pgup":
			m.cursor -= m.visibleRows()
			if m.cursor < 0 {
				m.cursor = 0
			}
			m.adjustScroll()
		case "pgdown":
			m.cursor += m.visibleRows()
			if m.cursor >= len(m.accounts) {
				m.cursor = len(m.accounts) - 1
			}
			m.adjustScroll()
		case "g", "home":
			m.cursor = 0
			m.adjustScroll()
		case "G", "end":
			m.cursor = len(m.accounts) - 1
			m.adjustScroll()
		case "b":
			// 快捷跳转到推荐账号（最快周重置）
			if m.bestID != "" {
				for i, acc := range m.accounts {
					if acc.ID == m.bestID {
						m.cursor = i
						m.adjustScroll()
						break
					}
				}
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
	b.WriteString(titleStyle.Render("agyctl 交互式选号与实时预览（纯读本地缓存，零网络请求）"))
	b.WriteString("\n")
	b.WriteString(subtitleStyle.Render("↑/↓ 或 j/k 移动预览 · b 跳到推荐号 · Enter " + m.action + " · q/Esc 取消"))
	b.WriteString("\n\n")

	// 顶部：紧凑单行总览表（可滚动窗口，多账号不溢屏）
	b.WriteString(headerStyle.Render(fmt.Sprintf("   %-14s %-9s %-18s %-18s %-10s %s",
		"ALIAS", "PLAN", "5H (RESET)", "7D (RESET)", "LAST QUOTA", "TAG")))
	b.WriteString("\n")

	rows := m.visibleRows()
	end := m.offset + rows
	if end > len(m.accounts) {
		end = len(m.accounts)
	}
	for i := m.offset; i < end; i++ {
		acc := m.accounts[i]
		cursor := " "
		if i == m.cursor {
			cursor = "▸"
		}
		mark := " "
		if acc.ID == m.activeID {
			mark = "*"
		}
		plan := acc.Plan
		if plan == "" {
			plan = "-"
		}
		fiveH, weekly, isShared := acc.PrimaryBuckets()
		f5, f7 := "-", "-"
		if !acc.SignedIn {
			f5, f7 = "未登录", "未登录"
		} else if isShared {
			f5, f7 = "Shared", "Shared"
		} else {
			f5 = compactBucket(fiveH, m.now)
			f7 = compactBucket(weekly, m.now)
		}
		lastQ := "never"
		if acc.LastQuotaAt != nil {
			lastQ = relativeAgo(*acc.LastQuotaAt, m.now)
		}
		tag := ""
		if acc.ID == m.activeID && acc.ID == m.bestID {
			tag = "[当前][推荐]"
		} else if acc.ID == m.activeID {
			tag = "[当前]"
		} else if acc.ID == m.bestID {
			tag = "[推荐]"
		}

		line := fmt.Sprintf("%s%s %-14s %-9s %-18s %-18s %-10s %s",
			cursor, mark,
			truncate(acc.Alias, 14),
			truncate(plan, 9),
			truncate(f5, 18),
			truncate(f7, 18),
			truncate(lastQ, 10),
			tag,
		)
		if i == m.cursor {
			b.WriteString(selectedStyle.Render(line))
		} else {
			b.WriteString(normalStyle.Render(line))
		}
		b.WriteString("\n")
	}

	if len(m.accounts) > rows {
		b.WriteString(dimStyle.Render(fmt.Sprintf("   显示 %d-%d / 共 %d 个账号（PgUp/PgDn 翻页）", m.offset+1, end, len(m.accounts))))
		b.WriteString("\n")
	}

	// 底部：当前高亮账号的完整详情预览卡片
	if len(m.accounts) > 0 {
		b.WriteString("\n")
		b.WriteString(m.renderPreviewCard(m.accounts[m.cursor]))
		b.WriteString("\n")
	}
	return b.String()
}

func (m selectorModel) renderPreviewCard(acc store.Account) string {
	var p strings.Builder

	// 第 1 行：身份头
	badges := []string{}
	if acc.ID == m.activeID {
		badges = append(badges, activeBadge.Render("● 当前默认"))
	}
	if acc.ID == m.bestID {
		badges = append(badges, bestBadge.Render("★ 推荐（最快周重置）"))
	}
	if !acc.SignedIn {
		badges = append(badges, barLowStyle.Render("✗ 未登录"))
	}
	email := acc.Email
	if email == "" {
		email = "(未识别邮箱)"
	}
	plan := acc.Plan
	if plan == "" {
		plan = "Unknown"
	}
	p.WriteString(fmt.Sprintf("%s %s (%s) [%s]", previewLabel.Render("账号预览:"), acc.Alias, email, plan))
	if len(badges) > 0 {
		p.WriteString("  " + strings.Join(badges, "  "))
	}
	p.WriteString("\n")

	if acc.Note != "" {
		p.WriteString(dimStyle.Render("备注: ") + acc.Note + "\n")
	}
	if acc.Proxy != nil && acc.Proxy.EffectiveMode() != store.ProxyModeInherit {
		switch acc.Proxy.EffectiveMode() {
		case store.ProxyModeDirect:
			p.WriteString(dimStyle.Render("固定代理: ") + "direct（强制直连）\n")
		case store.ProxyModeNode:
			endpoint := acc.Proxy.PassthroughURL
			if endpoint == "" && acc.Proxy.LocalPort > 0 {
				endpoint = fmt.Sprintf("http://127.0.0.1:%d", acc.Proxy.LocalPort)
			}
			p.WriteString(fmt.Sprintf("%s%s (%s)\n", dimStyle.Render("固定代理: "), acc.Proxy.NodeName, endpoint))
		}
	}
	if reason := m.bestReason[acc.ID]; reason != "" {
		p.WriteString(dimStyle.Render("推荐评估: ") + reason + "\n")
	}

	// 额度池明细（展示 Gemini Models 与 Claude/GPT 等全部额度池）
	if acc.Quota == nil {
		p.WriteString(dimStyle.Render("额度明细: ") + "尚无本地缓存（运行 `agyctl quota " + acc.Alias + " --refresh` 拉取）\n")
	} else if acc.Quota.IsShared {
		p.WriteString(dimStyle.Render("额度明细: ") + "Workspace / Shared（无消费者 5h / 每周重置桶）\n")
	} else {
		for _, g := range acc.Quota.Groups {
			var b5, b7 *store.QuotaBucket
			for i := range g.Buckets {
				switch g.Buckets[i].Window {
				case "5h":
					b5 = &g.Buckets[i]
				case "weekly":
					b7 = &g.Buckets[i]
				}
			}
			p.WriteString(fmt.Sprintf("%s\n", previewLabel.Render("• "+g.Name)))
			if b5 != nil {
				p.WriteString(fmt.Sprintf("   5h: %s\n", renderBucketBarDetailed(b5, m.now)))
			}
			if b7 != nil {
				p.WriteString(fmt.Sprintf("   7d: %s\n", renderBucketBarDetailed(b7, m.now)))
			}
		}
	}

	// 上次查额时间 + 最近 3 次切换时间
	lastQ := "never"
	if acc.LastQuotaAt != nil {
		lastQ = fmt.Sprintf("%s（%s）", relativeAgo(*acc.LastQuotaAt, m.now), acc.LastQuotaAt.Local().Format("2006-01-02 15:04"))
	}
	p.WriteString(dimStyle.Render("上次查额: ") + lastQ + "\n")

	switches := acc.LastNSwitches(3)
	if len(switches) == 0 {
		p.WriteString(dimStyle.Render("最近 3 次切换: ") + "-")
	} else {
		parts := make([]string, 0, len(switches))
		for _, ts := range switches {
			parts = append(parts, ts.Local().Format("01-02 15:04"))
		}
		p.WriteString(dimStyle.Render("最近 3 次切换: ") + strings.Join(parts, ", "))
	}

	box := previewBox
	if m.width > 20 {
		box = box.Width(minInt(m.width-2, 108))
	}
	return box.Render(p.String())
}

// SelectAccount 启动 Bubble Tea 交互式选号与预览界面，返回被选中的账号；用户取消时返回 (nil, nil)。
func SelectAccount(accounts []store.Account, activeID string, ranked []store.BestCandidate, action string) (*store.Account, error) {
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
	bestID := ""
	reasons := make(map[string]string, len(ranked))
	if len(ranked) > 0 {
		bestID = ranked[0].Account.ID
	}
	for _, c := range ranked {
		reasons[c.Account.ID] = c.Reason
	}

	m := selectorModel{
		action:     action,
		accounts:   accounts,
		activeID:   activeID,
		bestID:     bestID,
		bestReason: reasons,
		cursor:     initialCursor,
		now:        time.Now(),
	}
	p := tea.NewProgram(m, tea.WithOutput(os.Stderr))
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

func compactBucket(b *store.QuotaBucket, now time.Time) string {
	if b == nil {
		return "-"
	}
	pct := clampPct(b.RemainingFraction)
	if b.ResetTime == "" {
		return fmt.Sprintf("%d%%", pct)
	}
	return fmt.Sprintf("%d%% (%s)", pct, resetCountdown(b.ResetTime, now))
}

func renderBucketBarDetailed(b *store.QuotaBucket, now time.Time) string {
	if b == nil {
		return "-[------------]"
	}
	pct := clampPct(b.RemainingFraction)
	const width = 12
	filled := int(math.Round(float64(pct) / 100.0 * width))
	bar := strings.Repeat("█", filled) + strings.Repeat("░", width-filled)
	styled := barGoodStyle.Render(bar)
	if pct <= 15 {
		styled = barLowStyle.Render(bar)
	} else if pct <= 40 {
		styled = barWarnStyle.Render(bar)
	}
	resetPart := "未触发倒计时"
	if b.ResetTime != "" {
		if t, err := time.Parse(time.RFC3339, b.ResetTime); err == nil {
			resetPart = fmt.Sprintf("剩余 %s 重置（%s）", resetCountdown(b.ResetTime, now), t.Local().Format("01-02 15:04"))
		} else {
			resetPart = b.ResetTime
		}
	}
	return fmt.Sprintf("[%s] %3d%%  ·  %s", styled, pct, resetPart)
}

func resetCountdown(resetTime string, now time.Time) string {
	t, err := time.Parse(time.RFC3339, resetTime)
	if err != nil {
		return resetTime
	}
	d := t.Sub(now)
	if d <= 0 {
		return "已重置"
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

func clampPct(f float64) int {
	pct := int(math.Round(f * 100))
	if pct < 0 {
		return 0
	}
	if pct > 100 {
		return 100
	}
	return pct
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

func truncate(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 1 {
		return string(runes[:max])
	}
	return string(runes[:max-1]) + "…"
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
