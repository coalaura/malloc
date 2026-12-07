package main

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"log"
	"sync"
	"time"
)

const (
	deflateMatchLength = 258
	deflateMaxDistance = 1
	adlerModulus       = 65521

	// 10-byte gzip header: magic, deflate, no flags, zero mtime, unknown OS.
	gzipHeaderLength  = 10
	gzipTrailerLength = 8
	zlibHeaderLength  = 2
	zlibTrailerLength = 4
)

// The body is a run of 258-byte matches at distance one. In a dynamic block
// with one-bit codes for length 258 and distance one, every match is exactly
// the two bits "10", so the code stream collapses to a repeating byte.
var gzipHeader = [...]byte{0x1f, 0x8b, 0x08, 0, 0, 0, 0, 0, 0, 0xff}

// codeLengthCodeLengths are the three-bit lengths of the code length alphabet,
// in the order deflate requires. Only symbols 1, 17 and 18 are used: one-bit
// values and zero runs. The canonical codes are 18="0", 1="10" and 17="11".
var codeLengthCodeLengths = [...]byte{
	0, 2, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2, 0,
}

type builderFunction func(size uint64) ([]byte, error)

type compressedPayload struct {
	once      sync.Once
	data      []byte
	err       error
	innerSize uint64
}

var (
	gzipChainPayload     compressedPayload
	gzipSinglePayload    compressedPayload
	deflateChainPayload  compressedPayload
	deflateSinglePayload compressedPayload
	brotliChainPayload   compressedPayload
)

func (p *compressedPayload) get(size uint64, build builderFunction) ([]byte, error) {
	p.once.Do(func() {
		p.data, p.err = build(size)
	})

	return p.data, p.err
}

func (p *compressedPayload) set(data []byte, err error) {
	p.once.Do(func() {
		p.data = data
		p.err = err
	})
}

// warmDerived builds the single-layer stream once and derives the second layer
// from those few bytes, so the full payload is only produced once.
func warmDerived(name string, target *compressedPayload, size uint64, build builderFunction, compress func([]byte) ([]byte, error)) {
	start := time.Now()

	log.Printf("warm %s: building inner stream (%d bytes)", name, size)

	inner, err := build(size)
	if err != nil {
		target.set(nil, err)
		logWarmStage(name, "inner stream failed: "+err.Error(), start)

		return
	}

	logWarmStage(name, fmt.Sprintf("inner stream built (%d bytes)", len(inner)), start)

	log.Printf("warm %s: compressing inner stream", name)

	outer, err := compress(inner)
	if err != nil {
		target.set(nil, err)
		logWarmStage(name, "compression failed: "+err.Error(), start)

		return
	}

	target.innerSize = uint64(len(inner))
	target.set(outer, nil)
	logWarmStage(name, fmt.Sprintf("ready (%d bytes)", len(outer)), start)
}

func warmSingle(name string, target *compressedPayload, size uint64, build builderFunction) {
	start := time.Now()

	log.Printf("warm %s: building stream (%d bytes)", name, size)

	body, err := target.get(size, build)
	if err != nil {
		logWarmStage(name, "failed: "+err.Error(), start)

		return
	}

	logWarmStage(name, fmt.Sprintf("ready (%d bytes)", len(body)), start)
}

func logWarmStage(name, stage string, start time.Time) {
	log.Printf("warm %s: %s after %s", name, stage, time.Since(start).Round(time.Millisecond))
}

func warmCompressedPayloads() {
	var group sync.WaitGroup

	start := time.Now()

	log.Printf("warm-up: building all compressed payloads")

	group.Add(5)

	go func() {
		defer group.Done()

		warmDerived("br, br", &brotliChainPayload, brotliChainPayloadSize, buildBrotliPayload, brotliCompress)
	}()

	go func() {
		defer group.Done()

		warmDerived("gzip, gzip", &gzipChainPayload, gzipChainPayloadSize, buildGzipPayload, gzipCompress)
	}()

	go func() {
		defer group.Done()

		warmDerived("deflate, deflate", &deflateChainPayload, deflateChainPayloadSize, buildZlibPayload, zlibCompress)
	}()

	go func() {
		defer group.Done()

		warmSingle("gzip", &gzipSinglePayload, gzipSinglePayloadSize, buildGzipPayload)
	}()

	go func() {
		defer group.Done()

		warmSingle("deflate", &deflateSinglePayload, deflateSinglePayloadSize, buildZlibPayload)
	}()

	group.Wait()
	logWarmStage("all payloads", "warm-up complete", start)
}

func gzipCompress(data []byte) ([]byte, error) {
	var buffer bytes.Buffer

	writer, err := gzip.NewWriterLevel(&buffer, gzip.BestCompression)
	if err != nil {
		return nil, err
	}

	_, err = writer.Write(data)
	if err != nil {
		return nil, err
	}

	err = writer.Close()
	if err != nil {
		return nil, err
	}

	return buffer.Bytes(), nil
}

func zlibCompress(data []byte) ([]byte, error) {
	var buffer bytes.Buffer

	writer, err := zlib.NewWriterLevel(&buffer, zlib.BestCompression)
	if err != nil {
		return nil, err
	}

	_, err = writer.Write(data)
	if err != nil {
		return nil, err
	}

	err = writer.Close()
	if err != nil {
		return nil, err
	}

	return buffer.Bytes(), nil
}

func buildGzipPayload(size uint64) ([]byte, error) {
	return buildDeflateStream(size, false)
}

func buildZlibPayload(size uint64) ([]byte, error) {
	return buildDeflateStream(size, true)
}

func buildGzipGzipPayload(size uint64) ([]byte, error) {
	inner, err := buildGzipPayload(size)
	if err != nil {
		return nil, err
	}

	return gzipCompress(inner)
}

func buildDeflateDeflatePayload(size uint64) ([]byte, error) {
	inner, err := buildZlibPayload(size)
	if err != nil {
		return nil, err
	}

	return zlibCompress(inner)
}

func buildDeflateStream(size uint64, zlibStream bool) ([]byte, error) {
	err := validatePayloadSize(size)
	if err != nil {
		return nil, err
	}

	prefix := payloadPrefix(size)
	body := size - uint64(len(prefix))

	if body%deflateMatchLength != 0 {
		return nil, fmt.Errorf("body length %d is not a multiple of %d", body, deflateMatchLength)
	}

	matches := body / deflateMatchLength
	units := body / uint64(len(payloadUnit))

	capacity := len(prefix) + int(units)/258 + gzipHeaderLength + gzipTrailerLength
	builder := deflateBuilder{data: make([]byte, 0, capacity)}

	if zlibStream {
		builder.writeBytes([]byte{0x78, 0x01})
	} else {
		builder.writeBytes(gzipHeader[:])
	}

	builder.writeDeflate([]byte(prefix), matches)

	if builder.err != nil {
		return nil, builder.err
	}

	if zlibStream {
		checksum := adler32Repeated([]byte(prefix), []byte(payloadUnit), units)
		builder.writeBytes(binary.BigEndian.AppendUint32(nil, checksum))
	} else {
		checksum := crc32Repeated([]byte(prefix), []byte(payloadUnit), units)
		builder.writeBytes(binary.LittleEndian.AppendUint32(nil, checksum))
		builder.writeBytes(binary.LittleEndian.AppendUint32(nil, uint32(size)))
	}

	if builder.err != nil {
		return nil, builder.err
	}

	return builder.data, nil
}

type deflateBuilder struct {
	data     []byte
	pending  byte
	bitCount uint
	err      error
}

func (b *deflateBuilder) put(value uint32, width uint) {
	if b.err != nil {
		return
	}

	for index := range width {
		b.pending |= byte((value>>index)&1) << b.bitCount
		b.bitCount++

		if b.bitCount == 8 {
			b.flush()
		}
	}
}

func (b *deflateBuilder) flush() {
	b.data = append(b.data, b.pending)
	b.pending = 0
	b.bitCount = 0
}

func (b *deflateBuilder) align() {
	if b.bitCount != 0 {
		b.flush()
	}
}

func (b *deflateBuilder) writeBytes(value []byte) {
	b.align()
	b.data = append(b.data, value...)
}

func (b *deflateBuilder) writeDeflate(prefix []byte, matches uint64) {
	// Non-final stored block holding the prefix, so the body starts at an
	// exact distance of four and no literals need Huffman coding.
	b.put(0, 1)
	b.put(0, 2)
	b.writeBytes(nil)

	length := len(prefix)
	b.put(uint32(length), 16)
	b.put(uint32(uint16(length)^0xffff), 16)

	for _, value := range prefix {
		b.put(uint32(value), 8)
	}

	// Final dynamic block: only symbols 256 (end), 285 (length 258) and
	// distance 0 (distance one) are defined, each with a one-bit code.
	b.put(1, 1)
	b.put(2, 2)
	b.put(29, 5)
	b.put(deflateMaxDistance-1, 5)
	b.put(uint32(len(codeLengthCodeLengths))-4, 4)

	for _, value := range codeLengthCodeLengths {
		b.put(uint32(value), 3)
	}

	// Code length runs: 256 zeros, value one, 28 zeros and a final value one.
	b.put(0, 1)
	b.put(127, 7)
	b.put(0, 1)
	b.put(107, 7)
	b.put(1, 2)
	b.put(0, 1)
	b.put(17, 7)
	b.put(1, 2)
	b.put(1, 2)

	b.putAlternating(matches * 2)
	b.put(0, 1)
}

// putAlternating writes count bits alternating one and zero, starting with
// one, in whole bytes where possible.
func (b *deflateBuilder) putAlternating(count uint64) {
	if b.err != nil {
		return
	}

	value := uint32(1)

	for count > 0 && b.bitCount != 0 {
		b.put(value, 1)
		value ^= 1
		count--
	}

	if count >= 8 {
		repeated := count / 8
		pattern := byte(0x55)

		if value == 0 {
			pattern = 0xaa
		}

		b.data = append(b.data, make([]byte, repeated)...)

		for index := len(b.data) - int(repeated); index < len(b.data); index++ {
			b.data[index] = pattern
		}

		count -= repeated * 8
	}

	for count > 0 {
		b.put(value, 1)
		value ^= 1
		count--
	}
}

func adler32Repeated(prefix, unit []byte, count uint64) uint32 {
	var (
		low  uint64 = 1
		high uint64
	)

	for _, value := range prefix {
		low = (low + uint64(value)) % adlerModulus
		high = (high + low) % adlerModulus
	}

	var (
		unitSum    uint64
		unitWeight uint64
	)

	// low advances by the unit sum for every repeat. high advances by length
	// times the current low plus the order-weighted byte sum within a unit.
	for index, value := range unit {
		unitSum = (unitSum + uint64(value)) % adlerModulus
		unitWeight = (unitWeight + uint64(len(unit)-index)*uint64(value)) % adlerModulus
	}

	// count*(count-1)/2 overflows uint64 well before the 32 GiB payload, so
	// halve one even factor before reducing.
	triangularFirst := count
	triangularSecond := count - 1

	if triangularFirst%2 == 0 {
		triangularFirst /= 2
	} else {
		triangularSecond /= 2
	}

	triangular := (triangularFirst % adlerModulus) * (triangularSecond % adlerModulus) % adlerModulus
	repeats := count % adlerModulus
	length := uint64(len(unit)) % adlerModulus

	lastLow := (low + repeats*unitSum) % adlerModulus
	lastHigh := high
	lastHigh = (lastHigh + repeats*length%adlerModulus*low) % adlerModulus
	lastHigh = (lastHigh + length*unitSum%adlerModulus*triangular) % adlerModulus
	lastHigh = (lastHigh + repeats*unitWeight) % adlerModulus

	return uint32(lastHigh<<16 | lastLow)
}

func crc32Repeated(prefix, unit []byte, count uint64) uint32 {
	prefixCRC := crc32.ChecksumIEEE(prefix)
	unitCRC := crc32.ChecksumIEEE(unit)

	// Build the CRC of unit repeated count times by combining powers of two.
	var (
		repeated    uint32
		power       = unitCRC
		powerLength = uint64(len(unit))
		first       = true
	)

	for remaining := count; remaining > 0; remaining >>= 1 {
		if remaining&1 != 0 {
			if first {
				repeated = power
				first = false
			} else {
				repeated = crc32Combine(repeated, power, powerLength)
			}
		}

		if remaining > 1 {
			power = crc32Combine(power, power, powerLength)
			powerLength <<= 1
		}
	}

	return crc32Combine(prefixCRC, repeated, count*uint64(len(unit)))
}

func crc32Combine(first, second uint32, length uint64) uint32 {
	if length == 0 {
		return first
	}

	var (
		odd  [32]uint32
		even [32]uint32
	)

	odd[0] = 0xedb88320

	row := uint32(1)

	for index := 1; index < 32; index++ {
		odd[index] = row
		row <<= 1
	}

	gf2Square(&even, &odd)
	gf2Square(&odd, &even)

	for {
		gf2Square(&even, &odd)

		if length&1 != 0 {
			first = gf2Times(&even, first)
		}

		length >>= 1

		if length == 0 {
			break
		}

		gf2Square(&odd, &even)

		if length&1 != 0 {
			first = gf2Times(&odd, first)
		}

		length >>= 1

		if length == 0 {
			break
		}
	}

	return first ^ second
}

func gf2Times(matrix *[32]uint32, vector uint32) uint32 {
	var sum uint32

	for index := 0; vector != 0; index++ {
		if vector&1 != 0 {
			sum ^= matrix[index]
		}

		vector >>= 1
	}

	return sum
}

func gf2Square(square, matrix *[32]uint32) {
	for index := range 32 {
		square[index] = gf2Times(matrix, matrix[index])
	}
}
