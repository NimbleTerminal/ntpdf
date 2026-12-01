# examples/pdfview/demo.tape — Terminal recording for the pdfview demo GIF.
#
# Run via `task record` (ntrecord, renders high-resolution Kitty graphics +
# half-block Glyph fallback) or `task vhs` from the repo root.

Output examples/pdfview/demo.gif

Set Shell "bash"
Set FontSize 16
Set Width 1200
Set Height 700
Set Theme "Catppuccin Mocha"
Set TypingSpeed 60ms
Set PlaybackSpeed 1.0

# Launch — starts in ImageMode on embedded Example.pdf (3 pages).
Type "./bin/ntpdf-pdfview"
Enter
Wait+Screen@15s /page 1\/3/
Sleep 1400ms

# ImageMode tour: page through Example.pdf's 3 rasterized pages.
Type "n"
Wait+Screen@10s /page 2\/3/
Sleep 1400ms
Type "n"
Wait+Screen@10s /page 3\/3/
Sleep 1400ms
Type "p"
Wait+Screen@10s /page 2\/3/
Sleep 1000ms

# Zoom in and reset viewport on page 2.
Type "+"
Sleep 1000ms
Type "0"
Sleep 900ms

# Preview half-block Glyph rendering, then restore Kitty graphics.
Type "g"
Sleep 1100ms
Type "g"
Sleep 1000ms

# Toggle to TextMode — spatial rune projection + image badge placeholders.
Type "m"
Wait+Screen@10s /Text/
Sleep 1400ms
Type "p"
Wait+Screen@10s /page 1\/3/
Sleep 1100ms

# Return to ImageMode and quit cleanly.
Type "m"
Wait+Screen@10s /Image/
Sleep 1100ms
Type "q"

