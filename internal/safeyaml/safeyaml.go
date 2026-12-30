// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package safeyaml decodes YAML that comes from packages, uploads or
// upstreams. It bounds what anchors and aliases may add to a document: the
// decoder's own limit is a ratio of decoded nodes, which does not count the
// size of the values an alias repeats.
package safeyaml

import (
	"errors"

	"go.yaml.in/yaml/v3"
)

const (
	// allowance is how much larger than the written document the expanded one
	// may be. A node counts nodeCost plus the length of its scalar value, so
	// this is room for 1 MiB of repeated text or some 60000 repeated nodes.
	allowance = 1 << 20
	nodeCost  = 16
	// saturated caps a cost so that nested aliases cannot overflow it.
	saturated = 1 << 40
)

// ErrExpansion is returned for a document whose aliases expand beyond the
// allowance, or that contains itself.
var ErrExpansion = errors.New("yaml aliases expand the document too far")

// Unmarshal is yaml.Unmarshal with bounded alias expansion. The caller bounds
// len(data).
func Unmarshal(data []byte, v any) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}

	if doc.Kind == 0 {
		return nil
	}

	var budget Budget
	if err := budget.Check(&doc); err != nil {
		return err
	}

	return doc.Decode(v)
}

// Budget is the alias allowance shared by the documents of one input. The zero
// value is ready to use.
type Budget struct {
	spent int
	// anchored holds the expanded cost of each anchored node, -1 while it is
	// being measured. The decoder keeps anchors across the documents of a
	// stream, so an alias may name a node of an earlier one.
	anchored map[*yaml.Node]int
}

// Check charges the aliases of doc to the budget. It must pass before doc is
// decoded or walked through its aliases.
func (b *Budget) Check(doc *yaml.Node) error {
	if b.anchored == nil {
		b.anchored = make(map[*yaml.Node]int)
	}

	m := measure{anchored: b.anchored}

	expanded := m.cost(doc)
	if m.cyclic {
		return ErrExpansion
	}

	b.spent += expanded - m.written
	if b.spent > allowance {
		return ErrExpansion
	}

	return nil
}

type measure struct {
	// anchored is Budget.anchored; written and cyclic are of one document.
	anchored map[*yaml.Node]int
	written  int
	cyclic   bool
}

// cost is the expanded cost of n. Every node is visited once, so m.written ends
// up as the cost of the document as written.
func (m *measure) cost(n *yaml.Node) int {
	own := nodeCost + len(n.Value)
	m.written += own

	if n.Kind == yaml.AliasNode {
		// The target was written before the alias; it is
		// still being measured only when it contains the alias.
		c, ok := m.anchored[n.Alias]
		if !ok {
			// Anchored in a document that was never checked.
			written := m.written
			c = m.cost(n.Alias)
			m.written = written
		}

		if c < 0 {
			m.cyclic = true

			return own
		}

		return max(c, own)
	}

	if n.Anchor != "" {
		m.anchored[n] = -1
	}

	total := own
	for _, child := range n.Content {
		total = min(total+m.cost(child), saturated)
	}

	if n.Anchor != "" {
		m.anchored[n] = total
	}

	return total
}
