package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
)

const infoByteUnit = 1024

type infoRow struct {
	config      string
	transferred uint64
	single      uint64
	double      uint64
}

// innerSizeOrBuild uses the size recorded during warm-up, or measures it once
// if the payload was built directly by a request before warm-up finished.
func (p *compressedPayload) innerSizeOrBuild(size uint64, build builderFunction) (uint64, error) {
	if p.innerSize != 0 {
		return p.innerSize, nil
	}

	inner, err := build(size)
	if err != nil {
		return 0, err
	}

	return uint64(len(inner)), nil
}

func infoHandler(response http.ResponseWriter, request *http.Request) {
	rows, err := infoRows()
	if err != nil {
		log.Printf("info: %v", err)
		http.Error(response, "Encoding failed", http.StatusInternalServerError)

		return
	}

	response.Header().Set("Vary", "Accept-Encoding, User-Agent")
	response.Header().Set("Cache-Control", "no-store")
	response.Header().Set("Content-Type", "text/plain; charset=utf-8")

	kind, acceptable := selectEncoding(request.Header.Values("Accept-Encoding"))
	chainSupported := supportsChainedEncoding(request.UserAgent())

	selected := "none (406 response)"

	if acceptable {
		chain := kind != identityEncoding && chainSupported
		selected = selectionName(kind, chain)
	}

	var builder strings.Builder

	builder.WriteString("decompression bomb configurations\n\n")
	builder.WriteString("+--------------------+--------------+--------------+--------------+\n")
	fmt.Fprintf(&builder, "| %-18s | %-12s | %-12s | %-12s |\n", "configuration", "transferred", "1 decode", "2 decodes")
	builder.WriteString("+--------------------+--------------+--------------+--------------+\n")

	for _, row := range rows {
		double := "-"

		if row.double != 0 {
			double = formatBytes(row.double)
		}

		fmt.Fprintf(&builder, "| %-18s | %-12s | %-12s | %-12s |\n", row.config, formatBytes(row.transferred), formatBytes(row.single), double)
	}

	builder.WriteString("+--------------------+--------------+--------------+--------------+\n")
	fmt.Fprintf(&builder, "\nchained encodings supported by this browser: %s\n", yesNo(chainSupported))
	fmt.Fprintf(&builder, "selected for this browser: %s\n", selected)
	builder.WriteString("\nidentity is sent raw and single decode is the final size. For chained configurations, 1 decode is the intermediate stream and 2 decodes is the final size.\n")

	response.Header().Set("Content-Length", strconv.Itoa(builder.Len()))

	if request.Method == http.MethodHead {
		return
	}

	_, err = io.WriteString(response, builder.String())
	if err != nil {
		log.Printf("info write: %v", err)
	}
}

func infoRows() ([]infoRow, error) {
	brotliChain, err := brotliChainPayload.get(brotliChainPayloadSize, buildBrotliBrotliPayload)
	if err != nil {
		return nil, fmt.Errorf("brotli chain: %w", err)
	}

	gzipChain, err := gzipChainPayload.get(gzipChainPayloadSize, buildGzipGzipPayload)
	if err != nil {
		return nil, fmt.Errorf("gzip chain: %w", err)
	}

	gzipInnerSize, err := gzipChainPayload.innerSizeOrBuild(gzipChainPayloadSize, buildGzipPayload)
	if err != nil {
		return nil, fmt.Errorf("gzip inner: %w", err)
	}

	deflateChain, err := deflateChainPayload.get(deflateChainPayloadSize, buildDeflateDeflatePayload)
	if err != nil {
		return nil, fmt.Errorf("deflate chain: %w", err)
	}

	deflateInnerSize, err := deflateChainPayload.innerSizeOrBuild(deflateChainPayloadSize, buildZlibPayload)
	if err != nil {
		return nil, fmt.Errorf("deflate inner: %w", err)
	}

	gzipSingle, err := gzipSinglePayload.get(gzipSinglePayloadSize, buildGzipPayload)
	if err != nil {
		return nil, fmt.Errorf("gzip: %w", err)
	}

	deflateSingle, err := deflateSinglePayload.get(deflateSinglePayloadSize, buildZlibPayload)
	if err != nil {
		return nil, fmt.Errorf("deflate: %w", err)
	}

	rows := []infoRow{
		{"br, br", uint64(len(brotliChain)), brotliEncodedSize(brotliChainPayloadSize), brotliChainPayloadSize},
		{"gzip, gzip", uint64(len(gzipChain)), gzipInnerSize, gzipChainPayloadSize},
		{"deflate, deflate", uint64(len(deflateChain)), deflateInnerSize, deflateChainPayloadSize},
		{"br", brotliEncodedSize(brotliSinglePayloadSize), brotliSinglePayloadSize, 0},
		{"gzip", uint64(len(gzipSingle)), gzipSinglePayloadSize, 0},
		{"deflate", uint64(len(deflateSingle)), deflateSinglePayloadSize, 0},
		{"identity", identityPayloadSize, identityPayloadSize, 0},
	}

	return rows, nil
}

func selectionName(kind encodingKind, chain bool) string {
	name := encodingName(kind)

	if !chain {
		return name
	}

	return name + ", " + name
}

func encodingName(kind encodingKind) string {
	switch kind {
	case brotliEncoding:
		return "br"
	case gzipEncoding:
		return "gzip"
	case deflateEncoding:
		return "deflate"
	default:
		return "identity"
	}
}

func formatBytes(size uint64) string {
	if size < infoByteUnit {
		return strconv.FormatUint(size, 10) + " B"
	}

	divisor := uint64(infoByteUnit)
	exponent := 0

	for size/divisor >= infoByteUnit && exponent < 4 {
		divisor *= infoByteUnit
		exponent++
	}

	return fmt.Sprintf("%.1f %ciB", float64(size)/float64(divisor), "KMGTP"[exponent])
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}

	return "no"
}
