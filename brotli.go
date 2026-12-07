package main

import (
	"bytes"
	"io"

	"github.com/andybalholm/brotli"
)

const (
	// Command 391 inserts nothing and copies 2118 bytes plus 24 extra bits.
	copyCommand = 391
	// Distance code 17 with a one extra bit selects distance four: one payload
	// unit, so every copy re-emits that unit.
	distanceCode = 17

	maxMetaBlockSize = 1 << 24
)

func (w *bitWriter) blockHeader(size uint32, last bool, uncompressed bool) {
	lengthWidth := metaBlockLengthWidth(size)

	if last {
		w.put(1, 1) // ISLAST
		w.put(0, 1) // ISLASTEMPTY
	} else {
		w.put(0, 1) // ISLAST
	}

	w.put(uint32(lengthWidth/4-4), 2)
	w.put(size-1, lengthWidth)

	if !last {
		if uncompressed {
			w.put(1, 1) // ISUNCOMPRESSED
		} else {
			w.put(0, 1)
		}
	}
}

func (w *bitWriter) uncompressedBlock(data string, last bool) {
	w.blockHeader(uint32(len(data)), last, true)

	for index := 0; index < len(data); index++ {
		w.put(uint32(data[index]), 8)
	}
}

func (w *bitWriter) copyBlock(size uint32, last bool) {
	w.blockHeader(size, last, false)

	// One block type and one context tree for literals, commands and distances.
	w.put(0, 1)
	w.put(0, 1)
	w.put(0, 1)
	w.put(0, 2)
	w.put(0, 4)
	w.put(0, 2)
	w.put(0, 1)
	w.put(0, 1)

	// No literals are inserted, so the literal symbol is never used.
	w.singleSymbolTree(0, 8)
	w.singleSymbolTree(copyCommand, 10)
	w.singleSymbolTree(distanceCode, 6)

	w.put(size-minCopyLength, 24)
	w.put(1, 1) // Distance extra bit: distance four.
}

func writeBrotliPayload(destination io.Writer, size uint64) error {
	err := validatePayloadSize(size)
	if err != nil {
		return err
	}

	prefix := payloadPrefix(size)
	writer := bitWriter{destination: destination}

	// The 22-bit window is declared once for the entire stream.
	writer.put(0b1011, 4)
	writer.uncompressedBlock(prefix, false)

	remaining := size - uint64(len(prefix))

	for remaining != 0 {
		blockSize := uint32(min(remaining, maxMetaBlockSize))

		// Keep the final block large enough for the fixed copy-length command.
		if remaining > maxMetaBlockSize && remaining-maxMetaBlockSize < minCopyLength {
			blockSize = uint32(remaining - minCopyLength)
		}

		remaining -= uint64(blockSize)
		writer.copyBlock(blockSize, remaining == 0)

		if writer.err != nil {
			return writer.err
		}
	}

	return writer.finish()
}

func buildBrotliPayload(size uint64) ([]byte, error) {
	var buffer bytes.Buffer

	err := writeBrotliPayload(&buffer, size)
	if err != nil {
		return nil, err
	}

	return buffer.Bytes(), nil
}

func buildBrotliBrotliPayload(size uint64) ([]byte, error) {
	inner, err := buildBrotliPayload(size)
	if err != nil {
		return nil, err
	}

	return brotliCompress(inner)
}

func brotliCompress(data []byte) ([]byte, error) {
	var buffer bytes.Buffer

	writer := brotli.NewWriterLevel(&buffer, brotli.BestCompression)

	_, err := writer.Write(data)
	if err != nil {
		return nil, err
	}

	err = writer.Close()
	if err != nil {
		return nil, err
	}

	return buffer.Bytes(), nil
}

func brotliEncodedSize(size uint64) uint64 {
	prefixLength := len(payloadPrefix(size))

	bitCount := uint64(4 + 1 + 2)

	// The prefix is stored uncompressed; its header carries a length width
	// derived from the prefix size.
	bitCount += uint64(metaBlockLengthWidth(uint32(prefixLength))) + 1 + uint64(prefixLength)*8

	remaining := size - uint64(prefixLength)

	for remaining != 0 {
		blockSize := uint64(min(remaining, uint64(maxMetaBlockSize)))

		if remaining > maxMetaBlockSize && remaining-maxMetaBlockSize < minCopyLength {
			blockSize = remaining - minCopyLength
		}

		remaining -= blockSize
		// Each copy block adds 78 fixed bits plus its length field.
		bitCount += 78 + uint64(metaBlockLengthWidth(uint32(blockSize)))
	}

	return (bitCount + 7) / 8
}

func metaBlockLengthWidth(size uint32) uint {
	length := size - 1

	// Brotli rejects a redundant leading zero nibble in longer lengths.
	if length >= 1<<20 {
		return 24
	}

	if length >= 1<<16 {
		return 20
	}

	return 16
}
