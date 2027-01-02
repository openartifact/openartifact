// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// Dict is a property-list dictionary. Its values are string, int64, bool,
// []byte (a <data> element), Array and Dict.
type Dict map[string]any

// Array is a property-list array of the value types of Dict.
type Array []any

// maxPlistDepth bounds the nesting of a document: the XBPS documents are three
// levels deep, so a deeper one is hostile.
const maxPlistDepth = 16

// ErrPlist is wrapped by every error of the property-list decoder.
var ErrPlist = errors.New("xbps: invalid property list")

const plistHeader = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple Computer//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
`

// Encode renders d as the XML property list XBPS writes (proplib's layout: tab
// indentation, keys in ascending order).
func Encode(d Dict) []byte {
	var b bytes.Buffer

	b.WriteString(plistHeader)
	encodeValue(&b, d, 0)
	b.WriteString("</plist>\n")

	return b.Bytes()
}

func encodeValue(b *bytes.Buffer, v any, depth int) {
	indent := strings.Repeat("\t", depth)

	switch t := v.(type) {
	case string:
		b.WriteString(indent + "<string>")
		escapeText(b, t)
		b.WriteString("</string>\n")
	case int64:
		b.WriteString(indent + "<integer>" + strconv.FormatInt(t, 10) + "</integer>\n")
	case int:
		b.WriteString(indent + "<integer>" + strconv.Itoa(t) + "</integer>\n")
	case bool:
		if t {
			b.WriteString(indent + "<true/>\n")
		} else {
			b.WriteString(indent + "<false/>\n")
		}
	case []byte:
		b.WriteString(indent + "<data>" + base64.StdEncoding.EncodeToString(t) + "</data>\n")
	case Array:
		encodeArray(b, t, depth)
	case []string:
		arr := make(Array, len(t))
		for i, s := range t {
			arr[i] = s
		}

		encodeArray(b, arr, depth)
	case Dict:
		encodeDict(b, t, depth)
	}
}

func encodeArray(b *bytes.Buffer, a Array, depth int) {
	indent := strings.Repeat("\t", depth)
	if len(a) == 0 {
		b.WriteString(indent + "<array/>\n")
		return
	}

	b.WriteString(indent + "<array>\n")

	for _, e := range a {
		encodeValue(b, e, depth+1)
	}

	b.WriteString(indent + "</array>\n")
}

func encodeDict(b *bytes.Buffer, d Dict, depth int) {
	indent := strings.Repeat("\t", depth)
	if len(d) == 0 {
		b.WriteString(indent + "<dict/>\n")
		return
	}

	keys := make([]string, 0, len(d))
	for k := range d {
		keys = append(keys, k)
	}

	sort.Strings(keys)
	b.WriteString(indent + "<dict>\n")

	for _, k := range keys {
		b.WriteString(indent + "\t<key>")
		escapeText(b, k)
		b.WriteString("</key>\n")
		encodeValue(b, d[k], depth+1)
	}

	b.WriteString(indent + "</dict>\n")
}

// plistEscaper escapes what proplib escapes. Its parser knows the named entities
// only and refuses the whole document at a numeric one such as "&#39;", which is
// how xml.EscapeText writes quotes, tabs and line breaks.
var plistEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;") //nolint:gochecknoglobals // immutable

func escapeText(b *bytes.Buffer, s string) {
	_, _ = plistEscaper.WriteString(b, s)
}

// Decode parses an XML property list whose root is a dictionary.
func Decode(r io.Reader) (Dict, error) {
	d := make(Dict)

	if err := DecodeEach(r, func(key string, v any) error {
		d[key] = v
		return nil
	}); err != nil {
		return nil, err
	}

	return d, nil
}

// DecodeEach parses an XML property list whose root is a dictionary and calls
// fn for each entry of the root in document order, without holding the other
// entries: the index of a large repository is tens of MiB. An error of fn stops
// the parse and is returned as is.
func DecodeEach(r io.Reader, fn func(key string, v any) error) error {
	dec := xml.NewDecoder(r)
	dec.Strict = true

	// The dictionary of an index holds one entry per package, so the root is
	// walked here rather than by decodeValue, which would build all of it.
	if err := expectPlistRoot(dec); err != nil {
		return err
	}

	for {
		tok, err := nextToken(dec)
		if err != nil {
			return err
		}

		switch t := tok.(type) {
		case xml.EndElement:
			return expectPlistEnd(dec)
		case xml.StartElement:
			if t.Name.Local != "key" {
				return fmt.Errorf("%w: expected <key>, found <%s>", ErrPlist, t.Name.Local)
			}

			key, err := textOf(dec, "key")
			if err != nil {
				return err
			}

			v, err := decodeNext(dec, 1)
			if err != nil {
				return err
			}

			if err := fn(key, v); err != nil {
				return err
			}
		}
	}
}

// expectPlistRoot consumes the prolog, <plist> and the opening <dict> of the root.
func expectPlistRoot(dec *xml.Decoder) error {
	for _, want := range []string{"plist", "dict"} {
		tok, err := nextToken(dec)
		if err != nil {
			return err
		}

		start, ok := tok.(xml.StartElement)
		if !ok {
			return fmt.Errorf("%w: <%s> is missing", ErrPlist, want)
		}

		if start.Name.Local != want {
			return fmt.Errorf("%w: expected <%s>, found <%s>", ErrPlist, want, start.Name.Local)
		}
	}

	return nil
}

// expectPlistEnd consumes </plist> and the rest of the document: without the end
// tag it was cut short, and nothing but white space and comments may follow.
func expectPlistEnd(dec *xml.Decoder) error {
	tok, err := nextToken(dec)
	if err != nil {
		return err
	}

	for {
		switch t := tok.(type) {
		case xml.StartElement:
			return fmt.Errorf("%w: <%s> after the root dictionary", ErrPlist, t.Name.Local)
		case xml.CharData:
			if len(bytes.TrimSpace(t)) > 0 {
				return fmt.Errorf("%w: text after </plist>", ErrPlist)
			}
		}

		if tok, err = dec.Token(); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return fmt.Errorf("%w: %w", ErrPlist, err)
		}
	}
}

// nextToken returns the next significant token: character data between
// elements is skipped, so the caller sees elements, their ends and the text
// inside leaf elements only through textOf.
func nextToken(dec *xml.Decoder) (xml.Token, error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil, fmt.Errorf("%w: unexpected end of document", ErrPlist)
			}

			return nil, fmt.Errorf("%w: %w", ErrPlist, err)
		}

		switch tok.(type) {
		case xml.StartElement, xml.EndElement:
			return tok, nil
		}
	}
}

// textOf returns the character data of the element just opened, and consumes its end.
func textOf(dec *xml.Decoder, name string) (string, error) {
	var sb strings.Builder

	for {
		tok, err := dec.Token()
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrPlist, err)
		}

		switch t := tok.(type) {
		case xml.CharData:
			sb.Write(t)
		case xml.EndElement:
			return sb.String(), nil
		case xml.StartElement:
			return "", fmt.Errorf("%w: <%s> inside <%s>", ErrPlist, t.Name.Local, name)
		}
	}
}

// decodeNext reads the next value element.
func decodeNext(dec *xml.Decoder, depth int) (any, error) {
	tok, err := nextToken(dec)
	if err != nil {
		return nil, err
	}

	start, ok := tok.(xml.StartElement)
	if !ok {
		return nil, fmt.Errorf("%w: a value is missing", ErrPlist)
	}

	return decodeValue(dec, start, depth)
}

func decodeValue(dec *xml.Decoder, start xml.StartElement, depth int) (any, error) {
	if depth > maxPlistDepth {
		return nil, fmt.Errorf("%w: nested deeper than %d levels", ErrPlist, maxPlistDepth)
	}

	switch name := start.Name.Local; name {
	case "string":
		return textOf(dec, name)
	case "integer":
		s, err := textOf(dec, name)
		if err != nil {
			return nil, err
		}

		return parseInteger(s)
	case "true", "false":
		if _, err := textOf(dec, name); err != nil {
			return nil, err
		}

		return name == "true", nil
	case "data":
		s, err := textOf(dec, name)
		if err != nil {
			return nil, err
		}

		data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
		if err != nil {
			return nil, fmt.Errorf("%w: data: %w", ErrPlist, err)
		}

		return data, nil
	case "array":
		return decodeArray(dec, depth)
	case "dict":
		return decodeDict(dec, depth)
	default:
		return nil, fmt.Errorf("%w: unsupported element <%s>", ErrPlist, name)
	}
}

func parseInteger(s string) (int64, error) {
	s = strings.TrimSpace(s)

	n, err := strconv.ParseInt(s, 0, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: integer %q", ErrPlist, s)
	}

	return n, nil
}

func decodeArray(dec *xml.Decoder, depth int) (Array, error) {
	out := Array{}

	for {
		tok, err := nextToken(dec)
		if err != nil {
			return nil, err
		}

		switch t := tok.(type) {
		case xml.EndElement:
			return out, nil
		case xml.StartElement:
			v, err := decodeValue(dec, t, depth+1)
			if err != nil {
				return nil, err
			}

			out = append(out, v)
		}
	}
}

func decodeDict(dec *xml.Decoder, depth int) (Dict, error) {
	out := Dict{}

	for {
		tok, err := nextToken(dec)
		if err != nil {
			return nil, err
		}

		switch t := tok.(type) {
		case xml.EndElement:
			return out, nil
		case xml.StartElement:
			if t.Name.Local != "key" {
				return nil, fmt.Errorf("%w: expected <key>, found <%s>", ErrPlist, t.Name.Local)
			}

			key, err := textOf(dec, "key")
			if err != nil {
				return nil, err
			}

			v, err := decodeNext(dec, depth+1)
			if err != nil {
				return nil, err
			}

			out[key] = v
		}
	}
}
