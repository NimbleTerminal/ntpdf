package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"nimbleterminal.dev/ntpdf"
	"nimbleterminal.dev/ntpdf/examples/internal/pdfdoc"
)

func TestParseDroppedPath(t *testing.T) {
	cases := []struct {
		name string
		goos string
		raw  string
		want string
		ok   bool
	}{
		{
			name: "plain unix path with trailing newline",
			goos: "darwin",
			raw:  "/Users/evan/Documents/spec.pdf\n",
			want: "/Users/evan/Documents/spec.pdf",
			ok:   true,
		},
		{
			name: "finder backslash-escaped spaces and parens",
			goos: "darwin",
			raw:  `/Users/evan/My\ Documents/Report\ \(2026\).pdf `,
			want: `/Users/evan/My Documents/Report (2026).pdf`,
			ok:   true,
		},
		{
			name: "single-quoted path with embedded apostrophe",
			goos: "linux",
			raw:  `'/home/evan/Evan'\''s Draft.pdf'`,
			want: `/home/evan/Evan's Draft.pdf`,
			ok:   true,
		},
		{
			name: "double-quoted path",
			goos: "darwin",
			raw:  `"/tmp/Quoted File.pdf"`,
			want: `/tmp/Quoted File.pdf`,
			ok:   true,
		},
		{
			name: "file URL with percent encoding",
			goos: "darwin",
			raw:  "file:///Users/evan/My%20Deck.pdf",
			want: "/Users/evan/My Deck.pdf",
			ok:   true,
		},
		{
			name: "file URL with localhost",
			goos: "linux",
			raw:  "file://localhost/tmp/sample.pdf",
			want: "/tmp/sample.pdf",
			ok:   true,
		},
		{
			name: "windows file URL",
			goos: "windows",
			raw:  "file:///C:/Users/evan/My%20Spec.pdf",
			want: "C:/Users/evan/My Spec.pdf",
			ok:   true,
		},
		{
			name: "windows unquoted backslash path preserved",
			goos: "windows",
			raw:  `C:\Users\evan\Docs\Spec.pdf`,
			want: `C:\Users\evan\Docs\Spec.pdf`,
			ok:   true,
		},
		{
			name: "remote file host rejected",
			goos: "darwin",
			raw:  "file://evil.example/share/bad.pdf",
			want: "",
			ok:   false,
		},
		{
			name: "empty whitespace rejected",
			goos: "darwin",
			raw:  "   \r\n  ",
			want: "",
			ok:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseDroppedPathForOS(tc.raw, tc.goos)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("parseDroppedPathForOS(%q, %q) = (%q, %v), want (%q, %v)",
					tc.raw, tc.goos, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func stepCmd(m tea.Model, cmd tea.Cmd) tea.Model {
	if cmd == nil {
		return m
	}
	msg := cmd()
	if msg == nil {
		return m
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			m = stepCmd(m, sub)
		}
		return m
	}
	next, nextCmd := m.Update(msg)
	return stepCmd(next, nextCmd)
}

func TestOpenPDFDataAndDroppedFile(t *testing.T) {
	m0 := initialModel(ntpdf.Config{
		InitialData: embeddedExample,
		InitialName: "Example.pdf",
		RenderDPI:   72,
	})
	var tm tea.Model = m0
	tm, initCmd := tm.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	tm = stepCmd(tm, m0.Init())
	tm = stepCmd(tm, initCmd)

	specData := pdfdoc.BuildTelemetrySpec() // 2-page PDF
	var cmd tea.Cmd
	tm, cmd = tm.Update(openPDFDataMsg{name: "custom-upload.pdf", data: specData})
	tm = stepCmd(tm, cmd)

	got := tm.(model)
	if !strings.Contains(got.Summary(), "name=custom-upload.pdf page=1/2") {
		t.Fatalf("unexpected Summary after openPDFDataMsg: %s", got.Summary())
	}

	if runtime.GOOS == "js" {
		return
	}

	// Native-only: verify modal picker toggle ('o' -> 'esc') and bracketed-paste file drop.
	tm, cmd = tm.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	_ = cmd
	if _, active := tm.(model).pickerView(); !active {
		t.Fatal("expected native picker modal to activate on 'o'")
	}
	tm, cmd = tm.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	tm = stepCmd(tm, cmd)
	if _, active := tm.(model).pickerView(); active {
		t.Fatal("expected native picker modal to close on Esc")
	}

	tmpDir := t.TempDir()
	droppedPath := filepath.Join(tmpDir, "My Dropped Deck.pdf")
	deckData := pdfdoc.BuildArchitectureDeck() // 3-page PDF
	if err := os.WriteFile(droppedPath, deckData, 0o644); err != nil {
		t.Fatal(err)
	}
	escaped := strings.ReplaceAll(droppedPath, " ", `\ `)
	tm, cmd = tm.Update(tea.PasteMsg{Content: escaped + "\n"})
	tm = stepCmd(tm, cmd)

	gotDrop := tm.(model)
	if !strings.Contains(gotDrop.Summary(), "name=My Dropped Deck.pdf page=1/3") {
		t.Fatalf("unexpected Summary after PasteMsg drop: %s (openErr=%q)", gotDrop.Summary(), gotDrop.openErr)
	}
}
