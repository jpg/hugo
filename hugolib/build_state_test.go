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

package hugolib

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
)

const buildStateFiles = `
-- hugo.toml --
baseURL = "https://example.com/"
disableKinds = ["rss", "sitemap", "robotsTXT", "404"]
[pagination]
pagerSize = 2
[taxonomies]
brand = "brands"
[build]
stateFile = "STATE_FILE"
-- data/counts.yaml --
jobs: 3
houses: 7
-- data/brands/a.yaml --
city: Paris
-- data/brands/b.yaml --
city: Milan
-- content/jobs/_index.md --
-- content/jobs/j1.md --
---
title: J1
date: 2026-01-01
brands: [a]
---
-- content/jobs/j2.md --
---
title: J2
date: 2026-01-02
brands: [b]
---
-- content/jobs/j3.md --
---
title: J3
date: 2026-01-03
brands: [a]
---
-- content/about/_index.md --
-- content/about/us.md --
---
title: Us
---
{{< latest >}}
-- content/about/them.md --
---
title: Them
---
Them.
-- content/about/data.md --
---
title: Data
layout: data
---
-- content/about/quote.md --
---
title: Quote
layout: quote
---
-- layouts/_shortcodes/latest.html --
{{ (index site.RegularPages.ByDate.Reverse 0).Title }}
-- layouts/_partials/count.html --
{{ len (where site.RegularPages "Section" "jobs") }}
-- layouts/home.html --
{{ partialCached "count.html" . }}
-- layouts/page.html --
{{ .Title }}|{{ .Content }}
-- layouts/data.html --
{{ hugo.Data.counts.jobs }}|{{ range $k, $v := hugo.Data.brands }}{{ $k }}: {{ $v.city }}|{{ end }}
-- layouts/quote.html --
{{ with site.GetPage "/about/us" }}{{ .Content }}{{ end }}
-- layouts/section.html --
{{ range (.Paginate .RegularPages.ByDate.Reverse).Pages }}{{ .Title }}|{{ end }}
-- layouts/taxonomy.html --
{{ range .Data.Terms.ByCount }}{{ .Term }}: {{ .Count }}|{{ end }}
-- layouts/term.html --
{{ .Title }}: {{ with index hugo.Data.brands .Data.Term }}{{ .city }}{{ end }}: {{ range .Pages }}{{ .Title }}|{{ end }}
`

func TestBuildStatePredictions(t *testing.T) {
	t.Parallel()

	const newJob = `
-- content/jobs/j4.md --
---
title: J4
date: 2026-01-04
brands: [b]
---
`

	for _, test := range []struct {
		name      string
		replace   []string
		add       string
		predicted int
		changed   int
		filesNew  int
		filesGone int
		full      []string
	}{
		{name: "no change"},
		{name: "title", replace: []string{"title: J1", "title: J1b"}, predicted: 8, changed: 3},
		{name: "new page", add: newJob, predicted: 8, changed: 7, filesNew: 1},
		{name: "removed page", replace: []string{"-- content/jobs/j3.md --", "-- unused/j3.md --"}, predicted: 6, changed: 6, filesGone: 2},
		{name: "content of one page", replace: []string{"Them.", "Them!"}, predicted: 6, changed: 1},
		{name: "data value", replace: []string{"jobs: 3", "jobs: 4"}, predicted: 1, changed: 1},
		{name: "unused data value", replace: []string{"houses: 7", "houses: 8"}, predicted: 1},
		{name: "data in lookup and range", replace: []string{"Milan", "Rome"}, predicted: 2, changed: 2},
		{name: "layout", replace: []string{"{{ .Title }}: {{ with", "{{ .Title }}; {{ with"}, predicted: 15, changed: 2, full: []string{"layouts"}},
		{name: "config", replace: []string{"pagerSize = 2", "pagerSize = 10"}, predicted: 13, changed: 2, filesGone: 2, full: []string{"config"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			changed := test.add + buildStateFiles
			if len(test.replace) > 0 {
				changed = strings.NewReplacer(test.replace...).Replace(buildStateFiles)
			}
			r, js := buildTwice(t, buildStateFiles, changed)

			c.Check(r.Missed, qt.HasLen, 0)
			c.Check(r.Full, qt.DeepEquals, test.full)
			c.Check(r.FilesPredicted, qt.Equals, test.predicted, qt.Commentf("%s", js))
			c.Check(r.FilesChanged, qt.Equals, test.changed, qt.Commentf("%s", js))
			c.Check(r.FilesNew, qt.Equals, test.filesNew)
			c.Check(r.FilesGone, qt.Equals, test.filesGone)
		})
	}
}

func buildTwice(t *testing.T, first, second string) (buildStateReport, string) {
	t.Helper()
	c := qt.New(t)
	stateFile := filepath.Join(t.TempDir(), "state")
	build := func(files string) {
		Test(t, strings.Replace(files, "STATE_FILE", filepath.ToSlash(stateFile), 1))
	}

	build(first)
	_, err := os.Stat(stateFile + ".report.json")
	c.Assert(os.IsNotExist(err), qt.IsTrue)

	build(second)
	js, err := os.ReadFile(stateFile + ".report.json")
	c.Assert(err, qt.IsNil)
	var r buildStateReport
	c.Assert(json.Unmarshal(js, &r), qt.IsNil)
	return r, string(js)
}

func TestBuildStateMultilingual(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	files := `
-- hugo.toml --
baseURL = "https://example.com/"
disableKinds = ["rss", "sitemap", "robotsTXT", "404", "taxonomy", "term"]
defaultContentLanguage = "en"
[languages.en]
weight = 1
[languages.fr]
weight = 2
[build]
stateFile = "STATE_FILE"
-- content/a.en.md --
---
title: A
---
-- content/a.fr.md --
---
title: Un
---
-- content/b.en.md --
---
title: B
---
-- content/b.fr.md --
---
title: Deux
---
-- layouts/home.html --
{{ range .RegularPages }}{{ .Title }}|{{ end }}
-- layouts/page.html --
{{ .Title }}: {{ range .Translations }}{{ .Title }}{{ end }}
`
	r, js := buildTwice(t, files, strings.Replace(files, "title: Un", "title: Une", 1))
	c.Assert(r.Missed, qt.HasLen, 0)
	c.Assert(r.FilesChanged, qt.Equals, 3)
	c.Assert(r.FilesPredicted, qt.Equals, 3, qt.Commentf(js))
}

func TestBuildStateDeferAndVolatile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	files := `
-- hugo.toml --
baseURL = "https://example.com/"
disableKinds = ["rss", "sitemap", "robotsTXT", "404", "taxonomy", "term"]
[build]
stateFile = "STATE_FILE"
-- data/d.yaml --
v: 1
-- content/a.md --
-- content/b.md --
-- content/now.md --
---
layout: now
---
-- content/plain.md --
---
layout: plain
---
-- layouts/home.html --
Home.
-- layouts/plain.html --
Plain.
-- layouts/now.html --
{{ now.UnixNano }}
-- layouts/page.html --
{{ with (templates.Defer (dict "key" "k")) }}{{ hugo.Data.d.v }}{{ end }}
`
	r, js := buildTwice(t, files, strings.Replace(files, "v: 1", "v: 2", 1))
	c.Assert(r.Missed, qt.HasLen, 0)
	c.Assert(r.FilesChanged, qt.Equals, 3, qt.Commentf(js))
	c.Assert(r.FilesPredicted, qt.Equals, 3, qt.Commentf(js))
}

// See issue 15026.
func TestBuildStateIndirectDependencies(t *testing.T) {
	t.Parallel()

	files := `
-- hugo.toml --
baseURL = "https://example.com/"
disableKinds = ["rss", "sitemap", "robotsTXT", "404"]
[taxonomies]
tag = "tags"
[[menus.main]]
name = "P1"
pageRef = "/s/p1"
-- content/s/_index.md --
-- content/s/p1.md --
---
title: P1
tags: [a]
---
P1 content.
-- content/s/p2.md --
---
title: P2
tags: [a]
---
-- content/s/p3.md --
---
title: P3
layout: LAYOUT
---
SHORTCODE
-- content/s/plain.md --
---
title: Plain
layout: plain
---
-- layouts/_shortcodes/include.html --
{{ with site.GetPage "/s/p1" }}{{ .RenderShortcodes }}{{ end }}
-- layouts/_partials/sidebar.html --
{{ range first 5 site.RegularPages }}{{ .Title }}|{{ end }}
-- layouts/all.html --
{{ .Title }}
-- layouts/plain.html --
Plain.
-- layouts/include.html --
{{ .Content }}
-- layouts/sidebar.html --
{{ partial "sidebar.html" . }}
-- layouts/related.html --
{{ with site.GetPage "/s/p2" }}{{ range site.RegularPages.Related . }}{{ .Title }}: {{ .Plain }}|{{ end }}{{ end }}
-- layouts/tags.html --
{{ range $name, $pages := site.Taxonomies.tags }}{{ range $pages }}{{ .Title }}|{{ end }}{{ end }}
-- layouts/menu.html --
{{ range site.Menus.main }}{{ .Page.Title }}{{ end }}
-- layouts/next.html --
{{ with .Next }}{{ .Title }}{{ end }}{{ with .Prev }}{{ .Title }}{{ end }}
`
	stateConfig := "[build]\nstateFile = \"STATE_FILE\"\n[[menus.main]]"
	files = strings.Replace(files, "[[menus.main]]", stateConfig, 1)

	for _, test := range []struct {
		layout, shortcode, old, new string
	}{
		{"include", "{{< include >}}", "P1 content.", "P1 changed."},
		{"sidebar", "", "title: P1", "title: P1 changed"},
		{"related", "", "title: P1", "title: P1 changed"},
		{"tags", "", "title: P1", "title: P1 changed"},
		{"menu", "", "title: P1", "title: P1 changed"},
		{"next", "", "title: P2", "title: P2 changed"},
	} {
		t.Run(test.layout, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)
			files := strings.NewReplacer("LAYOUT", test.layout, "SHORTCODE", test.shortcode).Replace(files)
			r, js := buildTwice(t, files, strings.Replace(files, test.old, test.new, 1))
			c.Assert(r.Missed, qt.HasLen, 0)
			c.Assert(r.Full, qt.HasLen, 0)
			c.Assert(r.FilesChanged > 0, qt.IsTrue)
			c.Assert(r.FilesPredicted < r.Files, qt.IsTrue, qt.Commentf(js))
		})
	}
}
