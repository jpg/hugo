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

package pagereads

import (
	"maps"
	"slices"
)

// Set is a set of numbers.
type Set map[uint32]struct{}

func (s Set) Add(id uint32) {
	s[id] = struct{}{}
}

// Sorted returns the numbers in increasing order.
func (s Set) Sorted() []uint32 {
	return slices.Sorted(maps.Keys(s))
}
