# go-pixeldrain

`pd` is a command-line tool and MCP server for [Pixeldrain](https://pixeldrain.com):
upload, download and manage files and albums straight from your terminal,
shell scripts, pipelines and AI assistants.

This is a **clean-room implementation** of the `pd` command: it was written
from scratch against the [public Pixeldrain API documentation](https://pixeldrain.com/api)
and the README of the original tool, without using its source code, and it
fixes the two bugs documented in `pd` v0.9.4:

1. **`--api-key` now works.** Pixeldrain requires the API key to be sent as
   the **password** of HTTP Basic Auth (the username is ignored by the
   server). In v0.9.4 the flag existed but the key never reached the server
   in the form it expects, so requests failed with `authentication_required`
   (401), while the `PIXELDRAIN_API_KEY` environment variable did work. Both
   paths work here: the key is always sent as the Basic Auth password
   (`username` empty, `password` = API key).
2. **Huge uploads no longer abort.** The HTTP client no longer has an
   overall request timeout — an overall deadline is exactly what kills a
   multi-gigabyte PUT halfway through. Uploads are streamed with a known
   `Content-Length` (no chunked encoding, no buffering the whole file in
   memory), with automatic retries with exponential backoff on transient
   failures (network errors, 5xx, 429) and body rewinding from a seekable
   file handle, so a flaky connection cannot abort a big transfer.

## Install

```console
$ go install github.com/aldan9610/go-pixeldrain/cmd/pd@latest
```

Or build from source:

```console
$ git clone https://github.com/aldan9610/go-pixeldrain
$ cd go-pixeldrain
$ go build -o pd ./cmd/pd
```

## Authentication

Get an API key from <https://pixeldrain.com/user/api_keys> (anonymous
uploads are not supported by the API). Then either:

```console
$ export PIXELDRAIN_API_KEY="your-api-key"     # recommended
$ pd --api-key "your-api-key" upload file.zip  # or per invocation
```

The `--api-key` flag takes precedence over the environment variable.
Downloads of public files do not require a key.

## Usage

### Upload

```console
$ pd upload artwork.png
https://pixeldrain.com/u/AbCdEf

# custom display name (path:NAME syntax)
$ pd upload output_0042.png:cyberpunk-city.png

# several files at once, grouped into an album
$ pd upload --album "Neon Dreams" concept1.png concept2.png concept3.png
https://pixeldrain.com/u/AAAAAA
https://pixeldrain.com/u/BBBBBB
album: https://pixeldrain.com/l/w3yRLd

# stdin: use '-' as path and give a name (the '--' stops flag parsing)
$ cat build.log | pd upload -- -:build.log
$ tar zcf - my-app | pd upload -- -:my-app.tar.gz
```

Uploads print their `https://pixeldrain.com/u/<id>` link on stdout (one per
line), so they compose well in scripts:

```console
$ pd upload --quiet big.iso | tee links.txt
```

### Download

```console
$ pd download https://pixeldrain.com/u/AbCdEf            # one file, current dir
$ pd download -o ./downloads https://pixeldrain.com/u/AbCdEf
$ pd download --all https://pixeldrain.com/l/w3yRLd       # whole album
$ pd download --continue https://pixeldrain.com/l/w3yRLd  # skip files already complete
$ pd download --force https://pixeldrain.com/u/AbCdEf     # overwrite
```

Files are downloaded to a `.part` file first and renamed when complete, and
the final size is verified against the server-reported size.

### Manage

```console
$ pd list https://pixeldrain.com/l/w3yRLd    # show an album's files
$ pd delete https://pixeldrain.com/u/AbCdEf  # delete a file you own
$ pd user                                    # account info for the API key
```

### Redirect the endpoint (testing)

```console
$ export PIXELDRAIN_BASE_URL="http://127.0.0.1:8765/api"
```

## MCP server

`pd mcp` runs a [Model Context Protocol](https://modelcontextprotocol.io)
server over stdio, so MCP clients (Claude Desktop, Claude Code, VS Code,
Cursor, …) can manage Pixeldrain files directly. Add to your client's
configuration:

```json
{
  "mcpServers": {
    "pixeldrain": {
      "command": "pd",
      "args": ["--api-key", "YOUR_API_KEY", "mcp"]
    }
  }
}
```

(The key can also come from the `PIXELDRAIN_API_KEY` environment variable of
the server process.)

Available tools:

| Tool          | What it does                                                        |
| ------------- | ------------------------------------------------------------------- |
| `upload_file` | Upload a local file; optional custom display name; returns the link |
| `download`    | Download a file (or a whole album with `all=true`) to a directory   |
| `file_info`   | Metadata of a file: size, mime, dates, downloads, availability…     |
| `list_album`  | Files of an album with names, sizes and links                       |
| `create_album`| Group existing file IDs into a new album                            |
| `delete_file` | Delete a file owned by the key's account (cannot be undone)         |
| `user_info`   | Account info tied to the API key                                    |

Every tool returns both plain-text JSON (for text-only clients) and
structured output. Errors are reported as MCP tool errors (`isError`), never
as crashes.

## Exit codes

| Code | Meaning                                        |
| ---- | ---------------------------------------------- |
| 0    | success                                        |
| 1    | error (bad arguments, API error, I/O failure)  |

## Go SDK

The CLI is a thin wrapper over the importable client package:

```go
client := pixeldrain.New(os.Getenv("PIXELDRAIN_API_KEY"))

info, err := client.UploadFile(ctx, "backup.tar.gz", file)
// info.ID, info.Name, info.Size, ...

list, err := client.CreateList(ctx, "Backups", []string{info.ID})
```

See the [API documentation](https://pixeldrain.com/api) for the semantics of
each endpoint and [pixeldrain/client.go](pixeldrain/client.go) for the full
surface.

## Development

```console
$ go test ./...   # unit tests (httptest-based, no network)
$ go vet ./...
```

The repository includes a GitHub Actions workflow that builds and tests on
every push.

## License

MIT — see [LICENSE](LICENSE).
