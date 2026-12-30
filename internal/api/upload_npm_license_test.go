// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/formattest"
	"github.com/openartifact/openartifact/internal/licensemeta/archivetest"
	"github.com/openartifact/openartifact/internal/licensepolicy/policytest"
	"github.com/openartifact/openartifact/internal/middleware"
)

type npmLicenseDB struct{ npmPublishDB }

func (*npmLicenseDB) ListLicensePolicies(context.Context, string) ([]*models.LicensePolicy, error) {
	return []*models.LicensePolicy{policytest.Policy("block", []string{"MIT"}, nil)}, nil
}

// One allowed version does not admit another one in the same publish.
func TestNPMPublishJudgesEachVersionsLicense(t *testing.T) {
	versions := map[string]string{"1.0.0": "MIT", "2.0.0": "GPL-3.0-only"}
	manifests := make([]string, 0, len(versions))
	attachments := make([]string, 0, len(versions))

	for version, license := range versions {
		tarball := archivetest.TarGz(t, archivetest.File("package/package.json",
			fmt.Sprintf(`{"name":"demo","version":%q,"license":%q}`, version, license)))

		manifests = append(manifests, fmt.Sprintf(`%q:{"name":"demo","version":%q}`, version, version))
		attachments = append(attachments, fmt.Sprintf(`"demo-%s.tgz":{"content_type":"application/octet-stream","data":%q,"length":%d}`,
			version, base64.StdEncoding.EncodeToString(tarball), len(tarball)))
	}

	body := `{"name":"demo","versions":{` + strings.Join(manifests, ",") + `},"_attachments":{` + strings.Join(attachments, ",") + `}}`

	db := &npmLicenseDB{npmPublishDB{DB: formattest.NewDB("npm")}}
	h := NewNPMUploadHandler(formattest.NewLogger(t), db, formattest.NewBlobStore(), nil)
	router := chi.NewRouter()
	h.Register(router)

	ctx := middleware.WithPrincipal(t.Context(), &auth.Principal{Username: "alice"})
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPut, "/repos/myrepo/demo", strings.NewReader(body)))

	if w.Code != http.StatusForbidden || len(db.versions) != 0 {
		t.Fatalf("publish = %d with %d versions stored: %s", w.Code, len(db.versions), w.Body.String())
	}
}
