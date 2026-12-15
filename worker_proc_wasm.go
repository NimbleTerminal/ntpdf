//go:build js || wasm

package ntpdf

import (
	"errors"
	"io"
)

func defaultStartPDFWorker(WorkerConfig) (io.ReadWriteCloser, func() error, error) {
	return nil, nil, errors.New("pdf worker subprocesses are unsupported on WebAssembly")
}
