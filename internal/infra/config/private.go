package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// readPrivate reads a file that decides what Ultron captures. It refuses a
// non-regular file, one writable by group or others, or one owned by another
// user, checking the descriptor it then reads, so nothing can be swapped in
// between. O_NONBLOCK keeps a planted FIFO from hanging the hook; O_NOFOLLOW
// refuses a symlink in the last component.
func readPrivate(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%s: is a symlink", path)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if err := checkPrivate(path, st); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// readSecret is readPrivate for a credential: it also refuses any group or
// other access. A root-owned file passes: Docker shows a compose
// secret as root-owned, and root can rewrite any file anyway.
func readSecret(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, fmt.Errorf("%s: is a symlink", path)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if err := checkFile(path, st, 0o077, true); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

func checkPrivate(path string, st fs.FileInfo) error {
	return checkFile(path, st, 0o022, false)
}

// checkFile refuses a non-regular file, any perm bit in deny, and an owner
// other than this user (or root, when rootOK).
func checkFile(path string, st fs.FileInfo, deny fs.FileMode, rootOK bool) error {
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s: not a regular file", path)
	}
	if st.Mode().Perm()&deny != 0 {
		return fmt.Errorf("%s: mode %v is too open, want 0600", path, st.Mode().Perm())
	}
	if s, ok := st.Sys().(*syscall.Stat_t); ok && int(s.Uid) != os.Getuid() && (!rootOK || s.Uid != 0) {
		return fmt.Errorf("%s: owned by uid %d, not by this user", path, s.Uid)
	}
	return nil
}

// TightenHome creates home with mode 0700, or narrows an existing one to it.
func TightenHome(home string) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	st, err := os.Stat(home)
	if err != nil {
		return err
	}
	if st.Mode().Perm() != 0o700 {
		return os.Chmod(home, 0o700)
	}
	return nil
}
