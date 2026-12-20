// Command pd is a clean-room CLI for the public Pixeldrain API.
//
// It uploads, downloads and lists files and albums from the terminal.
//
// Authentication: the Pixeldrain API requires the API key as the *password*
// of HTTP Basic Auth (the username is ignored). The key is taken from the
// --api-key flag, falling back to the PIXELDRAIN_API_KEY environment
// variable. (In pd v0.9.4 the --api-key flag was broken: the key was sent
// in a way the server rejected. Both paths work here.)
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/aldan9610/go-pixeldrain/pixeldrain"
	"github.com/urfave/cli/v3"
)

// version is overridden at build time with -ldflags "-X main.version=x.y.z".
var version = "1.0.0"

func main() {
	cmd := &cli.Command{
		Name:    "pd",
		Usage:   "Upload, download and manage files on Pixeldrain",
		Version: version,
		Flags: []cli.Flag{
			// FIX (bug #1): in v0.9.4 this flag existed but never made
			// it into the HTTP requests. Here it is read once, after
			// flag parsing, and wired into the client constructor.
			&cli.StringFlag{
				Name:    "api-key",
				Usage:   "Pixeldrain API key (overrides the PIXELDRAIN_API_KEY environment variable)",
				Sources: cli.EnvVars("PIXELDRAIN_API_KEY"),
				Aliases: []string{"k"},
			},
		},
		Commands: []*cli.Command{
			uploadCommand(),
			downloadCommand(),
			listCommand(),
			deleteCommand(),
			userCommand(),
			mcpCommand(),
		},
	}
	if err := cmd.Run(context.Background(), os.Args); err != nil {
		fmt.Fprintf(os.Stderr, "pd: %v\n", err)
		os.Exit(1)
	}
}

// clientFrom builds a client from the resolved API key. The
// PIXELDRAIN_BASE_URL environment variable can redirect the client at
// another API endpoint (useful for tests).
func clientFrom(cmd *cli.Command) *pixeldrain.Client {
	c := pixeldrain.New(cmd.String("api-key"))
	if base := os.Getenv("PIXELDRAIN_BASE_URL"); base != "" {
		c.BaseURL = strings.TrimRight(base, "/")
	}
	return c
}

// uploadCommand implements `pd upload`.
func uploadCommand() *cli.Command {
	return &cli.Command{
		Name:      "upload",
		Usage:     "Upload files and print their Pixeldrain links",
		ArgsUsage: "[--] FILE[:NAME] [FILE[:NAME]...]",
		Description: `Upload one or more files. Each argument is a local path, optionally
followed by ':NAME' to set the remote display name. Use '-' as the path to
read from stdin, e.g.  pd upload -- -:backup.tar.gz. Use --album to group
the uploads into a new list (album) whose link is printed at the end.`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "album", Usage: "create a list with this title and add the uploads to it"},
			&cli.BoolFlag{Name: "quiet", Aliases: []string{"q"}, Usage: "print only the links"},
		},
		Action: runUpload,
	}
}

func runUpload(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args().Slice()
	if len(args) == 0 {
		return errors.New("upload: no files given (use 'pd upload file.txt' or 'pd upload -- -:name.tar.gz' for stdin)")
	}
	client := clientFrom(cmd)
	if client.APIKey == "" {
		// The API does not support anonymous uploads; fail early with a
		// clear message instead of a server-side 401.
		return errors.New("upload: an API key is required (set --api-key or the PIXELDRAIN_API_KEY environment variable)")
	}
	quiet := cmd.Bool("quiet")

	var ids []string
	for _, arg := range args {
		path, name := arg, ""
		if i := strings.LastIndex(arg, ":"); i > 0 {
			path, name = arg[:i], arg[i+1:]
		}
		if name == "" {
			// The remote display name defaults to the file's base
			// name; full paths are not valid remote names.
			name = filepath.Base(path)
		}
		if strings.ContainsAny(name, "/\\\x00") {
			return fmt.Errorf("upload: remote name %q must not contain path separators", name)
		}
		id, err := uploadOne(ctx, client, path, name, quiet)
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}

	if title := cmd.String("album"); title != "" && len(ids) > 0 {
		list, err := client.CreateList(ctx, title, ids)
		if err != nil {
			return fmt.Errorf("creating album %q: %w", title, err)
		}
		fmt.Printf("album: https://pixeldrain.com/l/%s\n", list.ID)
	}
	return nil
}

// uploadOne streams one file (or stdin) to Pixeldrain.
func uploadOne(ctx context.Context, client *pixeldrain.Client, path, name string, quiet bool) (string, error) {
	var f *os.File
	var err error
	isStdin := path == "-"
	if isStdin {
		f = os.Stdin
	} else {
		f, err = os.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
	}
	if isStdin {
		// Spool stdin to a temp file so the retry logic can rewind it.
		var tmp *os.File
		tmp, err = os.CreateTemp("", "pd-upload-*")
		if err != nil {
			return "", err
		}
		defer os.Remove(tmp.Name())
		defer tmp.Close()
		size, err := io.Copy(tmp, f)
		if err != nil {
			return "", fmt.Errorf("reading stdin: %w", err)
		}
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		if !quiet {
			fmt.Fprintf(os.Stderr, "uploading %s (%s) from stdin\n", name, humanBytes(size))
		}
		info, err := client.UploadFile(ctx, name, tmp)
		if err != nil {
			return "", fmt.Errorf("uploading %s: %w", name, err)
		}
		return finishUpload(info, quiet)
	}

	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !quiet {
		fmt.Fprintf(os.Stderr, "uploading %s (%s)\n", name, humanBytes(fi.Size()))
	}
	// os.File implements io.ReadSeeker, so the client streams it directly
	// (constant memory) and can rewind it to retry transient failures —
	// huge files no longer abort mid-transfer (bug #2 in v0.9.4).
	info, err := client.UploadFile(ctx, name, f)
	if err != nil {
		return "", fmt.Errorf("uploading %s: %w", name, err)
	}
	return finishUpload(info, quiet)
}

func finishUpload(info *pixeldrain.FileInfo, quiet bool) (string, error) {
	if !quiet {
		fmt.Fprintf(os.Stderr, "uploaded: https://pixeldrain.com/u/%s\n", info.ID)
	}
	fmt.Printf("https://pixeldrain.com/u/%s\n", info.ID)
	return info.ID, nil
}

// humanBytes formats a byte count for progress messages.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
