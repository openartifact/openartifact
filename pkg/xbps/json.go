// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
)

// ToJSON renders d as a JSON object, the form the database keeps a package's
// props.plist in. Integers stay integers; a <data> value becomes its base64 text.
func ToJSON(d Dict) ([]byte, error) {
	b, err := json.Marshal(jsonValue(d))
	if err != nil {
		return nil, fmt.Errorf("xbps: props to JSON: %w", err)
	}

	return b, nil
}

func jsonValue(v any) any {
	switch t := v.(type) {
	case Dict:
		m := make(map[string]any, len(t))
		for k, e := range t {
			m[k] = jsonValue(e)
		}

		return m
	case Array:
		a := make([]any, len(t))
		for i, e := range t {
			a[i] = jsonValue(e)
		}

		return a
	case []byte:
		return base64.StdEncoding.EncodeToString(t)
	default:
		return v
	}
}

// FromJSON is the inverse of ToJSON.
func FromJSON(b []byte) (Dict, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()

	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("xbps: props from JSON: %w", err)
	}

	d, err := plistValue(raw)
	if err != nil {
		return nil, err
	}

	return d.(Dict), nil //nolint:forcetypeassert // plistValue maps an object to a Dict
}

func plistValue(v any) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		d := make(Dict, len(t))

		for k, e := range t {
			pv, err := plistValue(e)
			if err != nil {
				return nil, err
			}

			d[k] = pv
		}

		return d, nil
	case []any:
		a := make(Array, len(t))

		for i, e := range t {
			pv, err := plistValue(e)
			if err != nil {
				return nil, err
			}

			a[i] = pv
		}

		return a, nil
	case json.Number:
		n, err := t.Int64()
		if err != nil {
			return nil, fmt.Errorf("xbps: props from JSON: %w", err)
		}

		return n, nil
	case string, bool:
		return t, nil
	default:
		return nil, fmt.Errorf("%w: JSON props: unsupported value %T", ErrBadProps, v)
	}
}
