// examples/pdfview/dpi_js.go: browser default DPI.
//
// 120 DPI keeps single-threaded browser WASM rasterization snappy while
// giving crisp Kitty output in the interactive web demo.

//go:build js && wasm

package main

func browserDefaultRenderDPI() int { return 120 }
