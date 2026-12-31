// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// recordingOpener serves an upstream and records the paths read through it.
type recordingOpener struct {
	up    fakeUpstream
	mu    sync.Mutex
	paths []string
}

func (o *recordingOpener) Open(ctx context.Context, repo *models.Repository, relPath string) (io.ReadCloser, error) {
	o.mu.Lock()
	o.paths = append(o.paths, relPath)
	o.mu.Unlock()

	return o.up.Open(ctx, repo, relPath)
}

// reset forgets the paths read so far.
func (o *recordingOpener) reset() {
	o.mu.Lock()
	o.paths = nil
	o.mu.Unlock()
}

// read reports whether a path starting with prefix was read since the reset.
func (o *recordingOpener) read(prefix string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()

	for _, p := range o.paths {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}

	return false
}

// upstreamDebDist returns the files of one main/amd64 distribution of an
// upstream; each package is "name version sha256".
func upstreamDebDist(t *testing.T, repoID, dist string, pkgs ...string) fakeUpstream {
	t.Helper()

	var packages strings.Builder

	for _, p := range pkgs {
		f := strings.Fields(p)
		name, version, sum := f[0], f[1], f[2]
		packages.WriteString("Package: " + name + "\nVersion: " + version + "\nArchitecture: amd64\nFilename: pool/main/" +
			name[:1] + "/" + name + "/" + name + "_" + version + "_amd64.deb\nSize: 5\nSHA256: " + sum + "\n\n")
	}

	index := gz(t, packages.String())
	sum := sha256.Sum256(index)
	release := "Origin: up\nCodename: " + dist + "\nArchitectures: amd64\nComponents: main\nSHA256:\n " +
		hex.EncodeToString(sum[:]) + " 100 main/binary-amd64/Packages.gz\n"

	return fakeUpstream{
		repoID + "|dists/" + dist + "/Release":                       []byte(release),
		repoID + "|dists/" + dist + "/main/binary-amd64/Packages.gz": index,
	}
}

func mergeUpstreams(ups ...fakeUpstream) fakeUpstream {
	out := fakeUpstream{}
	for _, u := range ups {
		maps.Copy(out, u)
	}

	return out
}

const (
	shaA    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	fooPath = "pool/main/f/foo/foo_1.0_amd64.deb"
)

// A distribution requested for the first time is generated on its own: the
// published ones are not read again and keep their files, and the result is
// what a full generation of the group produces.
func TestGroupDebAddsARequestedDistributionAlone(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()

	a := f.repo("deb-a", "deb", "proxy")
	b := f.repo("deb-b", "deb", "proxy")
	grp := f.repo("deb-group", "deb", "group", a.ID, b.ID)

	opener := &recordingOpener{up: mergeUpstreams(
		upstreamDebDist(t, a.ID, "bookworm", "foo 1.0 "+shaA),
		// b offers foo with other content for trixie: a owns the file, so the
		// trixie index must leave b's entry out, as a full generation would.
		upstreamDebDist(t, b.ID, "trixie", "foo 1.0 "+shaB, "bar 2.0 "+shaB),
		upstreamDebDist(t, a.ID, "trixie", "baz 3.0 "+shaA),
	)}

	w := NewGroupMetadataWorker(f.pg, f.blobs, opener, nil, fixedResolver{}, testLogger(t))
	t.Cleanup(w.Stop)

	if err := w.Generate(ctx, grp.ID, "bookworm", nil); err != nil {
		t.Fatal(err)
	}

	bookworm := f.metadata(grp.ID)
	before, err := f.pg.GetGroupMetadataState(ctx, grp.ID)
	if err != nil {
		t.Fatal(err)
	}

	// A member change recorded meanwhile must survive the addition.
	if err := f.pg.MarkGroupMetadataStale(ctx, grp.ID); err != nil {
		t.Fatal(err)
	}

	opener.reset()

	if err := w.Generate(ctx, grp.ID, "trixie", nil); err != nil {
		t.Fatal(err)
	}

	if opener.read("dists/bookworm/") {
		t.Error("adding trixie read bookworm again")
	}

	added := f.metadata(grp.ID)
	for path, data := range bookworm {
		if string(added[path]) != string(data) {
			t.Errorf("%s changed when trixie was added", path)
		}
	}

	rows := debListingOf(t, added, "trixie")
	if len(rows) != 2 || rows[0].name != "baz" || rows[1].name != "bar" {
		t.Errorf("trixie listing = %+v, want a's baz then b's bar (b's foo conflicts with a's)", rows)
	}

	if got := f.owner(grp.ID, fooPath); got != a.ID {
		t.Errorf("owner of %s = %s, want a, which bookworm lists it from", fooPath, got)
	}

	st, err := f.pg.GetGroupMetadataState(ctx, grp.ID)
	if err != nil {
		t.Fatal(err)
	}

	if !st.Stale || !equalStrings(st.Dists, []string{"bookworm", "trixie"}) {
		t.Errorf("state = stale %v, dists %v; want still stale, both distributions", st.Stale, st.Dists)
	}

	if st.RefreshAfter == nil || before.RefreshAfter == nil || st.RefreshAfter.After(before.RefreshAfter.Add(time.Second)) {
		t.Errorf("refresh_after = %v, was %v: adding a distribution must not push the refresh back", st.RefreshAfter, before.RefreshAfter)
	}

	// The full regeneration the stale flag asks for publishes the same thing.
	addedOwners := f.owners(grp.ID)

	if err := w.Generate(ctx, grp.ID, "", nil); err != nil {
		t.Fatal(err)
	}

	assertSameMetadata(t, added, f.metadata(grp.ID))

	if g, w := addedOwners, f.owners(grp.ID); !maps.Equal(g, w) {
		t.Errorf("owners after the addition = %v, after a full regeneration %v", g, w)
	}
}

// assertSameMetadata compares the files of two generations, ignoring what two
// generations of the same content may differ in (releaseHeader).
func assertSameMetadata(t *testing.T, got, want map[string][]byte) {
	t.Helper()

	if g, w := keys(got), keys(want); !equalStrings(g, w) {
		t.Fatalf("published %v, a full regeneration %v", g, w)
	}

	for path, data := range want {
		same := string(decompressed(t, path, got[path])) == string(decompressed(t, path, data))
		if strings.HasSuffix(path, "Release") {
			same = releaseHeader(got[path]) == releaseHeader(data)
		}

		if !same {
			t.Errorf("%s differs from a full regeneration", path)
		}
	}
}

// An owner stored before its checksum was can only be matched by member.
func TestGroupDebAddedDistributionAgainstOwnersWithoutChecksum(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()

	a := f.repo("deb-a", "deb", "proxy")
	b := f.repo("deb-b", "deb", "proxy")
	grp := f.repo("deb-group", "deb", "group", a.ID, b.ID)

	w := NewGroupMetadataWorker(f.pg, f.blobs, mergeUpstreams(
		upstreamDebDist(t, a.ID, "bookworm", "foo 1.0 "+shaA),
		upstreamDebDist(t, b.ID, "trixie", "foo 1.0 "+shaA),
		upstreamDebDist(t, a.ID, "noble", "foo 1.0 "+shaA),
	), nil, fixedResolver{}, testLogger(t))
	t.Cleanup(w.Stop)

	if err := w.Generate(ctx, grp.ID, "bookworm", nil); err != nil {
		t.Fatal(err)
	}

	if _, err := f.pg.GetDB().
		ExecContext(ctx, `UPDATE group_package_owners SET sha256 = NULL WHERE group_repo_id = $1`, grp.ID); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		dist string
		want int
	}{
		{"trixie", 0}, // b offers the file a serves: the checksum cannot be compared
		{"noble", 1},  // a offers it again: the same member serves the same file
	} {
		if err := w.Generate(ctx, grp.ID, tc.dist, nil); err != nil {
			t.Fatal(err)
		}

		if rows := debListingOf(t, f.metadata(grp.ID), tc.dist); len(rows) != tc.want {
			t.Errorf("%s listing = %+v, want %d entries", tc.dist, rows, tc.want)
		}
	}

	if got := f.owner(grp.ID, fooPath); got != a.ID {
		t.Errorf("owner of %s = %s, want a", fooPath, got)
	}
}

// A queued regeneration that finds the index up to date does nothing; a stale
// one regenerates.
func TestGroupQueuedRegenerationSkipsAnUpToDateIndex(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()

	hosted := f.repo("deb-a", "deb", "hosted")
	grp := f.repo("deb-group", "deb", "group", hosted.ID)
	f.debPackage(hosted, "foo", "1.0")

	w := NewGroupMetadataWorker(f.pg, f.blobs, fakeUpstream{}, nil, fixedResolver{}, testLogger(t))
	t.Cleanup(w.Stop)

	if err := w.Generate(ctx, grp.ID, "bookworm", nil); err != nil {
		t.Fatal(err)
	}

	generatedAt := func() time.Time {
		st, err := f.pg.GetGroupMetadataState(ctx, grp.ID)
		if err != nil || st.GeneratedAt == nil {
			t.Fatalf("state: %+v, %v", st, err)
		}

		return *st.GeneratedAt
	}

	first := generatedAt()

	if err := w.generate(ctx, grp.ID, "", false, nil); err != nil {
		t.Fatal(err)
	}

	if got := generatedAt(); !got.Equal(first) {
		t.Errorf("an up-to-date index was regenerated (generated_at %v, was %v)", got, first)
	}

	if err := f.pg.MarkGroupMetadataStale(ctx, grp.ID); err != nil {
		t.Fatal(err)
	}

	if err := w.generate(ctx, grp.ID, "", false, nil); err != nil {
		t.Fatal(err)
	}

	if got := generatedAt(); !got.After(first) {
		t.Errorf("a stale index was not regenerated (generated_at %v, was %v)", got, first)
	}
}

// debListingOf lists the packages of dist's main/amd64 index.
func debListingOf(t *testing.T, md map[string][]byte, dist string) []packageRow {
	t.Helper()

	data, ok := md["dists/"+dist+"/main/binary-amd64/Packages.gz"]
	if !ok {
		return nil
	}

	var rows []packageRow

	for block := range strings.SplitSeq(strings.TrimSpace(string(decompressed(t, "Packages.gz", data))), "\n\n") {
		var r packageRow

		for line := range strings.SplitSeq(block, "\n") {
			k, v, _ := strings.Cut(line, ": ")

			switch k {
			case "Package":
				r.name = v
			case "Version":
				r.version = v
			case "Filename":
				r.filename = v
			}
		}

		if r.name != "" {
			rows = append(rows, r)
		}
	}

	return rows
}

// TestGroupDebAddedDistributionGuards: a distribution is added alone only
// while that cannot publish something inconsistent, and an addition does not
// pass for the full regeneration a waiter asked for.
func TestGroupDebAddedDistributionGuards(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()

	a := f.repo("deb-a", "deb", "proxy")
	b := f.repo("deb-b", "deb", "proxy")
	grp := f.repo("deb-group", "deb", "group", a.ID, b.ID)

	opener := &recordingOpener{up: mergeUpstreams(
		upstreamDebDist(t, a.ID, "bookworm", "foo 1.0 "+shaA),
		upstreamDebDist(t, a.ID, "trixie", "baz 3.0 "+shaA),
		upstreamDebDist(t, a.ID, "noble", "baz 3.0 "+shaA),
	)}

	signer, _ := pacmanSigner(t)

	w := NewGroupMetadataWorker(f.pg, f.blobs, opener, nil, fixedResolver{signer}, testLogger(t))
	t.Cleanup(w.Stop)

	if err := w.Generate(ctx, grp.ID, "bookworm", nil); err != nil {
		t.Fatal(err)
	}

	db := f.pg.GetDB()

	// A worker of the previous release moves a path to another member without
	// writing the checksum: the stale checksum is cleared. A writer that knows
	// the column keeps the one it writes.
	if _, err := db.ExecContext(
		ctx,
		`UPDATE group_package_owners SET member_repo_id = $2 WHERE group_repo_id = $1`,
		grp.ID,
		b.ID,
	); err != nil {
		t.Fatal(err)
	}

	if got := f.ownerSHA(grp.ID, fooPath); got != "" {
		t.Errorf("checksum after a member change without one = %q, want cleared", got)
	}

	if _, err := db.ExecContext(ctx, `UPDATE group_package_owners SET member_repo_id = $2, sha256 = $3 WHERE group_repo_id = $1`,
		grp.ID, a.ID, shaA); err != nil {
		t.Fatal(err)
	}

	if got := f.ownerSHA(grp.ID, fooPath); got != shaA {
		t.Errorf("checksum written with the member change = %q, want kept", got)
	}

	// The owner writer moves a path to another member offering the same file
	// (A/X to B/X): the checksum it writes unchanged stays.
	tx, err := f.pg.BeginTx(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if err := syncOwners(ctx, tx, grp.ID, "", map[string]groupOwner{fooPath: {member: b.ID, sha256: shaA}}, nil); err != nil {
		t.Fatal(err)
	}

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	if got := f.ownerSHA(grp.ID, fooPath); got != shaA {
		t.Errorf("checksum after the owner writer moved A/X to B/X = %q, want kept", got)
	}

	// The addition leaves the group stale: a full regeneration that waited for
	// it must not take it for its own.
	before := time.Now()

	if err := f.pg.MarkGroupMetadataStale(ctx, grp.ID); err != nil {
		t.Fatal(err)
	}

	if err := w.Generate(ctx, grp.ID, "trixie", nil); err != nil {
		t.Fatal(err)
	}

	if w.freshSince(ctx, grp, "", "", before) {
		t.Error("a distribution addition passed for a full regeneration")
	}

	// After a signing key change, the published distributions must be signed
	// again: adding one regenerates them all.
	if _, err := db.ExecContext(ctx, `UPDATE repository_metadata SET blob_sha256 = $2 WHERE repository_id = $1 AND path = 'public.key'`,
		grp.ID, shaB); err != nil {
		t.Fatal(err)
	}

	opener.reset()

	if err := w.Generate(ctx, grp.ID, "noble", nil); err != nil {
		t.Fatal(err)
	}

	if !opener.read("dists/bookworm/") {
		t.Error("after a key change, adding noble did not regenerate bookworm")
	}
}

// ownerSHA is the stored checksum of path in the group, "" when NULL.
func (f *groupFixture) ownerSHA(groupID, path string) string {
	f.t.Helper()

	var sum string
	if err := f.pg.GetDB().QueryRowContext(context.Background(),
		`SELECT COALESCE(sha256, '') FROM group_package_owners WHERE group_repo_id = $1 AND path = $2`, groupID, path).
		Scan(&sum); err != nil {
		f.t.Fatal(err)
	}

	return sum
}

type debBookwormDown struct {
	up fakeUpstream
}

func (o debBookwormDown) Open(ctx context.Context, repo *models.Repository, relPath string) (io.ReadCloser, error) {
	if strings.HasPrefix(relPath, "dists/bookworm/") {
		return (downUpstream{}).Open(ctx, repo, relPath)
	}

	return o.up.Open(ctx, repo, relPath)
}

func TestGroupDebUnreadableDistributionKeepsOnlyListedOwners(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()
	a := f.repo("deb-a", "deb", "proxy")
	b := f.repo("deb-b", "deb", "proxy")
	grp := f.repo("deb-group", "deb", "group", a.ID, b.ID)

	const barPath = "pool/main/b/bar/bar_2.0_amd64.deb"
	const bazPath = "pool/main/b/baz/baz_3.0_amd64.deb"

	generate := func(opener MemberOpener, hints ...string) error {
		w := NewGroupMetadataWorker(f.pg, f.blobs, opener, nil, fixedResolver{}, testLogger(t))
		defer w.Stop()

		for _, hint := range hints {
			if err := w.Generate(ctx, grp.ID, hint, nil); err != nil {
				return err
			}
		}

		return nil
	}

	before := mergeUpstreams(
		upstreamDebDist(t, a.ID, "bookworm", "foo 1.0 "+shaA),
		upstreamDebDist(t, b.ID, "trixie", "bar 2.0 "+shaB),
	)
	if err := generate(before, "bookworm", "trixie"); err != nil {
		t.Fatal(err)
	}

	old := f.metadata(grp.ID)
	after := upstreamDebDist(t, b.ID, "trixie", "baz 3.0 "+shaB)

	if err := generate(debBookwormDown{after}, ""); err != nil {
		t.Fatal(err)
	}

	md := f.metadata(grp.ID)
	for p, data := range old {
		if strings.HasPrefix(p, "dists/bookworm/") && string(md[p]) != string(data) {
			t.Errorf("retained index %s changed", p)
		}
	}

	if got := f.owner(grp.ID, fooPath); got != a.ID {
		t.Fatalf("retained owner = %s", got)
	}

	if got := f.ownerSHA(grp.ID, fooPath); got != shaA {
		t.Fatalf("retained checksum = %s", got)
	}

	if got := f.owner(grp.ID, bazPath); got != b.ID {
		t.Fatalf("new owner = %s", got)
	}

	if _, ok, err := f.pg.GetGroupPackageOwner(ctx, grp.ID, barPath); err != nil || ok {
		t.Fatalf("removed owner still present: %v %v", ok, err)
	}

	// A current distribution cannot remap a retained pool path to different bytes.
	collision := upstreamDebDist(t, b.ID, "trixie", "foo 1.0 "+shaB)
	if err := generate(debBookwormDown{collision}, ""); err == nil {
		t.Fatal("conflicting generation published")
	}

	assertSameMetadata(t, md, f.metadata(grp.ID))

	if got := f.owner(grp.ID, fooPath); got != a.ID {
		t.Fatalf("conflict changed retained owner to %s", got)
	}

	// Once bookworm is authoritatively absent (not unreadable), the old owner drops.
	if err := generate(after, ""); err != nil {
		t.Fatal(err)
	}

	if _, ok, err := f.pg.GetGroupPackageOwner(ctx, grp.ID, fooPath); err != nil || ok {
		t.Fatalf("obsolete owner = %v %v", ok, err)
	}
}
