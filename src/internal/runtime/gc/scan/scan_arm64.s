// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build arm64

#include "textflag.h"

// func andPtrMaskNEON(dst, a, b *uintptr)
// Computes 128-byte (1024-bit) bitwise AND: dst[0..15] = a[0..15] & b[0..15] using ARM64 NEON.
TEXT ·andPtrMaskNEON(SB), NOSPLIT, $0-24
	MOVD	dst+0(FP), R0
	MOVD	a+8(FP), R1
	MOVD	b+16(FP), R2

	VLD1.P	64(R1), [V0.B16, V1.B16, V2.B16, V3.B16]
	VLD1.P	64(R2), [V4.B16, V5.B16, V6.B16, V7.B16]
	VAND	V0.B16, V4.B16, V0.B16
	VAND	V1.B16, V5.B16, V1.B16
	VAND	V2.B16, V6.B16, V2.B16
	VAND	V3.B16, V7.B16, V3.B16
	VST1.P	[V0.B16, V1.B16, V2.B16, V3.B16], 64(R0)

	VLD1	(R1), [V0.B16, V1.B16, V2.B16, V3.B16]
	VLD1	(R2), [V4.B16, V5.B16, V6.B16, V7.B16]
	VAND	V0.B16, V4.B16, V0.B16
	VAND	V1.B16, V5.B16, V1.B16
	VAND	V2.B16, V6.B16, V2.B16
	VAND	V3.B16, V7.B16, V3.B16
	VST1	[V0.B16, V1.B16, V2.B16, V3.B16], (R0)
	RET

// func scanMaskedWordsARM64(mem unsafe.Pointer, bufp *uintptr, scanMask *uintptr) int32
// Gathers all non-zero pointer words from an 8 KiB page selected by 1024-bit scanMask
// using 4-way superscalar independent loads and branchless CSEL compaction.
TEXT ·scanMaskedWordsARM64(SB), NOSPLIT, $0-28
	MOVD	mem+0(FP), R0       // R0 = current 512B chunk base in mem
	MOVD	bufp+8(FP), R1      // R1 = original bufp start
	MOVD	R1, R2              // R2 = current write cursor in bufp
	MOVD	scanMask+16(FP), R3 // R3 = mask cursor
	ADD	$128, R3, R4        // R4 = end of 16 uint64 mask words
	MOVD	$8, R5              // R5 = constant 8 (sizeof uintptr)

	PCALIGN	$32
chunk_loop:
	MOVD.P	8(R3), R6           // R6 = *scanMask++
	CBZ	R6, next_chunk

	// Unrolled 4-way independent load + branchless non-nil compact loop
quad_loop:
	RBIT	R6, R7
	CLZ	R7, R7              // b0
	SUB	$1, R6, R11
	ANDS	R11, R6, R6
	BEQ	rem_1

	RBIT	R6, R8
	CLZ	R8, R8              // b1
	SUB	$1, R6, R11
	ANDS	R11, R6, R6
	BEQ	rem_2

	RBIT	R6, R9
	CLZ	R9, R9              // b2
	SUB	$1, R6, R11
	ANDS	R11, R6, R6
	BEQ	rem_3

	RBIT	R6, R10
	CLZ	R10, R10            // b3
	SUB	$1, R6, R11
	AND	R11, R6, R6

	// Issue 4 independent loads across Apple M4's 4 L1D load pipes
	MOVD	(R0)(R7<<3), R12
	MOVD	(R0)(R8<<3), R13
	MOVD	(R0)(R9<<3), R14
	MOVD	(R0)(R10<<3), R15

	MOVD	R12, (R2)
	CMP	$0, R12
	CSEL	NE, R5, ZR, R16
	ADD	R16, R2, R2

	MOVD	R13, (R2)
	CMP	$0, R13
	CSEL	NE, R5, ZR, R16
	ADD	R16, R2, R2

	MOVD	R14, (R2)
	CMP	$0, R14
	CSEL	NE, R5, ZR, R16
	ADD	R16, R2, R2

	MOVD	R15, (R2)
	CMP	$0, R15
	CSEL	NE, R5, ZR, R16
	ADD	R16, R2, R2

	CBNZ	R6, quad_loop
	JMP	next_chunk

rem_3:
	MOVD	(R0)(R7<<3), R12
	MOVD	(R0)(R8<<3), R13
	MOVD	(R0)(R9<<3), R14

	MOVD	R12, (R2)
	CMP	$0, R12
	CSEL	NE, R5, ZR, R16
	ADD	R16, R2, R2

	MOVD	R13, (R2)
	CMP	$0, R13
	CSEL	NE, R5, ZR, R16
	ADD	R16, R2, R2

	MOVD	R14, (R2)
	CMP	$0, R14
	CSEL	NE, R5, ZR, R16
	ADD	R16, R2, R2
	JMP	next_chunk

rem_2:
	MOVD	(R0)(R7<<3), R12
	MOVD	(R0)(R8<<3), R13

	MOVD	R12, (R2)
	CMP	$0, R12
	CSEL	NE, R5, ZR, R16
	ADD	R16, R2, R2

	MOVD	R13, (R2)
	CMP	$0, R13
	CSEL	NE, R5, ZR, R16
	ADD	R16, R2, R2
	JMP	next_chunk

rem_1:
	MOVD	(R0)(R7<<3), R12
	MOVD	R12, (R2)
	CMP	$0, R12
	CSEL	NE, R5, ZR, R16
	ADD	R16, R2, R2

next_chunk:
	ADD	$512, R0, R0
	CMP	R4, R3
	BLO	chunk_loop

	SUB	R1, R2, R2
	LSR	$3, R2, R2
	MOVW	R2, ret+24(FP)
	RET

// func FilterNilNEON(bufp *uintptr, n int32) int32
// Compacts non-zero uintptrs in bufp[0:n] using 4-wide LDP + branchless CSEL.
TEXT ·FilterNilNEON(SB), NOSPLIT, $0-20
	MOVD	bufp+0(FP), R0      // R0 = read cursor
	MOVW	n+8(FP), R1         // R1 = count (sign-extended)
	CMPW	$0, R1
	BLE	empty
	MOVD	R0, R2              // R2 = base
	MOVD	R0, R3              // R3 = write cursor
	MOVD	$8, R5

	SUBS	$4, R1, R1
	BLT	tail_prep

	PCALIGN	$32
vec_loop:
	LDP.P	32(R0), (R6, R7)
	LDP	-16(R0), (R8, R9)

	MOVD	R6, (R3)
	CMP	$0, R6
	CSEL	NE, R5, ZR, R10
	ADD	R10, R3, R3

	MOVD	R7, (R3)
	CMP	$0, R7
	CSEL	NE, R5, ZR, R10
	ADD	R10, R3, R3

	MOVD	R8, (R3)
	CMP	$0, R8
	CSEL	NE, R5, ZR, R10
	ADD	R10, R3, R3

	MOVD	R9, (R3)
	CMP	$0, R9
	CSEL	NE, R5, ZR, R10
	ADD	R10, R3, R3

	SUBS	$4, R1, R1
	BGE	vec_loop

tail_prep:
	ADD	$4, R1, R1
	CBZ	R1, done

tail_loop:
	MOVD.P	8(R0), R6
	MOVD	R6, (R3)
	CMP	$0, R6
	CSEL	NE, R5, ZR, R10
	ADD	R10, R3, R3
	SUBS	$1, R1, R1
	BGT	tail_loop

done:
	SUB	R2, R3, R3
	LSR	$3, R3, R3
	MOVW	R3, ret+16(FP)
	RET

empty:
	MOVW	ZR, ret+16(FP)
	RET
