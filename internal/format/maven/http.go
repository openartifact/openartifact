// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package maven

import (
	"bytes"
	"context"
	"crypto/md5"  //nolint:gosec // required by the Maven protocol
	"crypto/sha1" //nolint:gosec // required by the Maven protocol
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
	"github.com/openartifact/openartifact/internal/iocopy"
	"github.com/openartifact/openartifact/internal/presign"
	"github.com/openartifact/openartifact/internal/quarantine"
	"github.com/openartifact/openartifact/internal/storage"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/pkg/logger"
	pkgmaven "github.com/openartifact/openartifact/pkg/maven"
)

// metadataMaxAge is how long shared caches may reuse a public repository's
// metadata and artifacts before revalidating.
// maxMetadataBlobBytes caps a maven-metadata.xml read back from the blob store.
const maxMetadataBlobBytes = 16 << 20

const metadataMaxAge = 300

var errNoDigest = errors.New("no digest for checksum suffix")

// HTTPStore is the part of the database HTTPHandler needs.
type HTTPStore interface {
	quarantine.Checker
	BlobReferenceCount(ctx context.Context, sha256 string) (int, error)
	// CountFileDownload counts one download of a package file; it is batched and
	// does not block.
	CountFileDownload(fileID string)
	DecrementStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) error
	GetLatestSnapshotFile(
		ctx context.Context,
		repoID string,
		groupID string,
		artifactID string,
		version string,
		classifier string,
		extension string,
	) (*models.MavenArtifact, error)
	GetMavenArtifactByPath(ctx context.Context, repoID string, path string) (*models.MavenArtifact, error)
	GetRawArtifact(ctx context.Context, repoID string, path string) (*models.RawArtifact, error)
	GetRepoMetadataByPath(ctx context.Context, repositoryID string, path string) (*models.RepoMetadata, error)
	GetRepositoryByName(ctx context.Context, name string) (*models.Repository, error)
	ReserveStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) (bool, error)
	UpsertRawArtifact(ctx context.Context, artifact *models.RawArtifact) error
}

type HTTPHandler struct {
	*base.Handler

	DB HTTPStore
}

func NewHTTPHandler(log *logger.Logger, db HTTPStore, blobStore storage.BlobStore) *HTTPHandler {
	return &HTTPHandler{Handler: base.New("maven", log, db, blobStore, ""), DB: db}
}

// RegisterRepoRoutes registers Maven-specific routes on the provided sub-router.
// Uses HandleFunc with internal method dispatch because chi v5.2.5 rejects
// non-standard HTTP methods (MKCOL) via Method()/MethodFunc().
//
// Uses a true chi wildcard ("/*") rather than a regexp param: chi's
// {name:regexp} params never span "/" (the tail delimiter is always '/'
// when nothing follows the closing brace, so the regexp is only ever
// tested against a single path segment) — a pattern like {path:.*/.+}
// can never match a multi-segment GAV path and silently 404s everything.
func (h *HTTPHandler) RegisterRepoRoutes(r chi.Router) {
	r.HandleFunc("/*", h.handlePath)
}

func (h *HTTPHandler) RegisterRoutes(r chi.Router, prefix string) {
	r.Route(prefix, func(r chi.Router) {
		h.RegisterRepoRoutes(r)
	})
}

// handlePath dispatches based on HTTP method. MKCOL is WebDAV and not
// supported by chi v5.2.5's Method(), so we route it manually here.
func (h *HTTPHandler) handlePath(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.handleGet(w, r)
	case http.MethodHead:
		h.handleHead(w, r)
	case "MKCOL":
		h.handleMKCOL(w)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (h *HTTPHandler) serveArtifactBlob(
	w http.ResponseWriter,
	r *http.Request,
	repoPublic bool,
	art *models.MavenArtifact,
	contentType string,
) {
	etag := `"` + art.SHA256 + `"`
	if base.Revalidate(w, r, repoPublic, etag, metadataMaxAge) {
		return
	}

	// The size is recorded with the blob row; only a row without one (zero) has
	// to ask the store.
	size := art.BlobSizeBytes
	if size <= 0 {
		var err error
		if size, err = h.BlobStore.GetSize(r.Context(), art.SHA256); err != nil {
			h.Log.Errorw("failed to stat artifact blob", "sha256", art.SHA256, "error", err)
			http.Error(w, "blob fetch failed", http.StatusInternalServerError)

			return
		}
	}

	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
		w.Header().Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusOK)

		return
	}

	if h.TryPresign(
		w,
		r,
		presign.Blob{SHA256: art.SHA256, Size: size, Filename: filepath.Base(art.RepoPath), ContentType: contentType},
	) {
		h.DB.CountFileDownload(art.ID)
		return
	}

	// ServeBlob declares the length, so a blob store that fails halfway ends in
	// a transport error instead of a shorter file.
	err := base.ServeBlob(w, r, h.BlobStore, art.SHA256, base.ServeBlobOptions{
		ContentType: contentType,
		Size:        size,
		ETag:        etag,
	})
	if err != nil {
		h.Log.Errorw("blob fetch failed", "sha256", art.SHA256, "error", err)
		http.Error(w, "blob fetch failed", http.StatusInternalServerError)

		return
	}

	// Only reached by a GET: HEAD and 304 returned above and transfer nothing.
	h.DB.CountFileDownload(art.ID)
}

func checksumSuffixes() []string { return []string{".md5", ".sha1", ".sha256", ".sha512"} }

// storedPath returns the path the file of the request is stored under: the
// decoded path of the URL. Up to 0.33 a path the client escaped in another way
// than Go does ("%2B" for "+") was stored as sent; a file that exists only
// under such a path keeps being served there.
func (h *HTTPHandler) storedPath(r *http.Request, repoID string) (string, error) {
	artPath, sent := urlparams.Decoded(r)["*"], urlparams.Vars(r)["*"]
	if artPath == sent {
		return artPath, nil
	}

	for _, p := range []string{artPath, sent} {
		found, err := h.exists(r.Context(), repoID, p)
		if err != nil {
			return artPath, err
		}

		if found {
			return p, nil
		}
	}

	return artPath, nil
}

// exists reports whether the repository serves artPath, or the file artPath is
// the checksum of.
func (h *HTTPHandler) exists(ctx context.Context, repoID, artPath string) (bool, error) {
	for _, suffix := range checksumSuffixes() {
		artPath = strings.TrimSuffix(artPath, suffix)
	}

	if filepath.Base(artPath) == "maven-metadata.xml" {
		meta, err := h.DB.GetRepoMetadataByPath(ctx, repoID, artPath)
		if err != nil {
			return false, fmt.Errorf("get repository metadata: %w", err)
		}

		return meta != nil, nil
	}

	art, err := h.DB.GetMavenArtifactByPath(ctx, repoID, artPath)
	if err != nil {
		return false, fmt.Errorf("get maven artifact: %w", err)
	}

	if art == nil {
		art, err = h.latestSnapshotFile(ctx, repoID, artPath)
	}

	return art != nil, err
}

//nolint:gocyclo,cyclop // protocol handler: branching mirrors spec state machine
func (h *HTTPHandler) handleGet(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Vars(r)
	repoName := vars["name"]

	repo, err := h.ResolveRepo(r.Context(), repoName)
	if err != nil {
		h.Log.Errorw("failed to resolve repo", "name", repoName, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if repo == nil {
		http.NotFound(w, r)
		return
	}

	repoID := repo.ID

	artPath, err := h.storedPath(r, repoID)
	if err != nil {
		h.Log.Errorw("failed to query artifact", "path", artPath, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	for _, suffix := range checksumSuffixes() {
		if before, ok := strings.CutSuffix(artPath, suffix); ok { //nolint:nestif // Maven path suffix matching requires nested checks
			underlyingPath := before
			underlyingFilename := filepath.Base(underlyingPath)

			if filepath.Base(underlyingPath) == "maven-metadata.xml" {
				meta, err := h.DB.GetRepoMetadataByPath(r.Context(), repoID, underlyingPath)
				if err != nil {
					h.Log.Errorw("failed to query repo metadata", "path", underlyingPath, "error", err)
					http.Error(w, "internal error", http.StatusInternalServerError)

					return
				}

				if meta == nil {
					http.NotFound(w, r)
					return
				}

				h.serveMetadataChecksum(w, r, repo.Public, meta, suffix)

				return
			}

			art, err := h.DB.GetMavenArtifactByPath(r.Context(), repoID, underlyingPath)
			if err != nil {
				h.Log.Errorw("failed to query artifact", "path", underlyingPath, "error", err)
				http.Error(w, "internal error", http.StatusInternalServerError)

				return
			}

			if art == nil {
				art, err = h.latestSnapshotFile(r.Context(), repoID, underlyingPath)
				if err != nil {
					h.Log.Errorw("failed to resolve latest snapshot", "path", underlyingPath, "error", err)
					http.Error(w, "internal error", http.StatusInternalServerError)

					return
				}
			}

			if art == nil {
				http.NotFound(w, r)
				return
			}

			// A checksum discloses the artifact's digest: it is as quarantined
			// as the artifact itself.
			if h.DenyIfQuarantined(w, r, repoID, quarantine.PathKeys(art.ID, art.RepoPath, underlyingPath, r.URL.Path, before)...) {
				return
			}

			var hashVal string

			switch suffix {
			case ".md5":
				hashVal = art.MD5
			case ".sha1":
				hashVal = art.SHA1
			case ".sha256":
				hashVal = art.SHA256
			case ".sha512":
				hashVal = art.SHA512
			}

			// New uploads store only the SHA-256 and SHA-1 (the digest Maven
			// asks for); MD5 and SHA-512 are computed from the blob when a
			// client asks for them.
			if hashVal == "" {
				if hashVal, err = h.digestOfBlob(r.Context(), art.SHA256, suffix); err != nil {
					h.Log.Errorw("failed to compute checksum", "path", underlyingPath, "suffix", suffix, "error", err)
					http.Error(w, "internal error", http.StatusInternalServerError)

					return
				}
			}

			w.Header().Set("Content-Type", "text/plain")
			//nolint:gosec // G705: Maven artifact content, not HTML output
			_, _ = fmt.Fprintf(w, "%s  %s\n", hashVal, underlyingFilename)

			return
		}
	}

	filename := filepath.Base(artPath)
	if filename == "maven-metadata.xml" {
		meta, err := h.DB.GetRepoMetadataByPath(r.Context(), repoID, artPath)
		if err != nil {
			h.Log.Errorw("failed to query repo metadata", "path", artPath, "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)

			return
		}

		if meta == nil {
			http.NotFound(w, r)
			return
		}

		h.serveMetadata(w, r, repo.Public, meta)

		return
	}

	art, err := h.DB.GetMavenArtifactByPath(r.Context(), repoID, artPath)
	if err != nil {
		h.Log.Errorw("failed to query artifact", "path", artPath, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	// A path with no row of its own may be the legacy non-unique snapshot name
	// ("foo-1.0-SNAPSHOT[-classifier].ext"): serve the newest build of that
	// very file.
	if art == nil {
		art, err = h.latestSnapshotFile(r.Context(), repoID, artPath)
		if err != nil {
			h.Log.Errorw("failed to resolve latest snapshot", "path", artPath, "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)

			return
		}

		if art != nil {
			if h.DenyIfQuarantined(w, r, repoID, quarantine.PathKeys(art.ID, art.RepoPath, artPath, r.URL.Path)...) {
				return
			}

			h.serveArtifactBlob(w, r, repo.Public, art, ContentTypeForFile(art.RepoPath))

			return
		}
	}

	if art == nil {
		http.NotFound(w, r)
		return
	}

	if h.DenyIfQuarantined(w, r, repoID, quarantine.PathKeys(art.ID, artPath, r.URL.Path)...) {
		return
	}

	h.serveArtifactBlob(w, r, repo.Public, art, ContentTypeForFile(filename))
}

// digestOfBlob hashes the blob with the algorithm the checksum suffix names.
func (h *HTTPHandler) digestOfBlob(ctx context.Context, sha256 string, suffix string) (string, error) {
	var hasher hash.Hash

	switch suffix {
	case ".md5":
		hasher = md5.New() //nolint:gosec // required by the Maven protocol
	case ".sha1":
		hasher = sha1.New() //nolint:gosec // required by the Maven protocol
	case ".sha512":
		hasher = sha512.New()
	default:
		return "", fmt.Errorf("%w: %q", errNoDigest, suffix)
	}

	rc, err := h.BlobStore.Get(ctx, sha256)
	if err != nil {
		return "", fmt.Errorf("get blob: %w", err)
	}

	defer func() { _ = rc.Close() }()

	if _, err := iocopy.Copy(hasher, rc); err != nil {
		return "", fmt.Errorf("hash blob: %w", err)
	}

	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// readMetadataBlob reads a maven-metadata.xml blob. The blob is content
// addressed, so what it returns for one digest never changes.
func (h *HTTPHandler) readMetadataBlob(ctx context.Context, sha256 string) ([]byte, error) {
	rc, err := h.BlobStore.Get(ctx, sha256)
	if err != nil {
		return nil, fmt.Errorf("get metadata blob: %w", err)
	}

	defer func() { _ = rc.Close() }()

	data, err := base.ReadAllLimited(rc, maxMetadataBlobBytes)
	if err != nil {
		return nil, fmt.Errorf("read metadata blob: %w", err)
	}

	return data, nil
}

// serveMetadata serves maven-metadata.xml. Every build tool polls it, so the
// rendering is cached by blob digest (no store round trip per poll) and sent
// compressed to clients that accept it.
func (h *HTTPHandler) serveMetadata(w http.ResponseWriter, r *http.Request, repoPublic bool, meta *models.RepoMetadata) {
	if base.Revalidate(w, r, repoPublic, `"`+meta.BlobSHA256+`"`, metadataMaxAge) {
		return
	}

	rendered, err := h.Rendered(r.Context(), "xml:"+meta.BlobSHA256, func(ctx context.Context) (*base.Rendered, error) {
		data, err := h.readMetadataBlob(ctx, meta.BlobSHA256)
		if err != nil {
			return nil, err
		}

		return &base.Rendered{Body: data, ContentType: "application/xml"}, nil
	})
	if err != nil {
		h.Log.Errorw("failed to read metadata blob", "sha256", meta.BlobSHA256, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	rendered.Serve(w, r)
}

// serveMetadataChecksum serves maven-metadata.xml.{md5,sha1,sha256,sha512}.
// The checksum is a pure function of the metadata blob, so the blob digest
// (plus the algorithm) is a complete validator: a revalidation never reads the
// blob, and a cache miss hashes it with the one algorithm asked for.
func (h *HTTPHandler) serveMetadataChecksum(
	w http.ResponseWriter,
	r *http.Request,
	repoPublic bool,
	meta *models.RepoMetadata,
	suffix string,
) {
	if base.Revalidate(w, r, repoPublic, `"`+meta.BlobSHA256+suffix+`"`, metadataMaxAge) {
		return
	}

	rendered, err := h.Rendered(r.Context(), "sum:"+meta.BlobSHA256+suffix, func(ctx context.Context) (*base.Rendered, error) {
		hashVal := meta.BlobSHA256

		if suffix != ".sha256" {
			data, err := h.readMetadataBlob(ctx, meta.BlobSHA256)
			if err != nil {
				return nil, err
			}

			hashVal = pkgmaven.Checksum(suffix, data)
		}

		return &base.Rendered{Body: []byte(hashVal + "  maven-metadata.xml\n"), ContentType: "text/plain"}, nil
	})
	if err != nil {
		h.Log.Errorw("failed to compute metadata checksum", "sha256", meta.BlobSHA256, "suffix", suffix, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	rendered.Serve(w, r)
}

// handleHead answers exactly what GET would (metadata, checksums, snapshots,
// quarantine, validators) without a body. Artifact blobs are never read: the
// size comes from the database.
func (h *HTTPHandler) handleHead(w http.ResponseWriter, r *http.Request) {
	hw := &headWriter{ResponseWriter: w}
	h.handleGet(hw, r)
	hw.finish()
}

// headWriter turns a GET response into a HEAD one. The small bodies GET
// builds itself (metadata, checksums) are buffered to learn their length; a
// handler that already declared Content-Length (artifact blobs) keeps it.
type headWriter struct {
	http.ResponseWriter

	status int
	body   bytes.Buffer
}

func (w *headWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *headWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}

	return w.body.Write(p)
}

func (w *headWriter) finish() {
	if w.status == 0 {
		w.status = http.StatusOK
	}

	hdr := w.Header()
	if hdr.Get("Content-Length") == "" && w.body.Len() > 0 {
		hdr.Set("Content-Length", strconv.Itoa(w.body.Len()))
	}

	w.ResponseWriter.WriteHeader(w.status)
}

// latestSnapshotFile resolves "<artifact>-<X>-SNAPSHOT[-classifier].<ext>" in
// <group>/<artifact>/<X>-SNAPSHOT/ to the newest build of that classifier and
// extension. It returns nil when the path has another shape or no build.
func (h *HTTPHandler) latestSnapshotFile(ctx context.Context, repoID, artPath string) (*models.MavenArtifact, error) {
	groupPath, artifactID, version, filename, err := pkgmaven.ParseRepositoryPath(artPath)
	if err != nil {
		return nil, nil //nolint:nilnil,nilerr // an unparsable path is simply not a snapshot file
	}

	if !pkgmaven.IsSnapshot(version) {
		return nil, nil //nolint:nilnil // not a snapshot path
	}

	classifier, ext, ok := splitSnapshotFilename(filename, artifactID, version)
	if !ok {
		return nil, nil //nolint:nilnil // not a legacy snapshot name
	}

	art, err := h.DB.GetLatestSnapshotFile(ctx, repoID, strings.ReplaceAll(groupPath, "/", "."), artifactID, version, classifier, ext)
	if err != nil {
		return nil, fmt.Errorf("get latest snapshot file: %w", err)
	}

	return art, nil
}

// splitSnapshotFilename splits "<artifact>-<version>[-classifier].<ext>"
// (extensions may contain dots: tar.gz).
func splitSnapshotFilename(filename, artifactID, version string) (string, string, bool) {
	rest, found := strings.CutPrefix(filename, artifactID+"-"+version)
	if !found {
		return "", "", false
	}

	if after, hasDash := strings.CutPrefix(rest, "-"); hasDash {
		cls, e, hasExt := strings.Cut(after, ".")
		if !hasExt || cls == "" || e == "" {
			return "", "", false
		}

		return cls, e, true
	}

	if after, hasDot := strings.CutPrefix(rest, "."); hasDot && after != "" {
		return "", after, true
	}

	return "", "", false
}

func (h *HTTPHandler) handleMKCOL(w http.ResponseWriter) {
	w.WriteHeader(http.StatusOK)
}

// ContentTypeForFile returns the media type served for a Maven repository file.
func ContentTypeForFile(filename string) string {
	switch filepath.Ext(filename) {
	case ".jar", ".war":
		return "application/java-archive"
	case ".pom":
		return "application/xml"
	default:
		return "application/octet-stream"
	}
}
