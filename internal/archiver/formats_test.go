package archiver

import (
	"archive/tar"
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestParseFormat(t *testing.T) {
	cases := map[string]Format{
		"out.zip":       FormatZip,
		"out.tar":       FormatTar,
		"out.tar.gz":    FormatTarGz,
		"out.tgz":       FormatTarGz,
		"report.txt.gz": FormatGzip,
	}
	for name, want := range cases {
		got, ok := ParseFormat(name)
		if !ok || got != want {
			t.Errorf("ParseFormat(%q) = %v, %v; want %v", name, got, ok, want)
		}
	}
	for _, name := range []string{"noext", "out.rar", "out.tbz2"} {
		if _, ok := ParseFormat(name); ok {
			t.Errorf("ParseFormat(%q) accepted", name)
		}
	}
}

func TestUpgradeGzipName(t *testing.T) {
	if got := UpgradeGzipName("backup.gz"); got != "backup.tar.gz" {
		t.Errorf("got %q", got)
	}
	if got := UpgradeGzipName("BACKUP.GZ"); got != "BACKUP.tar.gz" {
		t.Errorf("got %q", got)
	}
}

func TestTarRoundTrip(t *testing.T) {
	fsys, _ := newFS(t)
	write(t, fsys, "/docs/a.txt", "alpha")
	write(t, fsys, "/docs/sub/b.txt", "beta")
	if err := fsys.MkdirAll("/empty"); err != nil {
		t.Fatal(err)
	}

	for _, format := range []Format{FormatTar, FormatTarGz} {
		var buf bytes.Buffer
		if err := WriteFormat(fsys, &buf, []string{"/docs", "/empty"}, format); err != nil {
			t.Fatalf("format %v WriteFormat: %v", format, err)
		}
		need, known, err := ExtractSize(bytes.NewReader(buf.Bytes()), int64(buf.Len()), format)
		if err != nil || !known || need != int64(len("alpha")+len("beta")) {
			t.Fatalf("format %v ExtractSize = %d, %v, %v", format, need, known, err)
		}

		destFS, _ := newFS(t)
		created, err := ExtractFormat(destFS, bytes.NewReader(buf.Bytes()), int64(buf.Len()), "/out", "pack", format)
		if err != nil {
			t.Fatalf("format %v ExtractFormat: %v", format, err)
		}
		if len(created) != 2 {
			t.Errorf("format %v: created %d entries, want 2", format, len(created))
		}
		if got := readAll(t, destFS, "/out/docs/a.txt"); got != "alpha" {
			t.Errorf("format %v: a.txt = %q", format, got)
		}
		if got := readAll(t, destFS, "/out/docs/sub/b.txt"); got != "beta" {
			t.Errorf("format %v: b.txt = %q", format, got)
		}
		empty, err := destFS.Stat("/out/empty")
		if err != nil || !empty.IsDir {
			t.Errorf("format %v: empty folder missing: %v", format, err)
		}
	}
}

func TestGzipRoundTripSingleFile(t *testing.T) {
	fsys, _ := newFS(t)
	write(t, fsys, "/report.txt", "compressed content")

	var buf bytes.Buffer
	if err := WriteFormat(fsys, &buf, []string{"/report.txt"}, FormatGzip); err != nil {
		t.Fatalf("WriteFormat gzip: %v", err)
	}
	if need, known, err := ExtractSize(bytes.NewReader(buf.Bytes()), int64(buf.Len()), FormatGzip); err != nil || known || need != 0 {
		t.Fatalf("ExtractSize gzip = %d, %v, %v", need, known, err)
	}

	destFS, _ := newFS(t)
	created, err := ExtractFormat(destFS, bytes.NewReader(buf.Bytes()), int64(buf.Len()), "/out", "/report.txt.gz", FormatGzip)
	if err != nil {
		t.Fatalf("ExtractFormat gzip: %v", err)
	}
	if len(created) != 1 || created[0].Name != "report.txt" {
		t.Fatalf("created = %+v", created)
	}
	if got := readAll(t, destFS, "/out/report.txt"); got != "compressed content" {
		t.Errorf("content = %q", got)
	}
}

func TestGzipRefusesDirectoryAndMultiple(t *testing.T) {
	fsys, _ := newFS(t)
	write(t, fsys, "/a.txt", "a")
	if err := fsys.MkdirAll("/dir"); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := WriteFormat(fsys, &buf, []string{"/a.txt", "/dir"}, FormatGzip); !errors.Is(err, ErrGzipSingleFile) {
		t.Errorf("multiple: got %v, want ErrGzipSingleFile", err)
	}
	if err := WriteFormat(fsys, &buf, []string{"/dir"}, FormatGzip); !errors.Is(err, ErrGzipSingleFile) {
		t.Errorf("directory: got %v, want ErrGzipSingleFile", err)
	}
}

func TestExtractTarRejectsTraversal(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name: "../evil.txt", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	destFS, _ := newFS(t)
	_, err := ExtractFormat(destFS, bytes.NewReader(buf.Bytes()), int64(buf.Len()), "/out", "evil.tar", FormatTar)
	if !errors.Is(err, ErrUnsafeEntry) {
		t.Fatalf("got %v, want ErrUnsafeEntry", err)
	}
}

func TestExtractTarRejectsSymlink(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name: "link", Linkname: "/etc/passwd", Mode: 0o777, Typeflag: tar.TypeSymlink,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	destFS, _ := newFS(t)
	_, err := ExtractFormat(destFS, bytes.NewReader(buf.Bytes()), int64(buf.Len()), "/out", "link.tar", FormatTar)
	if !errors.Is(err, ErrUnsupportedEntry) {
		t.Fatalf("got %v, want ErrUnsupportedEntry", err)
	}
}

func TestExtractInvalidTarAndGzip(t *testing.T) {
	bad := "not an archive"
	destFS, _ := newFS(t)
	for _, tc := range []struct {
		name   string
		format Format
	}{
		{"bad.tar", FormatTar},
		{"bad.tar.gz", FormatTarGz},
		{"bad.gz", FormatGzip},
	} {
		_, err := ExtractFormat(destFS, strings.NewReader(bad), int64(len(bad)), "/out", tc.name, tc.format)
		if !errors.Is(err, ErrInvalidArchive) {
			t.Errorf("%s: got %v, want ErrInvalidArchive", tc.name, err)
		}
		if _, _, err := ExtractSize(strings.NewReader(bad), int64(len(bad)), tc.format); err == nil && tc.format != FormatGzip {
			t.Errorf("%s: ExtractSize accepted invalid archive", tc.name)
		}
	}
}

func TestExtractGzipFallsBackName(t *testing.T) {
	if got := gzipOutputName("/.gz"); got != "extracted" {
		t.Errorf("got %q", got)
	}
	if got := gzipOutputName("/foo.TXT.GZ"); got != "foo.TXT" {
		t.Errorf("got %q", got)
	}
}

func TestFormatExtensionAndContentType(t *testing.T) {
	if FormatExtension(FormatTarGz) != "tar.gz" {
		t.Errorf("tar.gz extension = %q", FormatExtension(FormatTarGz))
	}
	if ContentType(FormatTar) != "application/x-tar" || ContentType(FormatZip) != "application/zip" {
		t.Error("unexpected content types")
	}
}
