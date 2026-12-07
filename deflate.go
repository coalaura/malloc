package main

import (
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
	once sync.Once
	data []byte
	err  error
}

type payloadConfiguration struct {
	name   string
	target *compressedPayload
	size   uint64
	build  builderFunction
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

func buildCompressedPayloads() error {
	start := time.Now()

	log.Printf("building all compressed payloads")

	configurations := [...]payloadConfiguration{
		{"br, br", &brotliChainPayload, brotliChainPayloadSize, buildBrotliBrotliPayload},
		{"gzip, gzip", &gzipChainPayload, gzipChainPayloadSize, buildGzipGzipPayload},
		{"deflate, deflate", &deflateChainPayload, deflateChainPayloadSize, buildDeflateDeflatePayload},
		{"gzip", &gzipSinglePayload, gzipSinglePayloadSize, buildGzipPayload},
		{"deflate", &deflateSinglePayload, deflateSinglePayloadSize, buildZlibPayload},
	}

	for _, configuration := range configurations {
		err := buildPayload(configuration.name, configuration.target, configuration.size, configuration.build)
		if err != nil {
			return err
		}
	}

	log.Printf("all payloads built after %s", time.Since(start).Round(time.Millisecond))

	return nil
}

func buildPayload(name string, target *compressedPayload, size uint64, build builderFunction) error {
	start := time.Now()

	log.Printf("building %s (%d bytes)", name, size)

	body, err := target.get(size, build)
	if err != nil {
		log.Printf("building %s failed after %s: %v", name, time.Since(start).Round(time.Millisecond), err)

		return err
	}

	log.Printf("built %s (%d wire bytes) after %s", name, len(body), time.Since(start).Round(time.Millisecond))

	return nil
}

func buildGzipPayload(size uint64) ([]byte, error) {
	return buildDeflateStream(size, false)
}

func buildZlibPayload(size uint64) ([]byte, error) {
	return buildDeflateStream(size, true)
}

func buildGzipGzipPayload(size uint64) ([]byte, error) {
	return buildDeflateChainPayload(size, false)
}

func buildDeflateDeflatePayload(size uint64) ([]byte, error) {
	return buildDeflateChainPayload(size, true)
}

// buildDeflateChainPayload emits the outer stream directly. The inner stream is
// one long run of identical bytes, so the outer only needs stored blocks around
// the non-repeating bytes and distance-one copies for the run.
func buildDeflateChainPayload(size uint64, zlibStream bool) ([]byte, error) {
	prefix, suffix, runByte, runBytes, err := deflateInnerParts(size, zlibStream)
	if err != nil {
		return nil, err
	}

	innerLength := uint64(len(prefix)) + runBytes + uint64(len(suffix))

	var checksum uint32

	if zlibStream {
		checksum = adler32Chain(prefix, runByte, runBytes, suffix)
	} else {
		checksum = crc32Chain(prefix, runByte, runBytes, suffix)
	}

	// A distance-one copy needs the first run byte already emitted. Move it
	// into the stored prefix, which also makes the prefix end with runByte.
	storedPrefix := prefix

	if runBytes != 0 {
		storedPrefix = make([]byte, len(prefix)+1)
		copy(storedPrefix, prefix)
		storedPrefix[len(prefix)] = runByte
		runBytes--
	}

	matches := runBytes / deflateMatchLength
	leftover := int(runBytes % deflateMatchLength)
	tailLength := leftover + len(suffix)

	capacity := len(storedPrefix) + int(matches)/4 + tailLength + 64
	builder := deflateBuilder{data: make([]byte, 0, capacity)}

	if zlibStream {
		builder.writeBytes([]byte{0x78, 0x01})
	} else {
		builder.writeBytes(gzipHeader[:])
	}

	builder.writeStoredBlock(storedPrefix, false)
	builder.writeDynamicHeader(false)

	builder.putAlternating(matches * 2)
	builder.put(0, 1)

	// The tail block's header must start at the current bit position, so the
	// dynamic block is ended without aligning.
	builder.put(1, 1)
	builder.put(0, 2)
	builder.writeBytes(nil)
	builder.put(uint32(tailLength), 16)
	builder.put(uint32(uint16(tailLength)^0xffff), 16)

	for range leftover {
		builder.put(uint32(runByte), 8)
	}

	builder.writeBytes(suffix)

	if zlibStream {
		builder.writeBytes(binary.BigEndian.AppendUint32(nil, checksum))
	} else {
		builder.writeBytes(binary.LittleEndian.AppendUint32(nil, checksum))
		builder.writeBytes(binary.LittleEndian.AppendUint32(nil, uint32(innerLength)))
	}

	if builder.err != nil {
		return nil, builder.err
	}

	return builder.data, nil
}

// deflateInnerParts builds only the non-repeating parts of the inner stream.
// The returned run is the byte that would fill runBytes middle bytes.
func deflateInnerParts(size uint64, zlibStream bool) (prefix, suffix []byte, runByte byte, runBytes uint64, err error) {
	err = validatePayloadSize(size)
	if err != nil {
		return nil, nil, 0, 0, err
	}

	prefixPayload := payloadPrefix(size)
	body := size - uint64(len(prefixPayload))

	if body%deflateMatchLength != 0 {
		return nil, nil, 0, 0, fmt.Errorf("body length %d is not a multiple of %d", body, deflateMatchLength)
	}

	matches := body / deflateMatchLength
	units := body / uint64(len(payloadUnit))

	head := deflateBuilder{data: make([]byte, 0, len(prefixPayload)+512)}

	if zlibStream {
		head.writeBytes([]byte{0x78, 0x01})
	} else {
		head.writeBytes(gzipHeader[:])
	}

	head.writeStoredBlock([]byte(prefixPayload), false)
	head.writeDynamicHeader(true)

	if head.err != nil {
		return nil, nil, 0, 0, head.err
	}

	totalBits := matches * 2
	alignBits := uint64((8 - head.bitCount%8) % 8)

	if totalBits < alignBits {
		head.putAlternating(totalBits)
		head.put(0, 1)
		head.align()

		if zlibStream {
			checksum := adler32Repeated([]byte(prefixPayload), []byte(payloadUnit), units)
			head.writeBytes(binary.BigEndian.AppendUint32(nil, checksum))
		} else {
			checksum := crc32Repeated([]byte(prefixPayload), []byte(payloadUnit), units)
			head.writeBytes(binary.LittleEndian.AppendUint32(nil, checksum))
			head.writeBytes(binary.LittleEndian.AppendUint32(nil, uint32(size)))
		}

		return head.data, nil, 0, 0, head.err
	}

	head.putAlternating(alignBits)
	head.align()

	runBytes = (totalBits - alignBits) / 8
	remainder := (totalBits - alignBits) % 8

	runByte = 0x55

	if alignBits%2 != 0 {
		runByte = 0xaa
	}

	tail := deflateBuilder{data: make([]byte, 0, 16)}

	tail.putAlternating(remainder)
	tail.put(0, 1)
	tail.align()

	if tail.err != nil {
		return nil, nil, 0, 0, tail.err
	}

	prefix = head.data

	if zlibStream {
		checksum := adler32Repeated([]byte(prefixPayload), []byte(payloadUnit), units)
		tail.writeBytes(binary.BigEndian.AppendUint32(nil, checksum))
	} else {
		checksum := crc32Repeated([]byte(prefixPayload), []byte(payloadUnit), units)
		tail.writeBytes(binary.LittleEndian.AppendUint32(nil, checksum))
		tail.writeBytes(binary.LittleEndian.AppendUint32(nil, uint32(size)))
	}

	if tail.err != nil {
		return nil, nil, 0, 0, tail.err
	}

	return prefix, tail.data, runByte, runBytes, nil
}

func deflateInnerEncodedSize(size uint64, zlibStream bool) (uint64, error) {
	prefix, suffix, _, runBytes, err := deflateInnerParts(size, zlibStream)
	if err != nil {
		return 0, err
	}

	return uint64(len(prefix)) + runBytes + uint64(len(suffix)), nil
}

func crc32Chain(prefix []byte, runByte byte, runLength uint64, suffix []byte) uint32 {
	checksum := crc32.ChecksumIEEE(prefix)

	if runLength != 0 {
		runChecksum := crc32Repeated(nil, []byte{runByte}, runLength)
		checksum = crc32Combine(checksum, runChecksum, runLength)
	}

	return crc32Combine(checksum, crc32.ChecksumIEEE(suffix), uint64(len(suffix)))
}

func adler32Chain(prefix []byte, runByte byte, runLength uint64, suffix []byte) uint32 {
	var (
		low  uint64 = 1
		high uint64
	)

	for _, value := range prefix {
		low = (low + uint64(value)) % adlerModulus
		high = (high + low) % adlerModulus
	}

	if runLength != 0 {
		first := runLength
		second := runLength + 1

		if first%2 == 0 {
			first /= 2
		} else {
			second /= 2
		}

		triangular := (first % adlerModulus) * (second % adlerModulus) % adlerModulus
		high = (high + (runLength%adlerModulus)*low) % adlerModulus
		high = (high + uint64(runByte)%adlerModulus*triangular) % adlerModulus
		low = (low + (runLength%adlerModulus)*(uint64(runByte)%adlerModulus)) % adlerModulus
	}

	for _, value := range suffix {
		low = (low + uint64(value)) % adlerModulus
		high = (high + low) % adlerModulus
	}

	return uint32(high<<16 | low)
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
	b.writeStoredBlock(prefix, false)
	b.writeDynamicHeader(true)

	b.putAlternating(matches * 2)
	b.put(0, 1)
}

func (b *deflateBuilder) writeStoredBlock(value []byte, final bool) {
	if final {
		b.put(1, 1)
	} else {
		b.put(0, 1)
	}

	b.put(0, 2)
	b.writeBytes(nil)

	length := len(value)
	b.put(uint32(length), 16)
	b.put(uint32(uint16(length)^0xffff), 16)

	b.writeBytes(value)
}

// writeDynamicHeader emits a block header with only symbols 256 (end), 285
// (length 258) and distance code 0 (distance one) defined, each one bit wide.
func (b *deflateBuilder) writeDynamicHeader(final bool) {
	if final {
		b.put(1, 1)
	} else {
		b.put(0, 1)
	}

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
