// examples/pdfview/open_js.go: browser WASM PDF file-picker and drag-and-drop bridge.

//go:build js && wasm

package main

import (
	"fmt"
	"path/filepath"
	"syscall/js"

	tea "charm.land/bubbletea/v2"
)

// maxBrowserPDFBytes bounds incoming Uint8Array copies before allocating in
// 32-bit WebAssembly linear memory.
const maxBrowserPDFBytes = 64 << 20 // 64 MiB

type pickerState struct{}

func setupBridge(p *tea.Program) func() {
	openFn := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) < 2 {
			return false
		}
		name := "dropped.pdf"
		if args[0].Type() == js.TypeString {
			if base := filepath.Base(args[0].String()); base != "" && base != "." && base != "/" {
				name = base
			}
		}
		src := args[1]
		if src.Type() != js.TypeObject || src.Get("byteLength").Type() != js.TypeNumber {
			return false
		}
		n := src.Get("byteLength").Int()
		if n <= 0 {
			go p.Send(openPDFErrMsg{err: fmt.Errorf("open %q: empty file", name)})
			return false
		}
		if n > maxBrowserPDFBytes {
			go p.Send(openPDFErrMsg{err: fmt.Errorf("open %q: %d MiB exceeds %d MiB browser demo limit", name, n>>20, maxBrowserPDFBytes>>20)})
			return false
		}
		buf := make([]byte, n)
		copied := js.CopyBytesToGo(buf, src)
		buf = buf[:copied]
		go p.Send(openPDFDataMsg{name: name, data: buf})
		return true
	})
	js.Global().Set("ntpdf_open_pdf", openFn)
	return func() {
		js.Global().Delete("ntpdf_open_pdf")
		openFn.Release()
	}
}

func (m *model) startOpenPDF() tea.Cmd {
	return func() tea.Msg {
		pick := js.Global().Get("ntpdf_pick_pdf")
		if pick.Type() == js.TypeFunction {
			pick.Invoke()
		}
		return nil
	}
}

func (m *model) resizePicker() {}

func (m *model) handlePaste(_ tea.PasteMsg) tea.Cmd { return nil }

func (m *model) updatePicker(_ tea.Msg) (bool, tea.Cmd) { return false, nil }

func (m model) pickerView() (string, bool) { return "", false }
