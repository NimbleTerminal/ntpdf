module nimbleterminal.dev/ntpdf

go 1.27.0

// Pre-rename tags published under github.com/NimbleMarkets/ntcharts-pdf.
retract [v0.1.0, v0.3.1]

require (
	charm.land/bubbles/v2 v2.2.2
	charm.land/bubbletea/v2 v2.4.2
	charm.land/lipgloss/v2 v2.1.2
	github.com/go-text/typesetting v0.3.5
	github.com/ledongthuc/pdf v0.0.0-20261209143936-5d80f2d4399e
	golang.org/x/image v0.49.0
	nimbleterminal.dev/ntfonts v0.3.1
	nimbleterminal.dev/ntmediabox v0.8.0
	nimbleterminal.dev/ntmediabox/pkg/mediabox v0.8.0
	nimbleterminal.dev/ntpicture v0.4.0
)

require (
	github.com/bits-and-blooms/bitset v1.30.1 // indirect
	github.com/charmbracelet/colorprofile v0.4.3 // indirect
	github.com/charmbracelet/ultraviolet v0.0.0-20261229074204-f495e02b24d4 // indirect
	github.com/charmbracelet/x/ansi v0.12.4 // indirect
	github.com/charmbracelet/x/term v0.2.2 // indirect
	github.com/charmbracelet/x/termios v0.1.1 // indirect
	github.com/charmbracelet/x/windows v0.2.2 // indirect
	github.com/clipperhouse/displaywidth v0.11.0 // indirect
	github.com/clipperhouse/uax29/v2 v2.7.0 // indirect
	github.com/lucasb-eyer/go-colorful v1.5.0 // indirect
	github.com/mattn/go-runewidth v0.0.34 // indirect
	github.com/muesli/cancelreader v0.2.2 // indirect
	github.com/rivo/uniseg v0.4.8-0.20261110175422-3a370411ca06 // indirect
	github.com/xo/terminfo v1.3.1 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	nimbleterminal.dev/ntconfine v0.5.0 // indirect
	nimbleterminal.dev/ntconfine/pkg/confine v0.5.0 // indirect
)

// TinyGo cannot compile upstream Ultraviolet with Go 1.27 (tinygo-org/tinygo#5684).
replace github.com/charmbracelet/ultraviolet => github.com/neomantra/ultraviolet v0.0.0-20261231014519-868b075fce4e
