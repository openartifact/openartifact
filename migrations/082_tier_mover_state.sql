-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- The durable admission state for manual tier mover passes. A request and
-- queue row are committed together; a retry observes the same generation.
CREATE TABLE storage_tier_mover_state (
    id smallint PRIMARY KEY CHECK (id = 1),
    requested_generation bigint NOT NULL DEFAULT 0 CHECK (requested_generation >= 0),
    completed_generation bigint NOT NULL DEFAULT 0 CHECK (completed_generation >= 0),
    requested_at timestamptz,
    completed_at timestamptz,
    last_pass jsonb,
    last_manual_pass jsonb,
    CHECK (completed_generation <= requested_generation AND requested_generation - completed_generation <= 1),
    CHECK ((requested_generation = 0) = (requested_at IS NULL)),
    CHECK ((completed_generation = 0) = (completed_at IS NULL)),
    CHECK ((completed_generation = 0) = (last_manual_pass IS NULL))
);
INSERT INTO storage_tier_mover_state (id) VALUES (1);
