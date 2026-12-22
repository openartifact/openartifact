// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps

import "strings"

// Suffixes of the files of a repository directory.
const (
	// PackageSuffix ends the file name of a package.
	PackageSuffix = ".xbps"
	// SignatureSuffix ends the file name of the signature of a package (xbps
	// 0.60 and later; ".sig" is the older, deprecated form).
	SignatureSuffix = ".sig2"
	// RepodataSuffix ends the name of the index of an architecture.
	RepodataSuffix = "-repodata"
	// ArchNoarch is the architecture of a package that runs on every one.
	ArchNoarch = "noarch"
)

// FileKind is what a file name of a repository directory names.
type FileKind int

// The kinds ClassifyFile reports.
const (
	// FileInvalid is a name no XBPS client asks for.
	FileInvalid FileKind = iota
	// FilePackage is "<pkgver>.<arch>.xbps".
	FilePackage
	// FilePackageSig is the signature of a package, "<pkgver>.<arch>.xbps.sig2".
	FilePackageSig
	// FileRepodata is "<arch>-repodata".
	FileRepodata
)

// ValidArch reports whether s can be an architecture: lower-case letters,
// digits, "_" and "-" ("x86_64", "x86_64-musl", "armv7l", "noarch").
func ValidArch(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}

	for i := range len(s) {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}

	return true
}

// validPkgverChars reports whether pkgver is made of the characters a package
// name and version may have (xbps-src's: letters, digits and "._+~-").
func validPkgverChars(pkgver string) bool {
	for i := range len(pkgver) {
		c := pkgver[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("._+~-", rune(c)) {
			return false
		}
	}

	return pkgver != ""
}

// PackageFileName is the file name of the package pkgver built for arch.
func PackageFileName(pkgver, arch string) string { return pkgver + "." + arch + PackageSuffix }

// RepodataName is the file name of the index of arch.
func RepodataName(arch string) string { return arch + RepodataSuffix }

// ParsePackageFileName splits "<pkgver>.<arch>.xbps" into its pkgver and arch.
// The architecture is what follows the last ".": a version may contain dots,
// an architecture never does.
func ParsePackageFileName(file string) (string, string, bool) {
	stem, found := strings.CutSuffix(file, PackageSuffix)
	if !found {
		return "", "", false
	}

	dot := strings.LastIndexByte(stem, '.')
	if dot <= 0 {
		return "", "", false
	}

	pkgver, arch := stem[:dot], stem[dot+1:]
	if !ValidArch(arch) || !validPkgverChars(pkgver) {
		return "", "", false
	}

	if _, _, ok := SplitPkgver(pkgver); !ok {
		return "", "", false
	}

	return pkgver, arch, true
}

// ClassifyFile says what a file name of a repository directory is. For a
// package or its signature name is the package file ("<pkgver>.<arch>.xbps");
// for the index it is the architecture.
func ClassifyFile(file string) (FileKind, string) {
	if arch, ok := strings.CutSuffix(file, RepodataSuffix); ok {
		if ValidArch(arch) {
			return FileRepodata, arch
		}

		return FileInvalid, ""
	}

	if pkg, ok := strings.CutSuffix(file, SignatureSuffix); ok {
		if _, _, valid := ParsePackageFileName(pkg); valid {
			return FilePackageSig, pkg
		}

		return FileInvalid, ""
	}

	if _, _, ok := ParsePackageFileName(file); ok {
		return FilePackage, file
	}

	return FileInvalid, ""
}
