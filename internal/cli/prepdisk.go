// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/egzo-ai/egzo/internal/stack"
)

// newPrepDiskCommand makes, registers and forgets the disk images of volumes (stack.DiskJob), in the disk helper: the disks volume at
// stack.DiskImages, Kata's registrations folder at stack.DiskRegistry.
func newPrepDiskCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "disk JOB",
		Short: "Make, register and forget the disk images of volumes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var job stack.DiskJob
			if err := json.Unmarshal([]byte(args[0]), &job); err != nil {
				return fmt.Errorf("the disk job is not understood: %w", err)
			}
			return runDiskJob(job, stack.DiskImages, stack.DiskRegistry, mkfs, cmd.OutOrStdout())
		},
	}
}

// mkfs makes an ext4 filesystem in an image file whose root belongs to owner, with no blocks kept for root: the agent is not root.
// dirs are made in it from the start, empty and writable by owner: the workspace root must be there before the guest makes a
// mount target under it, and the host cannot add to an image later.
func mkfs(image, owner string, dirs []string) error {
	args := []string{"-q", "-F", "-m", "0", "-E", "root_owner=" + owner}
	if len(dirs) > 0 {
		staging, err := os.MkdirTemp("", "egzo-disk")
		if err != nil {
			return fmt.Errorf("make a staging directory: %w", err)
		}
		defer func() { _ = os.RemoveAll(staging) }() // best effort cleanup
		uid, gid, err := parseOwner(owner)
		if err != nil {
			return err
		}
		for _, dir := range dirs {
			path := filepath.Join(staging, dir)
			if err := os.MkdirAll(path, 0o777); err != nil {
				return fmt.Errorf("stage %s: %w", dir, err)
			}
			if err := os.Chown(path, uid, gid); err != nil {
				return fmt.Errorf("stage %s: %w", dir, err)
			}
			if err := os.Chmod(path, 0o777); err != nil {
				return fmt.Errorf("stage %s: %w", dir, err)
			}
		}
		args = append(args, "-d", staging)
	}
	args = append(args, image)
	out, err := exec.Command("mkfs.ext4", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("mkfs.ext4: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// diskFileName is a volume name egzo makes, or a registration key: base64url with its padding.
var diskFileName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.=-]*$`)

func runDiskJob(job stack.DiskJob, images, registry string, mkfs func(image, owner string, dirs []string) error, out io.Writer) error {
	for _, dir := range job.Dirs {
		if !diskFileName.MatchString(dir) {
			return fmt.Errorf("invalid disk directory %q", dir)
		}
	}
	for _, d := range job.Disks {
		// a volume name egzo makes and a key in base64url are plain file names
		if !diskFileName.MatchString(d.Name) || (d.Key != "" && !diskFileName.MatchString(d.Key)) {
			return fmt.Errorf("invalid disk entry %q", d.Name)
		}
		image := filepath.Join(images, d.Name+".img")
		device := job.Images + "/" + d.Name + ".img" // the image, as the host sees it
		var folder string
		if d.Key != "" {
			folder = filepath.Join(registry, d.Key)
		}
		switch d.Do {
		case "make":
			if err := makeDisk(image, folder, device, job.Size, job.Owner, job.Dirs, mkfs); err != nil {
				_ = os.Remove(image)
				if folder != "" {
					_ = os.RemoveAll(folder)
				}
				fmt.Fprintf(out, "failed %s %s\n", d.Name, strings.ReplaceAll(err.Error(), "\n", " "))
				continue
			}
			fmt.Fprintf(out, "made %s\n", d.Name)
		case "register":
			if _, err := os.Stat(image); err != nil {
				continue // not a disk
			}
			written, err := register(folder, device)
			if err != nil {
				return err
			}
			if written {
				fmt.Fprintf(out, "registered %s\n", d.Name)
			} else {
				fmt.Fprintf(out, "present %s\n", d.Name)
			}
		case "forget":
			_, statErr := os.Stat(image)
			if err := os.Remove(image); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if folder != "" {
				if err := os.RemoveAll(folder); err != nil {
					return err
				}
			}
			if statErr == nil {
				fmt.Fprintf(out, "forgot %s\n", d.Name)
			}
		default:
			return fmt.Errorf("unknown disk action %q", d.Do)
		}
	}
	left, err := filepath.Glob(filepath.Join(images, "*.img"))
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "left %d\n", len(left))
	return nil
}

func makeDisk(image, folder, device string, size int64, owner string, dirs []string, mkfs func(image, owner string, dirs []string) error) error {
	if size <= 0 || folder == "" {
		return fmt.Errorf("a disk needs a size and a volume")
	}
	if _, _, err := parseOwner(owner); err != nil {
		return err
	}
	_ = os.Remove(image) // what an earlier volume of the name left
	file, err := os.OpenFile(image, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = file.Truncate(size) // sparse: a generous size costs nothing until it is used
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := mkfs(image, owner, dirs); err != nil {
		return err
	}
	_ = os.RemoveAll(folder)
	_, err = register(folder, device)
	return err
}

// register writes a volume's registration unless it already says the same; it says whether it wrote.
func register(folder, device string) (bool, error) {
	if folder == "" {
		return false, fmt.Errorf("no volume to register")
	}
	want := stack.DiskRegistration(device)
	file := filepath.Join(folder, "mountInfo.json")
	if have, err := os.ReadFile(file); err == nil && string(have) == string(want) {
		return false, nil
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(file+".tmp", want, 0o644); err != nil {
		return false, err
	}
	return true, os.Rename(file+".tmp", file)
}
