package controlhost

import (
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

const unitDirectory = "/etc/systemd/system"
const overrideName = "90-almanaut-schedule.conf"

var timerRename = unix.Renameat2

var errMapping = errors.New("unsupported or changed local timer mapping")

// The open descriptors anchor reads, renames and unlinks to the verified directories.
type timerFiles struct {
	units, drop, state *os.File
	uid                uint32
	pinned             *timerMapping
}

type fileIdentity struct {
	Path           string
	UID, GID, Mode uint32
	Digest         string
	Device         uint64 `json:"-"`
	Inode          uint64 `json:"-"`
}

func identity(f *os.File, uid uint32, dir bool) (fileIdentity, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return fileIdentity{}, err
	}
	kind := uint32(unix.S_IFREG)
	if dir {
		kind = unix.S_IFDIR
	}
	if st.Uid != uid || st.Mode&0022 != 0 || uint32(st.Mode)&unix.S_IFMT != kind || (!dir && st.Nlink != 1) {
		return fileIdentity{}, errMapping
	}
	return fileIdentity{UID: st.Uid, GID: st.Gid, Mode: uint32(st.Mode) & 07777, Device: uint64(st.Dev), Inode: st.Ino}, nil
}

func childFile(parent *os.File, name string, dir bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if dir {
		flags |= unix.O_DIRECTORY
	}
	fd, err := unix.Openat(int(parent.Fd()), name, flags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func (s Systemd) trustedDir(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || path == "/" || filepath.Clean(path) != path {
		return nil, errMapping
	}
	root := s.root
	if root == "" {
		root = "/"
	}
	f, err := os.Open(root)
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Split(path[1:], "/") {
		if _, err = identity(f, s.uid, true); err != nil {
			f.Close()
			return nil, err
		}
		next, err := childFile(f, name, true)
		f.Close()
		if err != nil {
			return nil, err
		}
		f = next
	}
	if _, err = identity(f, s.uid, true); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (s Systemd) openFiles(j Job) (*timerFiles, error) {
	if !validSystemdMapping(j) {
		return nil, errMapping
	}
	units, err := s.trustedDir(unitDirectory)
	if err != nil {
		return nil, err
	}
	drop, err := childFile(units, j.Timer+".d", true)
	if err != nil {
		units.Close()
		return nil, err
	}
	state, err := s.trustedDir(s.StateDir)
	if err != nil {
		units.Close()
		drop.Close()
		return nil, err
	}
	f := &timerFiles{units: units, drop: drop, state: state, uid: s.uid}
	if _, err = identity(drop, s.uid, true); err != nil {
		f.close()
		return nil, err
	}
	stateInfo, err := state.Stat()
	if err != nil || stateInfo.Mode().Perm()&0077 != 0 {
		f.close()
		return nil, errMapping
	}
	return f, nil
}

func (f *timerFiles) close() { f.units.Close(); f.drop.Close(); f.state.Close() }

func (f *timerFiles) read(dir *os.File, name string) ([]byte, fileIdentity, error) {
	fd, err := childFile(dir, name, false)
	if err != nil {
		return nil, fileIdentity{}, err
	}
	defer fd.Close()
	id, err := identity(fd, f.uid, false)
	if err != nil {
		return nil, id, err
	}
	data, err := readBounded(fd, 65536)
	if err != nil {
		return nil, id, err
	}
	id.Digest = fmt.Sprintf("%x", sha256.Sum256(data))
	return data, id, nil
}

func optionalFile(f *timerFiles, dir *os.File, name string) ([]byte, error) {
	b, _, err := f.read(dir, name)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	return b, err
}

// An exchange retains the exact previous file, including its metadata, until
// the last deadline check and the manager submission have completed.
type timerFileChange struct {
	dir             *os.File
	name, temporary string
	replace, remove bool
	ownsTemporary   bool
}

func prepareTimerFile(dir *os.File, name string, b []byte, replace bool) (*timerFileChange, error) {
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return nil, err
	}
	c := &timerFileChange{dir: dir, name: name, temporary: fmt.Sprintf(".almanaut-%x", suffix), replace: replace, remove: b == nil}
	if c.remove {
		return c, nil
	}
	fd, err := unix.Openat(int(dir.Fd()), c.temporary, unix.O_WRONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_EXCL|unix.O_CREAT, 0600)
	if err != nil {
		return nil, err
	}
	c.ownsTemporary = true
	f := os.NewFile(uintptr(fd), c.temporary)
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		c.discard()
		return nil, err
	}
	return c, nil
}

func (c *timerFileChange) discard() {
	if c.ownsTemporary {
		_ = unix.Unlinkat(int(c.dir.Fd()), c.temporary, 0)
	}
}

func (c *timerFileChange) rename(undo bool) error {
	from, to := c.temporary, c.name
	flags := uint(unix.RENAME_NOREPLACE)
	if c.remove {
		from, to = c.name, c.temporary
	}
	if undo {
		from, to = to, from
	}
	if c.replace && !c.remove {
		flags = unix.RENAME_EXCHANGE
	}
	d := int(c.dir.Fd())
	if err := timerRename(d, from, d, to, flags); err != nil {
		return err
	}
	c.ownsTemporary = flags == unix.RENAME_EXCHANGE || to == c.temporary
	return nil
}

// Probe each pinned filesystem using private scratch names. A first update may
// only need NOREPLACE, but restoring or replacing it later can require EXCHANGE.
func probeTimerRenames(dir *os.File) error {
	a, err := prepareTimerFile(dir, "", []byte{}, false)
	if err != nil {
		return err
	}
	defer a.discard()
	b, err := prepareTimerFile(dir, "", []byte{}, false)
	if err != nil {
		return err
	}
	defer b.discard()
	fd := int(dir.Fd())
	if err := timerRename(fd, a.temporary, fd, b.temporary, unix.RENAME_EXCHANGE); err != nil {
		return err
	}
	if err := unix.Unlinkat(fd, b.temporary, 0); err != nil {
		return err
	}
	b.ownsTemporary = false
	if err := timerRename(fd, a.temporary, fd, b.temporary, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	a.ownsTemporary = false
	b.ownsTemporary = true
	return nil
}

func writeTimerFile(dir *os.File, name string, b []byte, replace bool) error {
	c, err := prepareTimerFile(dir, name, b, replace)
	if err != nil {
		return err
	}
	defer c.discard()
	if err = c.rename(false); err != nil {
		return err
	}
	return dir.Sync()
}

func removeTimerFile(dir *os.File, name string) error {
	err := unix.Unlinkat(int(dir.Fd()), name, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	if err != nil {
		return err
	}
	return dir.Sync()
}
