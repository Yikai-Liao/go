// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build arm64

package scan

import (
	"internal/goarch"
	"internal/runtime/gc"
	"internal/runtime/sys"
	"unsafe"
)

func HasFastScanSpanPacked() bool {
	return true
}

// Lookup tables for O(1) branchless bit-expansion on power-of-2 object sizes.
// Total .rodata footprint: 512B + 1024B + 2048B = 3.5 KiB (stays hot in L1D).
var (
	expandLUT2 = func() [256]uint16 {
		var t [256]uint16
		for b := range 256 {
			var v uint16
			for k := range 8 {
				if b&(1<<k) != 0 {
					v |= 0b11 << (2 * k)
				}
			}
			t[b] = v
		}
		return t
	}()

	expandLUT4 = func() [256]uint32 {
		var t [256]uint32
		for b := range 256 {
			var v uint32
			for k := range 8 {
				if b&(1<<k) != 0 {
					v |= 0b1111 << (4 * k)
				}
			}
			t[b] = v
		}
		return t
	}()

	expandLUT8 = func() [256]uint64 {
		var t [256]uint64
		for b := range 256 {
			var v uint64
			for k := range 8 {
				if b&(1<<k) != 0 {
					v |= 0xff << (8 * k)
				}
			}
			t[b] = v
		}
		return t
	}()
)

// ExpandARM64 expands each set bit in packed into f consecutive bits in unpacked,
// where f = SizeClassToSize[sizeClass] / 8.
func ExpandARM64(sizeClass int, packed *gc.ObjMask, unpacked *gc.PtrMask) {
	size := uintptr(gc.SizeClassToSize[sizeClass])
	f := size / goarch.PtrSize
	switch f {
	case 1:
		for i := range 16 {
			unpacked[i] = packed[i]
		}
	case 2:
		for i := range 8 {
			w := uint64(packed[i])
			if w == 0 {
				unpacked[2*i] = 0
				unpacked[2*i+1] = 0
				continue
			}
			lo := uint64(expandLUT2[byte(w)]) |
				(uint64(expandLUT2[byte(w>>8)]) << 16) |
				(uint64(expandLUT2[byte(w>>16)]) << 32) |
				(uint64(expandLUT2[byte(w>>24)]) << 48)
			hi := uint64(expandLUT2[byte(w>>32)]) |
				(uint64(expandLUT2[byte(w>>40)]) << 16) |
				(uint64(expandLUT2[byte(w>>48)]) << 32) |
				(uint64(expandLUT2[byte(w>>56)]) << 48)
			unpacked[2*i] = uintptr(lo)
			unpacked[2*i+1] = uintptr(hi)
		}
	case 4:
		for i := range 4 {
			w := uint64(packed[i])
			if w == 0 {
				unpacked[4*i] = 0
				unpacked[4*i+1] = 0
				unpacked[4*i+2] = 0
				unpacked[4*i+3] = 0
				continue
			}
			unpacked[4*i] = uintptr(uint64(expandLUT4[byte(w)]) | (uint64(expandLUT4[byte(w>>8)]) << 32))
			unpacked[4*i+1] = uintptr(uint64(expandLUT4[byte(w>>16)]) | (uint64(expandLUT4[byte(w>>24)]) << 32))
			unpacked[4*i+2] = uintptr(uint64(expandLUT4[byte(w>>32)]) | (uint64(expandLUT4[byte(w>>40)]) << 32))
			unpacked[4*i+3] = uintptr(uint64(expandLUT4[byte(w>>48)]) | (uint64(expandLUT4[byte(w>>56)]) << 32))
		}
	case 8:
		for i := range 2 {
			w := uint64(packed[i])
			if w == 0 {
				clear(unpacked[8*i : 8*i+8])
				continue
			}
			unpacked[8*i+0] = uintptr(expandLUT8[byte(w)])
			unpacked[8*i+1] = uintptr(expandLUT8[byte(w>>8)])
			unpacked[8*i+2] = uintptr(expandLUT8[byte(w>>16)])
			unpacked[8*i+3] = uintptr(expandLUT8[byte(w>>24)])
			unpacked[8*i+4] = uintptr(expandLUT8[byte(w>>32)])
			unpacked[8*i+5] = uintptr(expandLUT8[byte(w>>40)])
			unpacked[8*i+6] = uintptr(expandLUT8[byte(w>>48)])
			unpacked[8*i+7] = uintptr(expandLUT8[byte(w>>56)])
		}
	default:
		var out gc.PtrMask
		nObj := uintptr(gc.SizeClassToNPages[sizeClass]) * gc.PageSize / size
		nWords := (nObj + 63) / 64
		ones := ^uint64(0) >> (64 - f)
		for m := range nWords {
			w := uint64(packed[m])
			for w != 0 {
				k := uintptr(sys.TrailingZeros64(w))
				w &= w - 1
				objIdx := m*64 + k
				if objIdx >= nObj {
					break
				}
				bitPos := objIdx * f
				wi := bitPos >> 6
				sh := bitPos & 63
				out[wi] |= uintptr(ones << sh)
				if sh+f > 64 && wi+1 < 16 {
					out[wi+1] |= uintptr(ones >> (64 - sh))
				}
			}
		}
		*unpacked = out
	}
}

func ScanSpanPacked(mem unsafe.Pointer, bufp *uintptr, objMarks *gc.ObjMask, sizeClass uintptr, ptrMask *gc.PtrMask) (count int32) {
	return ScanSpanPackedARM64(mem, bufp, objMarks, sizeClass, ptrMask)
}

func ScanSpanPackedARM64(mem unsafe.Pointer, bufp *uintptr, objMarks *gc.ObjMask, sizeClass uintptr, ptrMask *gc.PtrMask) (count int32) {
	var scanMask gc.PtrMask
	size := uintptr(gc.SizeClassToSize[sizeClass])
	f := size / goarch.PtrSize

	switch f {
	case 1:
		andPtrMaskNEON(&scanMask[0], (*uintptr)(unsafe.Pointer(&objMarks[0])), &ptrMask[0])
	case 2:
		for i := range 8 {
			w := uint64(objMarks[i])
			if w == 0 {
				continue
			}
			lo := uint64(expandLUT2[byte(w)]) |
				(uint64(expandLUT2[byte(w>>8)]) << 16) |
				(uint64(expandLUT2[byte(w>>16)]) << 32) |
				(uint64(expandLUT2[byte(w>>24)]) << 48)
			hi := uint64(expandLUT2[byte(w>>32)]) |
				(uint64(expandLUT2[byte(w>>40)]) << 16) |
				(uint64(expandLUT2[byte(w>>48)]) << 32) |
				(uint64(expandLUT2[byte(w>>56)]) << 48)
			scanMask[2*i] = uintptr(lo) & ptrMask[2*i]
			scanMask[2*i+1] = uintptr(hi) & ptrMask[2*i+1]
		}
	case 4:
		for i := range 4 {
			w := uint64(objMarks[i])
			if w == 0 {
				continue
			}
			scanMask[4*i] = uintptr(uint64(expandLUT4[byte(w)])|(uint64(expandLUT4[byte(w>>8)])<<32)) & ptrMask[4*i]
			scanMask[4*i+1] = uintptr(uint64(expandLUT4[byte(w>>16)])|(uint64(expandLUT4[byte(w>>24)])<<32)) & ptrMask[4*i+1]
			scanMask[4*i+2] = uintptr(uint64(expandLUT4[byte(w>>32)])|(uint64(expandLUT4[byte(w>>40)])<<32)) & ptrMask[4*i+2]
			scanMask[4*i+3] = uintptr(uint64(expandLUT4[byte(w>>48)])|(uint64(expandLUT4[byte(w>>56)])<<32)) & ptrMask[4*i+3]
		}
	case 8:
		for i := range 2 {
			w := uint64(objMarks[i])
			if w == 0 {
				continue
			}
			scanMask[8*i+0] = uintptr(expandLUT8[byte(w)]) & ptrMask[8*i+0]
			scanMask[8*i+1] = uintptr(expandLUT8[byte(w>>8)]) & ptrMask[8*i+1]
			scanMask[8*i+2] = uintptr(expandLUT8[byte(w>>16)]) & ptrMask[8*i+2]
			scanMask[8*i+3] = uintptr(expandLUT8[byte(w>>24)]) & ptrMask[8*i+3]
			scanMask[8*i+4] = uintptr(expandLUT8[byte(w>>32)]) & ptrMask[8*i+4]
			scanMask[8*i+5] = uintptr(expandLUT8[byte(w>>40)]) & ptrMask[8*i+5]
			scanMask[8*i+6] = uintptr(expandLUT8[byte(w>>48)]) & ptrMask[8*i+6]
			scanMask[8*i+7] = uintptr(expandLUT8[byte(w>>56)]) & ptrMask[8*i+7]
		}
	default:
		nObj := uintptr(gc.SizeClassToNPages[sizeClass]) * gc.PageSize / size
		nWords := (nObj + 63) / 64
		ones := ^uint64(0) >> (64 - f)
		any := false
		for m := range nWords {
			w := uint64(objMarks[m])
			if w == 0 {
				continue
			}
			any = true
			for w != 0 {
				k := uintptr(sys.TrailingZeros64(w))
				w &= w - 1
				objIdx := m*64 + k
				if objIdx >= nObj {
					break
				}
				bitPos := objIdx * f
				wi := bitPos >> 6
				sh := bitPos & 63
				scanMask[wi] |= uintptr(ones << sh)
				if sh+f > 64 && wi+1 < 16 {
					scanMask[wi+1] |= uintptr(ones >> (64 - sh))
				}
			}
		}
		if !any {
			return 0
		}
		andPtrMaskNEON(&scanMask[0], &scanMask[0], &ptrMask[0])
	}

	return scanMaskedWordsARM64(mem, bufp, &scanMask[0])
}

//go:noescape
func andPtrMaskNEON(dst, a, b *uintptr)

//go:noescape
func scanMaskedWordsARM64(mem unsafe.Pointer, bufp *uintptr, scanMask *uintptr) int32
