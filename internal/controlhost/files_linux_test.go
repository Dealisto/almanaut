package controlhost

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestFileTrustAndSingleInstance(t *testing.T) {
	f := setupFixture(t)
	trust := f.h.files
	p := f.config.Jobs[0].TokenFile
	if second, err := trust.lockState(f.h.stateDir); err == nil {
		second.Close()
		t.Fatal("second instance acquired state directory")
	} else if !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal(err)
	}
	if _, err := trust.config(f.h.configPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(f.h.configPath, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := trust.config(f.h.configPath); err == nil {
		t.Fatal("public config accepted")
	}
	link := p + ".sym"
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	if _, err := trust.token(link); err == nil {
		t.Fatal("token symlink accepted")
	}
	link = p + ".hard"
	if err := os.Link(p, link); err != nil {
		t.Fatal(err)
	}
	if _, err := trust.token(p); err == nil {
		t.Fatal("token hardlink accepted")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0640); err != nil {
		t.Fatal(err)
	}
	if _, err := trust.token(p); err == nil {
		t.Fatal("shared token accepted")
	}
	badOwner := trust
	badOwner.uid++
	if _, err := badOwner.token(p); err == nil {
		t.Fatal("wrong owner accepted")
	}
	if err := os.Chmod(f.h.stateDir, 0750); err != nil {
		t.Fatal(err)
	}
	if trust.directory(f.h.stateDir, true) == nil {
		t.Fatal("shared state directory accepted")
	}
}

func TestRejectUnsafeFileAncestorsAndTypes(t *testing.T) {
	f := setupFixture(t)
	trust := f.h.files
	private := filepath.Join(trust.root, "private")
	if err := os.Mkdir(private, 0700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(private, "token")
	writePrivate(t, p, []byte("almctl_fixture"))
	alias := filepath.Join(trust.root, "alias")
	if err := os.Symlink(private, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := trust.token(filepath.Join(alias, "token")); err == nil {
		t.Fatal("symlinked parent accepted")
	}
	pipe := filepath.Join(private, "fifo")
	if err := syscall.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := trust.token(pipe); err == nil {
		t.Fatal("FIFO accepted")
	}
	if err := os.Chmod(private, 0770); err != nil {
		t.Fatal(err)
	}
	if _, err := trust.token(p); err == nil {
		t.Fatal("group-writable ancestor accepted")
	}
}

func TestDedicatedControlCredential(t *testing.T) {
	f := setupFixture(t)
	path := f.config.Jobs[0].TokenFile
	for _, s := range []string{"alm_regular_token", "almctl_", "almctl_ok\nAuthorization: data", "almctl_ok extra"} {
		writePrivate(t, path, []byte(s))
		if _, err := f.h.files.token(path); err == nil {
			t.Fatal("accepted invalid or unrelated credential")
		}
	}
}
