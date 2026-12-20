package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/aldan9610/go-pixeldrain/pixeldrain"
	"github.com/urfave/cli/v3"
)

// downloadCommand implements `pd download`.
func downloadCommand() *cli.Command {
	return &cli.Command{
		Name:      "download",
		Usage:     "Download a file or an entire album from Pixeldrain",
		ArgsUsage: "URL",
		Description: `Download a file (https://pixeldrain.com/u/ID) or a whole album
(https://pixeldrain.com/l/ID, requires --all).`,
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "output", Aliases: []string{"o"}, Usage: "destination directory (default: current directory)", Value: "."},
			&cli.StringFlag{Name: "filename", Usage: "save a single file under this name"},
			&cli.BoolFlag{Name: "all", Aliases: []string{"a"}, Usage: "download every file of the album"},
			&cli.BoolFlag{Name: "continue", Aliases: []string{"c"}, Usage: "skip files that already exist with the same size"},
			&cli.BoolFlag{Name: "force", Aliases: []string{"f"}, Usage: "overwrite existing files"},
		},
		Action: runDownload,
	}
}

// parseURL accepts u/ID, l/ID, /u/ID, /l/ID, full URLs or bare IDs, and
// returns the kind ("u" or "l") and the ID.
func parseURL(s string) (kind, id string, err error) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "www.")
	s = strings.TrimPrefix(s, "pixeldrain.com/")
	for _, p := range []string{"u/", "l/"} {
		if strings.HasPrefix(s, p) {
			k := string(p[0])
			return k, strings.Trim(strings.TrimPrefix(s, p), "/"), nil
		}
	}
	return "", "", fmt.Errorf("unrecognized target %q: expected https://pixeldrain.com/u/ID or https://pixeldrain.com/l/ID", s)
}

func runDownload(ctx context.Context, cmd *cli.Command) error {
	args := cmd.Args().Slice()
	if len(args) != 1 {
		return errors.New("download: exactly one URL argument is required")
	}
	kind, id, err := parseURL(args[0])
	if err != nil {
		return err
	}
	client := clientFrom(cmd)

	switch kind {
	case "u":
		if cmd.Bool("all") {
			return errors.New("download: --all is only valid for album (pixeldrain.com/l/...) links")
		}
		return downloadFileByID(ctx, client, id, cmd.String("output"), cmd.String("filename"), cmd.Bool("continue"), cmd.Bool("force"))
	case "l":
		if !cmd.Bool("all") {
			return errors.New("download: use --all to download every file of an album")
		}
		return downloadAlbum(ctx, client, id, cmd.String("output"), cmd.Bool("continue"), cmd.Bool("force"))
	}
	return nil
}

func downloadFileByID(ctx context.Context, client *pixeldrain.Client, id, dir, filename string, cont, force bool) error {
	info, err := client.GetFileInfo(ctx, id)
	if err != nil {
		return fmt.Errorf("fetching file info for %s: %w", id, err)
	}
	name := filename
	if name == "" {
		name = info.Name
		if name == "" {
			name = id
		}
	}
	dest := filepath.Join(dir, name)
	return fetchToFile(ctx, client, id, info, dest, cont, force)
}

func downloadAlbum(ctx context.Context, client *pixeldrain.Client, id, dir string, cont, force bool) error {
	list, err := client.GetList(ctx, id)
	if err != nil {
		return fmt.Errorf("fetching album %s: %w", id, err)
	}
	if len(list.Files) == 0 {
		fmt.Printf("album %q is empty\n", list.Title)
		return nil
	}
	fmt.Printf("album %q: %d file(s)\n", list.Title, len(list.Files))
	for i := range list.Files {
		f := &list.Files[i]
		dest := filepath.Join(dir, f.Name)
		fmt.Printf("[%d/%d] %s (%s)\n", i+1, len(list.Files), f.Name, humanBytes(f.Size))
		if err := fetchToFile(ctx, client, f.ID, f, dest, cont, force); err != nil {
			return err
		}
	}
	return nil
}

// fetchToFile downloads one file to dest, honoring --continue and --force.
func fetchToFile(ctx context.Context, client *pixeldrain.Client, id string, info *pixeldrain.FileInfo, dest string, cont, force bool) error {
	if st, err := os.Stat(dest); err == nil {
		if cont && info != nil && st.Size() == info.Size {
			fmt.Printf("skipping %s (already downloaded)\n", dest)
			return nil
		}
		if !force {
			return fmt.Errorf("%s already exists (use --force to overwrite or --continue to resume matching sizes)", dest)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	resp, err := client.DownloadFile(ctx, id)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s: status %d", id, resp.StatusCode)
	}
	tmp := dest + ".part"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, resp.Body)
	cerr := out.Close()
	if err != nil || cerr != nil {
		os.Remove(tmp)
		return fmt.Errorf("writing %s: %v", dest, errors.Join(err, cerr))
	}
	if info != nil && info.Size > 0 && n != info.Size {
		os.Remove(tmp)
		return fmt.Errorf("%s: got %d bytes, expected %d", dest, n, info.Size)
	}
	return os.Rename(tmp, dest)
}
