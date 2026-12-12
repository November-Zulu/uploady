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
	gohash "hash"
	"io"
	"math/rand/v2"
	"os"
	"sort"
	"sync/atomic"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/fserrors"
	"github.com/rclone/rclone/fs/hash"

	"github.com/November-Zulu/uploady/internal/fsid"
	"github.com/November-Zulu/uploady/internal/safefs"
)

// ErrSourceChanged is returned when the source file is found to differ from
// the version that was selected for transfer.
var ErrSourceChanged = errors.New("source file changed")

// Source is one exact version of a local file, presented to rclone as the
// source object of a copy.
//
// It deliberately does not use rclone's local backend: every open goes
// through the inbox root (so symbolic links cannot redirect the read) and
// is tied to the fingerprint taken when the file was selected, so that
// rclone can only ever read the very file version whose hashes were
// computed. Any divergence aborts the transfer.
type Source struct {
	root    *safefs.Root
	rel     string
	fp      fsid.Fingerprint
	modTime time.Time
	hashes  map[hash.Type]string
	info    *sourceInfo
	changed atomic.Bool
	// OnRead, if set, is called with the number of bytes handed to rclone.
	// It is used for fault injection in tests.
	OnRead func(n int) error
}

// NewSource describes the file rel below root in the version identified by
// fp, whose content hashes are hashes.
func NewSource(root *safefs.Root, rel string, fp fsid.Fingerprint, hashes map[hash.Type]string) *Source {
	set := hash.NewHashSet()
	for ht := range hashes {
		set.Add(ht)
	}
	return &Source{
		root:    root,
		rel:     rel,
		fp:      fp,
		modTime: time.Unix(0, fp.MtimeNS),
		hashes:  hashes,
		info:    &sourceInfo{root: root.Path(), hashes: set, features: &fs.Features{IsLocal: true, CanHaveEmptyDirectories: true}},
	}
}

// Fs implements fs.DirEntry.
func (s *Source) Fs() fs.Info { return s.info }

// String implements fs.DirEntry.
func (s *Source) String() string { return s.rel }

// Remote implements fs.DirEntry.
func (s *Source) Remote() string { return s.rel }

// ModTime implements fs.DirEntry.
func (s *Source) ModTime(context.Context) time.Time { return s.modTime }

// Size implements fs.DirEntry.
func (s *Source) Size() int64 { return s.fp.Size }

// Storable implements fs.ObjectInfo.
func (s *Source) Storable() bool { return true }

// Hash implements fs.ObjectInfo. It only ever returns the hashes that were
// computed from the selected version of the file.
func (s *Source) Hash(_ context.Context, ty hash.Type) (string, error) {
	if sum, ok := s.hashes[ty]; ok {
		return sum, nil
	}
	return "", hash.ErrUnsupported
}

// SetModTime implements fs.Object. The source is read only.
func (s *Source) SetModTime(context.Context, time.Time) error {
	return fs.ErrorCantSetModTime
}

// Update implements fs.Object. The source is read only.
func (s *Source) Update(context.Context, io.Reader, fs.ObjectInfo, ...fs.OpenOption) error {
	return errors.New("uploady source is read only")
}

// Remove implements fs.Object. The source is only ever removed by the
// commit step of the engine, never by rclone.
func (s *Source) Remove(context.Context) error {
	return errors.New("uploady source is read only")
}

// Open implements fs.Object.
func (s *Source) Open(_ context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	var offset, limit int64 = 0, -1
	for _, option := range options {
		switch x := option.(type) {
		case *fs.SeekOption:
			offset = x.Offset
		case *fs.RangeOption:
			offset, limit = x.Decode(s.fp.Size)
		case *fs.HashesOption:
			// Hashes are precomputed.
		default:
			if option.Mandatory() {
				return nil, fmt.Errorf("unsupported mandatory open option: %v", option)
			}
		}
	}
	f, fi, err := s.root.OpenRegular(s.rel)
	if err != nil {
		if err = openError(err); errors.Is(err, ErrSourceChanged) {
			s.changed.Store(true)
		}
		return nil, fserrors.NoLowLevelRetryError(err)
	}
	if got := fsid.FromFileInfo(fi); !got.Equal(s.fp) {
		_ = f.Close()
		s.changed.Store(true)
		return nil, fserrors.NoLowLevelRetryError(fmt.Errorf("%w: expected %v, found %v", ErrSourceChanged, s.fp, got))
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	// Never read beyond the size of the selected version.
	remaining := s.fp.Size - offset
	if limit >= 0 && limit < remaining {
		remaining = limit
	}
	if remaining < 0 {
		remaining = 0
	}
	return &sourceReader{src: s, f: f, remaining: remaining}, nil
}

type sourceReader struct {
	src       *Source
	f         *os.File
	remaining int64
}

// Read implements io.Reader. As rclone's local backend does, it checks on
// every read that the file is still the version being transferred, but
// against the full fingerprint rather than size and modification time only.
func (r *sourceReader) Read(p []byte) (int, error) {
	if err := r.check(); err != nil {
		return 0, err
	}
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.f.Read(p)
	r.remaining -= int64(n)
	if n > 0 && r.src.OnRead != nil {
		if hookErr := r.src.OnRead(n); hookErr != nil {
			return n, hookErr
		}
	}
	if err == io.EOF && r.remaining > 0 {
		// The file is shorter than the selected version.
		r.src.changed.Store(true)
		return n, fserrors.NoLowLevelRetryError(fmt.Errorf("%w: file was truncated during transfer", ErrSourceChanged))
	}
	if err == nil && r.remaining == 0 {
		// Everything was read: confirm once more that nothing changed
		// while the last chunk was being read.
		if err := r.check(); err != nil {
			return n, err
		}
	}
	return n, err
}

func (r *sourceReader) check() error {
	fi, err := r.f.Stat()
	if err != nil {
		return fmt.Errorf("cannot stat source while transferring: %w", err)
	}
	if got := fsid.FromFileInfo(fi); !got.Equal(r.src.fp) {
		r.src.changed.Store(true)
		return fserrors.NoLowLevelRetryError(fmt.Errorf("%w: modified during transfer (expected %v, found %v)", ErrSourceChanged, r.src.fp, got))
	}
	return nil
}

func (r *sourceReader) Close() error { return r.f.Close() }

// sourceInfo is the fs.Info of the pseudo filesystem Source objects live in.
type sourceInfo struct {
	root     string
	hashes   hash.Set
	features *fs.Features
}

func (i *sourceInfo) Name() string             { return "uploady-inbox" }
func (i *sourceInfo) Root() string             { return i.root }
func (i *sourceInfo) String() string           { return "inbox " + i.root }
func (i *sourceInfo) Precision() time.Duration { return time.Nanosecond }
func (i *sourceInfo) Hashes() hash.Set         { return i.hashes }
func (i *sourceInfo) Features() *fs.Features   { return i.features }

// HashFile computes the given hash types, and always SHA-256, of the file
// rel below root, provided that it is and stays the version identified by
// fp while it is read. It returns ErrSourceChanged otherwise.
func HashFile(ctx context.Context, root *safefs.Root, rel string, fp fsid.Fingerprint, types hash.Set) (map[hash.Type]string, error) {
	want, err := HashSource(ctx, root, rel, fp, types)
	if err != nil {
		return nil, err
	}
	return want.Hashes, nil
}

// Sizes of the spot check (verification mode "sample").
const (
	// sampleWholeBelow is the size up to which a file is compared in full.
	sampleWholeBelow = 4 << 20
	// sampleEdge is how much of the start and of the end is compared.
	sampleEdge = 1 << 20
	// sampleBlocks blocks of sampleBlock bytes at random positions are
	// compared in between.
	sampleBlocks = 6
	sampleBlock  = 256 << 10
)

// sampleRanges chooses the byte ranges of a file of the given size that the
// spot check compares: all of a small file; of a larger one its start, its
// end and a few blocks at random positions, different for every attempt.
func sampleRanges(size int64) []Sample {
	if size <= 0 {
		return nil
	}
	if size <= sampleWholeBelow {
		return []Sample{{Offset: 0, Length: size}}
	}
	ranges := []Sample{{Offset: 0, Length: sampleEdge}}
	span := size - 2*sampleEdge - sampleBlock
	for n := 0; n < sampleBlocks && span > 0; n++ {
		ranges = append(ranges, Sample{Offset: sampleEdge + rand.Int64N(span+1), Length: sampleBlock}) //nolint:gosec // not a secret
	}
	ranges = append(ranges, Sample{Offset: size - sampleEdge, Length: sampleEdge})
	sort.Slice(ranges, func(a, b int) bool { return ranges[a].Offset < ranges[b].Offset })
	return ranges
}

// HashSource reads the file rel below root once and returns everything
// verification of its delivery can be based on: its size and modification
// time, the given hash types and always SHA-256 over the whole content, and
// SHA-256 over the sample ranges of the spot check. The file has to be, and
// stay, the version identified by fp while it is read; otherwise
// ErrSourceChanged is returned.
func HashSource(ctx context.Context, root *safefs.Root, rel string, fp fsid.Fingerprint, types hash.Set) (Expected, error) {
	var none Expected
	types.Add(hash.SHA256)
	// Only hash types this build can compute.
	types = types.Overlap(hash.Supported())
	hasher, err := hash.NewMultiHasherTypes(types)
	if err != nil {
		return none, err
	}
	samples := sampleRanges(fp.Size)
	sampleHashers := make([]gohash.Hash, len(samples))
	for n := range samples {
		sampleHashers[n] = sha256.New()
	}

	f, fi, err := root.OpenRegular(rel)
	if err != nil {
		return none, openError(err)
	}
	defer f.Close()
	if got := fsid.FromFileInfo(fi); !got.Equal(fp) {
		return none, fmt.Errorf("%w: expected %v, found %v", ErrSourceChanged, fp, got)
	}
	buf := make([]byte, 1<<20)
	var pos int64
	for {
		if err := ctx.Err(); err != nil {
			return none, err
		}
		n, err := f.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			_, _ = hasher.Write(chunk)
			// Feed the part of this chunk that lies in each sample range.
			for idx, r := range samples {
				from, to := max(r.Offset, pos), min(r.Offset+r.Length, pos+int64(n))
				if from < to {
					sampleHashers[idx].Write(chunk[from-pos : to-pos])
				}
			}
			pos += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return none, err
		}
	}
	fi, err = f.Stat()
	if err != nil {
		return none, err
	}
	if got := fsid.FromFileInfo(fi); !got.Equal(fp) || pos != fp.Size {
		return none, fmt.Errorf("%w: modified while it was being hashed", ErrSourceChanged)
	}
	for n := range samples {
		samples[n].SHA256 = hex.EncodeToString(sampleHashers[n].Sum(nil))
	}
	return Expected{
		Size:    fp.Size,
		ModTime: time.Unix(0, fp.MtimeNS),
		Hashes:  hasher.Sums(),
		Samples: samples,
	}, nil
}

// openError classifies a failure to open the source. The file having
// disappeared or having been replaced by something that is not a plain file
// is a change of the source; anything else, such as a permission or I/O
// error, is reported as it is.
func openError(err error) error {
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, safefs.ErrUnsafePath) || errors.Is(err, safefs.ErrNotRegular) {
		return fmt.Errorf("%w: %v", ErrSourceChanged, err)
	}
	return fmt.Errorf("opening source: %w", err)
}

var (
	_ fs.Object = (*Source)(nil)
	_ fs.Info   = (*sourceInfo)(nil)
)
