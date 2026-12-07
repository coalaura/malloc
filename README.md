# malloc

Send the smallest biggest payload.

`malloc` is a small HTTP server that serves hand-crafted Brotli, gzip and deflate streams designed to maximize expansion ratio - down to 108 bytes on the wire for a 128 GiB decoded response.

## Payloads

Responses are negotiated from `Accept-Encoding` (preferring `br`, `gzip`, `deflate`, then `identity`) and `User-Agent`. Chained encodings are served to Chromium- and Firefox-based clients; WebKit and other clients receive a single layer.

| Encoding | Transferred | 1 Decode | 2 Decodes |
| :--- | ---: | ---: | ---: |
| `br, br` | 108 B | 102.5 KiB | 128.0 GiB |
| `gzip, gzip` | 32.3 KiB | 31.8 MiB | 32.0 GiB |
| `deflate, deflate` | 32.3 KiB | 31.8 MiB | 32.0 GiB |
| `br` | 26.0 KiB | 32.0 GiB | - |
| `gzip` | 7.9 MiB | 8.0 GiB | - |
| `deflate` | 7.9 MiB | 8.0 GiB | - |
| `identity` | 8.0 MiB | 8.0 MiB | - |

## Installation

Download a prebuilt binary for Linux, macOS or Windows (`amd64` / `arm64`) from [GitHub Releases](https://github.com/coalaura/malloc/releases). Each release includes `SHA256SUMS` and build attestations.

To build from source (requires Go 1.27+):

```sh
go build .
```

## Usage

Start the server:

```sh
./malloc
```

On startup, `malloc` pre-builds the compressed payloads in memory and listens on `http://localhost:6967`:

- `GET /` - info page with the payload table, detected client capabilities and a link to `/data`
- `GET /data` - serves the negotiated payload (`text/plain; charset=utf-8`, `Cache-Control: no-store`)

## License

Licensed under the [MPL-2.0](LICENSE).
