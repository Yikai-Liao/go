// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.greenteagc

package runtime

import (
	"internal/goarch"
	"internal/goexperiment"
	"internal/runtime/atomic"
	"internal/runtime/gc"
	"internal/runtime/gc/scan"
	"unsafe"
)

const (
	dct8CardShift = 13 // 8 KiB page granularity (matches gc.PageShift)
	dct8CardBits  = 21 // 2 MiB direct-mapped card table covering 16 GiB modulo VA
	dct8CardLen   = 1 << dct8CardBits
	dct8CardMask  = dct8CardLen - 1

	// dct8MinorPeriod controls how many consecutive heap-triggered minor cycles
	// run per full major cycle (e.g., 8 => 7 minor cycles : 1 major cycle).
	dct8MinorPeriod = 8
)

// dct8Cards is the global 2 MiB direct-mapped byte card table updated inline
// by compiler-emitted 2-instruction stores (when GOEXPERIMENT=dct8gc) and
// runtime bulk pointer write barriers.
var dct8Cards [dct8CardLen]uint8

//go:nosplit
//go:nowritebarrierrec
func dct8MarkCard(addr uintptr) {
	dct8Cards[(addr>>dct8CardShift)&dct8CardMask] = 1
}

// dct8MarkCardRange marks all 8 KiB cards overlapped by [ptr, ptr+size).
// Referenced by compiler intrinsics for large OpMoveWB and runtime bulk barriers.
//
//go:linkname dct8MarkCardRange
//go:nosplit
//go:nowritebarrierrec
func dct8MarkCardRange(ptr unsafe.Pointer, size uintptr) {
	if size == 0 {
		return
	}
	start := uintptr(ptr) >> dct8CardShift
	end := (uintptr(ptr) + size - 1) >> dct8CardShift
	span := end - start
	if span >= dct8CardLen {
		span = dct8CardLen - 1
	}
	for i := uintptr(0); i <= span; i++ {
		dct8Cards[(start+i)&dct8CardMask] = 1
	}
}

// dct8ClearCards zeroes the global card table during STW mark termination
// right before mutators resume in _GCoff for the next allocation generation.
//
//go:nosplit
func dct8ClearCards() {
	if !goexperiment.DCT8GC {
		return
	}
	memclrNoHeapPointers(unsafe.Pointer(&dct8Cards[0]), unsafe.Sizeof(dct8Cards))
}

//go:nosplit
func dct8IsMinorCycle() bool {
	return work.dct8Minor
}

// dct8ShouldRunMinor decides during STW sweep termination whether the new GC
// cycle can run as a fast generational sticky-mark minor cycle.
func dct8ShouldRunMinor(trigger gcTrigger) bool {
	if !goexperiment.DCT8GC {
		return false
	}
	if trigger.kind != gcTriggerHeap || work.userForced || useCheckmark || work.goroutineLeak.enabled {
		return false
	}
	if debug.dct8minor == 0 || debug.gccheckmark > 0 || debug.checkfinalizers > 0 || debug.gcstoptheworld > 0 {
		return false
	}
	if work.dct8HadFinRevived.Load() != 0 {
		work.dct8HadFinRevived.Store(0)
		return false
	}
	if work.dct8MajorCooldown > 0 {
		work.dct8MajorCooldown--
		return false
	}
	cycles := work.cycles.Load()
	// Cycle 1 (the very first GC) is always a full major cycle; thereafter run
	// (dct8MinorPeriod - 1) minor cycles per 1 major cycle.
	return cycles > 1 && cycles%dct8MinorPeriod != 0
}

// dct8IsOldObj reports whether objIndex in span s survived the previous GC cycle
// (and is therefore sticky-retained during a minor cycle).
//
//go:nosplit
//go:nowritebarrierrec
func (s *mspan) dct8IsOldObj(objIndex uintptr) bool {
	oldCnt := s.dct8OldCount
	if oldCnt == 0 {
		return false
	}
	if oldCnt == s.nelems {
		return true
	}
	return s.allocBitsForIndex(objIndex).isMarked()
}

// dct8ClearSpanOld clears old-generation metadata on span s when newly allocated or freed.
//
//go:nosplit
//go:nowritebarrierrec
func dct8ClearSpanOld(s *mspan) {
	s.dct8OldCount = 0
	if !goexperiment.DCT8GC {
		return
	}
	arena, pageIdx, pageMask := pageIndexOf(s.base())
	if arena.pageOld[pageIdx]&pageMask != 0 {
		atomic.And8(&arena.pageOld[pageIdx], ^pageMask)
	}
	if arena.pageFullOld[pageIdx]&pageMask != 0 {
		atomic.And8(&arena.pageFullOld[pageIdx], ^pageMask)
	}
}

// dct8RecordSweptSpan updates span s's old-generation survivor metadata at the end of sweep.
//
//go:nosplit
//go:nowritebarrierrec
func dct8RecordSweptSpan(s *mspan, nalloc uint16, hadFinRevived bool) {
	if !goexperiment.DCT8GC {
		return
	}
	if hadFinRevived {
		work.dct8HadFinRevived.Store(1)
	}
	arena, pageIdx, pageMask := pageIndexOf(s.base())
	if nalloc == 0 {
		s.dct8OldCount = 0
		if arena.pageOld[pageIdx]&pageMask != 0 {
			atomic.And8(&arena.pageOld[pageIdx], ^pageMask)
		}
		if arena.pageFullOld[pageIdx]&pageMask != 0 {
			atomic.And8(&arena.pageFullOld[pageIdx], ^pageMask)
		}
		return
	}
	s.dct8OldCount = nalloc
	if arena.pageOld[pageIdx]&pageMask == 0 {
		atomic.Or8(&arena.pageOld[pageIdx], pageMask)
	}
	if nalloc == s.nelems {
		if arena.pageFullOld[pageIdx]&pageMask == 0 {
			atomic.Or8(&arena.pageFullOld[pageIdx], pageMask)
		}
	} else {
		if arena.pageFullOld[pageIdx]&pageMask != 0 {
			atomic.And8(&arena.pageFullOld[pageIdx], ^pageMask)
		}
	}
}

// dct8IsMinorOld reports during mspan.sweep whether objIndex survived via sticky
// old-generation retention in a minor GC cycle.
//
//go:nosplit
func dct8IsMinorOld(s *mspan, objIndex uintptr) bool {
	return goexperiment.DCT8GC && work.dct8WasMinor && s.dct8IsOldObj(objIndex)
}

// dct8MergeOldMarks merges sticky old-generation bits (s.allocBits) into
// s.gcmarkBits right after inline young marks have been moved and reset.
//
//go:nosplit
func dct8MergeOldMarks(s *mspan) {
	if !goexperiment.DCT8GC || !work.dct8WasMinor || s.dct8OldCount == 0 {
		return
	}
	nbytes := divRoundUp(uintptr(s.nelems), 8)
	for i := uintptr(0); i < nbytes; i++ {
		*s.gcmarkBits.bytep(i) |= *s.allocBits.bytep(i)
	}
	if rem := s.nelems % 8; rem != 0 {
		*s.gcmarkBits.bytep(nbytes - 1) &= (uint8(1) << rem) - 1
	}
}

// dct8MarkRootOldSpans processes sticky-old spans in one markArenas shard during a minor GC:
// 1. Marks arena.pageMarks so reclaimChunk preserves the span.
// 2. Credits sticky-old bytes to gcw.bytesMarked.
// 3. Skips clean old spans in O(1), and scans only dirty old objects/pages as remembered-set roots.
//
//go:nowritebarrier
func dct8MarkRootOldSpans(gcw *gcWork, shard int) {
	ai := mheap_.markArenas[shard/(pagesPerArena/pagesPerSpanRoot)]
	ha := mheap_.arenas[ai.l1()][ai.l2()]
	arenaPage := uint(uintptr(shard) * pagesPerSpanRoot % pagesPerArena)

	oldSlice := ha.pageOld[arenaPage/8 : arenaPage/8+pagesPerSpanRoot/8]
	var skippedScan uint64

	for i := range oldSlice {
		bits := oldSlice[i]
		if bits == 0 {
			continue
		}
		pByteIdx := arenaPage/8 + uint(i)
		// Preserve all old spans from empty-span reclamation in one byte OR!
		if ha.pageMarks[pByteIdx]&bits != bits {
			atomic.Or8(&ha.pageMarks[pByteIdx], bits)
		}

		for b := bits; b != 0; b &= b - 1 {
			j := uint( trailingZeros8(b) )
			s := ha.spans[arenaPage+uint(i)*8+j]
			oldCnt := s.dct8OldCount
			if oldCnt == 0 {
				continue
			}

			oldBytes := uint64(oldCnt) * uint64(s.elemsize)
			gcw.bytesMarked += oldBytes

			if s.spanclass.noscan() {
				continue
			}

			base := s.base()
			if s.npages == 1 {
				if dct8Cards[(base>>dct8CardShift)&dct8CardMask] == 0 {
					skippedScan += oldBytes
					continue
				}
				dct8ScanDirtyOldSpan1Page(s, gcw)
			} else if s.spanclass.sizeclass() != 0 {
				dirty := false
				for pg := uintptr(0); pg < s.npages; pg++ {
					if dct8Cards[((base+pg*pageSize)>>dct8CardShift)&dct8CardMask] != 0 {
						dirty = true
						break
					}
				}
				if !dirty {
					skippedScan += oldBytes
					continue
				}
				dct8ScanDirtyOldMultiPageSmall(s, gcw)
			} else {
				skippedScan += dct8ScanDirtyOldLargeSpan(s, gcw)
			}
		}
	}

	if skippedScan != 0 {
		work.dct8SkippedScan.Add(int64(skippedScan))
	}
}

//go:nosplit
func trailingZeros8(x uint8) int {
	// Small inline de Bruijn / bit check to avoid importing math/bits in runtime.
	switch {
	case x&1 != 0:
		return 0
	case x&2 != 0:
		return 1
	case x&4 != 0:
		return 2
	case x&8 != 0:
		return 3
	case x&16 != 0:
		return 4
	case x&32 != 0:
		return 5
	case x&64 != 0:
		return 6
	default:
		return 7
	}
}

//go:nowritebarrier
func dct8ScanDirtyOldSpan1Page(s *mspan, gcw *gcWork) {
	base := s.base()
	nelems := s.nelems
	nbytes := divRoundUp(uintptr(nelems), 8)

	var oldMask gc.ObjMask
	abits := unsafe.Slice(s.allocBits.bytep(0), nbytes)
	dstBytes := (*[unsafe.Sizeof(oldMask)]byte)(unsafe.Pointer(&oldMask))[:nbytes]
	copy(dstBytes, abits)
	if rem := nelems % 8; rem != 0 {
		dstBytes[nbytes-1] &= (uint8(1) << rem) - 1
	}

	if gcUsesSpanInlineMarkBits(s.elemsize) &&
		scan.HasFastScanSpanPacked() &&
		s.elemsize <= 64 &&
		(s.elemsize&(s.elemsize-1)) == 0 &&
		int(s.dct8OldCount) >= int(nelems/4) {
		nptrs := scan.ScanSpanPacked(
			unsafe.Pointer(base),
			&gcw.ptrBuf[0],
			&oldMask,
			uintptr(s.spanclass.sizeclass()),
			spanPtrMaskUnsafe(base),
		)
		gcw.heapScanWork += int64(s.dct8OldCount) * int64(s.elemsize)
		dct8GreyPtrSlice(gcw.ptrBuf[:nptrs], gcw)
		return
	}

	if heapBitsInSpan(s.elemsize) {
		scanObjectsSmall(base, s.elemsize, nelems, gcw, &oldMask)
		return
	}

	for idx := uintptr(0); idx < uintptr(nelems); idx++ {
		if oldMask[idx/goarch.PtrBits]&(uintptr(1)<<(idx%goarch.PtrBits)) != 0 {
			dct8ScanOldObject(base+idx*s.elemsize, s, gcw)
		}
	}
}

//go:nowritebarrier
func dct8ScanDirtyOldMultiPageSmall(s *mspan, gcw *gcWork) {
	base := s.base()
	elemsize := s.elemsize
	nelems := uintptr(s.nelems)
	for idx := uintptr(0); idx < nelems; idx++ {
		if !s.allocBitsForIndex(idx).isMarked() {
			continue
		}
		b := base + idx*elemsize
		firstPage := b >> dct8CardShift
		lastPage := (b + elemsize - 1) >> dct8CardShift
		dirty := false
		for pg := firstPage; pg <= lastPage; pg++ {
			if dct8Cards[pg&dct8CardMask] != 0 {
				dirty = true
				break
			}
		}
		if dirty {
			dct8ScanOldObject(b, s, gcw)
		} else {
			work.dct8SkippedScan.Add(int64(elemsize))
		}
	}
}

// dct8ScanDirtyOldLargeSpan scans only the dirty 8 KiB card pages of a large
// pointer-containing old object, returning the skipped clean bytes.
//
//go:nowritebarrier
func dct8ScanDirtyOldLargeSpan(s *mspan, gcw *gcWork) uint64 {
	base := s.base()
	limit := base + s.elemsize
	npages := s.npages
	var skipped uint64

	tp0 := s.typePointersOfUnchecked(base)
	pg := uintptr(0)
	for pg < npages {
		pgStart := base + pg*pageSize
		if pgStart >= limit {
			break
		}
		if dct8Cards[(pgStart>>dct8CardShift)&dct8CardMask] == 0 {
			pgEnd := min(pgStart+pageSize, limit)
			skipped += uint64(pgEnd - pgStart)
			pg++
			continue
		}
		// Coalesce contiguous run of dirty pages.
		runStart := pgStart
		pg++
		for pg < npages {
			nextStart := base + pg*pageSize
			if nextStart >= limit || dct8Cards[(nextStart>>dct8CardShift)&dct8CardMask] == 0 {
				break
			}
			pg++
		}
		runEnd := min(base+pg*pageSize, limit)
		tp := tp0.fastForward(runStart-tp0.addr, runEnd)
		for {
			var addr uintptr
			if tp, addr = tp.nextFast(); addr == 0 {
				if tp, addr = tp.next(runEnd); addr == 0 {
					break
				}
			}
			if addr >= runEnd {
				break
			}
			val := *(*uintptr)(unsafe.Pointer(addr))
			if val != 0 && val-base >= s.elemsize {
				if !tryDeferToSpanScan(val, gcw) {
					if obj, span, objIndex := findObject(val, base, addr-base); obj != 0 {
						greyobject(obj, base, addr-base, span, gcw, objIndex)
					}
				}
			}
		}
		gcw.heapScanWork += int64(runEnd - runStart)
	}
	return skipped
}

// dct8ScanOldObject scans an old object without re-crediting gcw.bytesMarked.
//
//go:nowritebarrier
func dct8ScanOldObject(b uintptr, s *mspan, gcw *gcWork) {
	n := s.elemsize
	tp := s.typePointersOfUnchecked(b)
	var scanSize uintptr
	for {
		var addr uintptr
		if tp, addr = tp.nextFast(); addr == 0 {
			if tp, addr = tp.next(b + n); addr == 0 {
				break
			}
		}
		scanSize = addr - b + goarch.PtrSize
		val := *(*uintptr)(unsafe.Pointer(addr))
		if val != 0 && val-b >= n {
			if !tryDeferToSpanScan(val, gcw) {
				if obj, span, objIndex := findObject(val, b, addr-b); obj != 0 {
					greyobject(obj, b, addr-b, span, gcw, objIndex)
				}
			}
		}
	}
	gcw.heapScanWork += int64(scanSize)
}

// dct8GreyPtrSlice processes a slice of dereferenced non-nil pointers using
// DCT8's single-entry BatchMarkAcc target-span cache to coalesce consecutive
// sibling pointers in the same 8 KiB span into a single arena lookup & acquire.
//
//go:nowritebarrier
func dct8GreyPtrSlice(ptrs []uintptr, gcw *gcWork) {
	if useCheckmark {
		for _, p := range ptrs {
			if obj, span, objIndex := findObject(p, 0, 0); obj != 0 {
				greyobject(obj, 0, 0, span, gcw, objIndex)
			}
		}
		return
	}

	isMinor := goexperiment.DCT8GC && work.dct8Minor

	var (
		cachedBase     uintptr = ^uintptr(0)
		cachedImb      *spanInlineMarkBits
		cachedSpan     *mspan
		cachedDivMagic uint64
		cachedElemSize uint64
		cachedNoscan   bool
		cachedHasOld   bool
		cachedDirty    bool
		cachedMany     bool
		cachedRepIdx   uint16
	)

	flushCached := func() {
		if cachedDirty && !cachedNoscan {
			var acquired bool
			if cachedMany {
				acquired = cachedImb.owned.or(spanScanManyMark) == spanScanUnowned
			} else {
				acquired = cachedImb.tryAcquire()
			}
			if acquired {
				if gcw.spanq.put(makeObjPtr(cachedBase, cachedRepIdx)) {
					if gcphase == _GCmark {
						if !work.spanqMask.read(uint32(gcw.id)) {
							work.spanqMask.set(gcw.id)
						}
						gcw.mayNeedWorker = true
					}
					gcw.flushedWork = true
				}
			}
		}
		cachedDirty = false
		cachedMany = false
	}

	for _, p := range ptrs {
		if (p ^ cachedBase) < gc.PageSize {
			objIndex := uint16((uint64(p-cachedBase) * cachedDivMagic) >> 32)
			if cachedHasOld && cachedSpan.allocBitsForIndex(uintptr(objIndex)).isMarked() {
				continue
			}
			idx, mask := objIndex/8, uint8(1)<<(objIndex%8)
			if atomic.Load8(&cachedImb.marks[idx])&mask != 0 {
				continue
			}
			atomic.Or8(&cachedImb.marks[idx], mask)
			if cachedNoscan {
				gcw.bytesMarked += cachedElemSize
			} else if !cachedDirty {
				cachedDirty = true
				cachedMany = false
				cachedRepIdx = objIndex
			} else {
				cachedMany = true
			}
			continue
		}

		flushCached()

		ha := heapArenaOf(p)
		if ha == nil {
			continue
		}
		arenaPage := (p / pageSize) % pagesPerArena
		pageIdx := arenaPage / 8
		pageMask := byte(1 << (arenaPage % 8))

		if isMinor && ha.pageFullOld[pageIdx]&pageMask != 0 {
			continue
		}

		if ha.pageUseSpanInlineMarkBits[pageIdx]&pageMask != 0 {
			base := alignDown(p, gc.PageSize)
			imb := spanInlineMarkBitsFromBase(base)
			sc := imb.class.sizeclass()
			divMagic := uint64(gc.SizeClassToDivMagic[sc])
			hasOld := isMinor && ha.pageOld[pageIdx]&pageMask != 0
			var sp *mspan
			if hasOld {
				sp = ha.spans[arenaPage]
			}

			cachedBase = base
			cachedImb = imb
			cachedSpan = sp
			cachedDivMagic = divMagic
			cachedElemSize = uint64(gc.SizeClassToSize[sc])
			cachedNoscan = imb.class.noscan()
			cachedHasOld = hasOld

			objIndex := uint16((uint64(p-base) * divMagic) >> 32)
			if hasOld && sp.allocBitsForIndex(uintptr(objIndex)).isMarked() {
				continue
			}
			idx, mask := objIndex/8, uint8(1)<<(objIndex%8)
			if atomic.Load8(&imb.marks[idx])&mask != 0 {
				continue
			}
			atomic.Or8(&imb.marks[idx], mask)
			if cachedNoscan {
				gcw.bytesMarked += cachedElemSize
			} else {
				cachedDirty = true
				cachedMany = false
				cachedRepIdx = objIndex
			}
			continue
		}

		cachedBase = ^uintptr(0)
		if obj, span, objIndex := findObject(p, 0, 0); obj != 0 {
			greyobject(obj, 0, 0, span, gcw, objIndex)
		}
	}

	flushCached()
}
