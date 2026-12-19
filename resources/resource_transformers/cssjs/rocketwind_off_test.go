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

//go:build !withrocketwind

package cssjs_test

import (
	"testing"

	qt "github.com/frankban/quicktest"
	"github.com/gohugoio/hugo/hugolib"
)

func TestRocketwindUnavailable(t *testing.T) {
	t.Parallel()
	files := `
-- hugo.toml --
security.exec.allow = []
-- assets/main.css --
@import "tailwindcss";
-- layouts/home.html --
{{ $r := resources.Get "main.css" | css.TailwindCSS (dict "engine" "rocketwind") }}
{{ $r.RelPermalink }}
`
	_, err := hugolib.TestE(t, files)
	qt.Assert(t, err, qt.ErrorMatches, `(?s).*requires Hugo built with -tags withrocketwind.*`)
}
