// Copyright (c) 2026 Neomantra Corp
// SPDX-License-Identifier: MIT

//go:build js || wasm

package render

import (
	"errors"
	"io"
)

func defaultStartConfinedWorker(ConfinedWorkerConfig) (io.ReadWriteCloser, func() error, error) {
	return nil, nil, errors.New("confined pdf worker subprocesses are unsupported on WebAssembly")
}
