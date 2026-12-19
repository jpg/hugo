// Copyright 2026 The Hugo Authors. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package minifiers

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/cespare/xxhash/v2"
	qt "github.com/frankban/quicktest"
	"github.com/tdewolff/minify/v2"
	"github.com/tdewolff/parse/v2/buffer"
)

func TestFragmentKey(t *testing.T) {
	c := qt.New(t)
	calls := 0
	min := cacheFragments(minify.MinifierFunc(func(_ *minify.M, w io.Writer, r io.Reader, p map[string]string) error {
		calls++
		data := r.(*buffer.Reader).Bytes()
		_, err := fmt.Fprintf(w, "%s%s:%s", p["inline"], p["escape-html"], data)
		clear(data)
		return err
	}))
	for _, p := range []map[string]string{nil, {"inline": "1"}, {"escape-html": "1"}, {"other": "1"}} {
		for _, s := range []string{strings.Repeat("a", 256), strings.Repeat("b", 256)} {
			for range 3 {
				var dst bytes.Buffer
				err := min.Minify(nil, &dst, buffer.NewReader([]byte(s)), p)
				c.Assert(err, qt.IsNil)
				c.Assert(dst.String(), qt.Equals, p["inline"]+p["escape-html"]+":"+s)
			}
		}
	}
	c.Assert(calls, qt.Equals, 18) // Two misses per key for six keys, six bypasses.
}

func TestFragmentCacheCollision(t *testing.T) {
	c := qt.New(t)
	cache := cacheFragments(minify.MinifierFunc(func(_ *minify.M, w io.Writer, r io.Reader, _ map[string]string) error {
		_, err := io.Copy(w, r)
		return err
	})).(*fragmentCache)
	input := bytes.Repeat([]byte("x"), 256)
	h := xxhash.Sum64(input)
	for _, other := range []fragment{{input: bytes.Repeat([]byte("y"), 256)}, {input: input, mode: 1}} {
		cache.entries.Set(h, other)
		var dst bytes.Buffer
		c.Assert(cache.Minify(nil, &dst, buffer.NewReader(input), nil), qt.IsNil)
		c.Assert(dst.Bytes(), qt.DeepEquals, input)
	}
}

func TestFragmentCacheLimits(t *testing.T) {
	c := qt.New(t)
	cache := cacheFragments(minify.MinifierFunc(func(_ *minify.M, w io.Writer, r io.Reader, _ map[string]string) error {
		_, err := io.Copy(w, r)
		return err
	})).(*fragmentCache)
	run := func(data []byte) {
		for range 2 {
			c.Assert(cache.Minify(nil, io.Discard, buffer.NewReader(data), nil), qt.IsNil)
		}
	}
	run(make([]byte, 255))
	run(make([]byte, maxFragmentSize+1))
	c.Assert(cache.entries.Len(), qt.Equals, 0)
	for i := range 17 {
		run(bytes.Repeat([]byte{byte(i)}, 256))
	}
	c.Assert(cache.entries.Len(), qt.Equals, 16)
}

type shortWriter struct{}

func (shortWriter) Write([]byte) (int, error) { return 0, nil }

func TestFragmentErrors(t *testing.T) {
	c := qt.New(t)
	calls := 0
	parseErr := errors.New("invalid fragment")
	min := cacheFragments(minify.MinifierFunc(func(_ *minify.M, w io.Writer, r io.Reader, p map[string]string) error {
		calls++
		if calls == 2 {
			return parseErr
		}
		_, err := io.WriteString(w, "minified")
		return err
	}))
	run := func(w io.Writer) error { return min.Minify(nil, w, buffer.NewReader(make([]byte, 512)), nil) }
	c.Assert(run(io.Discard), qt.IsNil)
	c.Assert(run(io.Discard), qt.Equals, parseErr)
	c.Assert(run(io.Discard), qt.IsNil)
	c.Assert(run(shortWriter{}), qt.Equals, io.ErrShortWrite)
	c.Assert(calls, qt.Equals, 3)
}

func TestConcurrentFragments(t *testing.T) {
	c := qt.New(t)
	css := "svg{color:blue;}" + strings.Repeat(" /* test */ ", 30)
	doc := []byte("<html><body><svg><style>" + css + "</style></svg><script>" + strings.Repeat("var a = 2; ", 40) + "</script></body></html>")
	engine := minify.New()
	for suffix, kind := range map[string]string{"svg": "image/svg+xml", "css": "text/css", "js": "application/javascript", "html": "text/html"} {
		engine.Add(kind, getMinifier(defaultConfig, suffix))
	}
	want, err := engine.Bytes("text/html", bytes.Clone(doc))
	c.Assert(err, qt.IsNil)
	for suffix, kind := range map[string]string{"svg": "image/svg+xml", "css": "text/css", "js": "application/javascript", "html": "text/html"} {
		if suffix != "html" {
			engine.Add(kind, cacheFragments(getMinifier(defaultConfig, suffix)))
		}
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			for range 20 {
				got, err := engine.Bytes("text/html", bytes.Clone(doc))
				c.Check(err, qt.IsNil)
				c.Check(got, qt.DeepEquals, want)
			}
		})
	}
	wg.Wait()
}
