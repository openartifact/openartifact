// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"errors"
	"net/http"
	"path"
	"strings"
	"time"

	pkgapk "github.com/M0Rf30/pkgformat/apk"
	"github.com/openartifact/openartifact/internal/artifactpath"
	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/lazyre"
	"github.com/openartifact/openartifact/internal/ocipath"
	pkgconan "github.com/openartifact/openartifact/pkg/conan"
)

// Curation on download for the formats without a gate of their own.
//
// The formats that render their metadata (npm, pypi, ...) gate in their own
// Serve. The ones below mirror the upstream byte for byte: their package files
// are refused here, before the cache is read (a rule added after a file was
// cached applies at once), and the indexes that list those packages are served
// as the upstream has them, except the version list of Maven (serveMaven). A blocked package therefore stays listed in apt,
// dnf, apk and pacman indexes but its file answers 403 with the reason. Only
// files of exactly one package version are gated: indexes, metadata, checksum
// and signature files pass untouched. Each parser below names what it gates.

// curationRefusal refuses the download of rel when the repository's curation
// makes the version it belongs to unavailable. It reports whether it answered.
func (s *Service) curationRefusal(w http.ResponseWriter, r *http.Request, repo *models.Repository, h Hooks, rel string) bool {
	if h.Coordinates == nil || repo.CurationMode == "" || repo.CurationMode == curation.ModeOff {
		return false
	}

	key, ok := CleanPath(rel)
	if !ok {
		return false
	}

	pkg, version, ok := h.Coordinates(key)
	if !ok {
		return false
	}

	g, err := s.gateFor(r.Context(), repo, time.Now())
	if err == nil {
		err = checkGate(g, pkg, version, time.Time{})
	}

	if err == nil {
		return false
	}

	s.writeResolveError(w, r, err)

	return true
}

// checkUnlisted is the curation verdict on a cached package file that the
// cached upstream metadata does not list: by the release recorded when it was
// cached. Without one (cached before releases were recorded), the file is
// refused when a rule could hide a version of pkg ("" when not even the package
// is known: any version). It is nil when key is not cached (there is nothing to
// serve).
func (s *Service) checkUnlisted(
	ctx context.Context, repo *models.Repository, g versionGate, key, pkg string,
) error {
	entry, err := s.db.GetProxyCacheEntry(ctx, repo.ID, key)
	if err != nil {
		s.log.Errorw("failed to read proxy cache entry", "repo", repo.Name, "path", key, "error", err)
		return errInternal
	}

	if entry == nil || entry.BlobKey == "" {
		return nil
	}

	if rel := entry.Release; rel != nil && rel.Blob == entry.BlobKey {
		return checkGate(g, rel.Name, rel.Version, time.Time{})
	}

	if pkg != "" && !g.Set.CanHidePackage(pkg) {
		return nil
	}

	return &gateError{pkg: pkg, hold: curation.Hold{
		Source: curation.SourceCuration,
		Detail: "the version of this file is not known, so the repository's curation rules cannot be checked",
	}}
}

// ociCurationRefusal is curationRefusal for a docker manifest request: the
// package is the image name and the version the tag or digest as requested.
func (s *Service) ociCurationRefusal(w http.ResponseWriter, r *http.Request, repo *models.Repository, image, ref string) bool {
	if repo.CurationMode == "" || repo.CurationMode == curation.ModeOff {
		return false
	}

	g, err := s.gateFor(r.Context(), repo, time.Now())
	if err == nil {
		err = checkGate(g, image, ref, time.Time{})
	}

	if err == nil {
		return false
	}

	if ge, ok := errors.AsType[*gateError](err); ok {
		ge.block().WriteOCI(w)
		return true
	}

	s.writeOCIResolveError(w, ocipath.KindManifest, err)

	return true
}

// isChecksumFile reports whether name is a checksum or signature sidecar.
func isChecksumFile(name string) bool {
	for _, ext := range ivySidecarExts {
		if strings.HasSuffix(name, ext) {
			return true
		}
	}

	return false
}

// mavenDownloadCoordinates is the coordinates ("group:artifact" and the version
// directory) of every file of a Maven version directory, whatever it is called:
// a file whose name does not follow the directory (an sbt plugin published
// without its _<scala>_<sbt> suffix) belongs to that version all the same. The
// Ivy layout of an sbt plugin is read as such. Checksums, signatures and
// maven-metadata*.xml are not files of a version and pass.
func mavenDownloadCoordinates(key string) (string, string, bool) {
	segs := strings.Split(key, "/")
	if !versionFile(segs) {
		return "", "", false
	}

	if !namedAfterVersionDir(segs) {
		if pkg, version, ok := sbtIvyCoordinates(segs); ok {
			return pkg, version, true
		}
	}

	pkg, version := mavenDirCoordinates(segs)

	return pkg, version, true
}

// ivyDownloadCoordinates reads key like the hosted ivy and sbt repositories do
// (artifactpath.Split) and names the package "group:module", as for Maven. On
// top of those layouts it knows the two an sbt plugin may have upstream: a Maven
// directory whose file names lack the _<scala>_<sbt> suffix, and
// scala_<version>/sbt_<version> directories before the revision. Every file of
// the version except checksums, signatures and maven-metadata*.xml is gated,
// ivy.xml and the POM included.
func ivyDownloadCoordinates(key string) (string, string, bool) {
	segs := strings.Split(key, "/")
	if !versionFile(segs) {
		return "", "", false
	}

	if namedAfterVersionDir(segs) {
		pkg, version := mavenDirCoordinates(segs)
		return pkg, version, true
	}

	if pkg, version, ok := sbtIvyCoordinates(segs); ok {
		return pkg, version, true
	}

	cur, _, ok := artifactpath.Split(key)

	return cur.Group + ":" + cur.Module, cur.Version, ok
}

// versionFile reports whether the path segs can be a file of a package version:
// deep enough, without empty or dot segments, and not a checksum, a signature, a
// maven-metadata*.xml or an archetype catalog.
func versionFile(segs []string) bool {
	if len(segs) < 4 {
		return false
	}

	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}

	file := segs[len(segs)-1]

	return !isChecksumFile(file) && file != "archetype-catalog.xml" &&
		(!strings.HasPrefix(file, "maven-metadata") || !strings.HasSuffix(file, ".xml"))
}

// mavenDirCoordinates reads <group path>/<artifact>/<version>/<file>.
func mavenDirCoordinates(segs []string) (string, string) {
	n := len(segs)

	return strings.Join(segs[:n-3], ".") + ":" + segs[n-3], segs[n-2]
}

// namedAfterVersionDir reports whether the file is named
// "<artifact>-<version>..." after the two directories it is in. The artifact
// directory of an sbt plugin ends in _<scala>_<sbt>, which older plugins leave
// out of the file name.
func namedAfterVersionDir(segs []string) bool {
	n := len(segs)
	file, version, artifact := segs[n-1], segs[n-2], segs[n-3]

	for range 3 {
		if rest, ok := strings.CutPrefix(file, artifact+"-"); ok && mavenFileVersion(rest, version) {
			return true
		}

		i := strings.LastIndexByte(artifact, '_')
		if i < 1 {
			return false
		}

		artifact = artifact[:i]
	}

	return false
}

// sbtIvyCoordinates reads the Ivy layout sbt publishes plugins in,
// <org>/<module>/scala_<version>/sbt_<version>/<revision>/[<type>/]<file>; either
// of the two directories may be missing. A path that does not fit it as a whole
// is not read this way: "scala_2.12" may also be a revision, "scala_utils" a module.
func sbtIvyCoordinates(segs []string) (string, string, bool) {
	i := 2

	for _, prefix := range [...]string{"scala_", "sbt_"} {
		if i == len(segs) {
			break
		}

		if v, ok := strings.CutPrefix(segs[i], prefix); ok && v != "" && v[0] >= '0' && v[0] <= '9' {
			i++
		}
	}

	if below := len(segs) - i; i == 2 || below < 2 || below > 3 {
		return "", "", false
	}

	switch segs[i] {
	case "jars", "ivys", "poms", "srcs", "docs", "bundles":
		return "", "", false // the directory of a file type: what precedes it is the revision
	}

	return segs[0] + ":" + segs[1], segs[i], true
}

var mavenSnapshotPrefix = lazyre.New(`^\d{8}\.\d{6}-\d+[-.]`)

// mavenFileVersion reports whether rest (a file name below "<artifact>-")
// begins with version, or in a SNAPSHOT directory with a timestamped build of
// it, followed by a classifier or an extension.
func mavenFileVersion(rest, version string) bool {
	if tail, ok := strings.CutPrefix(rest, version); ok && tail != "" && (tail[0] == '-' || tail[0] == '.') {
		return true
	}

	base, snapshot := strings.CutSuffix(version, "-SNAPSHOT")
	if !snapshot {
		return false
	}

	tail, ok := strings.CutPrefix(rest, base+"-")

	return ok && mavenSnapshotPrefix().MatchString(tail)
}

// debCoordinates parses the "<name>_<version>_<arch>.deb" (or .udeb) file of a
// pool directory or a flat repository; the version is the file name's, which
// leaves out the epoch. Sources (.dsc, tarballs) and the indexes under dists/
// are not gated.
func debCoordinates(key string) (string, string, bool) {
	if inDir(key, "dists") {
		return "", "", false
	}

	return debFileCoordinates(key)
}

// debFileCoordinates is debCoordinates for a file in any directory: some
// repositories (Docker's) keep their packages in dists/SUITE/pool/.
func debFileCoordinates(key string) (string, string, bool) {
	stem, found := strings.CutSuffix(path.Base(key), ".deb")
	if !found {
		stem, found = strings.CutSuffix(path.Base(key), ".udeb")
	}

	parts := strings.Split(stem, "_")
	if !found || len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return "", "", false
	}

	return parts[0], parts[1], true
}

// rpmCoordinates parses "<name>-<version>-<release>.<arch>.rpm" (source RPMs
// included); the version is "<version>-<release>" and, as in file names, has no
// epoch. Delta RPMs (.drpm) and everything under repodata/ are not gated.
func rpmCoordinates(key string) (string, string, bool) {
	stem, found := strings.CutSuffix(path.Base(key), ".rpm")
	if !found || inDir(key, "repodata") {
		return "", "", false
	}

	dot := strings.LastIndexByte(stem, '.')
	if dot < 1 {
		return "", "", false
	}

	nameVersion, release, found := cutLastDash(stem[:dot])
	if !found {
		return "", "", false
	}

	name, version, found := cutLastDash(nameVersion)
	if !found || name == "" || version == "" || release == "" {
		return "", "", false
	}

	return name, version + "-" + release, true
}

// apkCoordinates parses the package files of a "<branch>/<repo>/<arch>"
// directory: "<name>-<version>-r<N>.apk" gives the name and "<version>-r<N>".
// APKINDEX files are not gated.
func apkCoordinates(key string) (string, string, bool) {
	if !apkPackageKey(key) {
		return "", "", false
	}

	return pkgapk.ParseFileName(keyName(key))
}

// pacmanCoordinates parses "<name>-<version>-<rel>-<arch>.pkg.tar.<ext>" with
// any compression (the epoch is a colon in the file name, as the mirror shows
// it); the version is "<version>-<rel>". Signatures (.sig) and the sync
// databases are not gated.
func pacmanCoordinates(key string) (string, string, bool) {
	stem, ext, found := strings.Cut(keyName(key), ".pkg.tar.")
	if !found || stem == "" || ext == "" || strings.Contains(ext, ".") {
		return "", "", false
	}

	rest, _, found := cutLastDash(stem)
	if !found {
		return "", "", false
	}

	rest, rel, found := cutLastDash(rest)
	if !found {
		return "", "", false
	}

	name, ver, found := cutLastDash(rest)
	if !found || name == "" || ver == "" || rel == "" {
		return "", "", false
	}

	return name, ver + "-" + rel, true
}

// conanCoordinates names the recipe of a Conan 2 path (its revisions, file
// lists and files) or of a Conan 1 path (snapshot, download URLs, digest and
// the v1/files URLs the client downloads from): package = recipe name, version
// = recipe version. Searches name no recipe and are not gated.
func conanCoordinates(key string) (string, string, bool) {
	ref := pkgconan.Ref{}

	if p, ok := pkgconan.ParsePath(key); ok {
		ref = p.Ref
	} else if p, ok := pkgconan.ParseV1Path(key); ok {
		ref = p.Ref
	}

	if ref.Name == "" || ref.Version == "" {
		return "", "", false
	}

	return ref.Name, ref.Version, true
}

// cutLastDash splits s around its last "-".
func cutLastDash(s string) (string, string, bool) {
	i := strings.LastIndexByte(s, '-') //nolint:modernize // CutLast unavailable in supported toolchains
	if i < 0 {
		return s, "", false
	}

	return s[:i], s[i+1:], true
}
