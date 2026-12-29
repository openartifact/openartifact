// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// NPMNamesHosted returns those of names that some hosted npm repository of the
// server holds as a package: the names an audit must not send to an upstream.
// Repositories in the trash and packages without a live version still count.
func (p *NPMStore) NPMNamesHosted(ctx context.Context, names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}

	rows, err := p.pool.Query(ctx, `
		SELECT q.name
		  FROM unnest($1::text[]) AS q(name)
		 WHERE EXISTS (
		       SELECT 1
		         FROM repositories r
		         JOIN packages p ON p.repository_id = r.id AND p.name_key = ANY (ARRAY[q.name, lower(q.name)])
		        WHERE r.format = 'npm' AND r.repo_type = 'hosted')`, names)
	if err != nil {
		return nil, fmt.Errorf("list hosted npm names: %w", err)
	}

	hosted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list hosted npm names: %w", err)
	}

	return hosted, nil
}
