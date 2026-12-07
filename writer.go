package main

import "io"

type bitWriter struct {
	destination io.Writer
	err         error
	pending     [1]byte
	bitCount    uint
}

func (w *bitWriter) put(value uint32, width uint) {
	if w.err != nil {
		return
	}

	for index := range width {
		w.pending[0] |= byte((value>>index)&1) << w.bitCount
		w.bitCount++

		if w.bitCount == 8 {
			w.writeByte()

			if w.err != nil {
				return
			}
		}
	}
}

func (w *bitWriter) singleSymbolTree(symbol uint32, width uint) {
	w.put(1, 2)
	w.put(0, 2)
	w.put(symbol, width)
}

func (w *bitWriter) finish() error {
	if w.err == nil && w.bitCount != 0 {
		w.writeByte()
	}

	return w.err
}

func (w *bitWriter) writeByte() {
	written, err := w.destination.Write(w.pending[:])
	if err != nil {
		w.err = err
	} else if written != len(w.pending) {
		w.err = io.ErrShortWrite
	}

	w.pending[0] = 0
	w.bitCount = 0
}
