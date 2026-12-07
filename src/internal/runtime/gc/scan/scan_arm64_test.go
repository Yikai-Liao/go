// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build arm64

package scan_test

import (
	"internal/runtime/gc/scan"
	"testing"
)

func TestExpandARM64(t *testing.T) {
	testExpand(t, scan.ExpandARM64)
}

func TestScanSpanPackedARM64(t *testing.T) {
	testScanSpanPacked(t, scan.ScanSpanPackedARM64)
}

func TestFilterNilARM64(t *testing.T) {
	runTestFilterNil(t, scan.FilterNilNEON)
}

func filterNilPlatform() func(*uintptr, int32) int32 {
	return scan.FilterNilNEON
}
