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

package publisher

import (
	"bytes"
	"maps"
	"strconv"

	"github.com/bep/myminify"
	"github.com/evanw/esbuild/pkg/api"
	"github.com/gohugoio/hugo/cache/dynacache"
	"github.com/gohugoio/hugo/config"
	"github.com/gohugoio/hugo/minifiers"
	"github.com/tdewolff/minify/v2"
)

var newlineBytes = []byte("\n")

var noopMinifier = myminify.MinifierFunc(func(dst, src []byte) ([]byte, error) {
	return append(dst, src...), nil
})

func newMyMinifier(cfg config.AllProvider, memCache *dynacache.Cache) (*myminify.M, bool, error) {
	conf := cfg.GetConfigSection("minify").(minifiers.MinifyConfig)
	if !conf.MinifyOutput {
		return nil, false, nil
	}

	var cache myminify.Cache
	if memCache != nil {
		p := dynacache.GetOrCreatePartition[string, []byte](
			memCache,
			"/mini",
			dynacache.OptionsPartition{ClearWhen: dynacache.ClearNever, Weight: 10},
		)
		cache = myminify.CacheFunc(func(key uint64, create func() ([]byte, error)) ([]byte, error) {
			return p.GetOrCreate(strconv.FormatUint(key, 36), func(string) ([]byte, error) {
				return create()
			})
		})
	}

	formats := make(map[string]myminify.FormatConfig)

	if !conf.DisableCSS {
		formats["text/css"] = myminify.FormatConfig{
			Minifier: newESBuildMinifier(api.LoaderCSS, false),
			Cache:    cache,
		}
	}
	if !conf.DisableJS {
		formats["text/javascript"] = myminify.FormatConfig{
			Minifier: newESBuildMinifier(api.LoaderJS, false),
			Cache:    cache,
		}
	}
	if conf.DisableSVG {
		formats["image/svg+xml"] = myminify.FormatConfig{Minifier: noopMinifier}
	} else {
		formats["image/svg+xml"] = myminify.FormatConfig{
			Minifier: myminify.NewSVGMinifier(myminify.XMLOptions{}),
			Cache:    cache,
		}
	}
	if conf.DisableHTML {
		formats["text/html"] = myminify.FormatConfig{Minifier: noopMinifier}
	}
	if conf.DisableJSON {
		formats["application/json"] = myminify.FormatConfig{Minifier: noopMinifier}
	}
	if conf.DisableXML {
		formats["text/xml"] = myminify.FormatConfig{Minifier: noopMinifier}
	}

	// Restrict the experiment to HTML. Standalone SVGs must keep their xmlns.
	if !conf.DisableHTML {
		inline := maps.Clone(formats)
		if !conf.DisableJS {
			inline["text/javascript"] = myminify.FormatConfig{
				Minifier: newESBuildMinifier(api.LoaderJS, true),
				Cache:    cache,
			}
		}
		if !conf.DisableSVG {
			m := minify.New()
			if !conf.DisableCSS {
				m.Add("text/css", &conf.Tdewolff.CSS)
			}
			params := map[string]string{"inline": "1"}
			conservative := formats["image/svg+xml"].Minifier
			inline["image/svg+xml"] = myminify.FormatConfig{
				Minifier: myminify.MinifierFunc(func(dst, src []byte) ([]byte, error) {
					// Preserve whitespace in SVG text and leave embedded markup alone.
					for _, tag := range []string{"<text", "<tspan", "<foreignObject", "<style", "<script", "xml:space"} {
						if bytes.Contains(src, []byte(tag)) {
							return conservative.Append(dst, src)
						}
					}
					var b bytes.Buffer
					b.Grow(len(src))
					if err := conf.Tdewolff.SVG.Minify(m, &b, bytes.NewReader(src), params); err != nil {
						return conservative.Append(dst, src)
					}
					return append(dst, b.Bytes()...), nil
				}),
				Cache: cache,
			}
		}
		html, err := myminify.New(myminify.Options{Formats: inline})
		if err != nil {
			return nil, false, err
		}
		formats["text/html"] = myminify.FormatConfig{
			Minifier: myminify.MinifierFunc(func(dst, src []byte) ([]byte, error) {
				return html.Append("text/html", dst, src)
			}),
		}
	}

	m, err := myminify.New(myminify.Options{
		Formats: formats,
	})
	if err != nil {
		return nil, false, err
	}
	return m, true, nil
}

func newESBuildMinifier(loader api.Loader, identifiers bool) myminify.Minifier {
	return myminify.MinifierFunc(func(dst, src []byte) ([]byte, error) {
		res := api.Transform(string(src), api.TransformOptions{
			Loader:            loader,
			MinifyWhitespace:  true,
			MinifySyntax:      true,
			MinifyIdentifiers: identifiers,
		})
		if len(res.Errors) > 0 {
			// When in doubt, leave it as-is.
			return append(dst, src...), nil
		}
		code := bytes.TrimSuffix(res.Code, newlineBytes)
		return append(dst, code...), nil
	})
}
