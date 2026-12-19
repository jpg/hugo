// Copyright 2026 The Hugo Authors. All rights reserved.
// Use of this source code is governed by the Apache 2.0 license
// that can be found in the LICENSE file.

//go:build withdeploy

package deploy

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"io"
	"runtime"
	"runtime/debug"

	"github.com/gohugoio/hugo/cache/filecache"
	"github.com/gohugoio/hugo/common/hashing"
	"github.com/gohugoio/hugo/deploy/deployconfig"
	"gocloud.dev/blob"
)

// One snapshot per target. No paths, credentials or file contents are stored.
// A record describes an encoding, never the state of the bucket.
type compressionRecord struct {
	Source [sha256.Size]byte
	MD5    [md5.Size]byte
	Size   int64
}

type compressionCache struct {
	remote  map[string]*blob.ListObject
	records map[[sha256.Size]byte]compressionRecord
}

func (d *Deployer) loadCompressionCache(matchers []*deployconfig.Matcher, remote map[string]*blob.ListObject) *compressionCache {
	d.summary.CompressionHits = 0
	if d.store == nil {
		return nil
	}
	for _, m := range matchers {
		if !m.Gzip && m.Brotli == nil {
			continue
		}
		if d.cfg.Force {
			return &compressionCache{}
		}
		records, err := readCompressionCache(d.store, d.compressionCacheID())
		if err != nil {
			d.logger.Warnf("Ignoring compression cache: %s\n", err)
		}
		return &compressionCache{remote: remote, records: records}
	}
	return nil
}

func (d *Deployer) compressionCacheID() string {
	name := ""
	if d.target != nil {
		name = d.target.Name
	}
	return "deploy-" + hashing.HashStringHex(name) + ".bin"
}

// Include the format and encoder versions in the checksum. A partial or stale
// snapshot is a cache miss, including when two deploys write concurrently.
func compressionChecksum(data []byte) [sha256.Size]byte {
	h := sha256.New()
	io.WriteString(h, "deploy-v2/gzip/"+runtime.Version())
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == "github.com/andybalholm/brotli" {
				if dep.Replace != nil {
					dep = dep.Replace
				}
				io.WriteString(h, dep.Path+"@"+dep.Version+":"+dep.Sum)
				break
			}
		}
	}
	h.Write(data)
	return [sha256.Size]byte(h.Sum(nil))
}

func readCompressionCache(store *filecache.Cache, id string) (map[[sha256.Size]byte]compressionRecord, error) {
	data, err := store.GetBytes(id)
	if err != nil || len(data) == 0 {
		return nil, err
	}
	n := len(data) - sha256.Size
	size := binary.Size(compressionRecord{})
	if n < 0 || n%size != 0 || compressionChecksum(data[:n]) != [sha256.Size]byte(data[n:]) {
		return nil, errors.New("invalid or outdated compression cache")
	}
	records := make(map[[sha256.Size]byte]compressionRecord, n/size)
	for data = data[:n]; len(data) > 0; data = data[size:] {
		var r compressionRecord
		if _, err := binary.Decode(data, binary.LittleEndian, &r); err != nil {
			return nil, err
		}
		records[r.Source] = r
	}
	return records, nil
}

func (d *Deployer) saveCompressionCache(cache *compressionCache, files map[string]*localFile) error {
	records := make(map[[sha256.Size]byte]*compressionRecord, len(files))
	changed := false
	for _, lf := range files {
		r := lf.record
		if r == nil {
			continue
		}
		if lf.cacheHit {
			d.summary.CompressionHits++
		} else {
			changed = true
		}
		records[r.Source] = r
	}
	d.logger.Infof("Skipped compression for %d files.\n", d.summary.CompressionHits)
	if len(records) == 0 || (!changed && len(records) == len(cache.records)) {
		return nil
	}
	data := make([]byte, 0, len(records)*binary.Size(compressionRecord{})+sha256.Size)
	for _, r := range records {
		var err error
		data, err = binary.Append(data, binary.LittleEndian, r)
		if err != nil {
			return err
		}
	}
	sum := compressionChecksum(data)
	return d.store.SetBytes(d.compressionCacheID(), append(data, sum[:]...))
}

func sourceHash(m *deployconfig.Matcher) hash.Hash {
	h := sha256.New()
	if m.Brotli != nil {
		h.Write([]byte{'b', byte(*m.Brotli)})
	} else {
		h.Write([]byte{'g', 0})
	}
	return h
}

// Only skip encoding if the ordinary diff would skip uploading these exact
// bytes. In particular, a missing remote checksum is never a hit.
func (c *compressionCache) lookup(lf *localFile, f io.ReadSeeker) (bool, error) {
	remote := c.remote[lf.SlashPath]
	if len(c.records) == 0 || lf.Force() || remote == nil || len(remote.MD5) == 0 {
		return false, nil
	}
	h := sourceHash(lf.matcher)
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	r, ok := c.records[[sha256.Size]byte(h.Sum(nil))]
	if ok && remote.Size == r.Size && bytes.Equal(remote.MD5, r.MD5[:]) {
		lf.record = &r
		lf.cacheHit = true
		lf.UploadSize, lf.md5 = r.Size, r.MD5[:]
		return true, nil
	}
	_, err := f.Seek(0, io.SeekStart)
	return false, err
}
