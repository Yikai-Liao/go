// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goexperiment.greenteagc

package runtime

import "unsafe"

const dct8MinorPeriod = 8

var dct8Cards [1 << 21]uint8

//go:nosplit
func dct8MarkCard(_ uintptr) {}

//go:linkname dct8MarkCardRange
//go:nosplit
func dct8MarkCardRange(_ unsafe.Pointer, _ uintptr) {}

//go:nosplit
func dct8ClearCards() {}

func dct8ShouldRunMinor(_ gcTrigger) bool { return false }

//go:nosplit
func dct8IsMinorCycle() bool { return false }

//go:nosplit
func (s *mspan) dct8IsOldObj(_ uintptr) bool { return false }

//go:nosplit
func dct8ClearSpanOld(s *mspan) { s.dct8OldCount = 0 }

//go:nosplit
func dct8RecordSweptSpan(_ *mspan, _ uint16, _ bool) {}

//go:nosplit
func dct8IsMinorOld(_ *mspan, _ uintptr) bool { return false }

//go:nosplit
func dct8MergeOldMarks(_ *mspan) {}

func dct8MarkRootOldSpans(_ *gcWork, _ int) {}

func dct8ScanOldObject(_ uintptr, _ *mspan, _ *gcWork) {}
