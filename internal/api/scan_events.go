// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/audit"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/vuln"
	"github.com/openartifact/openartifact/internal/webhook"
)

// The scan and quarantine webhook events of the three scan kinds share their
// payloads (webhook.ScanCompleted, webhook.QuarantineChange); the helpers here
// fill in the repository and the actor, then emit. Every one is a no-op for a
// nil publisher.

// vulnFindingStatus reports whether a vulnerability scan status carries findings.
func vulnFindingStatus(status string) bool { return status == "completed" || status == "partial" }

// emitScanCompleted announces scan.completed for s, a scan of repo.
func emitScanCompleted(ctx context.Context, p webhook.Publisher, repo *models.Repository, s webhook.ScanCompleted) {
	if p == nil {
		return
	}

	s.Repository, s.Format, s.RepoType = repo.Name, repo.Format, repo.RepoType
	webhook.Emit(ctx, p, repo.ID, webhook.EventScanCompleted, webhook.ScanPayload(webhook.EventScanCompleted, s))
}

// emitQuarantineChanged announces quarantine.changed for a change made by the
// request's principal (empty actor: the system).
func emitQuarantineChanged(r *http.Request, p webhook.Publisher, repo *models.Repository, q webhook.QuarantineChange) {
	if p == nil {
		return
	}

	q.Actor = actorOf(r)
	emitQuarantine(r.Context(), p, repo, q)
}

// actorOf names the request's principal for an event payload; empty when the
// request is anonymous.
func actorOf(r *http.Request) string {
	if pr := currentPrincipal(r); pr != nil && !pr.IsAnonymous {
		return pr.Username
	}

	return ""
}

func emitQuarantine(ctx context.Context, p webhook.Publisher, repo *models.Repository, q webhook.QuarantineChange) {
	q.Repository, q.Format, q.RepoType = repo.Name, repo.Format, repo.RepoType
	webhook.Emit(ctx, p, repo.ID, webhook.EventQuarantineChanged, webhook.QuarantineChangedPayload(q))
}

// reviewQuarantine is the quarantine.changed payload of an administrator's
// decision on a scan result; it names the artifact the way the audit trail does.
func reviewQuarantine(quarantined bool, kind webhook.ScanKind, artifactID, pkg, version string) webhook.QuarantineChange {
	return webhook.QuarantineChange{
		Quarantined: quarantined, Kind: kind, ArtifactID: artifactID, Package: pkg, Version: version,
		Reason: "review of a " + string(kind) + " scan",
	}
}

// announceTimeout bounds announcing one scan, however many tags its image has:
// a full audit buffer makes every event wait.
const announceTimeout = 10 * time.Second

// announceScan announces a stored vulnerability scan that reached a final
// status: scan.completed, and vulnerability.found when it has findings. The
// audit events left once announceTimeout (or ctx) is over are dropped, but never
// the first, so the findings are always mentioned.
func (h *VulnHandler) announceScan(ctx context.Context, res *models.VulnScanResult) {
	ctx, cancel := context.WithTimeout(ctx, announceTimeout)
	defer cancel()

	auditLog := audit.Default()
	if h.publisher == nil && (auditLog == nil || res.VulnCount == 0) {
		return
	}

	repo, err := h.db.GetRepositoryByID(ctx, res.RepositoryID)
	if err != nil || repo == nil {
		h.log.Errorw("vuln scan: reading the repository for the scan events", "repository_id", res.RepositoryID, "error", err)
		return
	}

	if h.publisher != nil {
		s := webhook.ScanCompleted{
			Repository: repo.Name, Format: repo.Format, RepoType: repo.RepoType,
			ScanID: res.ID, Kind: webhook.ScanKindVulnerability, Status: res.ScanStatus,
			ArtifactID: res.ArtifactID, Package: res.PackageName, Version: res.PackageVersion,
			Counts: map[string]int{
				"total": res.VulnCount, "critical": res.CriticalCount, "high": res.HighCount,
				"medium": res.MediumCount, "low": res.LowCount,
			},
		}

		webhook.Emit(ctx, h.publisher, repo.ID, webhook.EventScanCompleted, webhook.ScanPayload(webhook.EventScanCompleted, s))

		if vulnFindingStatus(res.ScanStatus) && res.VulnCount > 0 {
			webhook.Emit(ctx, h.publisher, repo.ID, webhook.EventVulnerabilityFound,
				webhook.ScanPayload(webhook.EventVulnerabilityFound, s))
		}
	}

	if auditLog == nil || !vulnFindingStatus(res.ScanStatus) || res.VulnCount == 0 {
		return
	}

	events := h.scanFindingEvents(ctx, repo, res)

	for i, event := range events {
		if i > 0 && ctx.Err() != nil {
			h.log.Warnw("vuln scan: out of time recording the findings; activity events dropped",
				"repository_id", repo.ID, "artifact_id", res.ArtifactID, "dropped", len(events)-i)

			return
		}

		auditLog.Log(ctx, event)
	}
}

// scanFindingEvents returns the audit events of a scan with findings: one per live tag of a scanned image, else one
// for the artifact. An image without a live tag, or whose tags cannot be read, is recorded under its digest, so its
// findings never go unmentioned. A tag's event names the digest too: the tag may move to another image later. The
// message ends with it, and the web activity view reads it there (scannedDigest) to link the tag with that digest.
func (h *VulnHandler) scanFindingEvents(ctx context.Context, repo *models.Repository, res *models.VulnScanResult) []audit.AuditEvent {
	details := scanFindingDetails(res)
	event := func(resourceType, resourceID, pkg, version, subject string) audit.AuditEvent {
		return audit.AuditEvent{
			Action: audit.ActionScanVulnDetected, ActorType: "system", Actor: "vulnerability-scanner",
			RepositoryID: &repo.ID, ResourceType: &resourceType, ResourceID: &resourceID,
			Details: details, Package: pkg, Version: version, Subject: subject,
		}
	}

	if !strings.EqualFold(res.Ecosystem, vuln.ImageEcosystem) {
		return []audit.AuditEvent{
			event("artifact", res.ArtifactID, res.PackageName, res.PackageVersion, spaced(res.PackageName, res.PackageVersion)),
		}
	}

	tags, err := h.db.ListDockerTagsByDigest(ctx, repo.ID, res.ArtifactID)
	if err != nil {
		h.log.Errorw("vuln scan: reading docker tags for activity; recording the digest",
			"repository_id", repo.ID, "digest", res.ArtifactID, "error", err)
	}

	if err != nil || len(tags) == 0 {
		return []audit.AuditEvent{event("docker_manifest", res.ArtifactID, "", "", res.ArtifactID)}
	}

	details += " in " + res.ArtifactID
	events := make([]audit.AuditEvent, 0, len(tags))

	for _, tag := range tags {
		pkg := repo.Name
		if tag.Image != "" {
			pkg += "/" + tag.Image
		}

		events = append(events, event("docker_tag", tag.ID, pkg, tag.Name, spaced(pkg, tag.Name)))
	}

	return events
}

// spaced joins a package name and its version, which may be empty.
func spaced(name, version string) string {
	if version == "" {
		return name
	}

	return name + " " + version
}

// scanFindingDetailsRe matches exactly what scanFindingEvents writes: counts and
// the digest of a tagged image, no advisory. Only such a message is shown to readers (readerMessage).
var scanFindingDetailsRe = regexp.MustCompile(
	`\A\d+ vulnerabilit(?:y|ies) found \(\d+ critical, \d+ high, \d+ medium, \d+ low\)(?: in sha256:[0-9a-f]{64})?\z`)

func scanFindingDetails(res *models.VulnScanResult) string {
	noun := "vulnerabilities"
	if res.VulnCount == 1 {
		noun = "vulnerability"
	}

	return fmt.Sprintf("%d %s found (%d critical, %d high, %d medium, %d low)",
		res.VulnCount, noun, res.CriticalCount, res.HighCount, res.MediumCount, res.LowCount)
}

// priorLicenseScan reads the stored license scan of an artifact before it is
// re-evaluated, so announceLicenseScan can tell a change of quarantine from a
// repeat. It reads nothing (nil, nil) without a publisher.
func priorLicenseScan(
	ctx context.Context,
	db LicenseStore,
	p webhook.Publisher,
	repoID, artifactID string,
) (*models.LicenseScanResult, error) {
	if p == nil {
		return nil, nil //nolint:nilnil // nobody listens: no previous state needed
	}

	return db.GetLicenseScanResult(ctx, repoID, artifactID) //nolint:wrapcheck // callers log and map to 500
}

// announceLicenseScan announces a stored license scan: scan.completed, and
// quarantine.changed when the result's quarantine differs from prior's (a
// blocking policy quarantined the artifact, or an earlier approval no longer
// holds). actor is who asked for the scan (actorOf), empty for the system.
func announceLicenseScan(
	ctx context.Context,
	p webhook.Publisher,
	repo *models.Repository,
	prior, res *models.LicenseScanResult,
	actor string,
) {
	if p == nil {
		return
	}

	emitScanCompleted(ctx, p, repo, webhook.ScanCompleted{
		ScanID: res.ID, Kind: webhook.ScanKindLicense, Status: res.ScanStatus, ArtifactID: res.ArtifactID,
		Counts: map[string]int{"licenses": len(res.Licenses)},
	})

	if wasQuarantined := prior != nil && prior.Quarantined; wasQuarantined != res.Quarantined {
		emitQuarantine(ctx, p, repo, webhook.QuarantineChange{
			Quarantined: res.Quarantined, Kind: webhook.ScanKindLicense, ArtifactID: res.ArtifactID,
			Reason: "blocking license policy", Actor: actor,
		})
	}
}
