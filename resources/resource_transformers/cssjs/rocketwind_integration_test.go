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

//go:build withrocketwind

package cssjs_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/gohugoio/hugo/htesting"
	"github.com/gohugoio/hugo/hugolib"
)

const rocketwindFiles = `
-- hugo.toml --
disableKinds = ['taxonomy', 'term', 'page', 'section', 'rss', 'sitemap']
security.exec.allow = []
-- layouts/home.html --
{{ $opts := dict "engine" "rocketwind" }}
{{ $css := resources.Get "css/main.css" | css.TailwindCSS $opts }}
{{ $css.RelPermalink }}
-- assets/css/main.css --
@import "tailwindcss" source(none);
`

func TestRocketwind(t *testing.T) {
	t.Parallel()
	files := rocketwindFiles + `
@import "component.css";
@source "layouts/**/*.html";
@source not "layouts/excluded";
@source "hugo_stats.json";
@source inline("underline");
@theme { --color-brand: red; }
@utility tag { @apply text-brand; }
-- assets/css/component.css --
.custom { @apply font-bold; }
-- layouts/page.html --
<span class="tag p-4"></span>
-- layouts/_partials/other.html --
<span class="md:flex"></span>
-- layouts/excluded/list.html --
<div class="text-green-500"></div>
-- hugo_stats.json --
{"htmlElements":{"classes":["top-5"]}}
-- .gitignore --
hugo_stats.json
-- other.html --
<div class="text-red-500"></div>
`
	b := hugolib.Test(t, files, hugolib.TestOptOsFs(), hugolib.TestOptRunning())
	b.AssertFileContent("public/css/main.css", ".tag {", ".p-4 {", ".md\\:flex", ".top-5 {", ".custom {", ".underline {", "! .text-green-500", "! .text-red-500")
	b.EditFileReplaceAll("assets/css/component.css", "font-bold", "italic").Build()
	b.AssertFileContent("public/css/main.css", "font-style: italic;")
	b.EditFileReplaceAll("layouts/page.html", "p-4", "p-7").Build()
	b.AssertFileContent("public/css/main.css", ".p-7 {", "! .p-4 {")
	b.AddFiles("layouts/_partials/new.html", "<p class=\"p-9\">").Build()
	b.AssertFileContent("public/css/main.css", ".p-9 {")
	b.RemoveFiles("layouts/_partials/new.html").Build()
	b.AssertFileContent("public/css/main.css", "! .p-9 {")
}

func TestRocketwindStdout(t *testing.T) {
	t.Parallel()
	files := strings.Replace(rocketwindFiles, `@import "tailwindcss" source(none);`, `@tailwind utilities source(none);
@source inline("flex");`, 1)
	b := hugolib.Test(t, files, hugolib.TestOptOsFs())
	// Tailwind 4.3.4 with --input=- and stdout as the destination.
	const want = "/*! tailwindcss v4.3.4 | MIT License | https://tailwindcss.com */\n.flex {\n  display: flex;\n}\n\n"
	b.Assert(b.FileContent("public/css/main.css"), qt.Equals, want)
}

func TestRocketwindAuto(t *testing.T) {
	t.Parallel()
	files := strings.Replace(rocketwindFiles, " source(none)", "", 1) + `
@plugin "@tailwindcss/typography";
@theme { --color-brand: #c00; --color-unused: #aba; }
-- .gitignore --
/ignored
-- ignored/page.html --
<div class="bg-green-400"></div>
-- components/card.html --
<div class="prose text-red-400"></div>
-- assets/css/second.css --
.bg-blue-100 { color: var(--color-brand); }
-- node_modules/a/index.js --
const s = "bg-cyan-700";
`
	b := hugolib.Test(t, files, hugolib.TestOptOsFs())
	b.AssertFileContent("public/css/main.css", ".prose {", ".text-red-400 {", "--color-brand: #c00", "! --color-unused:", "! .bg-green-400", "! .bg-blue-100", "! .bg-cyan-700")
}

func TestRocketwindOptions(t *testing.T) {
	t.Parallel()
	files := strings.Replace(rocketwindFiles, `{{ $opts := dict "engine" "rocketwind" }}`, `
{{ $extra := resources.FromString "extra.css" ".extra { @apply flex; }" }}
{{ $opts := dict "engine" "rocketwind" "importContext" (slice $extra) "minify" true }}`, 1) + `
@import "extra.css";
`
	b := hugolib.Test(t, files, hugolib.TestOptOsFs())
	b.AssertFileContent("public/css/main.css", ".extra{display:flex}")
}

func TestRocketwindReadPermissions(t *testing.T) {
	t.Parallel()
	c := qt.New(t)
	dir := t.TempDir()
	site, sibling := filepath.Join(dir, "site [dev]"), filepath.Join(dir, "sibling")
	c.Assert(os.Mkdir(site, 0o755), qt.IsNil)
	c.Assert(os.Mkdir(sibling, 0o755), qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(sibling, "card.html"), []byte("p-11"), 0o600), qt.IsNil)
	work := hugolib.TestOptWithConfig(func(cfg *hugolib.IntegrationTestConfig) { cfg.WorkingDir = site })
	files := rocketwindFiles + `
@source "layouts/*.html";
@source "../sibling";
-- layouts/page.html --
<div class="mt-11"></div>
`
	_, err := hugolib.TestE(t, files, hugolib.TestOptOsFs(), work)
	c.Assert(err, qt.ErrorMatches, `(?s).*security.node.permissions.allowRead.*`)
	files = strings.Replace(files, "security.exec.allow = []", "security.node.permissions.allowRead = ['.', '../sibling']", 1)
	b := hugolib.Test(t, files, hugolib.TestOptOsFs(), work)
	b.AssertFileContent("public/css/main.css", ".p-11 {", ".mt-11 {")
}

func TestRocketwindSymlinks(t *testing.T) {
	htesting.SkipIfNoSymlinks(t)
	c := qt.New(t)
	dir := t.TempDir()
	site := filepath.Join(dir, "site")
	c.Assert(os.Mkdir(site, 0o755), qt.IsNil)
	c.Assert(os.WriteFile(filepath.Join(dir, "card.html"), []byte("p-11"), 0o600), qt.IsNil)
	c.Assert(os.Symlink(filepath.Join("..", "card.html"), filepath.Join(site, "card.html")), qt.IsNil)
	work := hugolib.TestOptWithConfig(func(cfg *hugolib.IntegrationTestConfig) { cfg.WorkingDir = site })
	_, err := hugolib.TestE(t, rocketwindFiles+`@source "card.html";`, hugolib.TestOptOsFs(), work)
	c.Assert(err, qt.ErrorMatches, `(?s).*scanning.*card.html.*`)
}

func TestRocketwindRejectJavaScript(t *testing.T) {
	t.Parallel()
	_, err := hugolib.TestE(t, rocketwindFiles+`
@plugin "./plugin.js";
-- plugin.js --
throw new Error("JavaScript executed");
`, hugolib.TestOptOsFs())
	qt.Assert(t, err, qt.ErrorMatches, `(?s).*requires a registered Go module.*`)
}

func TestRocketwindSourceRoot(t *testing.T) {
	t.Parallel()
	files := strings.Replace(rocketwindFiles, "source(none)", `source("components")`, 1) + `
@source "missing.html";
@source not "components/skip/**";
-- components/a.html --
<span class="text-blue-100"></span>
-- components/skip/unused.html --
<div class="text-red-100"></div>
-- outside.html --
<div class="text-yellow-100"></div>
`
	b := hugolib.Test(t, files, hugolib.TestOptOsFs())
	b.AssertFileContent("public/css/main.css", ".text-blue-100", "! .text-red-100", "! .text-yellow-100")
}

func TestRocketwindImportPermissions(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	site := filepath.Join(dir, "site")
	qt.Assert(t, os.Mkdir(site, 0o755), qt.IsNil)
	qt.Assert(t, os.WriteFile(filepath.Join(dir, "outside.css"), []byte(".outside { color: red; }"), 0o600), qt.IsNil)
	work := hugolib.TestOptWithConfig(func(cfg *hugolib.IntegrationTestConfig) { cfg.WorkingDir = site })
	files := strings.Replace(rocketwindFiles, `"engine" "rocketwind"`, `"engine" "rocketwind" "disableInlineImports" true`, 1)
	_, err := hugolib.TestE(t, files+`@import "../outside.css";`, hugolib.TestOptOsFs(), work)
	qt.Assert(t, err, qt.ErrorMatches, `(?s).*could not resolve.*outside.css.*`)
}

func TestRocketwindUnknownEngine(t *testing.T) {
	t.Parallel()
	_, err := hugolib.TestE(t, strings.Replace(rocketwindFiles, "rocketwind", "other", 1), hugolib.TestOptOsFs())
	qt.Assert(t, err, qt.ErrorMatches, `(?s).*unknown Tailwind CSS engine "other".*`)
}
