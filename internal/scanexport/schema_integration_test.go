// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package scanexport_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/scanexport"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// sarifSchemaURL is the official OASIS SARIF 2.1.0 schema, pinned to a commit so
// that an upstream edit cannot change the test. It is fetched, not vendored: the
// repository's license terms (OASIS IPR policy, RF on RAND) are not an SPDX
// license we can redistribute under.
const sarifSchemaURL = "https://raw.githubusercontent.com/oasis-tcs/sarif-spec/" +
	"a560296ca8c921f3bdb8d4a8db57ab83dae968a7/sarif-2.1/schema/sarif-schema-2.1.0.json"

const schemaAttempts = 5

// download fetches url, trying again with a growing pause after a transport
// error, a 429 or a 5xx: shared CI runners get rate limited.
func download(ctx context.Context, url string) ([]byte, error) {
	pause := time.Second

	for attempt := 1; ; attempt++ {
		raw, retry, err := downloadOnce(ctx, url)
		if err == nil || !retry || attempt == schemaAttempts {
			return raw, err
		}

		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(pause):
			pause *= 2
		}
	}
}

// downloadOnce also reports whether a failure is worth another attempt.
func downloadOnce(ctx context.Context, url string) ([]byte, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, false, err
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, true, err
	}

	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		retry := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError
		return nil, retry, fmt.Errorf("unexpected status %s", resp.Status)
	}

	raw, err := io.ReadAll(resp.Body)

	return raw, true, err
}

func fetchSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	raw, err := download(ctx, sarifSchemaURL)
	if err != nil {
		if os.Getenv("CI") == "" {
			t.Skipf("SARIF schema not reachable: %v", err)
		}

		t.Fatalf("fetch SARIF schema: %v", err)
	}

	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}

	c := jsonschema.NewCompiler()
	if err := c.AddResource("sarif.json", doc); err != nil {
		t.Fatal(err)
	}

	schema, err := c.Compile("sarif.json")
	if err != nil {
		t.Fatal(err)
	}

	return schema
}

func TestSARIFMatchesOfficialSchema(t *testing.T) {
	schema := fetchSchema(t)

	vuln, _ := scanexport.VulnSARIF(vulnItems())
	empty, _ := scanexport.VulnSARIF(nil)
	secret, _ := scanexport.SecretsSARIF(secretItems())

	for name, doc := range map[string]*scanexport.Log{"vuln": vuln, "empty": empty, "secrets": secret} {
		out, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}

		inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(out))
		if err != nil {
			t.Fatal(err)
		}

		if err := schema.Validate(inst); err != nil {
			t.Errorf("%s SARIF does not match the 2.1.0 schema: %v", name, err)
		}
	}
}
