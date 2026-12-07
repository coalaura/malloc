package main

import (
	"bytes"
	_ "embed"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/netip"
	"net/url"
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

var (
	//go:embed info.html
	infoHTML []byte

	infoPre    = []byte("<pre>")
	infoPreIdx = bytes.Index(infoHTML, infoPre) + len(infoPre)
)

func infoHandler(response http.ResponseWriter, request *http.Request) {
	if infoPreIdx == -1 {
		log.Println("info: missing content <pre>")

		http.Error(response, "render failed", http.StatusInternalServerError)

		return
	}

	rows, err := infoRows()
	if err != nil {
		log.Printf("info: %v", err)

		http.Error(response, "Encoding failed", http.StatusInternalServerError)

		return
	}

	response.Header().Set("Vary", "Accept-Encoding, User-Agent")
	response.Header().Set("Cache-Control", "no-store")
	response.Header().Set("Content-Type", "text/html; charset=utf-8")

	kind, acceptable := selectEncoding(request.Header.Values("Accept-Encoding"))
	chainSupported := supportsChainedEncoding(request.UserAgent())

	selected := "none (406 response)"

	if acceptable {
		chain := kind != identityEncoding && chainSupported
		selected = selectionName(kind, chain)
	}

	var builder strings.Builder

	builder.Grow(len(infoHTML))

	builder.Write(infoHTML[:infoPreIdx])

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

	payloadURL := html.EscapeString(infoPayloadURL(request))

	builder.WriteString("+--------------------+--------------+--------------+--------------+\n")
	fmt.Fprintf(&builder, "\nchain supported: %s\n", yesNo(chainSupported))
	fmt.Fprintf(&builder, "selected: %s\n", selected)
	fmt.Fprintf(&builder, "\npayload: <a href=\"%s\" target=\"_blank\">%s</a>\n", payloadURL, payloadURL)

	builder.Write(infoHTML[infoPreIdx:])

	response.Header().Set("Content-Length", strconv.Itoa(builder.Len()))

	if request.Method == http.MethodHead {
		return
	}

	_, err = io.WriteString(response, builder.String())
	if err != nil {
		log.Printf("info write: %v", err)
	}
}

func infoPayloadURL(request *http.Request) string {
	scheme := "http"
	host := request.Host

	if request.TLS != nil || request.URL.Scheme == "https" {
		scheme = "https"
	}

	peer, err := netip.ParseAddrPort(request.RemoteAddr)
	if err == nil && peer.Addr().IsLoopback() {
		// Only local proxies are trusted to supply the public origin.
		forwardedProto, _, _ := strings.Cut(request.Header.Get("X-Forwarded-Proto"), ",")
		forwardedProto = strings.TrimSpace(forwardedProto)

		if forwardedProto == "http" || forwardedProto == "https" {
			scheme = forwardedProto
		}

		forwardedHost, _, _ := strings.Cut(request.Header.Get("X-Forwarded-Host"), ",")
		forwardedHost = strings.TrimSpace(forwardedHost)

		if forwardedHost != "" {
			host = forwardedHost
		}
	}

	if host == "" {
		host = listenAddress
	}

	payloadURL := url.URL{
		Scheme: scheme,
		Host:   host,
		Path:   "/data",
	}

	return payloadURL.String()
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

	gzipInnerSize, err := deflateInnerEncodedSize(gzipChainPayloadSize, false)
	if err != nil {
		return nil, fmt.Errorf("gzip inner: %w", err)
	}

	deflateChain, err := deflateChainPayload.get(deflateChainPayloadSize, buildDeflateDeflatePayload)
	if err != nil {
		return nil, fmt.Errorf("deflate chain: %w", err)
	}

	deflateInnerSize, err := deflateInnerEncodedSize(deflateChainPayloadSize, true)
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
