// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/apktest"
	"github.com/openartifact/openartifact/internal/database/models"
)

func (f *groupFixture) block(repo *models.Repository) {
	f.t.Helper()

	repo.Blocked = true
	if err := f.pg.UpdateRepository(context.Background(), repo); err != nil {
		f.t.Fatalf("block %s: %v", repo.Name, err)
	}
}

func TestGroupDebBlockedHostedMemberKeepsItsNames(t *testing.T) {
	f := newGroupFixture(t)
	hosted := f.repo("deb-a", "deb", "hosted")
	blocked := f.repo("deb-b", "deb", "hosted")
	up := f.repo("deb-up", "deb", "proxy")
	grp := f.repo("deb-group", "deb", "group", hosted.ID, blocked.ID, up.ID)

	f.debPackage(hosted, "foo", "1.0")
	f.debPackage(blocked, "internal", "1.0")
	f.block(blocked)

	w := NewGroupMetadataWorker(f.pg, f.blobs, upstreamDeb(t, up.ID, "internal 9.9", "qux 1.0"), nil, fixedResolver{}, testLogger(t))
	t.Cleanup(w.Stop)

	if err := w.Generate(context.Background(), grp.ID, "bookworm", nil); err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, r := range debListing(t, f.metadata(grp.ID)) {
		got = append(got, r.name)
	}

	slices.Sort(got)

	if !slices.Equal(got, []string{"foo", "qux"}) {
		t.Errorf("listing = %v, want foo and qux, internal from no member", got)
	}
}

func TestGroupRPMBlockedHostedMemberKeepsItsNames(t *testing.T) {
	f := newGroupFixture(t)
	blocked := f.repo("rpm-a", "rpm", "hosted")
	up := f.repo("rpm-up", "rpm", "proxy")
	grp := f.repo("rpm-group", "rpm", "group", blocked.ID, up.ID)
	f.block(blocked)

	loader := fakeRPMLoader{blocked.ID: {rpmPackage("internal", "1.0", "aaaa")}}
	opener := upstreamRPM(t, up.ID, rpmPackage("internal", "9.9", "bbbb"), rpmPackage("qux", "1.0", "cccc"))

	w := NewGroupMetadataWorker(f.pg, f.blobs, opener, loader, fixedResolver{}, testLogger(t))
	t.Cleanup(w.Stop)

	if err := w.Generate(context.Background(), grp.ID, "", nil); err != nil {
		t.Fatal(err)
	}

	rows := rpmListing(t, f.metadata(grp.ID))
	if len(rows) != 1 || rows[0].Name != "qux" {
		t.Errorf("listing = %+v, want only the proxy's qux", rows)
	}
}

func TestGroupPacmanBlockedHostedMemberKeepsItsNames(t *testing.T) {
	f := newGroupFixture(t)
	hosted := f.repo("arch-a", "pacman", "hosted")
	blocked := f.repo("arch-b", "pacman", "hosted")
	up := f.repo("extra", "pacman", "proxy")
	grp := f.repo("arch-group", "pacman", "group", hosted.ID, blocked.ID, up.ID)

	f.pacmanPackage(hosted, "mine", "1-1")
	f.pacmanPackage(blocked, "tool", "1-1")
	f.block(blocked)

	opener := upstreamPacman(t, up.ID, "extra", upstreamEntry("tool", "9-1", "SIG"), upstreamEntry("vim", "9.0-1", "SIG"))

	w := NewGroupMetadataWorker(f.pg, f.blobs, opener, nil, fixedResolver{}, testLogger(t))
	t.Cleanup(w.Stop)

	if err := w.Generate(context.Background(), grp.ID, "x86_64", nil); err != nil {
		t.Fatal(err)
	}

	got := readGroupDB(t, f.metadata(grp.ID))
	if _, listed := got["tool"]; listed || len(got) != 2 {
		t.Errorf("database = %+v, want mine and vim, tool from no member", got)
	}
}

// Through the group handler, which has to name the blocked member to the
// generation.
func TestApkGroupBlockedHostedMemberKeepsItsNames(t *testing.T) {
	s, m := newApkGroupStack(t, 2, 1)
	open, blocked, remote := m[0], m[1], m[2]

	s.upload(open, apkMainDir, apktest.Options{Name: "foo"})
	s.upload(blocked, apkMainDir, apktest.Options{Name: "internal"})
	s.proxyIndex(remote, apkMainDir,
		apkEntry("internal", "9.0-r0", "x86_64", apkSum("internal9")),
		apkEntry("baz", "3.0-r0", "x86_64", apkSum("baz3")),
	)
	s.block(blocked)

	s.generate(apkMainDir, []string{open.ID, blocked.ID, remote.ID})

	if got := strings.Join(names(s.index(apkMainDir)), ","); got != "baz-3.0-r0,foo-1.0-r0" {
		t.Errorf("index = %s, want foo and baz, internal from no member", got)
	}
}
