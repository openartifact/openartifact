// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// jsonDataKey is the only key of the object that stands for a <data> value:
// {"$data": "<base64>"}. A dictionary key that starts with "$" is stored with
// one more, so no document can be mistaken for it.
const jsonDataKey = "$data"

// ToJSON renders d as a JSON object, the form the database keeps a package's
// props.plist in. Integers stay integers; a <data> value becomes {"$data": base64}.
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
			if strings.HasPrefix(k, "$") {
				k = "$" + k
			}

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
		return map[string]any{jsonDataKey: base64.StdEncoding.EncodeToString(t)}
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

	return plistDict(raw)
}

func plistDict(m map[string]any) (Dict, error) {
	d := make(Dict, len(m))

	for k, e := range m {
		pv, err := plistValue(e)
		if err != nil {
			return nil, err
		}

		d[strings.TrimPrefix(k, "$")] = pv
	}

	return d, nil
}

func plistData(v any) ([]byte, error) {
	s, ok := v.(string)
	if !ok {
		return nil, fmt.Errorf("%w: JSON props: data is %T, not base64 text", ErrBadProps, v)
	}

	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("%w: JSON props: data: %w", ErrBadProps, err)
	}

	return b, nil
}

func plistValue(v any) (any, error) {
	switch t := v.(type) {
	case map[string]any:
		if data, ok := t[jsonDataKey]; ok {
			return plistData(data)
		}

		return plistDict(t)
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
