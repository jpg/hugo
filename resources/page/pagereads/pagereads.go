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

// Package pagereads records what templates read while rendering a page.
package pagereads

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/bep/helpers/contexthelpers"
	"github.com/gohugoio/hugo/common/hmaps"
	"github.com/gohugoio/hugo/navigation"
	"github.com/gohugoio/hugo/resources/page"
	"github.com/gohugoio/hugo/resources/resource"
)

type contextKey uint8

const contextKeyRecorder contextKey = iota

// Context holds the Recorder of the page being rendered, if any.
var Context = contexthelpers.NewContextDispatcher[*Recorder](contextKeyRecorder)

const (
	// MethodSelf is a read of a page's own content and metadata.
	MethodSelf = ""

	// MethodDataValue is a read of the value in hugo.Data with the path in Args.
	MethodDataValue = "dataValue"

	// MethodData is a read of the map in hugo.Data with the path in Args, not including any maps below it.
	MethodData = "data"

	// MethodDataDeep is as MethodData, but includes the maps below it.
	MethodDataDeep = "dataDeep"

	// MethodVolatile is a read that can't be compared between builds, named in Args.
	MethodVolatile = "volatile"

	// ArgSep separates the elements in Read.Args.
	ArgSep = "\x1f"
)

// Read identifies something read by a template.
type Read struct {
	Receiver any // A page.Page, a page.Site or nil.
	Method   string
	Args     string
}

// Tracker assigns a number to every distinct Read in a build.
type Tracker struct {
	mu    sync.RWMutex
	ids   map[Read]uint32
	reads []Read

	dataOnce sync.Once
	loadData func() map[string]any
	data     map[uintptr]string
}

// NewTracker creates a Tracker. The data func is invoked on first use of hugo.Data.
func NewTracker(data func() map[string]any) *Tracker {
	return &Tracker{ids: make(map[Read]uint32), loadData: data}
}

// Reads returns the reads by number. It must not be called while rendering.
func (t *Tracker) Reads() []Read {
	return t.reads
}

func (t *Tracker) id(r Read) uint32 {
	t.mu.RLock()
	id, found := t.ids[r]
	t.mu.RUnlock()
	if found {
		return id
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if id, found = t.ids[r]; found {
		return id
	}
	id = uint32(len(t.reads))
	t.ids[r] = id
	t.reads = append(t.reads, r)
	return id
}

func (t *Tracker) dataPath(v reflect.Value) (string, bool) {
	t.dataOnce.Do(func() {
		t.data = make(map[uintptr]string)
		var walk func(v reflect.Value, path string)
		walk = func(v reflect.Value, path string) {
			v = unwrap(v)
			if !isDataMap(v) {
				return
			}
			t.data[v.Pointer()] = path
			for iter := v.MapRange(); iter.Next(); {
				walk(iter.Value(), joinDataPath(path, iter.Key().String()))
			}
		}
		walk(reflect.ValueOf(t.loadData()), "")
	})
	s, found := t.data[v.Pointer()]
	return s, found
}

// Recorder collects the reads done by one page or one cached partial.
type Recorder struct {
	t *Tracker

	mu     sync.Mutex
	ids    Set
	merged map[*Recorder]struct{}
}

// NewRecorder creates a Recorder that numbers its reads with t.
func (t *Tracker) NewRecorder() *Recorder {
	return &Recorder{t: t, ids: make(Set)}
}

// New creates a Recorder that shares its Tracker with r.
func (r *Recorder) New() *Recorder {
	return r.t.NewRecorder()
}

// Reads returns the numbers of the reads done by r, and the Recorders merged into it.
// It must not be called while rendering.
func (r *Recorder) Reads() (Set, map[*Recorder]struct{}) {
	return r.ids, r.merged
}

// Merge adds the reads in other to r, including any recorded later.
func (r *Recorder) Merge(other *Recorder) {
	if r == other {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.merged == nil {
		r.merged = make(map[*Recorder]struct{})
	}
	r.merged[other] = struct{}{}
}

func (r *Recorder) add(read Read) {
	id := r.t.id(read)
	r.mu.Lock()
	r.ids.Add(id)
	r.mu.Unlock()
}

var (
	typeContext = reflect.TypeFor[context.Context]()
	typeParams  = reflect.TypeFor[hmaps.Params]()

	// Page methods with a simple result, tracked one by one as many pages link to pages that change often.
	pageValues = map[string]bool{
		"Description": true, "Kind": true, "LinkTitle": true, "Path": true, "Permalink": true,
		"RelPermalink": true, "Section": true, "Title": true, "Type": true, "Weight": true,
	}

	// Results that can change without the receiver changing.
	comparableResults = map[reflect.Type]bool{
		reflect.TypeFor[page.Page]():          true,
		reflect.TypeFor[page.Pages]():         true,
		reflect.TypeFor[page.TaxonomyList]():  true,
		reflect.TypeFor[navigation.Menus]():   true,
		reflect.TypeFor[time.Time]():          true,
		reflect.TypeFor[resource.Resources](): true,
	}
	volatileResults = map[reflect.Type]bool{
		reflect.TypeFor[page.PagesGroup]():      true,
		reflect.TypeFor[page.OrderedTaxonomy](): true,
	}
)

// OnMethod records the lookup of the named method on receiver.
// It returns the method to call, which records its arguments if it has any that matters.
func (r *Recorder) OnMethod(receiver reflect.Value, name string, method reflect.Value) reflect.Value {
	if !receiver.IsValid() || !receiver.CanInterface() {
		return method
	}

	var recv any
	switch v := receiver.Interface().(type) {
	case page.Page:
		if v == page.NilPage {
			return method
		}
		recv = v
		if pageValues[name] {
			r.add(Read{Receiver: recv, Method: name})
			return method
		}
		r.add(Read{Receiver: recv})
	case page.Site:
		recv = v
	default:
		return method
	}

	if name == "Data" || name == "Paginator" {
		if _, ok := recv.(page.Page); ok {
			r.add(Read{Receiver: recv, Method: name})
		}
		return method
	}

	if !method.IsValid() || method.Type().NumOut() == 0 {
		return method
	}

	typ := method.Type()
	out := typ.Out(0)
	if volatileResults[out] {
		r.add(Read{Method: MethodVolatile, Args: name})
		return method
	}
	if !comparableResults[out] {
		return method
	}

	numIn := typ.NumIn()
	if numIn > 0 && typ.In(0) == typeContext {
		numIn--
	}
	if numIn == 0 {
		r.add(Read{Receiver: recv, Method: name})
		return method
	}

	record := func(args ...string) {
		r.add(Read{Receiver: recv, Method: name, Args: strings.Join(args, ArgSep)})
	}
	switch fn := method.Interface().(type) {
	case func(...string) (page.Page, error):
		return reflect.ValueOf(func(args ...string) (page.Page, error) {
			record(args...)
			return fn(args...)
		})
	case func(string) (page.Page, error):
		return reflect.ValueOf(func(arg string) (page.Page, error) {
			record(arg)
			return fn(arg)
		})
	case func(string) page.Pages:
		return reflect.ValueOf(func(arg string) page.Pages {
			record(arg)
			return fn(arg)
		})
	}

	r.add(Read{Method: MethodVolatile, Args: name})
	return method
}

// OnMapLookup records the lookup of keys in one of the maps below hugo.Data.
func (r *Recorder) OnMapLookup(m reflect.Value, keys ...reflect.Value) {
	for _, key := range keys {
		m, key = unwrap(m), unwrap(key)
		if !isDataMap(m) || key.Kind() != reflect.String {
			return
		}
		path, found := r.t.dataPath(m)
		if !found {
			return
		}
		m = unwrap(m.MapIndex(key.Convert(m.Type().Key())))
		method := MethodDataValue
		if m.IsValid() && isDataMap(m) {
			// It may be ranged over.
			method = MethodData
		}
		r.add(Read{Method: method, Args: joinDataPath(path, key.String())})
	}
}

func isDataMap(v reflect.Value) bool {
	return v.Kind() == reflect.Map && v.Type() != typeParams && v.Type().Key().Kind() == reflect.String
}

func joinDataPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + ArgSep + key
}

func unwrap(v reflect.Value) reflect.Value {
	if v.Kind() == reflect.Interface {
		return v.Elem()
	}
	return v
}

// Volatile funcs, by their name in templates.
var volatileFuncs = map[string]bool{
	"now": true, "Now": true, "Getenv": true, "getenv": true, "shuffle": true, "Shuffle": true,
	"GetRemote": true, "ReadFile": true, "readFile": true, "ReadDir": true, "readDir": true,
	"Related": true, "Ref": true, "ref": true, "RelRef": true, "relref": true,
	"FileExists": true, "fileExists": true, "Stat": true, "imageConfig": true,
}

// Funcs that pass a map on without looking inside.
var passThroughFuncs = map[string]bool{
	"cond": true, "default": true, "dict": true, "partial": true, "partialCached": true, "return": true, "slice": true,
}

// OnCalled records the reads done by calling the named func or method with args.
func (r *Recorder) OnCalled(name string, args []reflect.Value) {
	if volatileFuncs[name] {
		r.add(Read{Method: MethodVolatile, Args: name})
	}
	if len(args) == 0 || passThroughFuncs[name] {
		return
	}
	if name == "index" || name == "Index" {
		keys := args[1:]
		if len(keys) == 1 && keys[0].Kind() == reflect.Slice {
			keys = nil
			for i := range args[1].Len() {
				keys = append(keys, args[1].Index(i))
			}
		}
		r.OnMapLookup(args[0], keys...)
		return
	}
	for _, arg := range args {
		if arg = unwrap(arg); isDataMap(arg) {
			if path, found := r.t.dataPath(arg); found {
				r.add(Read{Method: MethodDataDeep, Args: path})
			}
		}
	}
}
