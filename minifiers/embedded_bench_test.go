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

package minifiers_test

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/gohugoio/hugo/config/testconfig"
	"github.com/gohugoio/hugo/media"
	"github.com/gohugoio/hugo/minifiers"
	"github.com/gohugoio/hugo/output"
	"github.com/spf13/afero"
)

func embeddedPages(kind string) []string {
	pages := make([]string, 1024)
	for i := range pages {
		id := 0
		if kind == "unique" {
			id = i
		}
		var fragments string
		if kind != "none" {
			fragments = fmt.Sprintf(`<style>.item%04d { color: blue; } %s</style>
<svg id="icon%04d" viewBox="0 0 40 40">%s</svg>
<script>window.value = %04d + 1; %s</script>`,
				id, strings.Repeat(".card { margin: 0px 1px; } ", 16),
				id, strings.Repeat(`<circle cx="10" cy="10" r="8" />`, 16),
				id+1000, strings.Repeat("window.value += 1; ", 24))
		}
		pages[i] = fmt.Sprintf("<html><body><p>Page %04d</p>%s</body></html>", i, fragments)
	}
	return pages
}

func BenchmarkEmbeddedMinification(b *testing.B) {
	for _, kind := range []string{"none", "repeated", "unique"} {
		b.Run(kind, func(b *testing.B) {
			c := qt.New(b)
			m, err := minifiers.New(media.DefaultTypes, output.DefaultFormats, testconfig.GetTestConfig(afero.NewMemMapFs(), nil))
			c.Assert(err, qt.IsNil)
			pages := embeddedPages(kind)
			var src bytes.Buffer
			i := 0
			for b.Loop() {
				src.Reset()
				src.WriteString(pages[i%len(pages)])
				if err := m.Minify(media.Builtin.HTMLType, io.Discard, &src); err != nil {
					b.Fatal(err)
				}
				i++
			}
		})
	}
}
