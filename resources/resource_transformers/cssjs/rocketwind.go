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

package cssjs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/andreyvit/rocketwind"
	"github.com/gobwas/glob"
	"github.com/gohugoio/hugo/common/hexec"
	"github.com/gohugoio/hugo/identity"
	"github.com/gohugoio/hugo/resources"
)

func (t *tailwindcssTransformation) rocketwind(ctx *resources.ResourceTransformationCtx, opts TailwindCSSOptions) error {
	src := ctx.From
	if !opts.DisableInlineImports {
		imp := newImportResolver(ctx.Ctx, src, ctx.InPath, opts.InlineImports, t.rs.Assets.Fs, t.rs.Logger, ctx.DependencyManager)
		var err error
		if src, err = imp.resolve(); err != nil {
			return err
		}
	}
	input, err := io.ReadAll(src)
	if err != nil {
		return err
	}

	dir := t.rs.Cfg.BaseConfig().WorkingDir
	root, rel, err := t.rs.ExecHelper.OpenReadRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	project, err := fs.Sub(root.FS(), filepath.ToSlash(rel))
	if err != nil {
		return err
	}
	// Register component-relative identities, including files under mounts.
	// A new file cannot have an identity from a previous scan.
	register := func(string) {}
	if t.rs.Cfg.Watching() {
		ctx.DependencyManager.AddIdentity(identity.StructuralChangeAdd, identity.StructuralChangeRemove)
		register = func(filename string) {
			for _, p := range t.rs.BaseFs.ResolvePaths(filename) {
				ctx.DependencyManager.AddIdentity(identity.CleanStringIdentity(p.Path))
			}
		}
	}
	loader := rocketwind.Filesystem{FS: project, OnDependency: func(name string) {
		register(filepath.Join(dir, name))
	}}
	c, err := rocketwind.Compile(string(input), rocketwind.Config{
		From:           ctx.InPath,
		Base:           ".",
		LoadStylesheet: loader.LoadStylesheet,
		LoadModule:     loader.LoadModule,
	})
	if err != nil {
		return fmt.Errorf("rocketwind: %w", err)
	}
	classes, err := scanRocketwind(t.rs.ExecHelper, dir, c, register)
	if err != nil {
		return fmt.Errorf("rocketwind: %w", err)
	}
	css, err := c.Build(classes)
	if err != nil {
		return fmt.Errorf("rocketwind: %w", err)
	}
	// Match the license notice emitted by the Rocketwind CLI.
	css = "/*! tailwindcss v4.3.4 | MIT License | https://tailwindcss.com */\n" + css
	if opts.Optimize || opts.Minify {
		css, err = rocketwind.Optimize(css, rocketwind.OptimizeOptions{Minify: opts.Minify})
		if err != nil {
			return fmt.Errorf("rocketwind: %w", err)
		}
	}
	// The Tailwind CLI prints the result to stdout with a final newline,
	// even when the stylesheet already ends in one. This affects fingerprints.
	_, err = fmt.Fprintln(ctx.To, css)
	return err
}

// The compiler's disk scanner reads the host filesystem directly. Pass only
// trees rooted in Hugo's read permissions to the virtual filesystem scanner.
func scanRocketwind(ex *hexec.Exec, dir string, c *rocketwind.Compiler, register func(string)) ([]string, error) {
	sources := c.Sources()
	if r := c.Root(); r == nil {
		sources = append(sources, rocketwind.Source{Pattern: "."})
	} else if !r.Disabled {
		sources = append(sources, rocketwind.Source{Base: r.Base, Pattern: r.Pattern})
	}

	scanner := &rocketwindScanner{Scanner: rocketwind.NewScanner(nil)}
	var includes []rocketwindSource
	for _, s := range sources {
		// Split before joining so glob characters in the working directory
		// are always literal.
		base, pattern := filepath.ToSlash(s.Pattern), ""
		if i := strings.IndexAny(base, "*?[{"); i >= 0 {
			i = strings.LastIndexByte(base[:i], '/') + 1
			base, pattern = base[:i], base[i:]
		}
		base = filepath.FromSlash(base)
		if !filepath.IsAbs(base) {
			base = filepath.Join(dir, s.Base, base)
		}
		source := rocketwindSource{base: filepath.Clean(base)}
		if s.Negated || pattern != "" {
			g, err := sourceGlob(path.Join(glob.QuoteMeta(filepath.ToSlash(source.base)), pattern))
			if err != nil {
				return nil, err
			}
			if s.Negated {
				scanner.exclude = append(scanner.exclude, g)
				continue
			}
			source.include = g
		}
		includes = append(includes, source)
	}

	for _, source := range includes {
		if err := scanner.scan(ex, source, register); err != nil {
			return nil, fmt.Errorf("scanning %q: %w", source.base, err)
		}
	}
	classes, err := scanner.ScanFS()
	return append(classes, scanner.vars...), err
}

func sourceGlob(pattern string) (*glob.Pattern, error) {
	return glob.Compiler{Separators: []rune{'/'}, Globstar: true}.Compile(pattern)
}

type rocketwindScanner struct {
	*rocketwind.Scanner
	exclude []*glob.Pattern
	vars    []string
}

type rocketwindSource struct {
	base    string
	include *glob.Pattern
}

// ScanFS skips stylesheets. As in the CLI, only var() references in
// stylesheets count as candidates, never selectors or declarations.
func (s *rocketwindScanner) addCSS(data []byte) {
	for _, v := range rocketwind.CSSVariables(string(data)) {
		s.vars = append(s.vars, v.Value)
	}
}

func (s *rocketwindScanner) scan(ex *hexec.Exec, source rocketwindSource, register func(string)) error {
	base := source.base
	if slices.ContainsFunc(s.exclude, func(g *glob.Pattern) bool { return g.Match(filepath.ToSlash(base)) }) {
		return nil
	}
	root, rel, err := ex.OpenReadRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	fi, err := root.Stat(rel)
	if errors.Is(err, fs.ErrNotExist) {
		// Explicit sources such as hugo_stats.json can be absent on the first build.
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("expected a regular file or directory")
		}
		data, err := root.ReadFile(rel)
		if err != nil {
			return err
		}
		register(base)
		if filepath.Ext(base) == ".css" {
			s.addCSS(data)
		} else {
			s.ScanContent([]rocketwind.Content{{Text: string(data), Extension: strings.TrimPrefix(filepath.Ext(base), ".")}})
		}
		return nil
	}
	tree, err := fs.Sub(root.FS(), filepath.ToSlash(rel))
	if err != nil {
		return err
	}
	_, err = s.ScanFS(&rocketwindFS{FS: tree, base: filepath.ToSlash(base), include: source.include, scanner: s, register: register})
	return err
}

type rocketwindFS struct {
	fs.FS
	base     string
	include  *glob.Pattern
	scanner  *rocketwindScanner
	register func(string)
	ignores  []ignorePattern
}

type ignorePattern struct {
	*glob.Pattern
	negated bool
	dirOnly bool
}

func (s *rocketwindFS) ReadDir(dir string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(s.FS, dir)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.Name() == ".gitignore" && entry.Type().IsRegular() {
			data, err := s.ReadFile(path.Join(dir, entry.Name()))
			if err != nil {
				return nil, err
			}
			for line := range strings.Lines(string(data)) {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "#") {
					continue
				}
				p, negated := strings.CutPrefix(line, "!")
				p, dirOnly := strings.CutSuffix(p, "/")
				if !strings.Contains(p, "/") {
					p = "**/" + p
				}
				g, err := sourceGlob(path.Join(dir, p))
				if err == nil {
					s.ignores = append(s.ignores, ignorePattern{g, negated, dirOnly})
				}
			}
		}
	}
	entries = slices.DeleteFunc(entries, func(d fs.DirEntry) bool {
		if !d.IsDir() && !d.Type().IsRegular() {
			return true
		}
		name := path.Join(dir, d.Name())
		abs := path.Join(s.base, name)
		if !d.IsDir() && s.include != nil && !s.include.Match(abs) {
			return true
		}
		for _, g := range s.scanner.exclude {
			if g.Match(abs) {
				return true
			}
		}
		ignored := false
		for _, r := range s.ignores {
			if (!r.dirOnly || d.IsDir()) && r.Match(name) {
				ignored = !r.negated
			}
		}
		return ignored
	})
	for _, entry := range entries {
		if !entry.IsDir() && path.Ext(entry.Name()) == ".css" {
			data, err := s.ReadFile(path.Join(dir, entry.Name()))
			if err != nil {
				return nil, err
			}
			s.scanner.addCSS(data)
		}
	}
	return entries, nil
}

func (s *rocketwindFS) ReadFile(name string) ([]byte, error) {
	s.register(filepath.Join(s.base, name))
	return fs.ReadFile(s.FS, name)
}
