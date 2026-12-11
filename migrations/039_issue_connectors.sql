-- SPDX-FileCopyrightText: The OpenArtifact Authors
--
-- SPDX-License-Identifier: AGPL-3.0-or-later

-- Issue tracker connectors: an administrator connects OpenArtifact to Jira or
-- GitHub Issues, and every vulnerability finding of a scanned artifact at or
-- above a severity gets one issue there. Each (connector, artifact, finding)
-- is a row of issue_links, which is both the dedup record and the delivery
-- queue: the row says what the tracker should hold (desired_state), what it
-- holds (synced_state), and when and how often the next attempt runs.
-- Nothing changes on upgrade: no connector exists until an administrator adds
-- one.
SET LOCAL lock_timeout = '5s';

CREATE TABLE public.issue_connectors (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    repository_id uuid,
    name character varying(255) NOT NULL,
    kind text NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    base_url text NOT NULL,
    project text NOT NULL,
    issue_type text DEFAULT '' NOT NULL,
    close_transition text DEFAULT '' NOT NULL,
    username text DEFAULT '' NOT NULL,
    credentials_enc text DEFAULT '' NOT NULL,
    labels text[] DEFAULT '{}'::text[] NOT NULL,
    min_severity text DEFAULT 'high' NOT NULL,
    max_retries integer DEFAULT 5 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT issue_connectors_pkey PRIMARY KEY (id),
    CONSTRAINT issue_connectors_name_key UNIQUE (name),
    CONSTRAINT issue_connectors_repository_id_fkey FOREIGN KEY (repository_id) REFERENCES public.repositories(id) ON DELETE CASCADE,
    CONSTRAINT issue_connectors_kind_check CHECK (kind = ANY (ARRAY['jira'::text, 'github'::text])),
    CONSTRAINT issue_connectors_min_severity_check CHECK (min_severity = ANY (ARRAY['critical'::text, 'high'::text, 'medium'::text, 'low'::text])),
    CONSTRAINT issue_connectors_max_retries_check CHECK (max_retries >= 0 AND max_retries <= 20)
);

COMMENT ON TABLE public.issue_connectors IS 'Issue tracker connectors (Jira, GitHub Issues) that receive an issue per vulnerability finding; repository_id NULL applies to every repository.';
COMMENT ON COLUMN public.issue_connectors.base_url IS 'Jira site URL, or the GitHub REST API base (https://api.github.com, or https://HOST/api/v3 for GitHub Enterprise Server).';
COMMENT ON COLUMN public.issue_connectors.project IS 'Jira project key, or GitHub "owner/repo".';
COMMENT ON COLUMN public.issue_connectors.username IS 'Jira account (email) for basic authentication with an API token; empty sends the credential as a bearer token.';
COMMENT ON COLUMN public.issue_connectors.credentials_enc IS 'AES-256-GCM encrypted API token or personal access token. Plaintext MUST NOT be stored here. Encrypt before write, decrypt after read.';

CREATE TABLE public.issue_links (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    connector_id uuid NOT NULL,
    repository_id uuid NOT NULL,
    artifact_id text NOT NULL,
    finding_key text NOT NULL,
    finding jsonb NOT NULL,
    desired_state text DEFAULT 'open' NOT NULL,
    synced_state text DEFAULT 'none' NOT NULL,
    status text DEFAULT 'pending' NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    next_attempt_at timestamp with time zone DEFAULT now() NOT NULL,
    last_error text DEFAULT '' NOT NULL,
    external_key text DEFAULT '' NOT NULL,
    external_url text DEFAULT '' NOT NULL,
    last_synced_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT issue_links_pkey PRIMARY KEY (id),
    CONSTRAINT issue_links_finding_key UNIQUE (connector_id, repository_id, artifact_id, finding_key),
    CONSTRAINT issue_links_connector_id_fkey FOREIGN KEY (connector_id) REFERENCES public.issue_connectors(id) ON DELETE CASCADE,
    CONSTRAINT issue_links_repository_id_fkey FOREIGN KEY (repository_id) REFERENCES public.repositories(id) ON DELETE CASCADE,
    CONSTRAINT issue_links_desired_state_check CHECK (desired_state = ANY (ARRAY['open'::text, 'closed'::text])),
    CONSTRAINT issue_links_synced_state_check CHECK (synced_state = ANY (ARRAY['none'::text, 'open'::text, 'closed'::text])),
    CONSTRAINT issue_links_status_check CHECK (status = ANY (ARRAY['pending'::text, 'synced'::text, 'failed'::text]))
);

COMMENT ON TABLE public.issue_links IS 'One issue per (connector, artifact, finding): the dedup record and the delivery queue of the issue connectors.';
COMMENT ON COLUMN public.issue_links.finding_key IS 'Advisory id, plus "|package" for a finding of a container image scan; stable across rescans.';
COMMENT ON COLUMN public.issue_links.next_attempt_at IS 'When a pending link is next attempted; doubles as the claim lease while an attempt runs.';

CREATE INDEX idx_issue_links_due ON public.issue_links USING btree (next_attempt_at) WHERE (status = 'pending'::text);
CREATE INDEX idx_issue_links_artifact ON public.issue_links USING btree (repository_id, artifact_id);
CREATE INDEX idx_issue_links_connector ON public.issue_links USING btree (connector_id, status, updated_at DESC);
