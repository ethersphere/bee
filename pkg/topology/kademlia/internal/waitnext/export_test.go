// Copyright 2026 The Swarm Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package waitnext

func (r *WaitNext) Len() int {
	r.Lock()
	defer r.Unlock()

	return len(r.next)
}
