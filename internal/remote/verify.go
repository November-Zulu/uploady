// Copyright (C) 2026 the uploady authors.
//
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this file,
// You can obtain one at https://mozilla.org/MPL/2.0/.

package remote

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/accounting"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/operations"
)

// Verification modes, mirroring the configuration values.
const (
	ModeStrict   = "strict"
	ModeDownload = "download"
	ModeSample   = "sample"
	ModeSize     = "size"
)

// verifyStatsGroup keeps verification downloads out of the upload
// statistics while still subjecting them to the bandwidth limiter.
const verifyStatsGroup = "uploady-verify"

// Expected describes the content an object at the destination must have.
type Expected struct {
	Size int64
	// ModTime is the modification time of the source, which rclone stamps
	// on what it uploads. The zero value means it is not to be compared.
	ModTime time.Time
	// Hashes holds the content hashes of the source, keyed by type and in
	// rclone's textual encoding. It always includes SHA-256.
	Hashes map[hash.Type]string
	// Samples holds the byte ranges compared by the spot check, with the
	// SHA-256 the source has over each.
	Samples []Sample
}

// Sample is a byte range of a file and the SHA-256 of the source over it.
type Sample struct {
	Offset int64
	Length int64
	SHA256 string
}

// ErrMismatch is returned by Verify when the delivered object does not have
// the expected content.
var ErrMismatch = errors.New("delivered object does not match the source")

// Compare establishes whether obj has exactly the expected content.
//
// rclone's own post-transfer check treats a checksum that either side cannot
// provide as a match. Compare does not: in strict mode a checksum reported by
// the destination must match, and if the destination reports none, the
// object is downloaded and its SHA-256 compared. method describes how the
// result was obtained.
func (d *Dest) Compare(ctx context.Context, obj fs.Object, want Expected, mode string) (same bool, method string, err error) {
	size := obj.Size()
	if size >= 0 && size != want.Size {
		return false, "size", nil
	}
	if (mode == ModeSize || mode == ModeSample) && size < 0 {
		// The destination does not know the size of the object, so the
		// weaker modes have nothing to stand on: fall back to the checksum.
		mode = ModeStrict
	}
	switch mode {
	case ModeSize:
		// No content is compared at all. Size and modification time
		// establish that an object of the right length, written by this
		// kind of upload, is there - not that its bytes are right.
		if !d.modTimeMatches(ctx, obj, want) {
			return false, "size+time", nil
		}
		return true, "size+time", nil
	case ModeSample:
		// A spot check: size, modification time, and the content of the
		// sampled ranges. It catches a missing, truncated, empty, shifted
		// or garbled object; it cannot catch a difference confined to the
		// parts of a large file that were not sampled.
		if !d.modTimeMatches(ctx, obj, want) {
			return false, "sample", nil
		}
		for _, sample := range want.Samples {
			got, err := d.rangeSHA256(ctx, obj, sample.Offset, sample.Length)
			if err != nil {
				return false, "", fmt.Errorf("reading back a sample of the object: %w", err)
			}
			if got != sample.SHA256 {
				return false, "sample", nil
			}
		}
		return true, "sample", nil
	case ModeStrict:
		for _, ht := range d.f.Hashes().Array() {
			wantSum := want.Hashes[ht]
			if wantSum == "" {
				continue
			}
			got, err := obj.Hash(ctx, ht)
			if errors.Is(err, hash.ErrUnsupported) || (err == nil && got == "") {
				// Not available for this object, for example a
				// multipart upload without a stored checksum.
				continue
			}
			if err != nil {
				return false, "", fmt.Errorf("reading %v checksum from destination: %w", ht, err)
			}
			return got == wantSum, "hash:" + ht.String(), nil
		}
		// No checksum in common: fall through to comparing the content.
	case ModeDownload:
	default:
		return false, "", fmt.Errorf("unknown verification mode %q", mode)
	}
	wantSum := want.Hashes[hash.SHA256]
	if wantSum == "" {
		return false, "", errors.New("internal error: no SHA-256 of the source available")
	}
	got, n, err := d.downloadSHA256(ctx, obj)
	if err != nil {
		return false, "", fmt.Errorf("downloading object for verification: %w", err)
	}
	return n == want.Size && got == wantSum, "download", nil
}

// Verify looks up name afresh at the destination and requires it to have
// exactly the expected content. It returns ErrMismatch if it has not.
func (d *Dest) Verify(ctx context.Context, name string, want Expected, mode string) (method string, err error) {
	obj, err := d.Stat(ctx, name)
	if err != nil {
		return "", fmt.Errorf("looking up delivered object: %w", err)
	}
	same, method, err := d.Compare(ctx, obj, want, mode)
	if err != nil {
		return method, err
	}
	if !same {
		return method, fmt.Errorf("%w (checked by %s)", ErrMismatch, method)
	}
	return method, nil
}

// modTimeMatches reports whether obj carries the modification time of the
// source, within what the destination can store. A destination that does
// not store modification times, or an expectation without one, matches.
func (d *Dest) modTimeMatches(ctx context.Context, obj fs.Object, want Expected) bool {
	precision := d.f.Precision()
	if want.ModTime.IsZero() || precision == fs.ModTimeNotSupported {
		return true
	}
	delta := obj.ModTime(ctx).Sub(want.ModTime)
	if delta < 0 {
		delta = -delta
	}
	return delta <= precision
}

// rangeSHA256 reads length bytes at offset from obj and returns their
// SHA-256.
func (d *Dest) rangeSHA256(ctx context.Context, obj fs.Object, offset, length int64) (sum string, err error) {
	ctx = accounting.WithStatsGroup(ctx, verifyStatsGroup)
	in, err := obj.Open(ctx, &fs.RangeOption{Start: offset, End: offset + length - 1})
	if err != nil {
		return "", err
	}
	defer func() {
		if cerr := in.Close(); err == nil && cerr != nil {
			err = cerr
		}
	}()
	h := sha256.New()
	n, err := io.CopyN(h, in, length)
	if err != nil {
		return "", fmt.Errorf("read %d of %d bytes at offset %d: %w", n, length, offset, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (d *Dest) downloadSHA256(ctx context.Context, obj fs.Object) (sum string, n int64, err error) {
	ctx = accounting.WithStatsGroup(ctx, verifyStatsGroup)
	// operations.Open reopens the object on transient errors.
	in, err := operations.Open(ctx, obj)
	if err != nil {
		return "", 0, err
	}
	tr := accounting.Stats(ctx).NewTransfer(obj, nil)
	defer func() { tr.Done(ctx, err) }()
	acc := tr.Account(ctx, in).WithBuffer()
	defer func() {
		if cerr := acc.Close(); err == nil && cerr != nil {
			err = cerr
		}
	}()
	h := sha256.New()
	n, err = io.Copy(h, acc)
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
