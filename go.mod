module nimbleterminal.dev/ntpdf

go 1.26.8

// Pre-rename tags published under github.com/NimbleMarkets/ntcharts-pdf.
retract [v0.1.0, v0.3.1]

require (
	charm.land/bubbles/v2 v2.2.1
	charm.land/bubbletea/v2 v2.1.1
	charm.land/lipgloss/v2 v2.0.6
	github.com/go-text/typesetting v0.3.5
	github.com/klippa-app/go-pdfium v1.21.4
	github.com/ledongthuc/pdf v0.0.0-20261020125853-5e46805f718e
	github.com/srwiley/rasterx v0.0.0-20220730225603-2ab79fcdd4ef
	github.com/tetratelabs/wazero v1.12.0
	golang.org/x/image v0.47.0
	nimbleterminal.dev/ntfonts v0.3.1
	nimbleterminal.dev/ntmediabox v0.1.0
	nimbleterminal.dev/ntpicture v0.1.5
	nimbleterminal.dev/ntshim v0.6.1
)

require (
	github.com/Masterminds/semver/v3 v3.5.0 // indirect
	github.com/charmbracelet/colorprofile v0.4.3 // indirect
	github.com/charmbracelet/ultraviolet v0.0.0-20261023060817-a45b7c86333f // indirect
	github.com/charmbracelet/x/ansi v0.11.9 // indirect
	github.com/charmbracelet/x/term v0.2.2 // indirect
	github.com/charmbracelet/x/termios v0.1.1 // indirect
	github.com/charmbracelet/x/windows v0.2.2 // indirect
	github.com/clipperhouse/displaywidth v0.11.0 // indirect
	github.com/clipperhouse/uax29/v2 v2.7.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-text/typesetting-utils v0.0.0-20260419141703-4ffe8874dabc // indirect
	github.com/google/pprof v0.0.0-20261105003125-4bf881d7fb0b // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/jolestar/go-commons-pool/v2 v2.1.2 // indirect
	github.com/lucasb-eyer/go-colorful v1.4.1 // indirect
	github.com/mattn/go-runewidth v0.0.31 // indirect
	github.com/muesli/cancelreader v0.2.2 // indirect
	github.com/rivo/uniseg v0.4.7 // indirect
	github.com/xo/terminfo v1.3.1 // indirect
	golang.org/x/net v0.62.0 // indirect
	golang.org/x/sync v0.24.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/text v0.43.0 // indirect
	golang.org/x/tools v0.52.0 // indirect
	nimbleterminal.dev/ntconfine v0.1.1 // indirect
	nimbleterminal.dev/ntconfine/pkg/confine v0.1.0 // indirect
	nimbleterminal.dev/ntmediabox/pkg/mediabox v0.1.0 // indirect
)

// Vector rendering fork shared across ntsvg, nttypeset, nthtml, and ntbrowser.
replace github.com/srwiley/rasterx => github.com/neomantra/rasterx v0.1.1
