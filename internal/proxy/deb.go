// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
)

// A deb proxy mirrors its upstream path by path, so InRelease and Release.gpg
// keep the upstream's signature and a client checks them with the upstream's
// keys. An archive signs each release with keys of its own, and a release with
// several, and they rarely live below upstream_url: a repository that names them
// (upstream_key_urls) serves them together as public.key, where a hosted
// repository and a group have theirs. Without the setting public.key is the upstream's own file
// of that name.

const (
	debPublicKey = "public.key"

	// debKeyPrefix starts the cache key of an upstream signing key. CleanPath
	// never returns a path with a leading slash, so no request path, and so no
	// file the upstream itself serves, can fill or read the entry.
	debKeyPrefix = "/" + debPublicKey + "/"

	pgpKeysMediaType = "application/pgp-keys"

	// maxPGPKeyFile caps a key file; archive keyrings are well below it.
	maxPGPKeyFile = 1 << 20

	// OpenPGP packet tags (RFC 9580, section 5).
	pgpTagSecretKey    = 5
	pgpTagPublicKey    = 6
	pgpTagSecretSubkey = 7
)

var (
	errNoPGPKey     = errors.New("no OpenPGP public key")
	errSecretPGPKey = errors.New("file holds an OpenPGP secret key")
	errBigPGPKey    = errors.New("key file too large")
)

// serveDeb answers a request of a deb proxy repository.
func (s *Service) serveDeb(w http.ResponseWriter, r *http.Request, repo *models.Repository, rel string) {
	if len(repo.UpstreamKeyURLs) == 0 || strings.TrimPrefix(rel, "/") != debPublicKey {
		s.serveMirrored(w, r, repo, rel)
		return
	}

	s.servePublicKeys(w, r, repo)
}

// keyFile is the key file of one upstream_key_urls entry.
type keyFile struct {
	url     string
	armored []byte
	stale   bool
	err     error
}

// debKeyFiles resolves the key files of repo, in the order of the setting.
func (s *Service) debKeyFiles(ctx context.Context, repo *models.Repository) []keyFile {
	files := make([]keyFile, len(repo.UpstreamKeyURLs))

	var wg sync.WaitGroup

	for i, u := range repo.UpstreamKeyURLs {
		wg.Go(func() {
			armored, res, err := parseDoc(ctx, s, repo, s.debKeyDoc(repo, u), func(body []byte, _ *resolution) ([]byte, error) {
				return bytes.Clone(body), nil
			})
			files[i] = keyFile{url: u, armored: armored, stale: err == nil && res.stale, err: err}
		})
	}

	wg.Wait()

	return files
}

// servePublicKeys answers public.key with the keys of every key file as one
// armored block. One file that cannot be had fails the request: a client keeps
// the keyring it downloads, and one with a key missing breaks much later, on
// another release.
func (s *Service) servePublicKeys(w http.ResponseWriter, r *http.Request, repo *models.Repository) {
	var all []byte

	for _, f := range s.debKeyFiles(r.Context(), repo) {
		if f.err != nil {
			s.log.Warnw("proxy upstream signing key is unavailable", "repo", repo.Name, "error", f.err)
			s.writeResolveError(w, r, f.err)

			return
		}

		if f.stale {
			w.Header().Set("Warning", staleWarning)
		}

		all = append(all, f.armored...)
	}

	keys, err := armorPublicKeys(all)
	if err != nil {
		s.failWithoutValidators(w, r, err)
		return
	}

	sum := sha256.Sum256(keys)

	w.Header().Set("Content-Type", pgpKeysMediaType)

	if base.Revalidate(w, r, repo.Public, `"`+hex.EncodeToString(sum[:])+`"`, 0) {
		return
	}

	w.Header().Set("Content-Length", strconv.Itoa(len(keys)))
	_, _ = w.Write(keys)
}

// debKeyDoc is the key file at keyURL. Its cache key names the URL, so a changed
// setting never serves the keys of the previous one.
func (s *Service) debKeyDoc(repo *models.Repository, keyURL string) metaDoc {
	sum := sha256.Sum256([]byte(keyURL))

	return metaDoc{
		key: debKeyPrefix + hex.EncodeToString(sum[:]),
		url: func(string) (string, error) { return keyURL, nil },
		opts: func(_ context.Context, target string) fetchOpts {
			return fetchOpts{
				// The key may live on another host than the packages.
				noAuth:      !sameOriginStr(repo.UpstreamURL, target),
				contentType: pgpKeysMediaType,
				transform: func(resp *http.Response) error {
					err := armorKeyResponse(resp)
					if err != nil {
						s.log.Warnw("proxy upstream signing key is unusable, refusing", "repo", repo.Name, "error", err)
					}

					return err
				},
			}
		},
		limit: 2 * maxPGPKeyFile, // armored
		what:  "deb signing key",
	}
}

// armorKeyResponse replaces the upstream's key file with one armored block of
// the same keys, so clients get one form whether the upstream publishes a binary
// keyring or several armored blocks.
func armorKeyResponse(resp *http.Response) error {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPGPKeyFile+1))
	if err != nil {
		return fmt.Errorf("%w: read key: %w", errUpstreamDown, err)
	}

	if len(data) > maxPGPKeyFile {
		return fmt.Errorf("%w: %w", errUpstream, errBigPGPKey)
	}

	// Checked here: the armored body replaces the length of the answer.
	if resp.ContentLength >= 0 && int64(len(data)) != resp.ContentLength {
		return fmt.Errorf("%w: key truncated", errUpstreamDown)
	}

	armored, err := armorPublicKeys(data)
	if err != nil {
		return fmt.Errorf("%w: %w", errUpstream, err)
	}

	replaceBody(resp, armored)

	return nil
}

// armorPublicKeys returns the OpenPGP public keys of data, a binary keyring or
// any number of armored blocks, as one armored block. The packets are copied as
// they are, never re-encoded: the client's OpenPGP implementation judges them.
func armorPublicKeys(data []byte) ([]byte, error) {
	packets := data

	if bytes.Contains(data, []byte("-----BEGIN PGP")) {
		var err error
		if packets, err = dearmorAll(data); err != nil {
			return nil, err
		}
	}

	if err := checkPublicKeys(packets); err != nil {
		return nil, err
	}

	var out bytes.Buffer

	w, err := armor.Encode(&out, "PGP PUBLIC KEY BLOCK", nil)
	if err != nil {
		return nil, fmt.Errorf("armor key: %w", err)
	}

	if _, err := w.Write(packets); err != nil {
		return nil, fmt.Errorf("armor key: %w", err)
	}

	if err := w.Close(); err != nil {
		return nil, fmt.Errorf("armor key: %w", err)
	}

	out.WriteByte('\n')

	return out.Bytes(), nil
}

// dearmorAll concatenates the contents of every armored block of data.
func dearmorAll(data []byte) ([]byte, error) {
	var out []byte

	// Each block gets a reader of its own: armor.Decode buffers, which would
	// swallow the start of the next one.
	begin := []byte("-----BEGIN PGP")

	for {
		i := bytes.Index(data, begin)
		if i < 0 {
			return out, nil
		}

		data = data[i:]
		next := len(data)

		if j := bytes.Index(data[len(begin):], begin); j >= 0 {
			next = len(begin) + j
		}

		block, err := armor.Decode(bytes.NewReader(data[:next]))
		if err != nil {
			return nil, fmt.Errorf("%w: decode armor: %w", errNoPGPKey, err)
		}

		body, err := io.ReadAll(block.Body)
		if err != nil {
			return nil, fmt.Errorf("%w: decode armor: %w", errNoPGPKey, err)
		}

		out = append(out, body...)
		data = data[next:]
	}
}

// checkPublicKeys reports whether packets is a sequence of OpenPGP packets that
// starts with a public key and holds no secret key.
func checkPublicKeys(packets []byte) error {
	or := packet.NewOpaqueReader(bytes.NewReader(packets))

	for first := true; ; first = false {
		p, err := or.Next()

		switch {
		case errors.Is(err, io.EOF) && !first:
			return nil
		case err != nil:
			return fmt.Errorf("%w: %w", errNoPGPKey, err)
		case p.Tag == pgpTagSecretKey || p.Tag == pgpTagSecretSubkey:
			return errSecretPGPKey
		case first && p.Tag != pgpTagPublicKey:
			return errNoPGPKey
		}
	}
}
