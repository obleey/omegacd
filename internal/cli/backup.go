package cli

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
)

// backup writes the Control Plane's backup (Q114) to a new file, owner-only: the database, and the encrypted Git
// credentials with an in-process Source Server. The keys aren't in it (Q115): it says which to keep apart, and where a
// standalone Source Server's credentials are, read from what the tar holds (M7-04 finding 74).
func (c *CLI) backup(ctx context.Context, args []string) error {
	var o opts
	pos, err := parse(c.flags("backup", &o), args, 1, 1)
	if err != nil {
		return err
	}
	cl, err := c.client(o)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(pos[0], os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("backup file: %w (it is never overwritten)", err)
	}
	resp, err := cl.request(ctx, "GET", "/api/backup", nil)
	if err == nil {
		_, err = io.Copy(f, resp.Body)
		resp.Body.Close()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(pos[0])
		return err
	}
	const master = "the Master Key (OMEGACD_AGE_KEY_FILE; without it, enter the registry credentials again)"
	if holds(pos[0], "credentials.age") {
		fmt.Fprintf(c.Stdout, "backup written to %s: the database and the encrypted Git credentials.\n"+
			"Not in it, keep them apart: %s and the Source Server's source.key (without it, enter the Git credentials "+
			"again).\n", pos[0], master)
		return nil
	}
	fmt.Fprintf(c.Stdout, "backup written to %s: the database.\n"+
		"The Git credentials aren't in it: the standalone Source Server keeps them, with its source.key, in its own data "+
		"(Docker Compose: the source-data volume; the .deb: /var/lib/omegacd-source); back those up together.\n"+
		"Not in it either, keep it apart: %s.\n", pos[0], master)
	return nil
}

// holds says whether the tar file has an entry named name.
func holds(file, name string) bool {
	f, err := os.Open(file)
	if err != nil { // coverage: unreachable, the file was just written by this process
		return false
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if err != nil {
			return false
		}
		if h.Name == name {
			return true
		}
	}
}
