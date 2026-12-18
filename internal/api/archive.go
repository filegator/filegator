package api

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path"
	"strings"

	"github.com/filegator/filegator/internal/archiver"
	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/logger"
	"github.com/filegator/filegator/internal/router"
	"github.com/filegator/filegator/internal/storage"
)

// ZipRequest asks for an archive to be created in the storage.
type ZipRequest struct {
	// Paths are the entries to include.
	Paths []string `json:"paths"`
	// Destination is the folder to write the archive into; "/" by default.
	Destination string `json:"destination"`
	// Name is the archive file name. Empty means the configured default.
	Name string `json:"name"`
}

// UnzipRequest asks for an archive to be extracted.
type UnzipRequest struct {
	// Path is the archive to extract.
	Path string `json:"path"`
	// Destination is where to extract; "/" by default.
	Destination string `json:"destination"`
	// Folder, when set, is a subfolder created inside Destination. Empty uses
	// the archive's base name, matching v7's behaviour of never unpacking
	// loose files into the current folder.
	Folder string `json:"folder"`
}

// Zip handles POST /api/files/zip and creates an archive in place.
func (s *Server) Zip(w http.ResponseWriter, r *http.Request, u *auth.User) {
	fsys, err := s.requirePermission(u, auth.PermRead, auth.PermWrite, auth.PermZip)
	if err != nil {
		WriteError(w, err)
		return
	}
	if err := s.RequireCSRF(r); err != nil {
		WriteError(w, err)
		return
	}

	var req ZipRequest
	if err := DecodeJSON(w, r, &req, maxJSONBody); err != nil {
		WriteError(w, err)
		return
	}
	if len(req.Paths) == 0 {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "paths is required"))
		return
	}

	dest := req.Destination
	if dest == "" {
		dest = "/"
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = s.Config.Get().Frontend.DefaultArchiveName
	}
	if name == "" {
		name = "archive.zip"
	}
	if err := storage.ValidateName(name); err != nil {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "invalid archive name"))
		return
	}
	format, ok := archiver.ParseFormat(name)
	if !ok {
		// Preserve the old behavior for an arbitrary name: zip is the default.
		format = archiver.FormatZip
	}
	if format == archiver.FormatGzip {
		singleFile := len(req.Paths) == 1
		if singleFile {
			entry, err := fsys.Stat(req.Paths[0])
			if err != nil {
				s.writeStorageError(w, r, u, "stat archive input", req.Paths[0], err)
				return
			}
			singleFile = !entry.IsDir
		}
		if !singleFile {
			name = archiver.UpgradeGzipName(name)
			format = archiver.FormatTarGz
		}
	}

	target := path.Join(dest, name)
	if fsys.Exists(target) {
		WriteError(w, Errorf(http.StatusConflict, CodeConflict, "target already exists"))
		return
	}
	if _, _, err := s.checkFreeSpace(0); err != nil {
		s.writeStorageError(w, r, u, "check free space", target, err)
		return
	}

	// Write into a temporary file first: the archive size is unknown until it
	// is complete, and a failure must not leave a half-written archive in the
	// user's folder.
	tmp, err := os.CreateTemp("", "filegator-archive-*")
	if err != nil {
		WriteError(w, Errorf(http.StatusInternalServerError, CodeInternal, "cannot create the archive"))
		return
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	if err := archiver.WriteFormat(fsys, tmp, req.Paths, format); err != nil {
		s.writeStorageError(w, r, u, "write archive entries", target, mapArchiveError(err))
		return
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		WriteError(w, Errorf(http.StatusInternalServerError, CodeInternal, "cannot read the archive"))
		return
	}
	info, err := tmp.Stat()
	if err != nil {
		WriteError(w, Errorf(http.StatusInternalServerError, CodeInternal, "cannot read the archive"))
		return
	}
	allowance, guarded, err := s.checkFreeSpace(info.Size())
	if err != nil {
		s.writeStorageError(w, r, u, "check free space", target, err)
		return
	}
	var budget *writeBudget
	if guarded {
		budget = &writeBudget{remaining: allowance}
	}

	dst, err := fsys.Create(target)
	if err != nil {
		s.writeStorageError(w, r, u, "create archive", target, err)
		return
	}
	dst = budget.wrap(dst)
	if _, err := io.Copy(dst, tmp); err != nil {
		dst.Close()
		fsys.Remove(target)
		s.writeStorageError(w, r, u, "write archive", target, err)
		return
	}
	if err := dst.Close(); err != nil {
		fsys.Remove(target)
		s.writeStorageError(w, r, u, "close archive", target, err)
		return
	}

	entry, err := fsys.Stat(target)
	if err != nil {
		s.writeStorageError(w, r, u, "stat archive", target, err)
		return
	}
	s.logEvent(r, u, logger.EventZip, "archive created",
		logger.Fields{"paths": req.Paths, "target": target})
	WriteJSON(w, http.StatusCreated, toEntry(entry))
}

// Unzip handles POST /api/files/unzip and extracts an archive.
func (s *Server) Unzip(w http.ResponseWriter, r *http.Request, u *auth.User) {
	fsys, err := s.requirePermission(u, auth.PermRead, auth.PermWrite, auth.PermZip)
	if err != nil {
		WriteError(w, err)
		return
	}
	if err := s.RequireCSRF(r); err != nil {
		WriteError(w, err)
		return
	}

	var req UnzipRequest
	if err := DecodeJSON(w, r, &req, maxJSONBody); err != nil {
		WriteError(w, err)
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "path is required"))
		return
	}

	format, ok := archiver.ParseFormat(req.Path)
	if !ok {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "unsupported archive type"))
		return
	}

	entry, err := fsys.Stat(req.Path)
	if err != nil {
		s.writeStorageError(w, r, u, "stat archive to extract", req.Path, err)
		return
	}
	if entry.IsDir {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "not a file"))
		return
	}
	if _, _, err := s.checkFreeSpace(0); err != nil {
		s.writeStorageError(w, r, u, "check free space", req.Path, err)
		return
	}

	// Read the archive into a temporary file: archive/zip needs random access
	// and storage backends only offer a stream.
	src, err := fsys.Open(req.Path)
	if err != nil {
		s.writeStorageError(w, r, u, "open archive to extract", req.Path, err)
		return
	}
	defer src.Close()

	tmp, err := os.CreateTemp("", "filegator-unzip-*")
	if err != nil {
		WriteError(w, Errorf(http.StatusInternalServerError, CodeInternal, "cannot read the archive"))
		return
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	size, err := io.Copy(tmp, io.LimitReader(src, maxArchiveBytes))
	if err != nil {
		WriteError(w, Errorf(http.StatusInternalServerError, CodeInternal, "cannot read the archive"))
		return
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		WriteError(w, Errorf(http.StatusInternalServerError, CodeInternal, "cannot read the archive"))
		return
	}

	// Reserve the declared uncompressed size before writing anything. The
	// archive can lie, so the extraction itself runs behind a byte budget too.
	need, known, err := archiver.ExtractSize(tmp, size, format)
	if err != nil {
		s.writeStorageError(w, r, u, "read archive entries", req.Path, mapArchiveError(err))
		return
	}
	if !known {
		// A single-file gzip stream has no trustworthy size; reserve the
		// space the free-space guard leaves and rely on the write budget.
		need = 0
	}
	allowance, guarded, err := s.checkFreeSpace(need)
	if err != nil {
		s.writeStorageError(w, r, u, "check free space", req.Path, err)
		return
	}
	var budget *writeBudget
	if guarded {
		budget = &writeBudget{remaining: allowance}
	}

	// v7 always extracted into a subfolder so loose files never spill into the
	// current directory. The caller may override the name.
	dest := req.Destination
	if dest == "" {
		dest = "/"
	}
	folder := strings.TrimSpace(req.Folder)
	if folder == "" {
		folder = archiver.SuggestFolder(req.Path)
	}
	if err := storage.ValidateName(folder); err != nil {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "invalid folder name"))
		return
	}
	target := path.Join(dest, folder)

	if fsys.Exists(target) {
		WriteError(w, Errorf(http.StatusConflict, CodeConflict, "target already exists"))
		return
	}
	if err := fsys.MkdirAll(target); err != nil {
		s.writeStorageError(w, r, u, "create extraction folder", target, err)
		return
	}

	created, err := archiver.ExtractFormat(budgetFS{FS: fsys, budget: budget}, tmp, size, target, req.Path, format)
	if err != nil {
		// The target did not exist before this request; remove whatever was
		// extracted so a refusal leaves no partial tree behind.
		fsys.Remove(target)
		s.writeStorageError(w, r, u, "extract archive entries", target, mapArchiveError(err))
		return
	}

	out := make([]Entry, 0, len(created))
	for _, e := range created {
		out = append(out, toEntry(e))
	}
	s.logEvent(r, u, logger.EventUnzip, "archive extracted",
		logger.Fields{"archive": req.Path, "folder": target, "entries": len(out)})
	WriteJSON(w, http.StatusCreated, map[string]any{
		"folder":  target,
		"entries": out,
	})
}

// Batch handles GET /api/files/batch?path=/a&path=/b and streams a zip of the
// selected entries.
//
// Streaming straight to the response avoids temp files, session-bound archive
// ids and cleanup, which is what made v7's batch download security-sensitive.
func (s *Server) Batch(w http.ResponseWriter, r *http.Request, u *auth.User) {
	fsys, err := s.requirePermission(u, auth.PermRead, auth.PermDownload, auth.PermBatchDownload)
	if err != nil {
		WriteError(w, err)
		return
	}

	paths := r.URL.Query()["path"]
	if len(paths) == 0 {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "path is required"))
		return
	}

	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		name = s.Config.Get().Frontend.DefaultArchiveName
	}
	if name == "" {
		name = "archive.zip"
	}
	format, ok := archiver.ParseFormat(name)
	if !ok {
		format = archiver.FormatZip
	}
	// A batch is always multiple entries, so a .gz name upgrades to tar.gz.
	if format == archiver.FormatGzip {
		name = archiver.UpgradeGzipName(name)
		format = archiver.FormatTarGz
	}

	// A batch download is recorded even though the body is the payload: the
	// administrator needs to know what left the server.
	s.logEvent(r, u, logger.EventBatchDownload, "batch download", logger.Fields{"paths": paths})

	// Headers must be set before the first byte of the body is written.
	noStore(w)
	w.Header().Set("Content-Type", archiver.ContentType(format))
	w.Header().Set("Content-Disposition", contentDisposition("attachment", name))
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if err := archiver.WriteFormat(fsys, w, paths, format); err != nil {
		// The body is already partially written, so the status cannot change.
		// Log-worthy, but nothing more can be done for the client.
		return
	}
}

// maxArchiveBytes bounds how large an archive may be for extraction.
const maxArchiveBytes = 2 << 30 // 2 GiB

// mapArchiveError converts archiver errors into client-safe errors.
func mapArchiveError(err error) error {
	var coded *APICodeError
	if errors.As(err, &coded) {
		return err
	}
	switch {
	case errors.Is(err, archiver.ErrNoEntries):
		return Errorf(http.StatusBadRequest, CodeBadRequest, "no entries to archive")
	case errors.Is(err, archiver.ErrUnsafeEntry):
		return Errorf(http.StatusBadRequest, CodeBadRequest,
			"the archive contains an entry outside the destination")
	case errors.Is(err, archiver.ErrUnsupportedEntry):
		return Errorf(http.StatusBadRequest, CodeBadRequest,
			"the archive contains an unsupported entry type")
	case errors.Is(err, archiver.ErrGzipSingleFile):
		return Errorf(http.StatusBadRequest, CodeBadRequest,
			"gzip archives a single file")
	case errors.Is(err, archiver.ErrInvalidArchive):
		return Errorf(http.StatusBadRequest, CodeBadRequest, "the file is not a valid archive")
	}
	// Storage errors are returned raw so the caller can map and log them.
	return err
}

// ArchiveRoutes registers the archiver endpoints.
func (s *Server) ArchiveRoutes(rt *router.Router) {
	rt.Post("/api/files/zip", s.withUser(s.Zip))
	rt.Post("/api/files/unzip", s.withUser(s.Unzip))
	rt.Get("/api/files/batch", s.withUser(s.Batch))
}
