// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package safeyaml

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func repeatedScalar(size, times int) string {
	return "a: &a \"" + strings.Repeat("x", size) + "\"\nb: [" + strings.Repeat("*a,", times) + "]\n"
}

// nested is a document of levels lists, each repeating the one before ten times.
func nested(levels int) string {
	var doc strings.Builder

	doc.WriteString("l0: &l0 [0, 1, 2, 3, 4, 5, 6, 7, 8, 9]\n")

	for i := 1; i <= levels; i++ {
		fmt.Fprintf(&doc, "l%d: &l%d [%s]\n", i, i, strings.Repeat(fmt.Sprintf("*l%d,", i-1), 10))
	}

	return doc.String()
}

func TestUnmarshalRefusesExpansion(t *testing.T) {
	for name, doc := range map[string]string{
		"large scalar repeated": repeatedScalar(100<<10, 20000),
		"nested collections":    nested(9),
		"merge keys":            "a: &a {k: \"" + strings.Repeat("x", 100<<10) + "\"}\nb:\n" + strings.Repeat("- {<<: *a}\n", 2000),
		"contains itself":       "a: &a [*a]\n",
	} {
		t.Run(name, func(t *testing.T) {
			var (
				v             any
				before, after runtime.MemStats
			)

			runtime.ReadMemStats(&before)
			err := Unmarshal([]byte(doc), &v)
			runtime.ReadMemStats(&after)

			if !errors.Is(err, ErrExpansion) {
				t.Fatalf("err = %v, want ErrExpansion", err)
			}

			if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
				t.Errorf("allocated %d bytes for a %d byte document", got, len(doc))
			}
		})
	}
}

func TestUnmarshalAcceptsModestAliases(t *testing.T) {
	var v struct {
		Base  map[string]string `yaml:"base"`
		Other map[string]string `yaml:"other"`
	}

	if err := Unmarshal([]byte("base: &b {a: \"1\"}\nother: {<<: *b, c: \"2\"}\n"), &v); err != nil {
		t.Fatal(err)
	}

	if v.Other["a"] != "1" || v.Other["c"] != "2" {
		t.Errorf("other = %v", v.Other)
	}

	// A large document without aliases costs nothing.
	var list []string
	if err := Unmarshal([]byte(strings.Repeat("- item\n", 200000)), &list); err != nil || len(list) != 200000 {
		t.Errorf("%d items, %v", len(list), err)
	}
}

func TestBudgetIsSharedAcrossDocuments(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(repeatedScalar(1<<10, 600)), &doc); err != nil {
		t.Fatal(err)
	}

	var budget Budget
	if err := budget.Check(&doc); err != nil {
		t.Fatalf("first document: %v", err)
	}

	if err := budget.Check(&doc); !errors.Is(err, ErrExpansion) {
		t.Fatalf("second document: %v, want ErrExpansion", err)
	}
}

func TestBudgetChargesAliasesToEarlierDocuments(t *testing.T) {
	dec := yaml.NewDecoder(strings.NewReader(
		"a: &a \"" + strings.Repeat("x", 100<<10) + "\"\n---\nb: [" + strings.Repeat("*a,", 100) + "]\n"))

	var (
		budget      Budget
		first, next yaml.Node
	)

	for _, doc := range []*yaml.Node{&first, &next} {
		if err := dec.Decode(doc); err != nil {
			t.Fatal(err)
		}
	}

	if err := budget.Check(&first); err != nil {
		t.Fatalf("first document: %v", err)
	}

	if err := budget.Check(&next); !errors.Is(err, ErrExpansion) {
		t.Fatalf("second document: %v, want ErrExpansion", err)
	}
}

func TestBudgetChargesAliasesToUncheckedDocuments(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(repeatedScalar(100<<10, 100)), &doc); err != nil {
		t.Fatal(err)
	}

	// Only the list of aliases is checked, not the mapping that anchors.
	var budget Budget
	if err := budget.Check(doc.Content[0].Content[3]); !errors.Is(err, ErrExpansion) {
		t.Fatalf("err = %v, want ErrExpansion", err)
	}
}
