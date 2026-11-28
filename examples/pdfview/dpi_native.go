// examples/pdfview/dpi_native.go: native default DPI.
//
// Returns 0 so ntpdf.Config picks up its own default (DefaultRenderDPI = 300).

//go:build !js

package main

func browserDefaultRenderDPI() int { return 0 }
