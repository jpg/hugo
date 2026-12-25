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
	"bufio"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/gohugoio/hugo/common/hashing"
	"github.com/gohugoio/hugo/common/hmaps"
	"github.com/gohugoio/hugo/common/hreflect"
	"github.com/gohugoio/hugo/common/hugio"
	"github.com/gohugoio/hugo/common/hugo"
	"github.com/gohugoio/hugo/common/rungroup"
	"github.com/gohugoio/hugo/common/types"
	"github.com/gohugoio/hugo/hugofs"
	"github.com/gohugoio/hugo/navigation"
	"github.com/gohugoio/hugo/resources/kinds"
	"github.com/gohugoio/hugo/resources/page"
	"github.com/gohugoio/hugo/resources/page/pagereads"
	"github.com/gohugoio/hugo/resources/resource"
	"github.com/spf13/afero"
)

// The format of the state file, increment on any change.
const buildStateVersion = 1

// pageReads holds what's read, and the files written, when rendering a page.
type pageReads struct {
	output *pagereads.Recorder

	// The content is rendered once and may be used by any page.
	content *pagereads.Recorder

	targets map[string]*uint64
}

// addTarget returns where to store the hash of the published content.
// The outputs of a page are rendered in sequence, so there is no locking.
func (r *pageReads) addTarget(filename string) *uint64 {
	digest := new(uint64)
	r.targets[filename] = digest
	return digest
}

// buildStateData is what's stored in build.stateFile.
type buildStateData struct {
	Version int
	Global  map[string]uint64

	Reads  []readState
	Groups []readGroup
	Pages  map[string]pageBuildState
}

type readState struct {
	Site   string
	Page   string
	Method string
	Args   string
	Hash   uint64
}

func (r readState) String() string {
	s := r.Site
	if r.Page != "" {
		s = r.Page
	}
	if r.Method != "" {
		s += "." + r.Method
	}
	if r.Args != "" {
		s += " " + strings.ReplaceAll(r.Args, pagereads.ArgSep, ".")
	}
	return strings.TrimPrefix(s, ".")
}

// readGroup is the reads done by one Recorder.
type readGroup struct {
	Reads  []uint32
	Groups []uint32
}

type pageBuildState struct {
	Group   uint32
	Targets map[string]uint64
}

// buildStateReport compares the pages predicted to change since the last build with what did.
type buildStateReport struct {
	// If set, why all pages would need to be rendered.
	Full []string `json:"full,omitempty"`

	Pages          int `json:"pages"`
	PagesPredicted int `json:"pagesPredicted"`

	Files          int `json:"files"`
	FilesPredicted int `json:"filesPredicted"`
	FilesChanged   int `json:"filesChanged"`
	FilesNew       int `json:"filesNew"`
	FilesGone      int `json:"filesGone"`

	// Files that changed on pages not predicted to.
	Missed []string `json:"missed"`

	// The changed reads that most pages without any changes depend on.
	Causes []buildStateCause `json:"causes"`

	PrepareMs int64 `json:"prepareMs"`
	PredictMs int64 `json:"predictMs"`
	RenderMs  int64 `json:"renderMs"`
	SaveMs    int64 `json:"saveMs"`
}

type buildStateCause struct {
	Read  string `json:"read"`
	Pages int    `json:"pages"`
}

// buildState predicts which pages need to be rendered again and compares that with what changed.
type buildState struct {
	h        *HugoSites
	filename string
	tracker  *pagereads.Tracker

	sites map[string]page.Site
	pages map[string]*pageState

	pageHashes *hmaps.Cache[*pageState, uint64]

	global map[string]uint64

	prev         *buildStateData
	changedReads map[uint32]bool
	predicted    map[string]bool

	report      buildStateReport
	renderStart time.Time
}

// newBuildState returns nil if build.stateFile is not set.
// It must be called after the pages are assembled and before they are rendered.
func (h *HugoSites) newBuildState(buildStart time.Time) (*buildState, error) {
	filename := h.Configs.Base.Build.StateFile
	if filename == "" || h.Conf.Watching() || h.isRebuild() {
		return nil, nil
	}
	if !filepath.IsAbs(filename) {
		filename = filepath.Join(h.Configs.LoadingInfo.BaseConfig.WorkingDir, filename)
	}

	b := &buildState{
		h:          h,
		filename:   filename,
		tracker:    pagereads.NewTracker(h.Data),
		sites:      make(map[string]page.Site),
		pages:      make(map[string]*pageState),
		pageHashes: hmaps.NewCache[*pageState, uint64](),
	}

	for s := range h.allSites(nil) {
		b.sites[siteReadKey(s)] = s
		if err := s.pageMap.forEeachPageIncludingBundledPages(nil, func(p *pageState) (bool, error) {
			p.reads = &pageReads{
				output:  b.tracker.NewRecorder(),
				content: b.tracker.NewRecorder(),
				targets: make(map[string]*uint64),
			}
			b.pages[pageReadKey(p)] = p
			return false, nil
		}); err != nil {
			return nil, err
		}
	}

	start := time.Now()
	b.report.PrepareMs = start.Sub(buildStart).Milliseconds()

	var err error
	if b.global, err = b.hashGlobal(); err != nil {
		return nil, err
	}
	b.prev, err = readBuildState(filename)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			h.Log.Warnf("Ignoring build state: %s", err)
		}
	} else if err := b.predict(); err != nil {
		return nil, err
	}

	b.renderStart = time.Now()
	b.report.PredictMs = b.renderStart.Sub(start).Milliseconds()

	return b, nil
}

func (b *buildState) predict() error {
	for _, name := range slices.Sorted(maps.Keys(b.global)) {
		if b.prev.Global[name] != b.global[name] {
			b.report.Full = append(b.report.Full, name)
		}
	}

	reads := slices.Clone(b.prev.Reads)
	if err := b.hashReads(reads); err != nil {
		return err
	}

	b.changedReads = make(map[uint32]bool)
	for i, r := range reads {
		if r.Method == pagereads.MethodVolatile || r.Hash != b.prev.Reads[i].Hash {
			b.changedReads[uint32(i)] = true
		}
	}

	b.predicted = make(map[string]bool)
	full := len(b.report.Full) > 0
	for key := range b.pages {
		prev, found := b.prev.Pages[key]
		if full || !found || b.anyChanged(prev.Group) {
			b.predicted[key] = true
		}
	}
	return nil
}

func (b *buildState) anyChanged(group uint32) bool {
	var changed bool
	b.prev.walkReads(group, func(id uint32) bool {
		changed = b.changedReads[id]
		return !changed
	})
	return changed
}

// walkReads calls fn for all reads in group and below until it returns false.
func (d *buildStateData) walkReads(group uint32, fn func(id uint32) bool) {
	seen := map[uint32]bool{group: true}
	for stack := []uint32{group}; len(stack) > 0; {
		g := d.Groups[stack[len(stack)-1]]
		stack = stack[:len(stack)-1]
		for _, id := range g.Reads {
			if !fn(id) {
				return
			}
		}
		for _, id := range g.Groups {
			if !seen[id] {
				seen[id] = true
				stack = append(stack, id)
			}
		}
	}
}

// finish writes the state file and the report. It must be called after a successful build.
func (b *buildState) finish() error {
	start := time.Now()
	b.report.RenderMs = start.Sub(b.renderStart).Milliseconds()

	if err := b.hashPostProcessed(); err != nil {
		return err
	}
	data, err := b.collect()
	if err != nil {
		return err
	}
	if err := writeBuildState(b.filename, data); err != nil {
		return err
	}
	b.report.SaveMs = time.Since(start).Milliseconds()

	if b.prev == nil {
		return nil
	}

	b.compare(data)

	r := b.report
	b.h.Log.Printf("Build state: %d of %d files changed, %d predicted, %d missed", r.FilesChanged+r.FilesNew, r.Files, r.FilesPredicted, len(r.Missed))

	js, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return afero.WriteFile(hugofs.Os, b.filename+".report.json", js, 0o666)
}

// hashPostProcessed updates the hash of the files that was changed after they were published.
func (b *buildState) hashPostProcessed() error {
	filenames := make(map[string]bool)
	for _, filename := range b.h.BuildState.GetFilenamesWithPostPrefix() {
		filenames[filepath.Clean(filename)] = true
	}
	for _, de := range b.h.BuildState.DeferredExecutionsGroupedByRenderingContext {
		de.FilenamesWithPostPrefix.ForEeach(func(filename string, _ bool) bool {
			filenames[filepath.Clean(filename)] = true
			return true
		})
	}
	if len(filenames) == 0 {
		return nil
	}

	for _, p := range b.pages {
		for target, digest := range p.reads.targets {
			if !filenames[filepath.Clean(target)] {
				continue
			}
			f, err := p.s.BaseFs.PublishFs.Open(target)
			if err != nil {
				return err
			}
			*digest, _, err = hashing.XXHashFromReader(f)
			f.Close()
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func (b *buildState) collect() (*buildStateData, error) {
	d := &buildStateData{
		Version: buildStateVersion,
		Global:  b.global,
		Pages:   make(map[string]pageBuildState),
	}

	// The same page may be read via different wrappers.
	index := make(map[readState]uint32)
	ids := make([]uint32, len(b.tracker.Reads()))
	for i, r := range b.tracker.Reads() {
		rs := readState{Method: r.Method, Args: r.Args}
		switch v := r.Receiver.(type) {
		case page.Page:
			p, err := unwrapPage(v)
			if err != nil {
				return nil, err
			}
			rs.Page = pageReadKey(p)
		case page.Site:
			rs.Site = siteReadKey(v)
		}
		id, found := index[rs]
		if !found {
			id = uint32(len(d.Reads))
			index[rs] = id
			d.Reads = append(d.Reads, rs)
		}
		ids[i] = id
	}
	if err := b.hashReads(d.Reads); err != nil {
		return nil, err
	}

	groups := make(map[*pagereads.Recorder]uint32)
	var addGroup func(r *pagereads.Recorder) uint32
	addGroup = func(r *pagereads.Recorder) uint32 {
		if id, found := groups[r]; found {
			return id
		}
		id := uint32(len(d.Groups))
		groups[r] = id
		d.Groups = append(d.Groups, readGroup{})
		reads, merged := r.Reads()
		var g readGroup
		for _, read := range reads.Sorted() {
			g.Reads = append(g.Reads, ids[read])
		}
		for m := range merged {
			g.Groups = append(g.Groups, addGroup(m))
		}
		slices.Sort(g.Groups)
		d.Groups[id] = g
		return id
	}

	for key, p := range b.pages {
		if len(p.reads.targets) == 0 {
			continue
		}
		ps := pageBuildState{Group: addGroup(p.reads.output), Targets: make(map[string]uint64)}
		for target, digest := range p.reads.targets {
			ps.Targets[target] = *digest
		}
		d.Pages[key] = ps
	}

	return d, nil
}

func (b *buildState) compare(data *buildStateData) {
	r := &b.report
	r.Pages = len(data.Pages)
	causes := make(map[uint32]int)

	for key, p := range data.Pages {
		prev := b.prev.Pages[key]
		predicted := b.predicted[key]
		var changed bool
		for target, digest := range p.Targets {
			r.Files++
			if predicted {
				r.FilesPredicted++
			}
			prevDigest, found := prev.Targets[target]
			if found && prevDigest == digest {
				continue
			}
			changed = true
			if found {
				r.FilesChanged++
			} else {
				r.FilesNew++
			}
			if !predicted {
				r.Missed = append(r.Missed, target)
			}
		}
		if !predicted {
			continue
		}
		r.PagesPredicted++
		if !changed {
			seen := make(map[uint32]bool)
			b.prev.walkReads(prev.Group, func(id uint32) bool {
				if b.changedReads[id] && !seen[id] {
					seen[id] = true
					causes[id]++
				}
				return true
			})
		}
	}

	for key, prev := range b.prev.Pages {
		for target := range prev.Targets {
			if _, found := data.Pages[key].Targets[target]; !found {
				r.FilesGone++
			}
		}
	}

	slices.Sort(r.Missed)
	for id, n := range causes {
		r.Causes = append(r.Causes, buildStateCause{Read: b.prev.Reads[id].String(), Pages: n})
	}
	slices.SortFunc(r.Causes, func(a, b buildStateCause) int {
		return cmp.Or(cmp.Compare(b.Pages, a.Pages), cmp.Compare(a.Read, b.Read))
	})
	r.Causes = r.Causes[:min(len(r.Causes), 20)]
}

func (b *buildState) hashReads(reads []readState) error {
	g := rungroup.Run(context.Background(), rungroup.Config[*readState]{
		NumWorkers: b.h.numWorkers,
		Handle: func(ctx context.Context, r *readState) error {
			var err error
			r.Hash, err = b.hashRead(ctx, *r)
			if err != nil {
				return fmt.Errorf("failed to hash %q: %w", r, err)
			}
			return nil
		},
	})
	for i := range reads {
		if err := g.Enqueue(&reads[i]); err != nil {
			break
		}
	}
	return g.Wait()
}

// hashRead returns a hash of the current value of r, 0 if it does not exist.
func (b *buildState) hashRead(ctx context.Context, r readState) (uint64, error) {
	if r.Page != "" {
		p, found := b.pages[r.Page]
		if !found {
			return 0, nil
		}
		return b.hashPageMethod(ctx, p, r.Method, r.Args)
	}
	if r.Site != "" {
		s, found := b.sites[r.Site]
		if !found {
			return 0, nil
		}
		return b.hashSiteMethod(s, r.Method, r.Args)
	}
	if r.Method == pagereads.MethodVolatile {
		return 0, nil
	}
	return hashData(b.h.Data(), r.Method, r.Args)
}

func hashData(data map[string]any, method, path string) (uint64, error) {
	var v any = data
	if path != "" {
		for key := range strings.SplitSeq(path, pagereads.ArgSep) {
			m, err := hmaps.ToStringMapE(v)
			if err != nil {
				return 0, nil
			}
			var found bool
			if v, found = m[key]; !found {
				return 0, nil
			}
		}
	}
	if method != pagereads.MethodData {
		return hashing.Hash(v)
	}

	m, err := hmaps.ToStringMapE(v)
	if err != nil {
		return hashing.Hash(v)
	}
	shallow := make(map[string]any, len(m))
	for k, v := range m {
		if _, err := hmaps.ToStringMapE(v); err == nil {
			v = "map"
		}
		shallow[k] = v
	}
	return hashing.Hash(shallow)
}

func (b *buildState) hashSiteMethod(s page.Site, method, args string) (uint64, error) {
	switch method {
	case "AllPages":
		return b.hashPages(b.h.Pages())
	case "Pages":
		return b.hashPages(s.Pages())
	case "RegularPages":
		return b.hashPages(s.RegularPages())
	case "Sections":
		return b.hashPages(s.Sections())
	case "Home":
		return hashPageKey(s.Home())
	case "GetPage":
		p, err := s.GetPage(strings.Split(args, pagereads.ArgSep)...)
		if err != nil {
			return 0, nil
		}
		return hashPageKey(p)
	case "Lastmod":
		return hashing.Hash(s.Lastmod().UnixNano())
	case "Menus":
		return b.hashMenus(s.Menus())
	case "Taxonomies":
		var hashes []any
		taxonomies := s.Taxonomies()
		for _, name := range slices.Sorted(maps.Keys(taxonomies)) {
			h, err := b.hashTaxonomy(taxonomies[name])
			if err != nil {
				return 0, err
			}
			hashes = append(hashes, name, h)
		}
		return hashing.Hash(hashes...)
	default:
		return 0, fmt.Errorf("unsupported Site method %q", method)
	}
}

func (b *buildState) hashPageMethod(ctx context.Context, p *pageState, method, args string) (uint64, error) {
	switch method {
	case pagereads.MethodSelf:
		return b.hashPage(p)
	case "Data", "Paginator":
		pages := p.Pages()
		if method == "Paginator" && p.Kind() != kinds.KindTerm && p.Kind() != kinds.KindTaxonomy {
			pages = p.RegularPages()
			if p.Kind() == kinds.KindHome {
				pages = p.s.RegularPages()
			}
		}
		h, err := b.hashPages(pages)
		if err != nil || method != "Data" || p.Kind() != kinds.KindTaxonomy {
			return h, err
		}
		terms, _ := p.Data().(page.Data)["Terms"].(page.Taxonomy)
		th, err := b.hashTaxonomy(terms)
		if err != nil {
			return 0, err
		}
		return hashing.Hash(h, th)
	case "GetPage":
		pp, err := p.GetPage(args)
		if err != nil {
			return 0, nil
		}
		return hashPageKey(pp)
	case "GetTerms":
		return b.hashPages(p.GetTerms(args))
	case "Resources":
		return hashResources(p.Resources())
	}

	result := hreflect.CallMethodByName(ctx, method, reflect.ValueOf(p))
	if len(result) == 0 {
		return 0, fmt.Errorf("unsupported Page method %q", method)
	}
	switch v := result[0].Interface().(type) {
	case nil:
		return 0, nil
	case page.Page:
		return hashPageKey(v)
	case page.Pages:
		return b.hashPages(v)
	case time.Time:
		return hashing.Hash(v.UnixNano())
	case string, int:
		return hashing.Hash(v)
	default:
		return 0, fmt.Errorf("unsupported result %T from Page method %q", v, method)
	}
}

// hashPages returns a hash of the pages, their order, and all of their metadata and content,
// as the latter may be read without us knowing, e.g. by where.
func (b *buildState) hashPages(pages page.Pages) (uint64, error) {
	hashes := make([]int64, 0, 5*len(pages))
	for _, p := range pages {
		h, err := b.hashPage(p)
		if err != nil {
			return 0, err
		}
		hashes = append(hashes, int64(h), p.Date().UnixNano(), p.Lastmod().UnixNano(), p.PublishDate().UnixNano(), p.ExpiryDate().UnixNano())
	}
	return hashing.Hash(hashes)
}

// hashPageKey returns a hash of which page p is. What's read from it is recorded separately.
func hashPageKey(p page.Page) (uint64, error) {
	if types.IsNil(p) || p == page.NilPage {
		return 0, nil
	}
	return hashing.Hash(pageReadKey(p))
}

// hashPage returns a hash of the content and metadata of p, except the dates,
// which in e.g. sections change with their descendants.
func (b *buildState) hashPage(p page.Page) (uint64, error) {
	if types.IsNil(p) || p == page.NilPage {
		return 0, nil
	}
	up, err := unwrapPage(p)
	if err != nil {
		return 0, err
	}
	ps, ok := up.(*pageState)
	if !ok {
		return 0, fmt.Errorf("unsupported Page %T", up)
	}
	return b.pageHashes.GetOrCreate(ps, func() (uint64, error) {
		source, err := ps.m.content.pi.contentSource(ps.m.content)
		if err != nil {
			return 0, err
		}
		var git string
		if gi := ps.GitInfo(); gi != nil {
			git = gi.Hash
		}
		var filename string
		if f := ps.File(); f != nil {
			filename = f.Path()
		}
		return hashing.Hash(
			pageReadKey(ps), ps.Permalink(), ps.Type(), ps.Layout(), ps.Slug(), filename, git,
			ps.Title(), ps.LinkTitle(), ps.Description(), ps.Keywords(), ps.Weight(), ps.Draft(),
			map[string]any(ps.Params()), hashing.XxHashFromStringHexEncoded(string(source)),
		)
	})
}

func (b *buildState) hashTaxonomy(t page.Taxonomy) (uint64, error) {
	var hashes []any
	for _, term := range slices.Sorted(maps.Keys(t)) {
		h, err := b.hashPages(t[term].Pages())
		if err != nil {
			return 0, err
		}
		hashes = append(hashes, term, h)
	}
	return hashing.Hash(hashes...)
}

func (b *buildState) hashMenus(menus navigation.Menus) (uint64, error) {
	var hashMenu func(m navigation.Menu) (uint64, error)
	hashMenu = func(m navigation.Menu) (uint64, error) {
		var hashes []any
		for _, e := range m {
			var h uint64
			if p, ok := e.Page.(page.Page); ok {
				var err error
				if h, err = hashPageKey(p); err != nil {
					return 0, err
				}
			}
			ch, err := hashMenu(e.Children)
			if err != nil {
				return 0, err
			}
			hashes = append(hashes, e.MenuConfig, e.URL(), h, ch)
		}
		return hashing.Hash(hashes...)
	}

	var hashes []any
	for _, name := range slices.Sorted(maps.Keys(menus)) {
		h, err := hashMenu(menus[name])
		if err != nil {
			return 0, err
		}
		hashes = append(hashes, name, h)
	}
	return hashing.Hash(hashes...)
}

func hashResources(resources resource.Resources) (uint64, error) {
	var hashes []any
	for _, r := range resources {
		hashes = append(hashes, r.Name(), r.Title(), map[string]any(r.Params()))
		rr, ok := r.(resource.ReadSeekCloserResource)
		if !ok {
			continue
		}
		h, err := hashOpen(rr.ReadSeekCloser)
		if err != nil {
			return 0, err
		}
		hashes = append(hashes, h)
	}
	return hashing.Hash(hashes...)
}

func hashOpen(open hugio.OpenReadSeekCloser) (uint64, error) {
	f, err := open()
	if err != nil {
		return 0, err
	}
	defer f.Close()
	h, _, err := hashing.XXHashFromReader(f)
	return h, err
}

// hashGlobal returns the hashes of what may change any page.
func (b *buildState) hashGlobal() (map[string]uint64, error) {
	cfg, ok := b.h.Configs.LoadingInfo.Cfg.Get("").(hmaps.Params)
	if !ok {
		return nil, errors.New("no config found")
	}
	cfg = maps.Clone(cfg)
	delete(cfg, "workingdir")
	delete(cfg, "publishdir")

	m := make(map[string]uint64)
	var err error
	if m["config"], err = hashing.Hash(map[string]any(cfg)); err != nil {
		return nil, err
	}
	if m["hugo"], err = hashing.Hash(hugo.BuildVersionString()); err != nil {
		return nil, err
	}
	for name, fs := range map[string]afero.Fs{
		"layouts": b.h.BaseFs.Layouts.Fs,
		"assets":  b.h.BaseFs.Assets.Fs,
		"i18n":    b.h.BaseFs.I18n.Fs,
	} {
		if m[name], err = b.hashFs(fs); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (b *buildState) hashFs(fs afero.Fs) (uint64, error) {
	hashes := make(map[string]uint64)
	w := hugofs.NewWalkway(hugofs.WalkwayConfig{
		Fs:         fs,
		PathParser: b.h.Conf.PathParser(),
		WalkFn: func(ctx context.Context, path string, fi hugofs.FileMetaInfo) error {
			if fi.IsDir() {
				return nil
			}
			f, err := fi.Meta().Open()
			if err != nil {
				return err
			}
			defer f.Close()
			hashes[path], _, err = hashing.XXHashFromReader(f)
			return err
		},
	})
	if err := w.Walk(); err != nil {
		return 0, err
	}
	return hashing.Hash(hashes)
}

func siteReadKey(s page.Site) string {
	if ss, ok := s.(*Site); ok {
		s = ss.siteWrapped
	}
	return s.(resource.Identifier).Key()
}

func pageReadKey(p page.Page) string {
	return siteReadKey(p.Site()) + ":" + p.Kind() + ":" + p.Path()
}

func readBuildState(filename string) (*buildStateData, error) {
	f, err := hugofs.Os.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(bufio.NewReader(f))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	d := &buildStateData{}
	if err := gob.NewDecoder(zr).Decode(d); err != nil {
		return nil, err
	}
	if d.Version != buildStateVersion {
		return nil, fmt.Errorf("unsupported version %d", d.Version)
	}
	return d, nil
}

// writeBuildState replaces the file in one step, so a failed write leaves the previous intact.
func writeBuildState(filename string, d *buildStateData) error {
	if err := hugofs.Os.MkdirAll(filepath.Dir(filename), 0o777); err != nil {
		return err
	}
	f, err := afero.TempFile(hugofs.Os, filepath.Dir(filename), filepath.Base(filename))
	if err != nil {
		return err
	}
	defer hugofs.Os.Remove(f.Name())
	zw, _ := gzip.NewWriterLevel(f, gzip.BestSpeed)
	if err := errors.Join(gob.NewEncoder(zw).Encode(d), zw.Close(), f.Close()); err != nil {
		return err
	}
	return hugofs.Os.Rename(f.Name(), filename)
}
