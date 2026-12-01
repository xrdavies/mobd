package maintenance

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

// The macOS USB receiver (docs/macos-usb-importer.md): MobUSB.app, in its own archive next to
// mobd's, listed under the darwin platform's "usb" in release.json. mobd upgrade and install.sh put
// it in <install dir>/../lib/mobd, where mobd looks for it.

// ReceiverApp is the receiver's bundle name.
const ReceiverApp = "MobUSB.app"

const receiverID = "com.xrdavies.mobd.usb"

// receivers: whether this system uses the receiver (tests turn it on elsewhere).
var receivers = runtime.GOOS == "darwin"

// ReceiverPath is where the receiver of the mobd at exe is installed.
func ReceiverPath(exe string) string {
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return filepath.Join(filepath.Dir(exe), "..", "lib", "mobd", ReceiverApp)
}

// prepareReceiver downloads and verifies version's receiver into dir/MobUSB.app. A release without
// one (before it shipped, or not macOS) leaves nothing and is not an error.
func (u Upgrader) prepareReceiver(ctx context.Context, rel manifest, key, arch, dir string) error {
	usb := rel.Platforms[key].USB
	if !receivers || usb == nil {
		return nil
	}
	want := strings.ToLower(usb.SHA256)
	if len(want) != 64 {
		return errors.New("invalid checksum for the USB receiver")
	}
	b, err := u.base()
	if err != nil {
		return err
	}
	archive := filepath.Join(dir, "mobd-usb.tar.gz")
	f, err := os.OpenFile(archive, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	err = u.get(ctx, fmt.Sprintf("%s/mobd/v%s/mobd-usb_%s_%s.tar.gz", b, rel.Version, rel.Version, arch), io.MultiWriter(f, h), 128<<20)
	f.Close()
	if err != nil {
		return err
	}
	defer os.Remove(archive)
	if hex.EncodeToString(h.Sum(nil)) != want {
		return errors.New("USB receiver checksum mismatch; nothing was changed")
	}
	app := filepath.Join(dir, ReceiverApp)
	if err := extractApp(archive, dir); err != nil {
		os.RemoveAll(app)
		return fmt.Errorf("USB receiver: %w", err)
	}
	verify := u.Verify
	if verify == nil {
		verify = u.verifySignature
	}
	if err := verify(app); err != nil {
		os.RemoveAll(app)
		return fmt.Errorf("USB receiver signature check: %w", err)
	}
	return nil
}

// extractApp writes MobUSB.app from archive into dir; the archive may hold only directories and
// regular files inside MobUSB.app.
func extractApp(archive, dir string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	var total int64
	found := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := path.Clean(hdr.Name)
		if name != ReceiverApp && !strings.HasPrefix(name, ReceiverApp+"/") {
			return errors.New("unexpected archive contents")
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if hdr.Mode&0o111 != 0 {
				mode = 0o755
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			n, err := io.Copy(out, io.LimitReader(tr, 128<<20-total))
			if cerr := out.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			total += n
			if total >= 128<<20 {
				return errors.New("archive is larger than expected")
			}
			if name == ReceiverApp+"/Contents/MacOS/mobd-usb" {
				found = true
			}
		default:
			return errors.New("archive contains links or special files")
		}
	}
	if !found {
		return errors.New("unexpected archive contents")
	}
	return nil
}

// installReceiver copies the verified app over the one installed for exe, keeping the old one as
// MobUSB.app.previous for Unswap.
func installReceiver(exe, app string) error {
	dest := ReceiverPath(exe)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	staged, previous := dest+".new", dest+".previous"
	os.RemoveAll(staged)
	if err := copyTree(app, staged); err != nil {
		os.RemoveAll(staged)
		return err
	}
	os.RemoveAll(previous)
	if _, err := os.Stat(dest); err == nil {
		if err := os.Rename(dest, previous); err != nil {
			os.RemoveAll(staged)
			return err
		}
	}
	return os.Rename(staged, dest)
}

// unswapReceiver puts back the receiver installReceiver replaced, if it did.
func unswapReceiver(exe string) {
	dest := ReceiverPath(exe)
	if _, err := os.Stat(dest + ".previous"); err != nil {
		return
	}
	os.RemoveAll(dest)
	_ = os.Rename(dest+".previous", dest)
}

func copyTree(from, to string) error {
	return filepath.WalkDir(from, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, p)
		if err != nil {
			return err
		}
		target := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

// InstallReceiver is `mobd usb setup` on macOS: downloads this version's receiver from its release,
// verifies it like mobd upgrade does and installs it next to mobd.
func (u Upgrader) InstallReceiver(ctx context.Context) (string, error) {
	if !receivers {
		return "", errors.New("the USB receiver is for macOS")
	}
	if u.Verify == nil {
		if _, err := teamID(u.Exe); err != nil {
			return "", errors.New("this mobd is a development build: build the receiver with make usb-receiver (docs/macos-usb-importer.md)")
		}
	}
	key, arch, err := platform()
	if err != nil {
		return "", err
	}
	if !stableVersion.MatchString(u.Current) {
		return "", fmt.Errorf("mobd %s is not a release", u.Current)
	}
	rel, err := u.manifest(ctx, "v"+u.Current+"/release.json")
	if err != nil {
		return "", err
	}
	if rel.Version != u.Current {
		return "", errors.New("release version mismatch")
	}
	if rel.Platforms[key].USB == nil {
		return "", fmt.Errorf("mobd %s has no USB receiver; run mobd upgrade", u.Current)
	}
	dir, err := os.MkdirTemp(u.Cache, "usb-")
	if err != nil {
		if err := os.MkdirAll(u.Cache, 0o700); err != nil {
			return "", err
		}
		if dir, err = os.MkdirTemp(u.Cache, "usb-"); err != nil {
			return "", err
		}
	}
	defer os.RemoveAll(dir)
	if err := u.prepareReceiver(ctx, rel, key, arch, dir); err != nil {
		return "", err
	}
	if err := installReceiver(u.Exe, filepath.Join(dir, ReceiverApp)); err != nil {
		return "", err
	}
	dest := ReceiverPath(u.Exe)
	os.RemoveAll(dest + ".previous")
	return filepath.Clean(dest), nil
}
