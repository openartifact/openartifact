// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// jsonValues counts, without decoding or allocating, the arrays and objects of
// a document and the separators between their elements and members.
func jsonValues(data []byte) int {
	var (
		n       int
		inQuote bool
	)

	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case inQuote && c == '\\':
			i++
		case c == '"':
			inQuote = !inQuote
		case !inQuote && (c == ',' || c == '{' || c == '['):
			n++
		}
	}

	return n
}

// capped is an array that fails to decode past MaxExternalFindings elements,
// before holding them.
type capped[T any] []T

// UnmarshalJSON implements json.Unmarshaler.
func (c *capped[T]) UnmarshalJSON(data []byte) error {
	return decodeElements(data, (*[]T)(c), MaxExternalFindings, false)
}

// head is an array of which only the first L elements are decoded.
type head[T any, L limit] []T

// UnmarshalJSON implements json.Unmarshaler.
func (h *head[T, L]) UnmarshalJSON(data []byte) error {
	var l L

	return decodeElements(data, (*[]T)(h), l.max(), true)
}

type limit interface{ max() int }

type locations struct{}

func (locations) max() int { return maxSARIFLocations }

// decodeElements appends the elements of the JSON array data to out, at most
// n of them: past that it stops when truncate is set and fails otherwise. As
// encoding/json does for a slice, it leaves out nil for null only, so that an
// empty array differs from one that is not there.
func decodeElements[T any](data []byte, out *[]T, n int, truncate bool) error {
	*out = nil
	if string(data) != "null" {
		*out = []T{}
	}

	return eachElement(data, func(dec *json.Decoder) (bool, error) {
		if len(*out) == n {
			if truncate {
				return false, nil
			}

			return false, fmt.Errorf("%w: more than %d elements in an array", ErrExternalInvalid, n)
		}

		var v T
		if err := dec.Decode(&v); err != nil {
			return false, fmt.Errorf("read array element: %w", err)
		}

		*out = append(*out, v)

		return true, nil
	})
}

// eachElement calls next at every element of the JSON array data, which reads
// the element, until it returns false; null is an empty array.
func eachElement(data []byte, next func(dec *json.Decoder) (bool, error)) error {
	if string(data) == "null" {
		return nil
	}

	dec := json.NewDecoder(bytes.NewReader(data))

	if t, err := dec.Token(); err != nil {
		return fmt.Errorf("read array: %w", err)
	} else if t != json.Delim('[') {
		return fmt.Errorf("%w: expected an array", ErrExternalInvalid)
	}

	for dec.More() {
		if more, err := next(dec); err != nil || !more {
			return err
		}
	}

	return nil
}
