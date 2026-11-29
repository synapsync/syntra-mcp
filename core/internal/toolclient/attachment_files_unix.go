//go:build linux || darwin

package toolclient

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func attachmentParent(path string) (int, error) {
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, errAttachmentPath
	}
	parent := strings.TrimPrefix(filepath.Dir(path), "/")
	if parent == "" {
		return fd, nil
	}
	for part := range strings.SplitSeq(parent, "/") {
		child, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		_ = unix.Close(fd)
		if err != nil {
			return -1, errAttachmentPath
		}
		fd = child
	}
	return fd, nil
}

func openAttachmentUpload(path string) (*os.File, error) {
	parent, err := attachmentParent(path)
	if err != nil {
		return nil, err
	}
	defer unix.Close(parent)
	name := filepath.Base(path)
	var stat unix.Stat_t
	if unix.Fstatat(parent, name, &stat, unix.AT_SYMLINK_NOFOLLOW) != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, fmt.Errorf("%w: upload requires a regular file without symbolic links", ErrAttachment)
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, errAttachmentPath
	}
	return os.NewFile(uintptr(fd), name), nil
}

func writeAttachmentDownload(path string, transfer func(*os.File) error) error {
	parent, err := attachmentParent(path)
	if err != nil {
		return err
	}
	defer unix.Close(parent)
	name := filepath.Base(path)
	fd, err := unix.Openat(parent, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return fmt.Errorf("%w: output must be a new file in an existing directory", ErrAttachment)
	}
	dest := os.NewFile(uintptr(fd), name)
	info, statErr := dest.Stat()
	err = transfer(dest)
	if closeErr := dest.Close(); err == nil && closeErr != nil {
		err = fmt.Errorf("%w: closing output failed", ErrAttachmentIntegrity)
	}
	if err != nil {
		// Avoid removing an unrelated entry if the destination was replaced.
		var current unix.Stat_t
		if statErr == nil && unix.Fstatat(parent, name, &current, unix.AT_SYMLINK_NOFOLLOW) == nil {
			original := info.Sys().(*syscall.Stat_t)
			if current.Ino == original.Ino && current.Dev == original.Dev {
				if unix.Unlinkat(parent, name, 0) != nil {
					err = errors.Join(err, fmt.Errorf("%w: partial output cleanup failed", ErrAttachment))
				}
			}
		}
	}
	return err
}
