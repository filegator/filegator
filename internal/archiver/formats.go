package archiver

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strings"
	"time"

	"github.com/filegator/filegator/internal/storage"
)

// Format selects the archive container and compression. Zip, tar and
// gzip-compressed tar all hold arbitrary folder trees; gzip alone compresses a
// single file.
type Format int

const (
	FormatZip Format = iota
	FormatTar
	FormatTarGz
	FormatGzip
)

// Errors specific to the non-zip formats.
var (
	// ErrUnsupportedEntry is returned for an archive entry that is neither a
	// regular file nor a directory, such as a symlink or device node.
	ErrUnsupportedEntry = errors.New("archiver: unsupported archive entry type")
	// ErrGzipSingleFile is returned when gzip is asked to compress anything
	// other than one file.
	ErrGzipSingleFile = errors.New("archiver: gzip compresses a single file")
)

// ParseFormat reports the archive format for a filename extension. Unknown
// extensions return ok false.
func ParseFormat(name string) (format Format, ok bool) {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return FormatTarGz, true
	case strings.HasSuffix(lower, ".tar"):
		return FormatTar, true
	case strings.HasSuffix(lower, ".gz"):
		return FormatGzip, true
	case strings.HasSuffix(lower, ".zip"):
		return FormatZip, true
	}
	return FormatZip, false
}

// FormatExtension returns the canonical extension for a format.
func FormatExtension(format Format) string {
	switch format {
	case FormatTar:
		return "tar"
	case FormatTarGz:
		return "tar.gz"
	case FormatGzip:
		return "gz"
	default:
		return "zip"
	}
}

// ContentType returns the MIME type for a created or streamed archive.
func ContentType(format Format) string {
	switch format {
	case FormatTar:
		return "application/x-tar"
	case FormatTarGz, FormatGzip:
		return "application/gzip"
	default:
		return "application/zip"
	}
}

// UpgradeGzipName turns a .gz archive name into .tar.gz for a folder or
// multi-entry selection, which cannot be represented by a single-file gzip.
func UpgradeGzipName(name string) string {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".gz") {
		return name[:len(name)-3] + ".tar.gz"
	}
	return name + ".tar.gz"
}

// WriteFormat serialises paths into w using format.
func WriteFormat(fsys storage.FS, w io.Writer, paths []string, format Format) error {
	switch format {
	case FormatZip:
		return Write(fsys, w, paths)
	case FormatTar:
		return writeTar(fsys, w, paths)
	case FormatTarGz:
		gz := gzip.NewWriter(w)
		if err := writeTar(fsys, gz, paths); err != nil {
			gz.Close()
			return err
		}
		return gz.Close()
	case FormatGzip:
		return writeGzip(fsys, w, paths)
	default:
		return fmt.Errorf("archiver: unknown archive format %d", format)
	}
}

// writeGzip compresses one regular file.
func writeGzip(fsys storage.FS, w io.Writer, paths []string) error {
	if len(paths) != 1 {
		return ErrGzipSingleFile
	}
	clean, err := storage.CleanPath(paths[0])
	if err != nil {
		return err
	}
	entry, err := fsys.Stat(clean)
	if err != nil {
		return err
	}
	if entry.IsDir {
		return ErrGzipSingleFile
	}
	src, err := fsys.Open(clean)
	if err != nil {
		return err
	}
	defer src.Close()

	gz := gzip.NewWriter(w)
	if !entry.Modified.IsZero() {
		gz.ModTime = entry.Modified
	}
	if _, err := io.Copy(gz, src); err != nil {
		gz.Close()
		return err
	}
	return gz.Close()
}

// writeTar serialises paths as an uncompressed tar stream.
func writeTar(fsys storage.FS, w io.Writer, paths []string) error {
	if len(paths) == 0 {
		return ErrNoEntries
	}
	tw := tar.NewWriter(w)
	for _, p := range paths {
		clean, err := storage.CleanPath(p)
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(clean, "/")
		if name == "" {
			name = "."
		}
		if err := addTarPath(tw, fsys, clean, name); err != nil {
			return err
		}
	}
	return tw.Close()
}

// addTarPath writes one file or directory tree to the tar stream.
func addTarPath(tw *tar.Writer, fsys storage.FS, virtual, name string) error {
	entry, err := fsys.Stat(virtual)
	if err != nil {
		return err
	}
	mode := int64(entry.Mode.Perm())
	if entry.IsDir {
		if mode == 0 {
			mode = 0o755
		}
		hdr := tar.Header{
			Name:     strings.TrimSuffix(name, "/") + "/",
			Mode:     mode,
			ModTime:  tarModTime(entry.Modified),
			Typeflag: tar.TypeDir,
		}
		if err := tw.WriteHeader(&hdr); err != nil {
			return err
		}
		children, err := fsys.ReadDir(virtual)
		if err != nil {
			return err
		}
		for _, child := range children {
			childName := strings.TrimPrefix(child.Path, "/")
			if err := addTarPath(tw, fsys, child.Path, childName); err != nil {
				return err
			}
		}
		return nil
	}
	if mode == 0 {
		mode = 0o644
	}
	src, err := fsys.Open(virtual)
	if err != nil {
		return err
	}
	defer src.Close()

	hdr := tar.Header{
		Name:     name,
		Mode:     mode,
		Size:     entry.Size,
		ModTime:  tarModTime(entry.Modified),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(&hdr); err != nil {
		return err
	}
	if _, err := io.CopyN(tw, src, entry.Size); err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("archiver: %s shrank while being archived", virtual)
		}
		return err
	}
	return nil
}

func tarModTime(t time.Time) time.Time {
	if t.IsZero() {
		return time.Unix(0, 0)
	}
	return t
}

// ExtractFormat unpacks an archive into destDir using format. archiveName is
// used to name the output of a single-file gzip stream.
func ExtractFormat(fsys storage.FS, r io.ReaderAt, size int64, destDir, archiveName string, format Format) ([]*storage.Entry, error) {
	switch format {
	case FormatZip:
		return Extract(fsys, r, size, destDir)
	case FormatTar:
		cleanDest, err := storage.CleanPath(destDir)
		if err != nil {
			return nil, err
		}
		return extractTar(fsys, io.NewSectionReader(r, 0, size), cleanDest)
	case FormatTarGz:
		cleanDest, err := storage.CleanPath(destDir)
		if err != nil {
			return nil, err
		}
		gz, err := gzip.NewReader(io.NewSectionReader(r, 0, size))
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
		}
		defer gz.Close()
		return extractTar(fsys, gz, cleanDest)
	case FormatGzip:
		cleanDest, err := storage.CleanPath(destDir)
		if err != nil {
			return nil, err
		}
		return extractGzip(fsys, io.NewSectionReader(r, 0, size), cleanDest, archiveName)
	default:
		return nil, fmt.Errorf("archiver: unknown archive format %d", format)
	}
}

// ExtractSize reports the uncompressed bytes an archive declares. The boolean
// is false for gzip, whose header carries no trustworthy size. Zip and tar
// sizes are checked against the free-space guard before extraction begins.
func ExtractSize(r io.ReaderAt, size int64, format Format) (need int64, known bool, err error) {
	switch format {
	case FormatZip:
		zr, err := zip.NewReader(r, size)
		if err != nil {
			return 0, false, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
		}
		var total int64
		for _, f := range zr.File {
			if f.UncompressedSize64 > uint64(math.MaxInt64-total) {
				total = math.MaxInt64
				break
			}
			total += int64(f.UncompressedSize64)
		}
		return total, true, nil
	case FormatTar:
		need, err := sumTar(tar.NewReader(io.NewSectionReader(r, 0, size)))
		return need, true, err
	case FormatTarGz:
		gz, err := gzip.NewReader(io.NewSectionReader(r, 0, size))
		if err != nil {
			return 0, false, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
		}
		defer gz.Close()
		need, err := sumTar(tar.NewReader(gz))
		return need, true, err
	case FormatGzip:
		gz, err := gzip.NewReader(io.NewSectionReader(r, 0, size))
		if err != nil {
			return 0, false, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
		}
		_ = gz.Close()
		return 0, false, nil
	default:
		return 0, false, fmt.Errorf("archiver: unknown archive format %d", format)
	}
}

func sumTar(tr *tar.Reader) (int64, error) {
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return total, nil
		}
		if err != nil {
			return 0, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
		}
		if hdr.Typeflag == tar.TypeDir || hdr.Size <= 0 {
			continue
		}
		if hdr.Size > math.MaxInt64-total {
			total = math.MaxInt64
		} else {
			total += hdr.Size
		}
	}
}

func extractTar(fsys storage.FS, r io.Reader, destDir string) ([]*storage.Entry, error) {
	tr := tar.NewReader(r)
	created := make([]*storage.Entry, 0)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return created, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
		}
		target, err := entryTarget(destDir, hdr.Name)
		if err != nil {
			return nil, err
		}
		if target == destDir {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := ensureDir(fsys, target); err != nil {
				return nil, err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := ensureDir(fsys, path.Dir(target)); err != nil {
				return nil, err
			}
			if err := extractTarFile(fsys, tr, target); err != nil {
				return nil, err
			}
			entry, err := fsys.Stat(target)
			if err != nil {
				return nil, err
			}
			created = append(created, entry)
		default:
			return nil, fmt.Errorf("%w: %q", ErrUnsupportedEntry, hdr.Name)
		}
	}
}

func extractTarFile(fsys storage.FS, tr *tar.Reader, target string) error {
	dst, err := fsys.Create(target)
	if err != nil {
		return err
	}
	buf := make([]byte, 32*1024)
	var writeErr error
	for {
		n, rerr := tr.Read(buf)
		if n > 0 {
			if _, err := dst.Write(buf[:n]); err != nil {
				writeErr = err
				break
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				writeErr = fmt.Errorf("%w: %v", ErrInvalidArchive, rerr)
			}
			break
		}
	}
	if err := dst.Close(); writeErr == nil {
		writeErr = err
	}
	return writeErr
}

func extractGzip(fsys storage.FS, r io.Reader, destDir, archiveName string) ([]*storage.Entry, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidArchive, err)
	}
	defer gz.Close()

	if err := ensureDir(fsys, destDir); err != nil {
		return nil, err
	}
	target := path.Join(destDir, gzipOutputName(archiveName))
	dst, err := fsys.Create(target)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 32*1024)
	var writeErr error
	for {
		n, rerr := gz.Read(buf)
		if n > 0 {
			if _, err := dst.Write(buf[:n]); err != nil {
				writeErr = err
				break
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				writeErr = fmt.Errorf("%w: %v", ErrInvalidArchive, rerr)
			}
			break
		}
	}
	if err := dst.Close(); writeErr == nil {
		writeErr = err
	}
	if writeErr != nil {
		return nil, writeErr
	}
	entry, err := fsys.Stat(target)
	if err != nil {
		return nil, err
	}
	return []*storage.Entry{entry}, nil
}

func gzipOutputName(archiveName string) string {
	base := path.Base(archiveName)
	if lower := strings.ToLower(base); strings.HasSuffix(lower, ".gz") {
		base = base[:len(base)-3]
	}
	if err := storage.ValidateName(base); err != nil || base == "" {
		return "extracted"
	}
	return base
}
