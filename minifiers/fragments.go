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
	"io"
	"sync/atomic"

	"github.com/bep/lazycache"
	"github.com/cespare/xxhash/v2"
	"github.com/tdewolff/minify/v2"
	"github.com/tdewolff/parse/v2/buffer"
)

const maxFragmentSize = 64 << 10

type fragment struct {
	input, output []byte
	mode          uint64
}

type fragmentCache struct {
	inner   minify.Minifier
	entries *lazycache.Cache[uint64, fragment]
	seen    [64]atomic.Uint64
}

func cacheFragments(inner minify.Minifier) minify.Minifier {
	if _, disabled := inner.(noopMinifier); disabled {
		return inner
	}
	// At most 2 MiB of input and output per configured minifier.
	return &fragmentCache{inner: inner, entries: lazycache.New(lazycache.Options[uint64, fragment]{MaxEntries: 16})}
}

func (c *fragmentCache) Minify(m *minify.M, w io.Writer, r io.Reader, params map[string]string) error {
	// Embedded content comes from the HTML and SVG parsers as byte slices.
	src, ok := r.(*buffer.Reader)
	if !ok || src.Len() < 256 || src.Len() > maxFragmentSize {
		return c.inner.Minify(m, w, r, params)
	}

	var mode uint64
	switch {
	case len(params) == 0:
	case len(params) == 1 && params["inline"] == "1":
		mode = 1
	case len(params) == 1 && params["escape-html"] == "1":
		mode = 2
	default:
		return c.inner.Minify(m, w, r, params)
	}

	data := src.Bytes()
	h := xxhash.Sum64(data) ^ mode
	f, found := c.entries.Get(h)
	if !found || f.mode != mode || !bytes.Equal(f.input, data) {
		// Buffer only likely repeats. A hash match alone never serves output.
		if c.seen[h%uint64(len(c.seen))].Swap(h) != h {
			return c.inner.Minify(m, w, r, params)
		}
		// The parser may modify the input in place.
		f = fragment{input: bytes.Clone(data), mode: mode}
		var dst bytes.Buffer
		if err := c.inner.Minify(m, &dst, r, params); err != nil {
			return err
		}
		f.output = dst.Bytes()
		if len(f.output) <= maxFragmentSize {
			f.output = bytes.Clone(f.output)
			c.entries.Set(h, f)
		}
	}
	n, err := w.Write(f.output)
	if err == nil && n != len(f.output) {
		return io.ErrShortWrite
	}
	return err
}
