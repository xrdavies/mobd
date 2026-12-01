package maintenance

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// appArchive builds a receiver tarball: MobUSB.app with its program saying version, plus extra
// entries (name → typeflag) to test the checks.
func appArchive(version string, extra map[string]byte) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, d := range []string{"MobUSB.app/", "MobUSB.app/Contents/", "MobUSB.app/Contents/MacOS/"} {
		tw.WriteHeader(&tar.Header{Name: d, Mode: 0o755, Typeflag: tar.TypeDir})
	}
	body := "receiver " + version
	tw.WriteHeader(&tar.Header{Name: "MobUSB.app/Contents/MacOS/mobd-usb", Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg})
	tw.Write([]byte(body))
	for name, typ := range extra {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Typeflag: typ, Linkname: "/etc/passwd"})
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// receiverServer serves version's release with mobd and, when usb is not nil, the receiver.
func receiverServer(t *testing.T, version string, usb []byte, usbSum string) *httptest.Server {
	t.Helper()
	key, arch, err := platform()
	if err != nil {
		t.Skip(err)
	}
	old := receivers
	receivers = true
	t.Cleanup(func() { receivers = old })
	tarball := archive(t, map[string]string{"LICENSE": "", "README.md": "", "mobd": script(version)})
	entry := fmt.Sprintf(`{"sha256":%q}`, sum(tarball))
	if usb != nil {
		if usbSum == "" {
			usbSum = sum(usb)
		}
		entry = fmt.Sprintf(`{"sha256":%q,"usb":{"sha256":%q}}`, sum(tarball), usbSum)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/mobd/latest.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"version":%q}`, version)
	})
	mux.HandleFunc("/mobd/v"+version+"/release.json", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"version":%q,"platforms":{%q:%s}}`, version, key, entry)
	})
	mux.HandleFunc(fmt.Sprintf("/mobd/v%s/mobd_%s_%s.tar.gz", version, version, arch), func(w http.ResponseWriter, r *http.Request) {
		w.Write(tarball)
	})
	mux.HandleFunc(fmt.Sprintf("/mobd/v%s/mobd-usb_%s_%s.tar.gz", version, version, arch), func(w http.ResponseWriter, r *http.Request) {
		w.Write(usb)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func receiverOf(t *testing.T, exe string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ReceiverPath(exe), "Contents", "MacOS", "mobd-usb"))
	if err != nil {
		return ""
	}
	return string(b)
}

func TestUpgradeInstallsTheReceiverAndUnswapRestoresIt(t *testing.T) {
	srv := receiverServer(t, "0.6.0", appArchive("0.6.0", nil), "")
	u := upgraderFor(t, srv.URL)
	var checked []string
	u.Verify = func(p string) error { checked = append(checked, filepath.Base(p)); return nil }
	old := filepath.Join(ReceiverPath(u.Exe), "Contents", "MacOS")
	os.MkdirAll(old, 0o755)
	os.WriteFile(filepath.Join(old, "mobd-usb"), []byte("receiver 0.5.2"), 0o755)
	bin, _, err := u.Prepare(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(checked, ",") != "mobd,MobUSB.app" {
		t.Fatalf("verified %v", checked)
	}
	if err := Swap(u.Exe, bin); err != nil {
		t.Fatal(err)
	}
	if got := receiverOf(t, u.Exe); got != "receiver 0.6.0" {
		t.Fatalf("after swap: %q", got)
	}
	info, err := os.Stat(filepath.Join(ReceiverPath(u.Exe), "Contents", "MacOS", "mobd-usb"))
	if err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("receiver program not executable: %v %v", info, err)
	}
	if err := Unswap(u.Exe); err != nil {
		t.Fatal(err)
	}
	if got := receiverOf(t, u.Exe); got != "receiver 0.5.2" {
		t.Fatalf("after unswap: %q", got)
	}
}

func TestUpgradeWithoutAReceiverLeavesNone(t *testing.T) {
	srv := receiverServer(t, "0.6.0", nil, "")
	u := upgraderFor(t, srv.URL)
	bin, _, err := u.Prepare(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := Swap(u.Exe, bin); err != nil {
		t.Fatal(err)
	}
	if got := receiverOf(t, u.Exe); got != "" {
		t.Fatalf("receiver %q", got)
	}
}

func TestPrepareRefusesBadReceivers(t *testing.T) {
	good := appArchive("0.6.0", nil)
	for name, c := range map[string]struct {
		usb    []byte
		sum    string
		verify func(string) error
		want   string
	}{
		"checksum": {good, strings.Repeat("0", 64), nil, "checksum mismatch"},
		"outside":  {appArchive("0.6.0", map[string]byte{"Other.app/x": tar.TypeReg}), "", nil, "unexpected archive contents"},
		"escape":   {appArchive("0.6.0", map[string]byte{"MobUSB.app/../../x": tar.TypeReg}), "", nil, "unexpected archive contents"},
		"symlink":  {appArchive("0.6.0", map[string]byte{"MobUSB.app/Contents/link": tar.TypeSymlink}), "", nil, "links or special files"},
		"signature": {good, "", func(p string) error {
			if filepath.Base(p) == ReceiverApp {
				return fmt.Errorf("not ours")
			}
			return nil
		}, "USB receiver signature check"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := receiverServer(t, "0.6.0", c.usb, c.sum)
			u := upgraderFor(t, srv.URL)
			if c.verify != nil {
				u.Verify = c.verify
			}
			_, _, err := u.Prepare(context.Background(), "")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
			if entries, _ := os.ReadDir(u.Cache); len(entries) != 0 {
				t.Fatalf("cache kept %v", entries)
			}
		})
	}
}

func TestInstallReceiverForThisVersion(t *testing.T) {
	srv := receiverServer(t, "0.6.0", appArchive("0.6.0", nil), "")
	u := upgraderFor(t, srv.URL)
	u.Current = "0.6.0"
	path, err := u.InstallReceiver(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if path != filepath.Clean(ReceiverPath(u.Exe)) || receiverOf(t, u.Exe) != "receiver 0.6.0" {
		t.Fatalf("%s: %q", path, receiverOf(t, u.Exe))
	}
	if _, err := os.Stat(path + ".previous"); err == nil {
		t.Fatal("kept a .previous")
	}
	u.Current = "0.5.2"
	if _, err := u.InstallReceiver(context.Background()); err == nil {
		t.Fatal("installed for a version without a release")
	}
}
