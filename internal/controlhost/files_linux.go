package controlhost

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	ctrl "github.com/Dealisto/almanaut/internal/automationcontrol"
)

// Production trust starts at the filesystem root. Tests use an isolated tree.
type fileTrust struct {
	root string
	uid  uint32
}

func (t fileTrust) directory(path string, private bool) error {
	rel, err := filepath.Rel(t.root, path)
	if err != nil || !filepath.IsAbs(path) || path != filepath.Clean(path) || !filepath.IsLocal(rel) {
		return errors.New("directory outside trusted tree")
	}
	if path != t.root {
		if err := t.directory(filepath.Dir(path), false); err != nil {
			return err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	mask := os.FileMode(0022)
	if private {
		mask = 0077
	}
	if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != t.uid || info.Mode().Perm()&mask != 0 {
		return fmt.Errorf("untrusted directory %s", path)
	}
	return nil
}

func (t fileTrust) openPrivate(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || path != filepath.Clean(path) {
		return nil, errors.New("expected a clean absolute file path")
	}
	if err := t.directory(filepath.Dir(path), false); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	st := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || st.Uid != t.uid || st.Nlink != 1 {
		f.Close()
		return nil, errors.New("expected a private, singly linked regular file with trusted ownership")
	}
	return f, nil
}

func (t fileTrust) read(path string, limit int) ([]byte, error) {
	f, err := t.openPrivate(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readBounded(f, limit)
}

func readBounded(r io.Reader, limit int) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, errors.New("size limit exceeded")
	}
	return b, nil
}

func (t fileTrust) config(path string) (Config, error) {
	var c Config
	b, err := t.read(path, ctrl.MaxBody)
	if err != nil {
		return c, err
	}
	if err := ctrl.Decode(b, &c); err != nil {
		return c, err
	}
	return c, c.validate()
}

var controlCredential = regexp.MustCompile(`^almctl_[A-Za-z0-9_-]+$`)

func (t fileTrust) token(path string) (string, error) {
	b, err := t.read(path, 512)
	if err != nil {
		return "", err
	}
	s := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if !controlCredential.MatchString(s) {
		return "", errors.New("invalid control token file")
	}
	return s, nil
}

func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (t fileTrust) lockState(path string) (*os.File, error) {
	if err := t.directory(filepath.Dir(path), false); err != nil {
		return nil, err
	}
	err := os.Mkdir(path, 0700)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err := t.directory(path, true); err != nil {
		return nil, err
	}
	// Sync even on retry after a failed mkdir/fsync sequence.
	if err := syncDir(filepath.Dir(path)); err != nil {
		return nil, err
	}
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		dir.Close()
		return nil, fmt.Errorf("cannot lock helper state: %w", err)
	}
	return dir, nil
}
