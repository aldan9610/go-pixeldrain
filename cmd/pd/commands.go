package main

import (
	"context"
	"fmt"

	"github.com/urfave/cli/v3"
)

// listCommand implements `pd list`.
func listCommand() *cli.Command {
	return &cli.Command{
		Name:      "list",
		Usage:     "Show the files of a list (album)",
		ArgsUsage: "LIST_ID_or_URL",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			args := cmd.Args().Slice()
			if len(args) != 1 {
				return fmt.Errorf("list: exactly one list URL or ID is required")
			}
			kind, id, err := parseURL(args[0])
			if err != nil {
				return err
			}
			if kind != "l" {
				return fmt.Errorf("list: %q is not an album link", args[0])
			}
			client := clientFrom(cmd)
			l, err := client.GetList(ctx, id)
			if err != nil {
				return err
			}
			fmt.Printf("album: %s\n", l.Title)
			fmt.Printf("link:  https://pixeldrain.com/l/%s\n", l.ID)
			fmt.Printf("files: %d\n", len(l.Files))
			for i := range l.Files {
				f := &l.Files[i]
				fmt.Printf("%3d. %-40s %10s  https://pixeldrain.com/u/%s\n", i+1, f.Name, humanBytes(f.Size), f.ID)
			}
			return nil
		},
	}
}

// deleteCommand implements `pd delete`.
func deleteCommand() *cli.Command {
	return &cli.Command{
		Name:      "delete",
		Usage:     "Delete a file you own",
		ArgsUsage: "FILE_ID_or_URL",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			args := cmd.Args().Slice()
			if len(args) != 1 {
				return fmt.Errorf("delete: exactly one file URL or ID is required")
			}
			kind, id, err := parseURL(args[0])
			if err != nil {
				return err
			}
			if kind != "u" {
				return fmt.Errorf("delete: %q is not a file link", args[0])
			}
			client := clientFrom(cmd)
			if err := client.DeleteFile(ctx, id); err != nil {
				return err
			}
			fmt.Printf("deleted %s\n", id)
			return nil
		},
	}
}

// userCommand implements `pd user`.
func userCommand() *cli.Command {
	return &cli.Command{
		Name:  "user",
		Usage: "Show information about the account owning the API key",
		Action: func(ctx context.Context, cmd *cli.Command) error {
			client := clientFrom(cmd)
			u, err := client.GetUser(ctx)
			if err != nil {
				return err
			}
			fmt.Printf("user:          %s\n", u.Username)
			fmt.Printf("email:         %s\n", u.Email)
			fmt.Printf("files:         %d\n", u.FileCount)
			fmt.Printf("storage used:  %s\n", humanBytes(u.StorageSpaceUsed))
			return nil
		},
	}
}
