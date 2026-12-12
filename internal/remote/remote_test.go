// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"github.com/rclone/rclone/fs/config/configstruct"
	"github.com/rclone/rclone/fs/hash"

	"github.com/November-Zulu/uploady/internal/config"
	"github.com/November-Zulu/uploady/internal/fsid"
	"github.com/November-Zulu/uploady/internal/safefs"
)

func setup(t *testing.T) (root *safefs.Root, src string, dest *Dest, dst string) {
	t.Helper()
	if err := Init(Options{ConfigFile: os.DevNull}); err != nil {
		t.Fatal(err)
	}
	src, dst = t.TempDir(), t.TempDir()
	root, err := safefs.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	dest, err = Open(context.Background(), dst)
	if err != nil {
		t.Fatal(err)
	}
	return root, src, dest, dst
}

func writeFile(t *testing.T, path string, size int) []byte {
	t.Helper()
	data := make([]byte, size)
	_, _ = rand.Read(data)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return data
}

func fingerprint(t *testing.T, root *safefs.Root, rel string) fsid.Fingerprint {
	t.Helper()
	fi, err := root.Lstat(rel)
	if err != nil {
		t.Fatal(err)
	}
	return fsid.FromFileInfo(fi)
}

func TestUploadAndVerify(t *testing.T) {
	ctx := context.Background()
	root, src, dest, dst := setup(t)
	data := writeFile(t, filepath.Join(src, "sub", "file.bin"), 3<<20+17)
	fp := fingerprint(t, root, "sub/file.bin")

	hashes, err := HashFile(ctx, root, "sub/file.bin", fp, dest.HashTypes())
	if err != nil {
		t.Fatal(err)
	}
	if hashes[hash.SHA256] == "" || hashes[hash.MD5] == "" {
		t.Fatalf("missing hashes: %v", hashes)
	}
	if _, err := dest.Stat(ctx, "sub/file.bin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if err := dest.Upload(ctx, "sub/file.bin", NewSource(root, "sub/file.bin", fp, hashes)); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "sub", "file.bin"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("delivered content differs: %v", err)
	}
	want := Expected{Size: fp.Size, Hashes: hashes}
	for _, mode := range []string{ModeStrict, ModeDownload, ModeSize} {
		method, err := dest.Verify(ctx, "sub/file.bin", want, mode)
		if err != nil {
			t.Fatalf("verify %s: %v", mode, err)
		}
		t.Logf("mode %s verified by %s", mode, method)
	}

	// The modification time is preserved.
	fi, err := os.Stat(filepath.Join(dst, "sub", "file.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(time.Unix(0, fp.MtimeNS)) {
		t.Errorf("modification time not preserved: %v vs %v", fi.ModTime(), time.Unix(0, fp.MtimeNS))
	}
}

func TestVerifyDetectsCorruption(t *testing.T) {
	ctx := context.Background()
	root, src, dest, dst := setup(t)
	writeFile(t, filepath.Join(src, "a.bin"), 100000)
	fp := fingerprint(t, root, "a.bin")
	hashes, err := HashFile(ctx, root, "a.bin", fp, dest.HashTypes())
	if err != nil {
		t.Fatal(err)
	}
	if err := dest.Upload(ctx, "a.bin", NewSource(root, "a.bin", fp, hashes)); err != nil {
		t.Fatal(err)
	}
	want := Expected{Size: fp.Size, Hashes: hashes}

	// Flip one byte at the destination, keeping size and modification time.
	path := filepath.Join(dst, "a.bin")
	fi, _ := os.Stat(path)
	data, _ := os.ReadFile(path)
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{ModeStrict, ModeDownload} {
		if _, err := dest.Verify(ctx, "a.bin", want, mode); !errors.Is(err, ErrMismatch) {
			t.Errorf("mode %s: expected ErrMismatch, got %v", mode, err)
		}
	}
	// Size only verification cannot see the corruption; that is why it has
	// to be selected explicitly.
	if _, err := dest.Verify(ctx, "a.bin", want, ModeSize); err != nil {
		t.Errorf("size mode: %v", err)
	}
	// A truncated object is detected in every mode.
	if err := os.WriteFile(path, data[:10], 0o644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{ModeStrict, ModeDownload, ModeSize} {
		if _, err := dest.Verify(ctx, "a.bin", want, mode); !errors.Is(err, ErrMismatch) {
			t.Errorf("truncated, mode %s: expected ErrMismatch, got %v", mode, err)
		}
	}
}

func TestSourceChangedDuringUpload(t *testing.T) {
	ctx := context.Background()
	root, src, dest, dst := setup(t)
	path := filepath.Join(src, "a.bin")
	writeFile(t, path, 4<<20)
	fp := fingerprint(t, root, "a.bin")
	hashes, err := HashFile(ctx, root, "a.bin", fp, dest.HashTypes())
	if err != nil {
		t.Fatal(err)
	}
	source := NewSource(root, "a.bin", fp, hashes)
	modified := false
	source.OnRead = func(int) error {
		if !modified {
			modified = true
			f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = f.Write([]byte("appended while uploading"))
			return err
		}
		return nil
	}
	err = dest.Upload(ctx, "a.bin", source)
	if !errors.Is(err, ErrSourceChanged) {
		t.Fatalf("expected ErrSourceChanged, got %v", err)
	}
	// Nothing must have been left at the destination, not even a partial
	// file.
	entries, _ := os.ReadDir(dst)
	if len(entries) != 0 {
		t.Errorf("destination is not empty after aborted upload: %v", entries)
	}
}

func TestHashFileDetectsChange(t *testing.T) {
	ctx := context.Background()
	root, src, dest, _ := setup(t)
	path := filepath.Join(src, "a.bin")
	writeFile(t, path, 1000)
	fp := fingerprint(t, root, "a.bin")
	writeFile(t, path, 1000) // same size, new content
	if _, err := HashFile(ctx, root, "a.bin", fp, dest.HashTypes()); !errors.Is(err, ErrSourceChanged) {
		// The rewrite may land within the same timestamp tick on coarse
		// filesystems; the inode change time is nanosecond precise on the
		// supported platforms, so this is expected to be detected.
		t.Fatalf("expected ErrSourceChanged, got %v", err)
	}
}

func TestSourceRefusesSymlink(t *testing.T) {
	ctx := context.Background()
	root, src, dest, _ := setup(t)
	secret := filepath.Join(t.TempDir(), "secret")
	writeFile(t, secret, 100)
	if err := os.Symlink(secret, filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(secret)
	if _, err := HashFile(ctx, root, "link", fsid.FromFileInfo(fi), dest.HashTypes()); err == nil {
		t.Fatal("hashing through a symlink must fail")
	}
}

func TestProbeLocalRequiresExistingDirectory(t *testing.T) {
	ctx := context.Background()
	if err := Init(Options{ConfigFile: os.DevNull}); err != nil {
		t.Fatal(err)
	}
	dest, err := Open(ctx, filepath.Join(t.TempDir(), "not-mounted", "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	if err := dest.Probe(ctx); err == nil {
		t.Fatal("probe of a missing local destination must fail")
	}
}

// Every rclone option the configuration allows must exist in this version
// of rclone: configstruct silently ignores unknown names, which would turn
// a setting into a no-op after an rclone upgrade.
func TestAllowedRcloneOptionsExist(t *testing.T) {
	items, err := configstruct.Items(fs.GetConfig(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, item := range items {
		known[item.Name] = true
	}
	for name := range config.AllowedRcloneOptions {
		if !known[name] {
			t.Errorf("rclone has no global option %q", name)
		}
	}
}

// Options that would disable rclone's own checks cannot be smuggled in.
func TestInitKeepsChecksEnabled(t *testing.T) {
	if err := Init(Options{ConfigFile: os.DevNull}); err != nil {
		t.Fatal(err)
	}
	ci := fs.GetConfig(context.Background())
	if ci.IgnoreChecksum || ci.IgnoreSize || ci.DryRun || ci.AskPassword {
		t.Errorf("unsafe rclone configuration: %+v", ci)
	}
}

// Every allowed option can actually be set from the kind of value a TOML
// file provides.
func TestAllowedRcloneOptionsCanBeSet(t *testing.T) {
	samples := map[string]string{
		"low_level_retries":       "5",
		"timeout":                 "2m",
		"contimeout":              "30s",
		"expect_continue_timeout": "2s",
		"multi_thread_streams":    "2",
		"multi_thread_cutoff":     "64M",
		"multi_thread_chunk_size": "16M",
		"buffer_size":             "8M",
		"use_mmap":                "true",
		"user_agent":              "uploady-test",
		"ca_cert":                 "/etc/ssl/a.pem",
		"client_cert":             "/etc/ssl/c.pem",
		"client_key":              "/etc/ssl/c.key",
		"tpslimit":                "10",
		"tpslimit_burst":          "2",
		"password_command":        "pass show rclone",
		"partial_suffix":          ".part",
		"disable_http2":           "true",
		"max_connections":         "8",
	}
	for name := range config.AllowedRcloneOptions {
		value, ok := samples[name]
		if !ok {
			t.Errorf("no sample value for allowed option %q", name)
			continue
		}
		ci := *fs.GetConfig(context.Background()) // a copy; the global configuration stays untouched
		if err := configstruct.Set(configmap.Simple{name: value}, &ci); err != nil {
			t.Errorf("option %q cannot be set to %q: %v", name, value, err)
		}
	}
	ci := *fs.GetConfig(context.Background())
	if err := configstruct.Set(configmap.Simple{"low_level_retries": "7", "timeout": "90s"}, &ci); err != nil {
		t.Fatal(err)
	}
	if ci.LowLevelRetries != 7 || time.Duration(ci.Timeout) != 90*time.Second {
		t.Errorf("options were not applied: retries=%d timeout=%v", ci.LowLevelRetries, ci.Timeout)
	}
}

// Large files are uploaded to capable backends in several concurrent
// streams, each of which opens the source with a byte range. The source
// object has to serve these ranges exactly.
func TestMultiThreadUpload(t *testing.T) {
	root, src, dest, dst := setup(t)
	data := writeFile(t, filepath.Join(src, "big.bin"), 9<<20+123)
	fp := fingerprint(t, root, "big.bin")

	ctx, ci := fs.AddConfig(context.Background())
	ci.MultiThreadStreams = 4
	ci.MultiThreadSet = true
	ci.MultiThreadCutoff = 1 << 20
	ci.MultiThreadChunkSize = 1 << 20

	hashes, err := HashFile(ctx, root, "big.bin", fp, dest.HashTypes())
	if err != nil {
		t.Fatal(err)
	}
	source := NewSource(root, "big.bin", fp, hashes)
	var opens atomic.Int64
	source.OnRead = func(int) error { opens.Add(1); return nil }
	if err := dest.Upload(ctx, "big.bin", source); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "big.bin"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("multi-thread upload delivered wrong content (%v)", err)
	}
	if _, err := dest.Verify(ctx, "big.bin", Expected{Size: fp.Size, Hashes: hashes}, ModeStrict); err != nil {
		t.Fatal(err)
	}
}

// Ranged reads of the source return exactly the requested bytes and never
// more than the selected version of the file holds.
func TestSourceRanges(t *testing.T) {
	root, src, dest, _ := setup(t)
	data := writeFile(t, filepath.Join(src, "r.bin"), 100_000)
	fp := fingerprint(t, root, "r.bin")
	hashes, err := HashFile(context.Background(), root, "r.bin", fp, dest.HashTypes())
	if err != nil {
		t.Fatal(err)
	}
	source := NewSource(root, "r.bin", fp, hashes)
	cases := []struct {
		opt  fs.OpenOption
		want []byte
	}{
		{&fs.RangeOption{Start: 10, End: 19}, data[10:20]},
		{&fs.RangeOption{Start: 99_990, End: -1}, data[99_990:]},
		{&fs.RangeOption{Start: -1, End: 5}, data[99_995:]},
		{&fs.SeekOption{Offset: 50_000}, data[50_000:]},
		{&fs.RangeOption{Start: 99_000, End: 500_000}, data[99_000:]},
	}
	for _, c := range cases {
		in, err := source.Open(context.Background(), c.opt)
		if err != nil {
			t.Fatalf("%v: %v", c.opt, err)
		}
		got, err := io.ReadAll(in)
		in.Close()
		if err != nil || !bytes.Equal(got, c.want) {
			t.Errorf("%v: got %d bytes, want %d (%v)", c.opt, len(got), len(c.want), err)
		}
	}
}

// The spot check ("sample") compares small files in full and, of large
// files, the start, the end and a few random blocks, plus size and
// modification time.
func TestSampleVerification(t *testing.T) {
	ctx := context.Background()
	root, src, dest, dst := setup(t)

	upload := func(name string, size int) (Expected, string) {
		t.Helper()
		writeFile(t, filepath.Join(src, name), size)
		fp := fingerprint(t, root, name)
		want, err := HashSource(ctx, root, name, fp, dest.HashTypes())
		if err != nil {
			t.Fatal(err)
		}
		if err := dest.Upload(ctx, name, NewSource(root, name, fp, want.Hashes)); err != nil {
			t.Fatal(err)
		}
		if method, err := dest.Verify(ctx, name, want, ModeSample); err != nil || method != "sample" {
			t.Fatalf("%s: verify = %q, %v", name, method, err)
		}
		return want, filepath.Join(dst, name)
	}
	// flip changes one byte of the delivered file, keeping size and
	// modification time, and restores it afterwards.
	flip := func(path string, offset int64) (restore func()) {
		t.Helper()
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		write := func() {
			f, err := os.OpenFile(path, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			var b [1]byte
			_, _ = f.ReadAt(b[:], offset)
			b[0] ^= 0xff
			_, _ = f.WriteAt(b[:], offset)
			f.Close()
			if err := os.Chtimes(path, fi.ModTime(), fi.ModTime()); err != nil {
				t.Fatal(err)
			}
		}
		write()
		return write
	}

	// A small file is compared in full: any flipped byte is found.
	small, smallPath := upload("small.bin", 300_000)
	if len(small.Samples) != 1 || small.Samples[0].Length != 300_000 {
		t.Fatalf("a small file should be sampled in full: %+v", small.Samples)
	}
	for _, offset := range []int64{0, 150_000, 299_999} {
		restore := flip(smallPath, offset)
		if _, err := dest.Verify(ctx, "small.bin", small, ModeSample); !errors.Is(err, ErrMismatch) {
			t.Errorf("small file, byte %d flipped: verify = %v, want ErrMismatch", offset, err)
		}
		restore()
	}

	// A large file: start, end and the sampled blocks are covered.
	const size = 24 << 20
	large, largePath := upload("large.bin", size)
	if len(large.Samples) != sampleBlocks+2 {
		t.Fatalf("large file has %d samples, want %d", len(large.Samples), sampleBlocks+2)
	}
	var sampled int64
	for _, s := range large.Samples {
		sampled += s.Length
	}
	if sampled > 4<<20 {
		t.Errorf("the spot check reads back %d bytes of a %d byte file", sampled, size)
	}
	covered := []int64{0, sampleEdge - 1, size - sampleEdge, size - 1}
	for _, s := range large.Samples {
		covered = append(covered, s.Offset+s.Length/2)
	}
	for _, offset := range covered {
		restore := flip(largePath, offset)
		if _, err := dest.Verify(ctx, "large.bin", large, ModeSample); !errors.Is(err, ErrMismatch) {
			t.Errorf("large file, byte %d flipped: verify = %v, want ErrMismatch", offset, err)
		}
		restore()
	}
	if _, err := dest.Verify(ctx, "large.bin", large, ModeSample); err != nil {
		t.Fatalf("restored file does not verify: %v", err)
	}

	// The limit of a spot check, stated as a test: a byte flipped where no
	// sample looks goes unnoticed, while the full comparison finds it.
	inSample := func(offset int64) bool {
		for _, s := range large.Samples {
			if offset >= s.Offset && offset < s.Offset+s.Length {
				return true
			}
		}
		return false
	}
	var blind int64 = -1
	for offset := int64(sampleEdge); offset < size-sampleEdge; offset += 4096 {
		if !inSample(offset) {
			blind = offset
			break
		}
	}
	restore := flip(largePath, blind)
	if _, err := dest.Verify(ctx, "large.bin", large, ModeSample); err != nil {
		t.Errorf("unexpected: the spot check noticed a change outside its samples: %v", err)
	}
	if _, err := dest.Verify(ctx, "large.bin", large, ModeDownload); !errors.Is(err, ErrMismatch) {
		t.Errorf("full comparison = %v, want ErrMismatch", err)
	}
	restore()

	// A zero-filled or truncated object, and one with another timestamp,
	// are found by the spot check.
	zeros := make([]byte, size)
	fi, _ := os.Stat(largePath)
	if err := os.WriteFile(largePath, zeros, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(largePath, fi.ModTime(), fi.ModTime())
	if _, err := dest.Verify(ctx, "large.bin", large, ModeSample); !errors.Is(err, ErrMismatch) {
		t.Errorf("zero-filled object: verify = %v, want ErrMismatch", err)
	}
	restoreSmall := flip(smallPath, 0)
	restoreSmall() // content intact again
	later := time.Now().Add(time.Hour)
	_ = os.Chtimes(smallPath, later, later)
	for _, mode := range []string{ModeSample, ModeSize} {
		if _, err := dest.Verify(ctx, "small.bin", small, mode); !errors.Is(err, ErrMismatch) {
			t.Errorf("mode %s, different modification time: verify = %v, want ErrMismatch", mode, err)
		}
	}
}

// The sample digests computed while hashing equal digests computed directly
// from the ranges.
func TestHashSourceSamples(t *testing.T) {
	root, src, dest, _ := setup(t)
	for _, size := range []int{0, 1, sampleWholeBelow, sampleWholeBelow + 1, 9<<20 + 77} {
		data := writeFile(t, filepath.Join(src, "f.bin"), size)
		fp := fingerprint(t, root, "f.bin")
		want, err := HashSource(context.Background(), root, "f.bin", fp, dest.HashTypes())
		if err != nil {
			t.Fatal(err)
		}
		if size == 0 && len(want.Samples) != 0 {
			t.Errorf("an empty file has samples: %+v", want.Samples)
		}
		for _, s := range want.Samples {
			if s.Offset < 0 || s.Offset+s.Length > int64(size) {
				t.Fatalf("size %d: sample out of range: %+v", size, s)
			}
			sum := sha256.Sum256(data[s.Offset : s.Offset+s.Length])
			if hex.EncodeToString(sum[:]) != s.SHA256 {
				t.Errorf("size %d: wrong digest for sample at %d", size, s.Offset)
			}
		}
		whole := sha256.Sum256(data)
		if want.Hashes[hash.SHA256] != hex.EncodeToString(whole[:]) || want.Size != int64(size) {
			t.Errorf("size %d: wrong whole-file hash or size", size)
		}
	}
}
