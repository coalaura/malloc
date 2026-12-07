package main

import (
	"log"
	"net/http"
	"time"
)

const (
	listenAddress = "localhost:6967"

	// Decoded sizes per encoding, chosen so the wire stays small and the first
	// decode layer stays modest. Every size is the largest multiple of
	// payloadAlignment at or below the intended target.
	brotliChainPayloadSize   = 137_438_952_960 // 128 GiB
	gzipChainPayloadSize     = 34_359_738_240  // 32 GiB
	deflateChainPayloadSize  = 34_359_738_240
	brotliSinglePayloadSize  = 34_359_738_240
	gzipSinglePayloadSize    = 8_589_934_560 // 8 GiB
	deflateSinglePayloadSize = 8_589_934_560

	// Clients that accept no compression get a smaller body instead of a full
	// payload over the wire, staying under the transfer budget.
	identityPayloadSize = 8 * 1024 * 1024
)

func main() {
	sizes := [...]uint64{
		brotliChainPayloadSize,
		gzipChainPayloadSize,
		deflateChainPayloadSize,
		brotliSinglePayloadSize,
		gzipSinglePayloadSize,
		deflateSinglePayloadSize,
	}

	for _, size := range sizes {
		err := validatePayloadSize(size)
		if err != nil {
			log.Fatal(err)
		}
	}

	mux := http.NewServeMux()

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead:
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}

		w.Header().Set("Location", "/")
		w.WriteHeader(http.StatusFound)
	})

	mux.HandleFunc("GET /", infoHandler)
	mux.HandleFunc("GET /data", payloadHandler)

	err := buildCompressedPayloads()
	if err != nil {
		log.Fatal(err)
	}

	server := http.Server{
		Addr:              listenAddress,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      5 * time.Minute,
		IdleTimeout:       60 * time.Second,
	}

	log.Printf("listening on http://%s (up to %d decoded bytes per response)", listenAddress, brotliChainPayloadSize)

	err = server.ListenAndServe()
	if err != nil {
		log.Fatal(err)
	}
}
