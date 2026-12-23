package tui

import (
	"fmt"
	"os"
	"strings"

	"agyctl/internal/proxy"

	tea "github.com/charmbracelet/bubbletea"
)

type proxyMultiModel struct {
	title    string
	subtitle string
	allNodes []proxy.Node
	filtered []int // 映射到 allNodes 的下标
	selected map[int]bool
	cursor   int
	offset   int
	query    string
	width    int
	height   int
	done     bool
	cancel   bool
}

func newProxyMultiModel(title, subtitle string, nodes []proxy.Node) proxyMultiModel {
	m := proxyMultiModel{
		title:    title,
		subtitle: subtitle,
		allNodes: nodes,
		selected: make(map[int]bool),
	}
	m.applyFilter()
	return m
}

func (m *proxyMultiModel) applyFilter() {
	q := strings.ToLower(strings.TrimSpace(m.query))
	m.filtered = m.filtered[:0]
	for i, n := range m.allNodes {
		if q == "" ||
			strings.Contains(strings.ToLower(n.Name), q) ||
			strings.Contains(strings.ToLower(n.Protocol), q) ||
			strings.Contains(strings.ToLower(n.SourceDetail), q) {
			m.filtered = append(m.filtered, i)
		}
	}
	if m.cursor >= len(m.filtered) {
		m.cursor = len(m.filtered) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	m.adjustScroll()
}

func (m proxyMultiModel) visibleRows() int {
	if m.height <= 0 {
		return 12
	}
	avail := m.height - 10
	if avail < 5 {
		avail = 5
	}
	if avail > 20 {
		avail = 20
	}
	return avail
}

func (m *proxyMultiModel) adjustScroll() {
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

func (m proxyMultiModel) Init() tea.Cmd { return nil }

func (m proxyMultiModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.adjustScroll()
	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC, tea.KeyEsc:
			m.cancel = true
			return m, tea.Quit
		case tea.KeyUp:
			if m.cursor > 0 {
				m.cursor--
				m.adjustScroll()
			}
		case tea.KeyDown:
			if m.cursor < len(m.filtered)-1 {
				m.cursor++
				m.adjustScroll()
			}
		case tea.KeyPgUp:
			m.cursor -= m.visibleRows()
			if m.cursor < 0 {
				m.cursor = 0
			}
			m.adjustScroll()
		case tea.KeyPgDown:
			m.cursor += m.visibleRows()
			if m.cursor >= len(m.filtered) {
				m.cursor = len(m.filtered) - 1
			}
			m.adjustScroll()
		case tea.KeySpace:
			if len(m.filtered) > 0 {
				idx := m.filtered[m.cursor]
				m.selected[idx] = !m.selected[idx]
				if !m.selected[idx] {
					delete(m.selected, idx)
				}
			}
		case tea.KeyCtrlA:
			// 全选/取消全选当前筛选结果
			allSelected := len(m.filtered) > 0
			for _, idx := range m.filtered {
				if !m.selected[idx] {
					allSelected = false
					break
				}
			}
			for _, idx := range m.filtered {
				if allSelected {
					delete(m.selected, idx)
				} else {
					m.selected[idx] = true
				}
			}
		case tea.KeyBackspace:
			if len(m.query) > 0 {
				runes := []rune(m.query)
				m.query = string(runes[:len(runes)-1])
				m.applyFilter()
			}
		case tea.KeyEnter:
			// 若未勾选任何项，默认选中当前光标所在节点（方便单选快速回车）
			if len(m.selected) == 0 && len(m.filtered) > 0 {
				m.selected[m.filtered[m.cursor]] = true
			}
			m.done = true
			return m, tea.Quit
		case tea.KeyRunes:
			m.query += string(msg.Runes)
			m.applyFilter()
		}
	}
	return m, nil
}

func (m proxyMultiModel) View() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render(m.title))
	b.WriteString("\n")
	b.WriteString(subtitleStyle.Render(m.subtitle))
	b.WriteString("\n")
	b.WriteString(fmt.Sprintf("%s %s  %s\n\n",
		previewLabel.Render("搜索过滤:"),
		m.query+"▌",
		dimStyle.Render(fmt.Sprintf("(匹配 %d/%d，已勾选 %d)", len(m.filtered), len(m.allNodes), len(m.selected))),
	))

	b.WriteString(headerStyle.Render(fmt.Sprintf("      %-28s %-10s %-24s %s", "NODE", "PROTO", "SOURCE", "ENDPOINT")))
	b.WriteString("\n")

	rows := m.visibleRows()
	end := m.offset + rows
	if end > len(m.filtered) {
		end = len(m.filtered)
	}
	for i := m.offset; i < end; i++ {
		idx := m.filtered[i]
		n := m.allNodes[idx]
		cursor := " "
		if i == m.cursor {
			cursor = "▸"
		}
		check := "[ ]"
		if m.selected[idx] {
			check = "[x]"
		}
		line := fmt.Sprintf("%s %s %-28s %-10s %-24s %s",
			cursor,
			check,
			truncate(n.Name, 28),
			truncate(n.Protocol, 10),
			truncate(n.SourceDetail, 24),
			n.MaskEndpoint(),
		)
		if i == m.cursor {
			b.WriteString(selectedStyle.Render(line))
		} else if m.selected[idx] {
			b.WriteString(activeBadge.Render(line))
		} else {
			b.WriteString(normalStyle.Render(line))
		}
		b.WriteString("\n")
	}
	if len(m.filtered) == 0 {
		b.WriteString(dimStyle.Render("   (没有匹配关键词的节点，按 Backspace 修改搜索词)\n"))
	} else if len(m.filtered) > rows {
		b.WriteString(dimStyle.Render(fmt.Sprintf("   显示 %d-%d / 共 %d 项（PgUp/PgDn 翻页）\n", m.offset+1, end, len(m.filtered))))
	}
	return b.String()
}

func isInteractiveTTY() bool {
	inInfo, err := os.Stdin.Stat()
	if err != nil || inInfo.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	outInfo, err := os.Stdout.Stat()
	if err != nil || outInfo.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	return true
}

// SelectProxyNodesMulti 打开支持实时搜索过滤的多选 TUI，返回用户勾选的节点。
func SelectProxyNodesMulti(title string, nodes []proxy.Node) ([]proxy.Node, error) {
	if len(nodes) == 0 {
		return nil, nil
	}
	if !isInteractiveTTY() {
		return nil, fmt.Errorf("当前不是交互式终端，请使用 --all 或 --filter 关键词非交互导入")
	}
	m := newProxyMultiModel(
		title,
		"直接输入关键词搜索 · ↑/↓ 移动 · Space 勾选 · Ctrl+A 全选当前 · Enter 导入 · Esc 取消",
		nodes,
	)
	p := tea.NewProgram(m, tea.WithInput(os.Stdin), tea.WithOutput(os.Stdout))
	finalModel, err := p.Run()
	if err != nil {
		return nil, err
	}
	res := finalModel.(proxyMultiModel)
	if res.cancel {
		return nil, nil
	}
	var out []proxy.Node
	for i, n := range res.allNodes {
		if res.selected[i] {
			out = append(out, n)
		}
	}
	return out, nil
}

// ProxyBindOption 表示绑定交互列表中可选的一项（节点、强制直连或恢复继承）。
type ProxyBindOption struct {
	Kind   string // "node" | "direct" | "inherit"
	Node   *proxy.Node
	Label  string
	Detail string
}

type proxySingleModel struct {
	title    string
	options  []ProxyBindOption
	filtered []int
	cursor   int
	offset   int
	query    string
	height   int
	chosen   *ProxyBindOption
	cancel   bool
}

func newProxySingleModel(title string, options []ProxyBindOption) proxySingleModel {
	m := proxySingleModel{
		title:   title,
		options: options,
	}
	m.applyFilter()
	return m
}

func (m *proxySingleModel) applyFilter() {
	q := strings.ToLower(strings.TrimSpace(m.query))
	m.filtered = m.filtered[:0]
	for i, opt := range m.options {
		if q == "" ||
			strings.Contains(strings.ToLower(opt.Label), q) ||
			strings.Contains(strings.ToLower(opt.Detail), q) {
			m.filtered = append(m.filtered, i)
		}
	}
	if m.cursor >= len(m.filtered) {
		m.cursor = len(m.filtered) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	m.adjustScroll()
}

func (m proxySingleModel) visibleRows() int {
	if m.height <= 0 {
		return 12
	}
	avail := m.height - 9
	if avail < 5 {
		avail = 5
	}
	if avail > 20 {
		avail = 20
	}
	return avail
}

func (m *proxySingleModel) adjustScroll() {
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

func (m proxySingleModel) Init() tea.Cmd { return nil }

func (m proxySingleModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.height = msg.Height
		m.adjustScroll()
	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC, tea.KeyEsc:
			m.cancel = true
			return m, tea.Quit
		case tea.KeyUp:
			if m.cursor > 0 {
				m.cursor--
				m.adjustScroll()
			}
		case tea.KeyDown:
			if m.cursor < len(m.filtered)-1 {
				m.cursor++
				m.adjustScroll()
			}
		case tea.KeyBackspace:
			if len(m.query) > 0 {
				runes := []rune(m.query)
				m.query = string(runes[:len(runes)-1])
				m.applyFilter()
			}
		case tea.KeyEnter:
			if len(m.filtered) > 0 {
				opt := m.options[m.filtered[m.cursor]]
				m.chosen = &opt
			}
			return m, tea.Quit
		case tea.KeyRunes:
			m.query += string(msg.Runes)
			m.applyFilter()
		}
	}
	return m, nil
}

func (m proxySingleModel) View() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render(m.title))
	b.WriteString("\n")
	b.WriteString(subtitleStyle.Render("输入关键词筛选 · ↑/↓ 选择 · Enter 确认绑定 · Esc 取消"))
	b.WriteString("\n")
	b.WriteString(fmt.Sprintf("%s %s\n\n", previewLabel.Render("筛选:"), m.query+"▌"))

	rows := m.visibleRows()
	end := m.offset + rows
	if end > len(m.filtered) {
		end = len(m.filtered)
	}
	for i := m.offset; i < end; i++ {
		opt := m.options[m.filtered[i]]
		cursor := " "
		if i == m.cursor {
			cursor = "▸"
		}
		line := fmt.Sprintf("%s %-30s %s", cursor, truncate(opt.Label, 30), opt.Detail)
		if i == m.cursor {
			b.WriteString(selectedStyle.Render(line))
		} else {
			b.WriteString(normalStyle.Render(line))
		}
		b.WriteString("\n")
	}
	if len(m.filtered) == 0 {
		b.WriteString(dimStyle.Render("   (无匹配项)\n"))
	}
	return b.String()
}

// SelectProxyBindOption 打开单选 TUI，供 `agyctl proxy bind` 选择要绑定的节点或直连策略。
func SelectProxyBindOption(title string, options []ProxyBindOption) (*ProxyBindOption, error) {
	if len(options) == 0 {
		return nil, nil
	}
	if !isInteractiveTTY() {
		return nil, fmt.Errorf("当前不是交互式终端，请显式传入账号与节点名称")
	}
	p := tea.NewProgram(newProxySingleModel(title, options), tea.WithInput(os.Stdin), tea.WithOutput(os.Stdout))
	finalModel, err := p.Run()
	if err != nil {
		return nil, err
	}
	res := finalModel.(proxySingleModel)
	if res.cancel {
		return nil, nil
	}
	return res.chosen, nil
}
