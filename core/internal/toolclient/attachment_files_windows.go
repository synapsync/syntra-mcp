//go:build windows

package toolclient

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func attachmentParent(path string) (windows.Handle, error) {
	drive := filepath.VolumeName(path)
	if len(drive) != 2 || drive[1] != ':' || !validWindowsComponent(filepath.Base(path)) {
		return windows.InvalidHandle, errAttachmentPath
	}
	access := uint32(windows.FILE_LIST_DIRECTORY | windows.FILE_TRAVERSE | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE)
	options := uint32(windows.FILE_DIRECTORY_FILE | windows.FILE_OPEN_REPARSE_POINT | windows.FILE_SYNCHRONOUS_IO_NONALERT)
	fd, err := ntCreateRelative(0, `\??\`+drive+`\`, access, windowsSharePinnedDirectory, windows.FILE_OPEN, options, nil)
	if err != nil {
		return windows.InvalidHandle, errAttachmentPath
	}
	if checkDirectoryAttributes(fd) != nil {
		_ = windows.CloseHandle(fd)
		return windows.InvalidHandle, errAttachmentPath
	}
	parent := strings.TrimPrefix(filepath.Dir(path)[len(drive):], `\`)
	if parent == "" {
		return fd, nil
	}
	for part := range strings.SplitSeq(parent, `\`) {
		if !validWindowsComponent(part) {
			_ = windows.CloseHandle(fd)
			return windows.InvalidHandle, errAttachmentPath
		}
		child, err := ntCreateRelative(fd, part, access, windowsSharePinnedDirectory, windows.FILE_OPEN, options, nil)
		_ = windows.CloseHandle(fd)
		if err != nil {
			return windows.InvalidHandle, errAttachmentPath
		}
		if checkDirectoryAttributes(child) != nil {
			_ = windows.CloseHandle(child)
			return windows.InvalidHandle, errAttachmentPath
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
	defer windows.CloseHandle(parent)
	name := filepath.Base(path)
	handle, err := ntCreateRelative(parent, name, windows.FILE_GENERIC_READ, windowsShareOrdinaryFile, windows.FILE_OPEN,
		windows.FILE_NON_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, nil)
	if err != nil {
		return nil, errAttachmentPath
	}
	var info windows.ByHandleFileInformation
	if windows.GetFileInformationByHandle(handle, &info) != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		_ = windows.CloseHandle(handle)
		return nil, errAttachmentPath
	}
	return os.NewFile(uintptr(handle), name), nil
}

func writeAttachmentDownload(path string, transfer func(*os.File) error) error {
	parent, err := attachmentParent(path)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(parent)
	sid, err := currentWindowsUserSID()
	if err != nil {
		return errAttachmentPath
	}
	security := privateSecurityDescriptor(sid)
	if security == nil {
		return errAttachmentPath
	}
	name := filepath.Base(path)
	handle, err := ntCreateRelative(parent, name, windows.FILE_GENERIC_WRITE|windows.DELETE, windowsSharePinnedDirectory, windows.FILE_CREATE,
		windows.FILE_NON_DIRECTORY_FILE|windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, security)
	if err != nil {
		return fmt.Errorf("%w: output must be a new file in an existing directory", ErrAttachment)
	}
	dest := os.NewFile(uintptr(handle), name)
	err = transfer(dest)
	if err != nil && markHandleForDeletion(handle) != nil {
		err = errors.Join(err, fmt.Errorf("%w: partial output cleanup failed", ErrAttachment))
	}
	if closeErr := dest.Close(); err == nil && closeErr != nil {
		err = fmt.Errorf("%w: closing output failed", ErrAttachmentIntegrity)
	}
	return err
}
