// Copyright 2026 The Hugo Authors. All rights reserved.
// Use of this source code is governed by the Apache 2.0 license
// that can be found in the LICENSE file.

//go:build withdeploy

package deploy

import (
	"bytes"
	"regexp"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"
	"github.com/gohugoio/hugo/cache/filecache"
	"github.com/gohugoio/hugo/config/allconfig"
	"github.com/gohugoio/hugo/deploy/deployconfig"
	"github.com/gohugoio/hugo/hugofs"
	"github.com/spf13/afero"
	"gocloud.dev/blob/memblob"
)

func TestCompressionCache(t *testing.T) {
	c := qt.New(t)
	ctx := t.Context()
	dir := t.TempDir()
	fs := newMemPublishFs(t)
	bucket := memblob.OpenBucket(nil)
	defer bucket.Close()
	m := &deployconfig.Matcher{Gzip: true, Re: regexp.MustCompile("\\.html$")}
	d := newDeployer()
	d.target = &deployconfig.Target{Name: "staging", StripIndexHTML: true}
	d.localFs, d.bucket = fs, bucket
	d.cfg.Matchers = []*deployconfig.Matcher{m}
	d.cfg.MaxDeletes = 1
	write := func(name, body string) {
		c.Assert(writeFiles(fs, []*fileData{{name, body}}), qt.IsNil)
	}
	maxAge := time.Duration(-1)
	run := func(hits, uploads, deletes int) {
		t.Helper()
		// Reopen the on-disk cache as a new invocation would.
		d.store = filecache.NewCache(hugofs.NewBasePathFs(afero.NewOsFs(), dir), filecache.FileCacheConfig{Dir: dir, MaxAge: maxAge})
		c.Assert(d.Deploy(ctx), qt.IsNil)
		c.Assert(d.summary.CompressionHits, qt.Equals, hits)
		c.Assert(d.summary.NumUploads, qt.Equals, uploads)
		c.Assert(d.summary.NumDeletes, qt.Equals, deletes)
	}
	write("a/index.html", "hello")
	write("b.html", "")
	write("other.txt", "pass through")
	run(0, 3, 0)
	run(2, 0, 0)
	write("a/index.html", "world") // Same length, different bytes.
	run(1, 1, 0)
	run(2, 0, 0)

	data, err := bucket.ReadAll(ctx, "a/")
	c.Assert(err, qt.IsNil)
	c.Assert(bucket.WriteAll(ctx, "a/", bytes.Repeat([]byte{1}, len(data)), nil), qt.IsNil)
	run(1, 1, 0)
	got, err := bucket.ReadAll(ctx, "a/")
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, data)
	c.Assert(bucket.Delete(ctx, "b.html"), qt.IsNil)
	run(1, 1, 0)

	m.Force = true
	run(0, 2, 0)
	m.Force = false
	d.cfg.Force = true
	run(0, 3, 0)
	d.cfg.Force = false
	d.target.Name = "different"
	run(0, 0, 0)
	d.target.Name = "staging"
	run(2, 0, 0)

	id := d.compressionCacheID()
	cache, err := d.store.GetBytes(id)
	c.Assert(err, qt.IsNil)
	cache[0] ^= 1
	c.Assert(d.store.SetBytes(id, cache), qt.IsNil)
	run(0, 0, 0)
	c.Assert(d.store.SetBytes(id, []byte("partial")), qt.IsNil)
	run(0, 0, 0)
	run(2, 0, 0)
	maxAge = 0
	run(0, 0, 0)
	maxAge = -1

	c.Assert(fs.Remove("b.html"), qt.IsNil)
	write("a/index.html", "again")
	d.cfg.DryRun = true
	run(0, 1, 1)
	d.cfg.DryRun = false
	run(0, 1, 1)
	run(1, 0, 0)
}

func TestCompressionCacheCodecAndQuality(t *testing.T) {
	c := qt.New(t)
	ctx := t.Context()
	d := newDeployer()
	dir := t.TempDir()
	d.store = filecache.NewCache(hugofs.NewBasePathFs(afero.NewOsFs(), dir), filecache.FileCacheConfig{Dir: dir, MaxAge: -1})
	d.localFs = newMemPublishFs(t)
	d.bucket = memblob.OpenBucket(nil)
	defer d.bucket.Close()
	quality := 5
	m := &deployconfig.Matcher{Brotli: &quality, Re: regexp.MustCompile(".*")}
	d.cfg.Matchers = []*deployconfig.Matcher{m}
	content := bytes.Repeat([]byte("A long enough page to test the encoder. "), 3200)
	c.Assert(afero.WriteFile(d.localFs, "page.html", content, 0o644), qt.IsNil)
	run := func(hits int) {
		t.Helper()
		c.Assert(d.Deploy(ctx), qt.IsNil)
		c.Assert(d.summary.CompressionHits, qt.Equals, hits)
	}
	run(0)
	run(1)
	for _, q := range []int{0, 11, 5} {
		quality = q
		run(0)
		run(1)
	}
	m.Brotli, m.Gzip = nil, true
	run(0)
	run(1)
	attrs, err := d.bucket.Attributes(ctx, "page.html")
	c.Assert(err, qt.IsNil)
	c.Assert(attrs.ContentEncoding, qt.Equals, "gzip")
	m.Gzip = false
	run(0)
	got, err := d.bucket.ReadAll(ctx, "page.html")
	c.Assert(err, qt.IsNil)
	c.Assert(got, qt.DeepEquals, content)
}

func TestCompressionCacheProjectConfig(t *testing.T) {
	c := qt.New(t)
	fs := afero.NewMemMapFs()
	const toml = `
cacheDir = "/cache"
[deployment]
invalidateCDN = false
[[deployment.targets]]
name = "test"
[[deployment.matchers]]
pattern = '\.html$'
brotli = 5
[[deployment.matchers]]
pattern = '\.xml$'
gzip = true
`
	c.Assert(afero.WriteFile(fs, "hugo.toml", []byte(toml), 0o644), qt.IsNil)
	publish := newMemPublishFs(t)
	c.Assert(writeFiles(publish, []*fileData{{"index.html", "Hello"}, {"feed.xml", "<xml/>"}}), qt.IsNil)
	bucket := memblob.OpenBucket(nil)
	defer bucket.Close()
	for _, hits := range []int{0, 2} {
		configs, err := allconfig.LoadConfig(allconfig.ConfigSourceDescriptor{Fs: fs, Filename: "hugo.toml"})
		c.Assert(err, qt.IsNil)
		d, err := New(configs.GetFirstLanguageConfig(), nil, publish)
		c.Assert(err, qt.IsNil)
		d.bucket = bucket
		c.Assert(d.Deploy(t.Context()), qt.IsNil)
		c.Assert(d.summary.CompressionHits, qt.Equals, hits)
		c.Assert(d.summary.NumUploads, qt.Equals, 2-hits)
	}
}
