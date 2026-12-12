// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package remote

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/rclone/rclone/fs"
	rcconfig "github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/obscure"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/operations"

	"github.com/November-Zulu/uploady/internal/safefs"
)

// The tests in this file talk to a real SMB server. They run only when
// UPLOADY_SMB_TEST_ENV names a file with the lines
//
//	SMBTEST_USER=user
//	SMBTEST_PASSWORD=password
//	SMBTEST_SHARE=//server/share
//
// Nothing from that file is ever printed.

type smbTarget struct{ host, user, pass, share string }

func loadSMBTarget(t *testing.T) smbTarget {
	t.Helper()
	path := os.Getenv("UPLOADY_SMB_TEST_ENV")
	if path == "" {
		t.Skip("UPLOADY_SMB_TEST_ENV is not set; skipping tests against a real SMB server")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	values := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(strings.TrimPrefix(key, "export "))] = strings.Trim(strings.TrimSpace(value), `"'`)
	}
	target := smbTarget{
		host:  values["SMBTEST_HOST"],
		user:  values["SMBTEST_USER"],
		pass:  values["SMBTEST_PASSWORD"],
		share: values["SMBTEST_SHARE"],
	}
	// The share may be given as a location: //host/share, smb://host/share
	// or \\host\share.
	share := strings.ReplaceAll(target.share, `\`, "/")
	share = strings.TrimPrefix(share, "smb:")
	if strings.HasPrefix(share, "//") {
		host, rest, _ := strings.Cut(strings.TrimPrefix(share, "//"), "/")
		if target.host == "" {
			target.host = host
		}
		target.share = strings.Trim(rest, "/")
	}
	if target.host == "" || target.user == "" || target.share == "" {
		t.Fatal("the SMB test file needs SMBTEST_USER and SMBTEST_SHARE (as //host/share, or with SMBTEST_HOST)")
	}
	return target
}

// defineSMBRemote defines an rclone remote from environment variables, the
// way a user could, and returns its name.
func defineSMBRemote(t *testing.T, target smbTarget) string {
	t.Helper()
	t.Setenv("RCLONE_CONFIG_UPLOADYSMBTEST_TYPE", "smb")
	t.Setenv("RCLONE_CONFIG_UPLOADYSMBTEST_HOST", target.host)
	t.Setenv("RCLONE_CONFIG_UPLOADYSMBTEST_USER", target.user)
	t.Setenv("RCLONE_CONFIG_UPLOADYSMBTEST_PASS", obscure.MustObscure(target.pass))
	return "uploadysmbtest"
}

// purgeTestFolders removes what earlier test runs left in the share: the
// folders named "uploady-test-..." that the suites create. The Go tests
// remove theirs when they finish; this also covers runs that were killed
// and the tests of the Mac app, which cannot delete on the server.
func purgeTestFolders(t *testing.T, ctx context.Context, remoteName, share string) {
	t.Helper()
	f, err := fs.NewFs(ctx, remoteName+":"+share)
	if err != nil {
		t.Logf("housekeeping skipped: %v", err)
		return
	}
	entries, err := f.List(ctx, "")
	if err != nil {
		t.Logf("housekeeping skipped: %v", err)
		return
	}
	for _, entry := range entries {
		name := entry.Remote()
		if _, isDir := entry.(fs.Directory); !isDir || !strings.HasPrefix(name, "uploady-test-") {
			continue
		}
		sub, err := fs.NewFs(ctx, remoteName+":"+share+"/"+name)
		if err != nil {
			continue
		}
		// operations.Purge also works for backends without a purge of
		// their own, by deleting the files and then the directories.
		if err := operations.Purge(ctx, sub, ""); err != nil {
			t.Logf("could not remove %s: %v", name, err)
		} else {
			t.Logf("removed leftover test folder %s", name)
		}
	}
}

func TestSMBUploadVerifyBrowse(t *testing.T) {
	target := loadSMBTarget(t)
	if err := Init(Options{ConfigFile: os.DevNull}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	name := defineSMBRemote(t, target)
	purgeTestFolders(t, ctx, name, target.share)

	// The root of the connection lists the shares of the server.
	rootFs, err := fs.NewFs(ctx, name+":")
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	entries, err := rootFs.List(ctx, "")
	if err != nil {
		t.Fatalf("listing shares: %v", err)
	}
	foundShare := false
	for _, entry := range entries {
		if _, isDir := entry.(fs.Directory); isDir && entry.Remote() == target.share {
			foundShare = true
		}
	}
	if !foundShare {
		t.Errorf("the share was not listed among %d entries at the root", len(entries))
	}

	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	dir := "uploady-test-" + hex.EncodeToString(nonce[:])
	dest, err := Open(ctx, name+":"+target.share+"/"+dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Remove everything this test created.
		if f, err := fs.NewFs(context.Background(), name+":"+target.share+"/"+dir); err == nil {
			_ = operations.Purge(context.Background(), f, "")
		}
	})
	t.Logf("destination hash types: %v (local=%v)", dest.HashTypes(), dest.IsLocal())
	if dest.HashTypes().Count() != 0 {
		t.Logf("note: this SMB backend reports checksums; verification would not need to read back")
	}
	if err := dest.Probe(ctx); err != nil {
		t.Fatalf("probe: %v", err)
	}

	src := t.TempDir()
	root, err := safefs.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	data := writeFile(t, src+"/sub/photo.raw", 3<<20+11)
	fp := fingerprint(t, root, "sub/photo.raw")
	hashes, err := HashFile(ctx, root, "sub/photo.raw", fp, dest.HashTypes())
	if err != nil {
		t.Fatal(err)
	}
	want := Expected{Size: fp.Size, Hashes: hashes}

	if _, err := dest.Stat(ctx, "sub/photo.raw"); err != ErrNotFound {
		t.Fatalf("Stat before upload = %v, want ErrNotFound", err)
	}
	if err := dest.Upload(ctx, "sub/photo.raw", NewSource(root, "sub/photo.raw", fp, hashes)); err != nil {
		t.Fatalf("upload: %v", err)
	}
	method, err := dest.Verify(ctx, "sub/photo.raw", want, ModeStrict)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	t.Logf("verified by %s", method)

	// The modes that do not read the whole object back. Both rely on the
	// server storing the modification time of the upload exactly enough.
	full, err := HashSource(ctx, root, "sub/photo.raw", fp, dest.HashTypes())
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{ModeSample, ModeSize} {
		method, err := dest.Verify(ctx, "sub/photo.raw", full, mode)
		if err != nil {
			t.Errorf("verify in mode %s: %v", mode, err)
		}
		t.Logf("mode %s verified by %s", mode, method)
	}
	// A large file is spot checked without reading all of it.
	writeFile(t, src+"/big.bin", 12<<20)
	bigFP := fingerprint(t, root, "big.bin")
	big, err := HashSource(ctx, root, "big.bin", bigFP, dest.HashTypes())
	if err != nil {
		t.Fatal(err)
	}
	if err := dest.Upload(ctx, "big.bin", NewSource(root, "big.bin", bigFP, big.Hashes)); err != nil {
		t.Fatalf("upload: %v", err)
	}
	if method, err := dest.Verify(ctx, "big.bin", big, ModeSample); err != nil || method != "sample" {
		t.Errorf("spot check of a large file = %q, %v", method, err)
	}
	wrong := big
	wrong.Samples = append([]Sample(nil), big.Samples...)
	wrong.Samples[len(wrong.Samples)/2].SHA256 = strings.Repeat("0", 64)
	if _, err := dest.Verify(ctx, "big.bin", wrong, ModeSample); !errors.Is(err, ErrMismatch) {
		t.Errorf("spot check with a wrong sample digest = %v, want ErrMismatch", err)
	}

	// A different object of the same size is told apart.
	obj, err := dest.Stat(ctx, "sub/photo.raw")
	if err != nil {
		t.Fatal(err)
	}
	other := make(map[hash.Type]string, len(hashes))
	for k, v := range hashes {
		other[k] = v
	}
	other[hash.SHA256] = strings.Repeat("0", 64)
	same, _, err := dest.Compare(ctx, obj, Expected{Size: fp.Size, Hashes: other}, ModeStrict)
	if err != nil || same {
		t.Errorf("Compare with a different checksum = %v, %v; want false", same, err)
	}

	// What arrived is what was sent.
	in, err := obj.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	_, err = got.ReadFrom(in)
	in.Close()
	if err != nil || !bytes.Equal(got.Bytes(), data) {
		t.Errorf("content read back differs (%v)", err)
	}
}

// Saved connections: create, list, test, browse, create a folder, update,
// delete. The password never comes back out.
func TestSMBConnections(t *testing.T) {
	target := loadSMBTarget(t)
	if err := Init(Options{ConfigFile: os.DevNull}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const name = "uploady-conn-test"
	_ = DeleteConnection(name)
	t.Cleanup(func() { _ = DeleteConnection(name) })

	// Testing settings before they are saved.
	shares, err := TrySMB(ctx, SMBParams{Host: target.host, User: target.user, Password: target.pass})
	if err != nil {
		t.Fatalf("TrySMB: %v", err)
	}
	if !contains(shares, target.share) {
		t.Errorf("the share is not among the %d shares listed", len(shares))
	}
	if _, err := TrySMB(ctx, SMBParams{Host: target.host, User: target.user, Password: target.pass + "-wrong"}); err == nil {
		t.Error("TrySMB with a wrong password succeeded")
	} else if strings.Contains(err.Error(), target.pass) {
		t.Error("the error of a failed sign-in contains the password")
	}

	params := SMBParams{Name: name, Host: target.host, User: target.user, Password: target.pass}
	if err := CreateSMB(ctx, params); err != nil {
		t.Fatalf("CreateSMB: %v", err)
	}
	if err := CreateSMB(ctx, params); !errors.Is(err, ErrConnectionExists) {
		t.Errorf("creating a connection twice = %v, want ErrConnectionExists", err)
	}
	conn, err := GetConnection(name)
	if err != nil || conn.Type != TypeSMB || conn.Host != target.host || conn.User != target.user || !conn.Usable {
		t.Fatalf("GetConnection = %+v, %v", conn, err)
	}
	found := false
	for _, c := range Connections() {
		found = found || c.Name == name
	}
	if !found {
		t.Error("the new connection is not listed")
	}
	// The stored password is obscured, not plain.
	if stored, _ := rcconfig.FileGetValue(name, "pass"); stored == "" || stored == target.pass {
		t.Error("the password is not stored obscured")
	}

	// Browsing: shares at the top, folders below.
	top, err := ListFolders(ctx, name, "")
	if err != nil || !contains(top, target.share) {
		t.Fatalf("ListFolders at the top: %d entries, %v", len(top), err)
	}
	var nonce [6]byte
	_, _ = rand.Read(nonce[:])
	dir := "uploady-test-" + hex.EncodeToString(nonce[:])
	folder := target.share + "/" + dir + "/nested/deeper"
	if err := MakeFolder(ctx, name, folder); err != nil {
		t.Fatalf("MakeFolder: %v", err)
	}
	t.Cleanup(func() {
		if f, err := fs.NewFs(context.Background(), name+":"+target.share+"/"+dir); err == nil {
			_ = operations.Purge(context.Background(), f, "")
		}
	})
	inShare, err := ListFolders(ctx, name, target.share)
	if err != nil || !contains(inShare, dir) {
		t.Errorf("the new folder is not listed in the share (%v)", err)
	}
	nested, err := ListFolders(ctx, name, "/"+target.share+"/"+dir+"/")
	if err != nil || len(nested) != 1 || nested[0] != "nested" {
		t.Errorf("ListFolders of the new folder = %v, %v", nested, err)
	}
	if _, err := ListFolders(ctx, name, target.share+"/"+dir+"/does-not-exist"); err == nil {
		t.Error("listing a missing folder succeeded")
	}
	if err := MakeFolder(ctx, name, "a-new-share"); err == nil {
		t.Error("creating a share must be refused")
	}
	if err := MakeFolder(ctx, name, target.share+"/../escape"); err == nil {
		t.Error("a folder path with .. must be refused")
	}

	// A wrong password in an update makes the connection fail; the right
	// one makes it work again. An empty password keeps the saved one.
	if err := UpdateSMB(ctx, name, SMBParams{Host: target.host, User: target.user, Password: target.pass + "-wrong"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ListFolders(ctx, name, ""); err == nil {
		t.Error("listing with a wrong saved password succeeded")
	}
	if err := UpdateSMB(ctx, name, SMBParams{Host: target.host, User: target.user, Password: target.pass}); err != nil {
		t.Fatal(err)
	}
	if err := UpdateSMB(ctx, name, SMBParams{Host: target.host, User: target.user}); err != nil {
		t.Fatal(err)
	}
	if _, err := ListFolders(ctx, name, target.share); err != nil {
		t.Errorf("listing after restoring the password: %v", err)
	}

	if err := DeleteConnection(name); err != nil {
		t.Fatal(err)
	}
	if _, err := GetConnection(name); !errors.Is(err, ErrNoConnection) {
		t.Errorf("GetConnection after delete = %v", err)
	}
	if _, err := ListFolders(ctx, name, ""); !errors.Is(err, ErrNoConnection) {
		t.Errorf("ListFolders after delete = %v", err)
	}
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestSMBParamsValidation(t *testing.T) {
	if err := Init(Options{ConfigFile: os.DevNull}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, p := range []SMBParams{
		{Name: "", Host: "server"},
		{Name: "-bad", Host: "server"},
		{Name: "has/slash", Host: "server"},
		{Name: "has:colon", Host: "server"},
		{Name: "ok", Host: ""},
		{Name: "ok", Host: "smb://server/share"},
		{Name: "ok", Host: `\\server\share`},
	} {
		if err := CreateSMB(ctx, p); err == nil {
			_ = DeleteConnection(p.Name)
			t.Errorf("CreateSMB(%+v) succeeded", p)
		}
	}
	if err := DeleteConnection("does-not-exist"); !errors.Is(err, ErrNoConnection) {
		t.Errorf("DeleteConnection of a missing connection = %v", err)
	}
	if err := UpdateSMB(ctx, "does-not-exist", SMBParams{Host: "x"}); !errors.Is(err, ErrNoConnection) {
		t.Errorf("UpdateSMB of a missing connection = %v", err)
	}
}
