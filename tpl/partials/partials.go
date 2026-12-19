// Copyright 2017 The Hugo Authors. All rights reserved.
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

// Package partials provides template functions for working with reusable
// templates.
package partials

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"strings"
	"sync/atomic"
	"time"

	"github.com/bep/lazycache"
	"github.com/gohugoio/hugo/common/constants"
	"github.com/gohugoio/hugo/common/hashing"
	"github.com/gohugoio/hugo/common/hmaps"
	"github.com/gohugoio/hugo/identity"
	"github.com/gohugoio/hugo/resources/page"
	texttemplate "github.com/gohugoio/hugo/tpl/internal/go_templates/texttemplate"

	"github.com/gohugoio/hugo/tpl"
	"github.com/gohugoio/hugo/tpl/tplimpl"

	bp "github.com/gohugoio/hugo/bufferpool"
	"github.com/gohugoio/hugo/deps"
)

type partialCacheKey struct {
	Name     string
	Variants []any
}
type includeResult struct {
	name     string
	result   any
	mangager identity.Manager
	err      error
}

func (k partialCacheKey) Key() string {
	if k.Variants == nil {
		return k.Name
	}
	return hashing.HashString(append([]any{k.Name}, k.Variants...)...)
}

type partialCache = lazycache.Cache[string, includeResult]

func newPartialCache(limit int) *partialCache {
	return lazycache.New(lazycache.Options[string, includeResult]{MaxEntries: limit})
}

type counters struct {
	hits, misses atomic.Int64
	entries      int64
}

// A site can receive several build-end notifications. Report only new calls
// and account for entries retained between partial server renders.
func (c *counters) report(d *deps.Deps, scope string, size func() int) {
	hits, misses := c.hits.Swap(0), c.misses.Swap(0)
	if hits+misses == 0 {
		return
	}
	n := int64(size())
	evicted := c.entries + misses - n
	c.entries = n
	d.Log.Printf("partial cache %s %s hits=%d misses=%d evictions=%d", d.Site.Language().Lang, scope, hits, misses, evicted)
}

// New returns a new instance of the templates-namespaced template functions.
func New(deps *deps.Deps) *Namespace {
	cfg := deps.ResourceSpec.BuildConfig().PartialCache
	ns := &Namespace{
		deps:           deps,
		cachedPartials: newPartialCache(cfg.MaxEntries),
		perPage:        cfg.MaxEntriesPerPage,
		pages:          hmaps.NewCache[page.Page, *partialCache](),
		stats:          cfg.Stats,
	}
	deps.BuildStartListeners.Add(func(...any) bool {
		ns.cachedPartials.DeleteFunc(func(string, includeResult) bool { return true })
		ns.pages.Reset()
		ns.siteStats = counters{}
		ns.pageStats = counters{}
		return false
	})
	if cfg.Stats {
		deps.BuildEndListeners.Add(func(...any) bool {
			ns.siteStats.report(deps, "site", ns.cachedPartials.Len)
			ns.pageStats.report(deps, "page", func() int {
				var entries int
				ns.pages.ForEeach(func(_ page.Page, cache *partialCache) bool {
					entries += cache.Len()
					return true
				})
				return entries
			})
			return false
		})
	}
	return ns
}

// Namespace provides template functions for the "templates" namespace.
type Namespace struct {
	deps                 *deps.Deps
	cachedPartials       *partialCache
	pages                *hmaps.Cache[page.Page, *partialCache]
	perPage              int
	stats                bool
	siteStats, pageStats counters
}

// Include executes the named partial.
// If the partial contains a return statement, that value will be returned.
// Else, the rendered output will be returned:
// A string if the partial is a text/template, or template.HTML when html/template.
// Note that ctx is provided by Hugo, not the end user.
func (ns *Namespace) Include(ctx context.Context, name string, contextList ...any) (any, error) {
	res := ns.include(ctx, name, contextList...)
	if res.err != nil {
		return nil, res.err
	}

	if ns.deps.Metrics != nil {
		ns.deps.Metrics.TrackValue(res.name, res.result, false)
	}

	return res.result, nil
}

func (ns *Namespace) include(ctx context.Context, name string, dataList ...any) includeResult {
	name, err := ns.deps.TemplateStore.ResolvePartialName(ctx, name)
	if err != nil {
		return includeResult{err: err}
	}
	v, err := ns.lookup(name)
	if err != nil {
		return includeResult{err: err}
	}
	return ns.doInclude(ctx, "", v, dataList...)
}

func (ns *Namespace) lookup(name string) (*tplimpl.TemplInfo, error) {
	if strings.HasPrefix(name, "partials/") {
		// This is most likely not what the user intended.
		// This worked before Hugo 0.146.0.
		ns.deps.Log.Warnidf(constants.WarnPartialSuperfluousPrefix, "Doubtful use of partial function in {{ partial \"%s\"}}), this is most likely not what you want. Consider removing superfluous prefix \"partials/\" from template name given as first function argument.", name)
	}
	v := ns.deps.TemplateStore.LookupPartial(name)
	if v == nil {
		return nil, fmt.Errorf("partial %q not found", name)
	}
	return v, nil
}

// include is a helper function that lookups and executes the named partial.
// Returns the final template name and the rendered output.
func (ns *Namespace) doInclude(ctx context.Context, key string, templ *tplimpl.TemplInfo, dataList ...any) includeResult {
	if templ.ParseInfo.HasPartialInner {
		stack := tpl.Context.PartialDecoratorIDStack.Get(ctx)
		if stack != nil {
			if id, ok := stack.Peek(); ok {
				// Signal that inner exists.
				id.Bool = true
			}
		}
	}
	var data any
	if len(dataList) > 0 {
		data = dataList[0]
	}

	b := bp.GetBuffer()
	defer bp.PutBuffer(b)

	if err := ns.deps.GetTemplateStore().ExecuteWithContextAndKey(ctx, key, templ, b, data); err != nil {
		var rerr *texttemplate.ReturnError
		if !errors.As(err, &rerr) {
			return includeResult{err: err}
		}
		// The partial has a {{ return <value> }}; any rendered output is discarded.
		return includeResult{
			name:   templ.Name(),
			result: rerr.Value,
		}
	}

	var result any

	if _, ok := templ.Template.(*texttemplate.Template); ok {
		result = b.String()
	} else {
		result = template.HTML(b.String())
	}

	return includeResult{
		name:   templ.Name(),
		result: result,
	}
}

// IncludeCached executes and caches partial templates.  The cache is created with name+variants as the key.
// Note that ctx is provided by Hugo, not the end user.
func (ns *Namespace) IncludeCached(ctx context.Context, name string, context any, variants ...any) (any, error) {
	return ns.includeCached(ctx, ns.cachedPartials, name, context, variants)
}

// IncludeCachedForPage caches a partial by owner, name and variants within this site.
func (ns *Namespace) IncludeCachedForPage(ctx context.Context, name string, owner page.Page, data any, variants ...any) (any, error) {
	if owner == nil || owner.Page() == nil {
		return nil, fmt.Errorf("expected a page owner for partial %q", name)
	}
	cache, err := ns.pages.GetOrCreate(owner.Page(), func() (*partialCache, error) {
		return newPartialCache(ns.perPage), nil
	})
	if err != nil {
		return nil, err
	}
	return ns.includeCached(ctx, cache, name, data, variants)
}

func (ns *Namespace) includeCached(ctx context.Context, cache *partialCache, name string, context any, variants []any) (any, error) {
	start := time.Now()
	name, err := ns.deps.TemplateStore.ResolvePartialName(ctx, name)
	if err != nil {
		return nil, err
	}
	keyString := name
	if len(variants) > 0 {
		key := partialCacheKey{
			Name:     name,
			Variants: variants,
		}
		keyString = key.Key()
	}

	// Distinguish nested calls with the same partial and variants but a different owner.
	if cache != ns.cachedPartials {
		keyString = fmt.Sprintf("page:%p:%s", cache, keyString)
	}
	depsManagerIn := tpl.Context.GetDependencyManagerInCurrentScope(ctx)
	ti, err := ns.lookup(name)
	if err != nil {
		return nil, err
	}

	if parent := tpl.Context.CurrentTemplate.Get(ctx); parent != nil {
		for parent != nil {
			if parent.CurrentTemplateInfoOps == ti && parent.Key == keyString {
				// This will deadlock if we continue.
				return nil, fmt.Errorf("circular call stack detected in partial %q", ti.Filename())
			}
			parent = parent.Parent
		}
	}

	r, found, err := cache.GetOrCreate(keyString, func(string) (includeResult, error) {
		var depsManagerShared identity.Manager
		if ns.deps.Conf.Watching() {
			// We need to create a shared dependency manager to pass downwards
			// and add those same dependencies to any cached invocation of this partial.
			depsManagerShared = identity.NewManager()
			ctx = tpl.Context.DependencyManagerScopedProvider.Set(ctx, depsManagerShared.(identity.DependencyManagerScopedProvider))
		}
		// Mark the ctx so templates.Defer can reject being called from a cached body.
		ctx = tpl.Context.IsInPartialCached.Set(ctx, true)
		r := ns.doInclude(ctx, keyString, ti, context)
		if ns.deps.Conf.Watching() {
			r.mangager = depsManagerShared
		}
		return r, r.err
	})
	if err != nil {
		return nil, err
	}

	if ns.stats {
		c := &ns.siteStats
		if cache != ns.cachedPartials {
			c = &ns.pageStats
		}
		if found {
			c.hits.Add(1)
		} else {
			c.misses.Add(1)
		}
	}

	if ns.deps.Metrics != nil {
		if found {
			// The templates that gets executed is measured in Execute.
			// We need to track the time spent in the cache to
			// get the totals correct.
			ns.deps.Metrics.MeasureSince(r.name, start)
		}
		ns.deps.Metrics.TrackValue(r.name, r.result, found)
	}

	if r.mangager != nil && depsManagerIn != nil {
		depsManagerIn.AddIdentity(r.mangager)
	}

	return r.result, nil
}
