// TinyGo's js/wasm wasm_exec.js resolves go.run(instance) from proc_exit
// rather than when a rescheduled main goroutine returns.
//go:build tinygo && js

package demohelp

import "os"

func exitZero() {
	os.Exit(0)
}
