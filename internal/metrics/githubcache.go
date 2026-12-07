// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package metrics

import "github.com/prometheus/client_golang/prometheus"

// GitHubCacheMetrics are the collectors of the github-actions storage backend
// (docs/operations/github-actions-cache.md). The labels are fixed small sets,
// never blob digests.
type GitHubCacheMetrics struct {
	// Lookups counts the reads the local store could not answer by result:
	// hit, miss (the cache holds no such entry), unavailable (the service
	// failed or refused after bounded retries) or throttled (the lookup
	// budget was exhausted).
	Lookups *prometheus.CounterVec
	// Publications counts publication attempts by result: success, failure or
	// deferred (the entry is reserved by another upload; no attempt is used up).
	// An attempt cut short by shutdown is not counted.
	Publications *prometheus.CounterVec
	// Retries counts the requests to the cache service retried after
	// throttling (429), a server error or a lost connection.
	Retries prometheus.Counter
	// PublicationsPending is the number of local blobs not yet in the cache.
	PublicationsPending prometheus.Gauge
}

// NewGitHubCacheMetrics creates the collectors without registering them.
func NewGitHubCacheMetrics() *GitHubCacheMetrics {
	return &GitHubCacheMetrics{
		Lookups: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "openartifact_github_cache_lookups_total",
			Help: "Remote reads of the github-actions storage backend by result: hit, miss (no such cache entry), " +
				"unavailable (the cache service failed or refused after retries) or throttled (the lookup budget was exhausted).",
		}, []string{"result"}),
		Publications: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "openartifact_github_cache_publications_total",
			Help: "Publication attempts of local blobs to the GitHub Actions cache by result: " +
				"success, failure or deferred (the entry is reserved by another upload).",
		}, []string{"result"}),
		Retries: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "openartifact_github_cache_request_retries_total",
			Help: "Requests to the GitHub Actions cache service retried after throttling, a server error or a lost connection.",
		}),
		PublicationsPending: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "openartifact_github_cache_publications_pending",
			Help: "Local blobs queued for the GitHub Actions cache that are not published yet (including failed ones).",
		}),
	}
}

// Collectors lists the collectors to register.
func (m *GitHubCacheMetrics) Collectors() []prometheus.Collector {
	return []prometheus.Collector{m.Lookups, m.Publications, m.Retries, m.PublicationsPending}
}
