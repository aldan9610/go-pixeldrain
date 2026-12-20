package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aldan9610/go-pixeldrain/pixeldrain"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/urfave/cli/v3"
)

// mcpCommand implements `pd mcp`: runs the MCP server over stdio.
func mcpCommand() *cli.Command {
	return &cli.Command{
		Name:  "mcp",
		Usage: "Run the Model Context Protocol (MCP) server over stdio",
		Description: `Runs pd as an MCP server on stdin/stdout so AI assistants and
other MCP clients can upload, download and manage Pixeldrain files.

The API key is resolved from --api-key or PIXELDRAIN_API_KEY, exactly like
the other subcommands. Example client configuration:

    {
      "mcpServers": {
        "pixeldrain": {
          "command": "pd",
          "args": ["--api-key", "YOUR_API_KEY", "mcp"]
        }
      }
    }`,
		Action: runMCP,
	}
}

func runMCP(ctx context.Context, cmd *cli.Command) error {
	client := clientFrom(cmd)
	if client.APIKey == "" {
		fmt.Fprintln(os.Stderr, "pd mcp: warning: no API key set (--api-key or PIXELDRAIN_API_KEY); tools that need authentication will fail")
	}
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "pd",
		Title:   "Pixeldrain",
		Version: version,
	}, nil)
	addPDTools(server, client)
	return server.Run(ctx, &mcp.StdioTransport{})
}

// addPDTools registers every Pixeldrain tool on the MCP server.
func addPDTools(server *mcp.Server, client *pixeldrain.Client) {

	// ---- upload_file ----
	type uploadArgs struct {
		Path string `json:"path" jsonschema:"local path of the file to upload"`
		Name string `json:"name,omitempty" jsonschema:"remote display name; defaults to the file's base name"`
	}
	type uploadResult struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Size int64  `json:"size"`
		URL  string `json:"url"`
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "upload_file",
		Description: "Upload a local file to Pixeldrain and return its share link. Requires an API key. Large files are streamed with automatic retries.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args uploadArgs) (*mcp.CallToolResult, uploadResult, error) {
		var zero uploadResult
		if args.Path == "" {
			return nil, zero, fmt.Errorf("path is required")
		}
		f, err := os.Open(args.Path)
		if err != nil {
			return nil, zero, fmt.Errorf("opening %s: %w", args.Path, err)
		}
		defer f.Close()
		name := args.Name
		if name == "" {
			name = filepath.Base(args.Path)
		}
		info, err := client.UploadFile(ctx, name, f)
		if err != nil {
			return nil, zero, fmt.Errorf("uploading %s: %w", name, err)
		}
		out := uploadResult{ID: info.ID, Name: info.Name, Size: info.Size, URL: "https://pixeldrain.com/u/" + info.ID}
		return textResult(out), out, nil
	})

	// ---- download ----
	type downloadArgs struct {
		URL       string `json:"url" jsonschema:"Pixeldrain file URL (https://pixeldrain.com/u/ID) or album URL (https://pixeldrain.com/l/ID)"`
		All       bool   `json:"all,omitempty" jsonschema:"download every file of the album; required for album URLs"`
		OutputDir string `json:"output_dir,omitempty" jsonschema:"destination directory (default: current directory)"`
		Filename  string `json:"filename,omitempty" jsonschema:"save a single file under this name"`
		Force     bool   `json:"force,omitempty" jsonschema:"overwrite existing files"`
	}
	type downloadResult struct {
		Files []string `json:"files"`
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "download",
		Description: "Download a Pixeldrain file (or a whole album with all=true) to the local filesystem. Files already present with the same size are skipped unless force=true. Returns the saved paths.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args downloadArgs) (*mcp.CallToolResult, downloadResult, error) {
		var zero downloadResult
		if args.URL == "" {
			return nil, zero, fmt.Errorf("url is required")
		}
		kind, id, err := parseURL(args.URL)
		if err != nil {
			return nil, zero, err
		}
		dir := args.OutputDir
		if dir == "" {
			dir = "."
		}
		var files []string
		switch kind {
		case "u":
			if args.All {
				return nil, zero, fmt.Errorf("all=true is only valid for album (pixeldrain.com/l/...) URLs")
			}
			info, err := client.GetFileInfo(ctx, id)
			if err != nil {
				return nil, zero, fmt.Errorf("fetching file info for %s: %w", id, err)
			}
			name := args.Filename
			if name == "" {
				name = info.Name
			}
			dest := filepath.Join(dir, name)
			if err := fetchToFile(ctx, client, id, info, dest, !args.Force, args.Force); err != nil {
				return nil, zero, err
			}
			files = append(files, dest)
		case "l":
			if !args.All {
				return nil, zero, fmt.Errorf("use all=true to download every file of an album")
			}
			list, err := client.GetList(ctx, id)
			if err != nil {
				return nil, zero, fmt.Errorf("fetching album %s: %w", id, err)
			}
			for i := range list.Files {
				f := &list.Files[i]
				dest := filepath.Join(dir, f.Name)
				if err := fetchToFile(ctx, client, f.ID, f, dest, !args.Force, args.Force); err != nil {
					return nil, zero, err
				}
				files = append(files, dest)
			}
		}
		out := downloadResult{Files: files}
		return textResult(out), out, nil
	})

	// ---- file_info ----
	type fileInfoArgs struct {
		File string `json:"file" jsonschema:"file ID or https://pixeldrain.com/u/ID URL"`
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "file_info",
		Description: "Get metadata of a Pixeldrain file: name, size, mime type, upload date, downloads, bandwidth used, availability and more.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args fileInfoArgs) (*mcp.CallToolResult, *pixeldrain.FileInfo, error) {
		if args.File == "" {
			return nil, nil, fmt.Errorf("file is required")
		}
		id, err := fileRef(args.File)
		if err != nil {
			return nil, nil, err
		}
		info, err := client.GetFileInfo(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		return textResult(info), info, nil
	})

	// ---- list_album ----
	type listAlbumArgs struct {
		List string `json:"list" jsonschema:"album ID or https://pixeldrain.com/l/ID URL"`
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_album",
		Description: "List the files of a Pixeldrain album (list), with their names, sizes and links.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args listAlbumArgs) (*mcp.CallToolResult, *pixeldrain.ListInfo, error) {
		if args.List == "" {
			return nil, nil, fmt.Errorf("list is required")
		}
		id, err := listRef(args.List)
		if err != nil {
			return nil, nil, err
		}
		l, err := client.GetList(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		return textResult(l), l, nil
	})

	// ---- create_album ----
	type createAlbumArgs struct {
		Title   string   `json:"title" jsonschema:"title of the new album"`
		FileIDs []string `json:"file_ids" jsonschema:"IDs of the files to include in the album"`
	}
	type albumRef struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "create_album",
		Description: "Create a Pixeldrain album (list) grouping existing file IDs under a title, and return its link. Requires an API key.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args createAlbumArgs) (*mcp.CallToolResult, albumRef, error) {
		var zero albumRef
		if args.Title == "" {
			return nil, zero, fmt.Errorf("title is required")
		}
		if len(args.FileIDs) == 0 {
			return nil, zero, fmt.Errorf("file_ids is required (an album cannot be empty)")
		}
		list, err := client.CreateList(ctx, args.Title, args.FileIDs)
		if err != nil {
			return nil, zero, fmt.Errorf("creating album %q: %w", args.Title, err)
		}
		out := albumRef{ID: list.ID, URL: "https://pixeldrain.com/l/" + list.ID}
		return textResult(out), out, nil
	})

	// ---- delete_file ----
	type deleteArgs struct {
		File string `json:"file" jsonschema:"file ID or https://pixeldrain.com/u/ID URL"`
	}
	type deleted struct {
		ID      string `json:"id"`
		Deleted bool   `json:"deleted"`
	}
	mcp.AddTool(server, &mcp.Tool{
		Name:        "delete_file",
		Description: "Delete a Pixeldrain file owned by the account of the API key. This cannot be undone. Requires an API key.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args deleteArgs) (*mcp.CallToolResult, deleted, error) {
		var zero deleted
		if args.File == "" {
			return nil, zero, fmt.Errorf("file is required")
		}
		id, err := fileRef(args.File)
		if err != nil {
			return nil, zero, err
		}
		if err := client.DeleteFile(ctx, id); err != nil {
			return nil, zero, err
		}
		out := deleted{ID: id, Deleted: true}
		return textResult(out), out, nil
	})

	// ---- user_info ----
	mcp.AddTool(server, &mcp.Tool{
		Name:        "user_info",
		Description: "Show the Pixeldrain account tied to the configured API key: username, email, file count and storage used. Requires an API key.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, *pixeldrain.UserInfo, error) {
		u, err := client.GetUser(ctx)
		if err != nil {
			return nil, nil, err
		}
		return textResult(u), u, nil
	})
}

// textResult renders v as JSON text content, so MCP clients that only read
// text (instead of structured output) still see the full result.
func textResult(v any) *mcp.CallToolResult {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		b = []byte(fmt.Sprint(v))
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
	}
}

// fileRef extracts a file ID from a /u/ URL, a "u/ID" string or a bare ID.
func fileRef(s string) (string, error) {
	kind, id, err := parseURL(s)
	if err == nil {
		if kind != "u" {
			return "", fmt.Errorf("%q is an album link; expected a file link (pixeldrain.com/u/...)", s)
		}
		return id, nil
	}
	if v := bareID(s); v != "" {
		return v, nil
	}
	return "", err
}

// listRef extracts a list ID from an /l/ URL, an "l/ID" string or a bare ID.
func listRef(s string) (string, error) {
	kind, id, err := parseURL(s)
	if err == nil {
		if kind != "l" {
			return "", fmt.Errorf("%q is a file link; expected an album link (pixeldrain.com/l/...)", s)
		}
		return id, nil
	}
	if v := bareID(s); v != "" {
		return v, nil
	}
	return "", err
}

// bareID returns s when it looks like a bare Pixeldrain ID (no separators).
func bareID(s string) string {
	if s == "" || strings.ContainsAny(s, "/.:") {
		return ""
	}
	return s
}
