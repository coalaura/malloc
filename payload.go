package main

import (
	"fmt"
	"io"
	"strings"
)

const (
	// One repeated unit compresses to the longest possible match at a fixed
	// short distance, so the body costs the fewest bits to transfer while
	// still decoding to the full size.
	payloadUnit = "    "

	payloadUnitLength = len(payloadUnit)
	// Align the repeated body to the least common multiple of the unit length
	// and deflate's maximum match length of 258, so both encoders see whole
	// repetitions.
	payloadAlignment = 516

	// Brotli's shortest copy command still copies 2118 bytes plus extra bits.
	minCopyLength = 2118

	// A whole unit ahead of the padding keeps the four-byte copy distance
	// reachable when the first match starts.
	payloadPrefixBase = payloadUnit
)

var minPayloadSize = uint64(len(payloadPrefixBase) + payloadAlignment - 1 + payloadUnitLength + minCopyLength)

type payloadReader struct {
	prefix    string
	size      uint64
	read      uint64
	unitIndex int
}

func newPayloadReader(size uint64) *payloadReader {
	return &payloadReader{prefix: payloadPrefix(size), size: size}
}

func (r *payloadReader) Read(destination []byte) (int, error) {
	if r.read == r.size {
		return 0, io.EOF
	}

	length := min(uint64(len(destination)), r.size-r.read)

	for index := range int(length) {
		position := r.read + uint64(index)

		if position < uint64(len(r.prefix)) {
			destination[index] = r.prefix[position]

			continue
		}

		destination[index] = payloadUnit[r.unitIndex]
		r.unitIndex++

		if r.unitIndex == len(payloadUnit) {
			r.unitIndex = 0
		}
	}

	r.read += length

	return int(length), nil
}

func payloadPrefix(size uint64) string {
	// Pad so the repeated body is a whole number of aligned units and the
	// document ends with a complete unit instead of a truncated one.
	padding := (size - uint64(len(payloadPrefixBase)) - uint64(payloadUnitLength)) % payloadAlignment

	return payloadPrefixBase + strings.Repeat(" ", int(padding)) + payloadUnit
}

func validatePayloadSize(size uint64) error {
	if size < minPayloadSize {
		return fmt.Errorf("decoded size must be at least %d bytes", minPayloadSize)
	}

	return nil
}
