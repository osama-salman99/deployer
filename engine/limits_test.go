package engine

import (
	"archive/tar"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A health check runs as root: it must ask only the address the owner set, never one
// a redirect points it to.
func TestHealthCheckDoesNotFollowRedirects(t *testing.T) {
	hits := 0
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer elsewhere.Close()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/x", http.StatusFound)
	}))
	defer app.Close()

	if !httpOK(app.URL) {
		t.Errorf("a redirect is an answer below 500 and should count as healthy")
	}
	if _, err := servedVersion(app.URL); err == nil {
		t.Errorf("a version check that was redirected should fail, not read the other page")
	}
	if hits != 0 {
		t.Errorf("the redirect was followed %d times", hits)
	}
}

func writeTarGz(t *testing.T, files map[string]string, mode int64) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "site.tar.gz")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	f.Close()
	return p
}

func TestUntarStopsAtItsSizeAndEntryLimits(t *testing.T) {
	prevBytes, prevEntries := untarMaxBytes, untarMaxEntries
	t.Cleanup(func() { untarMaxBytes, untarMaxEntries = prevBytes, prevEntries })
	untarMaxBytes, untarMaxEntries = 100, 3

	big := writeTarGz(t, map[string]string{"a": strings.Repeat("x", 60), "b": strings.Repeat("y", 60)}, 0o644)
	if err := untar(big, t.TempDir()); err == nil {
		t.Errorf("an archive unpacking past the size limit was accepted")
	}
	many := writeTarGz(t, map[string]string{"a": "1", "b": "2", "c": "3", "d": "4"}, 0o644)
	if err := untar(many, t.TempDir()); err == nil {
		t.Errorf("an archive with more entries than the limit was accepted")
	}
	fine := writeTarGz(t, map[string]string{"index.html": "hi", "version.json": "{}"}, 0o644)
	if err := untar(fine, t.TempDir()); err != nil {
		t.Errorf("a small archive was refused: %v", err)
	}
}

func TestUntarNeverWritesFilesOthersCanChange(t *testing.T) {
	old := syscall.Umask(0) // the archive's own mode decides, as under a service with umask 0
	t.Cleanup(func() { syscall.Umask(old) })
	arc := writeTarGz(t, map[string]string{"index.html": "hi"}, 0o777)
	dest := t.TempDir()
	if err := untar(arc, dest); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dest, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		t.Errorf("unpacked file is %v, writable by group or others", fi.Mode().Perm())
	}
}
