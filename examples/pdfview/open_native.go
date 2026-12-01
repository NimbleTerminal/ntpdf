// examples/pdfview/open_native.go: native terminal PDF file picker and path-drop support.

//go:build !js

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"nimbleterminal.dev/ntpdf"
)

var (
	pickerTitleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#8de3b6"))
	pickerHintStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("242"))
	pickerDirStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#4ea8de"))
	pickerFileStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("252"))
	pickerSizeStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("242"))
	pickerSelStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#11151c")).Background(lipgloss.Color("#8de3b6"))
)

type pickerEntry struct {
	name  string
	path  string
	isDir bool
	size  int64
}

type pickerState struct {
	active     bool
	dir        string
	showHidden bool
	entries    []pickerEntry
	cursor     int
	offset     int
}

func setupBridge(_ *tea.Program) func() { return nil }

func (m *model) startOpenPDF() tea.Cmd {
	startDir := ""
	if cur := m.pv.Name(); cur != "" {
		if st, err := os.Stat(cur); err == nil && !st.IsDir() {
			startDir = filepath.Dir(cur)
		}
	}
	if startDir == "" {
		if wd, err := os.Getwd(); err == nil {
			startDir = wd
		} else {
			startDir = "."
		}
	}
	if abs, err := filepath.Abs(startDir); err == nil {
		startDir = abs
	}

	m.picker = pickerState{
		active: true,
		dir:    startDir,
	}
	m.loadPickerDir(startDir)
	m.openErr = ""
	return m.pv.SetVisible(false)
}

func (m *model) loadPickerDir(dir string) {
	dents, err := os.ReadDir(dir)
	if err != nil {
		m.openErr = fmt.Sprintf("read %q: %v", filepath.Base(dir), err)
		return
	}
	m.picker.dir = dir
	m.picker.cursor = 0
	m.picker.offset = 0
	var dirs, pdfs []pickerEntry
	for _, de := range dents {
		name := de.Name()
		if !m.picker.showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		full := filepath.Join(dir, name)
		info, err := os.Stat(full)
		if err != nil {
			continue
		}
		if info.IsDir() {
			dirs = append(dirs, pickerEntry{name: name, path: full, isDir: true})
			continue
		}
		if strings.EqualFold(filepath.Ext(name), ".pdf") {
			pdfs = append(pdfs, pickerEntry{name: name, path: full, size: info.Size()})
		}
	}
	cmpName := func(a, b pickerEntry) int {
		return strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
	}
	slices.SortFunc(dirs, cmpName)
	slices.SortFunc(pdfs, cmpName)
	m.picker.entries = append(dirs, pdfs...)
}

func (m model) pickerRows() int {
	_, innerH := m.innerSize()
	return max(1, innerH-3)
}

func (m *model) clampPickerScroll() {
	rows := m.pickerRows()
	if len(m.picker.entries) == 0 {
		m.picker.cursor = 0
		m.picker.offset = 0
		return
	}
	m.picker.cursor = max(0, min(len(m.picker.entries)-1, m.picker.cursor))
	if m.picker.cursor < m.picker.offset {
		m.picker.offset = m.picker.cursor
	}
	if m.picker.cursor >= m.picker.offset+rows {
		m.picker.offset = m.picker.cursor - rows + 1
	}
	maxOff := max(0, len(m.picker.entries)-rows)
	m.picker.offset = max(0, min(maxOff, m.picker.offset))
}

func (m *model) resizePicker() {
	if m.picker.active {
		m.clampPickerScroll()
	}
}

func (m *model) handlePaste(msg tea.PasteMsg) tea.Cmd {
	path, ok := parseDroppedPath(msg.Content)
	if !ok {
		return nil
	}
	return m.openDiskPath(path)
}

func (m *model) openDiskPath(path string) tea.Cmd {
	st, err := os.Stat(path)
	if err != nil {
		m.openErr = fmt.Sprintf("open %q: %v", filepath.Base(path), err)
		return nil
	}
	if st.IsDir() {
		if m.picker.active {
			m.loadPickerDir(path)
			return nil
		}
		m.openErr = fmt.Sprintf("open %q: is a directory", filepath.Base(path))
		return nil
	}
	m.openErr = ""
	var cmds []tea.Cmd
	if m.picker.active {
		m.picker.active = false
		cmds = append(cmds, m.pv.SetVisible(true))
	}
	cmds = append(cmds, m.pv.SetPDF(path))
	return tea.Batch(cmds...)
}

func (m *model) updatePicker(msg tea.Msg) (handled bool, cmd tea.Cmd) {
	if !m.picker.active {
		return false, nil
	}
	km, ok := msg.(tea.KeyMsg)
	if !ok {
		return true, nil
	}
	switch km.String() {
	case "esc", "o":
		m.picker.active = false
		return true, m.pv.SetVisible(true)
	case "up", "k":
		m.picker.cursor--
		m.clampPickerScroll()
	case "down", "j":
		m.picker.cursor++
		m.clampPickerScroll()
	case "pgup":
		m.picker.cursor -= m.pickerRows()
		m.clampPickerScroll()
	case "pgdown":
		m.picker.cursor += m.pickerRows()
		m.clampPickerScroll()
	case "g", "home":
		m.picker.cursor = 0
		m.clampPickerScroll()
	case "G", "end":
		m.picker.cursor = max(0, len(m.picker.entries)-1)
		m.clampPickerScroll()
	case "left", "backspace", "h":
		parent := filepath.Dir(m.picker.dir)
		if parent != "" && parent != m.picker.dir {
			m.loadPickerDir(parent)
		}
	case ".":
		m.picker.showHidden = !m.picker.showHidden
		m.loadPickerDir(m.picker.dir)
	case "enter", "right", "l":
		if m.picker.cursor >= 0 && m.picker.cursor < len(m.picker.entries) {
			sel := m.picker.entries[m.picker.cursor]
			if sel.isDir {
				m.loadPickerDir(sel.path)
			} else {
				m.picker.active = false
				m.openErr = ""
				return true, tea.Batch(m.pv.SetVisible(true), m.pv.SetPDF(sel.path))
			}
		}
	}
	return true, nil
}

func formatPickerSize(b int64) string {
	switch {
	case b >= 1<<20:
		return fmt.Sprintf("%6.1f MiB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%6.1f KiB", float64(b)/(1<<10))
	default:
		return fmt.Sprintf("%6d B  ", b)
	}
}

func (m model) pickerView() (string, bool) {
	if !m.picker.active {
		return "", false
	}
	innerW, innerH := m.innerSize()
	dir := ntpdf.SanitizeForTerminal(m.picker.dir)
	title := pickerTitleStyle.Render("Open PDF") + "  " + pickerHintStyle.Render(dir)
	hint := pickerHintStyle.Render("↑/↓ move · →/enter open · ←/bksp parent · . hidden · esc cancel · or drop a .pdf file")

	rows := m.pickerRows()
	var lines []string
	if len(m.picker.entries) == 0 {
		lines = append(lines, pickerHintStyle.Render("  (no subdirectories or .pdf files in this folder)"))
	} else {
		end := min(len(m.picker.entries), m.picker.offset+rows)
		for i := m.picker.offset; i < end; i++ {
			e := m.picker.entries[i]
			safeName := ntpdf.SanitizeForTerminal(e.name)
			if e.isDir {
				label := fmt.Sprintf(" ▸ %s/", safeName)
				if i == m.picker.cursor {
					lines = append(lines, pickerSelStyle.Render(label+" "))
				} else {
					lines = append(lines, pickerDirStyle.Render(label))
				}
			} else {
				sz := formatPickerSize(e.size)
				if i == m.picker.cursor {
					lines = append(lines, pickerSelStyle.Render(fmt.Sprintf("   %s  (%s) ", safeName, strings.TrimSpace(sz))))
				} else {
					lines = append(lines, "   "+pickerFileStyle.Render(safeName)+"  "+pickerSizeStyle.Render(sz))
				}
			}
		}
	}

	content := lipgloss.JoinVertical(lipgloss.Left, append([]string{title, hint, ""}, lines...)...)
	styled := lipgloss.NewStyle().Width(innerW).Height(innerH).MaxHeight(innerH).Render(content)
	return styled, true
}
