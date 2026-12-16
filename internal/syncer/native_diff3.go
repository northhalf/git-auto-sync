package syncer

import (
	"bytes"
	"slices"
	"strings"
)

const maxDiffEditDistance = 2048

type editHunk struct {
	baseStart int
	baseEnd   int
	repl      []string
}

// @description    Performs a pure-Go line-based 3-way text merge.
//
// merge3Text checks for binary NUL bytes first, splits base, ours, and theirs into lines while
// preserving line endings, computes edit hunks against base, and merges non-overlapping or
// identical overlapping edits cleanly. Differing overlapping edits or binary inputs report
// conflict = true without returning conflict markers so automated rebase can abort cleanly.
//
// @param           base    "common ancestor file content"
//
// @param           ours    "target branch (rebased onto) file content"
//
// @param           theirs  "replayed commit file content"
//
// @return          []byte  "merged content when conflict is false"
//
// @return          bool    "true when inputs are binary or edits conflict"
func merge3Text(base, ours, theirs []byte) ([]byte, bool) {
	if bytes.Equal(ours, theirs) {
		return append([]byte(nil), ours...), false
	}
	if bytes.Equal(base, ours) {
		return append([]byte(nil), theirs...), false
	}
	if bytes.Equal(base, theirs) {
		return append([]byte(nil), ours...), false
	}
	if isBinarySample(base) || isBinarySample(ours) || isBinarySample(theirs) {
		return nil, true
	}

	baseLines := splitLinesPreserve(string(base))
	oursLines := splitLinesPreserve(string(ours))
	theirsLines := splitLinesPreserve(string(theirs))

	oursHunks, ok := diffHunks(baseLines, oursLines)
	if !ok {
		return nil, true
	}
	theirsHunks, ok := diffHunks(baseLines, theirsLines)
	if !ok {
		return nil, true
	}

	var out []string
	basePos := 0
	oi, ti := 0, 0

	for oi < len(oursHunks) && ti < len(theirsHunks) {
		oh := oursHunks[oi]
		th := theirsHunks[ti]

		if oh.baseEnd < th.baseStart || (oh.baseEnd == th.baseStart && oh.baseStart < oh.baseEnd && th.baseStart < th.baseEnd) ||
			(oh.baseStart < th.baseStart && oh.baseEnd == th.baseStart) {
			out = append(out, baseLines[basePos:oh.baseStart]...)
			out = append(out, oh.repl...)
			basePos = oh.baseEnd
			oi++
			continue
		}
		if th.baseEnd < oh.baseStart || (th.baseEnd == oh.baseStart && th.baseStart < th.baseEnd && oh.baseStart < oh.baseEnd) ||
			(th.baseStart < oh.baseStart && th.baseEnd == oh.baseStart) {
			out = append(out, baseLines[basePos:th.baseStart]...)
			out = append(out, th.repl...)
			basePos = th.baseEnd
			ti++
			continue
		}

		// Expand overlapping cluster across both sides.
		clusterStart := min(oh.baseStart, th.baseStart)
		clusterEnd := max(oh.baseEnd, th.baseEnd)
		oStart, tStart := oi, ti
		for oi < len(oursHunks) || ti < len(theirsHunks) {
			advanced := false
			for oi < len(oursHunks) && (oursHunks[oi].baseStart < clusterEnd ||
				(oursHunks[oi].baseStart == clusterEnd && oursHunks[oi].baseStart == oursHunks[oi].baseEnd &&
					ti < len(theirsHunks) && theirsHunks[ti].baseStart == clusterEnd)) {
				if oursHunks[oi].baseEnd > clusterEnd {
					clusterEnd = oursHunks[oi].baseEnd
				}
				oi++
				advanced = true
			}
			for ti < len(theirsHunks) && (theirsHunks[ti].baseStart < clusterEnd ||
				(theirsHunks[ti].baseStart == clusterEnd && theirsHunks[ti].baseStart == theirsHunks[ti].baseEnd &&
					oi > oStart && oursHunks[oi-1].baseEnd == clusterEnd)) {
				if theirsHunks[ti].baseEnd > clusterEnd {
					clusterEnd = theirsHunks[ti].baseEnd
				}
				ti++
				advanced = true
			}
			if !advanced {
				break
			}
		}

		resO := applyHunks(baseLines, clusterStart, clusterEnd, oursHunks[oStart:oi])
		resT := applyHunks(baseLines, clusterStart, clusterEnd, theirsHunks[tStart:ti])
		if !slices.Equal(resO, resT) {
			return nil, true
		}
		out = append(out, baseLines[basePos:clusterStart]...)
		out = append(out, resO...)
		basePos = clusterEnd
	}

	for oi < len(oursHunks) {
		oh := oursHunks[oi]
		out = append(out, baseLines[basePos:oh.baseStart]...)
		out = append(out, oh.repl...)
		basePos = oh.baseEnd
		oi++
	}
	for ti < len(theirsHunks) {
		th := theirsHunks[ti]
		out = append(out, baseLines[basePos:th.baseStart]...)
		out = append(out, th.repl...)
		basePos = th.baseEnd
		ti++
	}
	out = append(out, baseLines[basePos:]...)

	return []byte(strings.Join(out, "")), false
}

// @description    Applies non-overlapping hunks within [start, end) to produce replacement lines.
//
// @param           baseLines  "full base line slice"
//
// @param           start      "inclusive base start index"
//
// @param           end        "exclusive base end index"
//
// @param           hunks      "sorted hunks lying inside [start, end)"
//
// @return          []string   "resulting lines for the span"
func applyHunks(baseLines []string, start, end int, hunks []editHunk) []string {
	var out []string
	pos := start
	for _, h := range hunks {
		if h.baseStart > pos {
			out = append(out, baseLines[pos:h.baseStart]...)
		}
		out = append(out, h.repl...)
		pos = h.baseEnd
	}
	if pos < end {
		out = append(out, baseLines[pos:end]...)
	}
	return out
}

// @description    Checks up to the first 8 KB of data for a NUL byte indicating binary content.
//
// @param           data  "raw file bytes"
//
// @return          bool  "true when data appears binary"
func isBinarySample(data []byte) bool {
	if len(data) > 8192 {
		data = data[:8192]
	}
	return bytes.IndexByte(data, 0) >= 0
}

// @description    Splits text into lines while keeping each line's trailing newline sequence.
//
// @param           s         "raw text"
//
// @return          []string  "slice of lines whose concatenation equals s"
func splitLinesPreserve(s string) []string {
	if s == "" {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// @description    Computes minimal base->target line replacement hunks using Myers' diff algorithm.
//
// diffHunks bounds edit distance by maxDiffEditDistance to avoid unbounded memory allocation on
// large divergent files on constrained mobile devices.
//
// @param           base    "base lines"
//
// @param           target  "modified lines"
//
// @return          []editHunk  "ordered list of edit hunks"
//
// @return          bool        "false when edit distance exceeds maxDiffEditDistance"
func diffHunks(base, target []string) ([]editHunk, bool) {
	n := len(base)
	m := len(target)
	maxD := n + m
	if maxD > maxDiffEditDistance {
		maxD = maxDiffEditDistance
	}
	offset := maxD
	v := make([]int, 2*offset+1)
	trace := make([][]int, 0, maxD+1)

	for d := 0; d <= maxD; d++ {
		snap := make([]int, len(v))
		copy(snap, v)
		trace = append(trace, snap)
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
				x = v[offset+k+1]
			} else {
				x = v[offset+k-1] + 1
			}
			y := x - k
			for x < n && y < m && base[x] == target[y] {
				x++
				y++
			}
			v[offset+k] = x
			if x >= n && y >= m {
				return extractHunks(base, target, trace, d, offset), true
			}
		}
	}
	return nil, false
}

// @description    Backtracks a Myers diff trace into grouped editHunk operations.
//
// @param           base    "base lines"
//
// @param           target  "target lines"
//
// @param           trace   "saved V arrays per edit distance step"
//
// @param           dFinal  "minimum edit distance reached"
//
// @param           offset  "k-index offset into V"
//
// @return          []editHunk  "ordered list of merged edit hunks"
func extractHunks(base, target []string, trace [][]int, dFinal, offset int) []editHunk {
	type opKind uint8
	const (
		opKeep opKind = iota
		opDel
		opIns
	)
	type step struct {
		kind opKind
		bx   int
		ty   int
	}

	var rev []step
	x, y := len(base), len(target)
	for d := dFinal; d > 0; d-- {
		v := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && v[offset+k-1] < v[offset+k+1]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := v[offset+prevK]
		prevY := prevX - prevK

		for x > prevX && y > prevY {
			x--
			y--
			rev = append(rev, step{kind: opKeep, bx: x, ty: y})
		}
		if prevK == k+1 {
			y--
			rev = append(rev, step{kind: opIns, bx: x, ty: y})
		} else {
			x--
			rev = append(rev, step{kind: opDel, bx: x, ty: y})
		}
	}
	for x > 0 && y > 0 {
		x--
		y--
		rev = append(rev, step{kind: opKeep, bx: x, ty: y})
	}

	var hunks []editHunk
	var cur *editHunk
	flush := func() {
		if cur != nil {
			hunks = append(hunks, *cur)
			cur = nil
		}
	}

	for i := len(rev) - 1; i >= 0; i-- {
		st := rev[i]
		switch st.kind {
		case opKeep:
			flush()
		case opDel:
			if cur == nil {
				cur = &editHunk{baseStart: st.bx, baseEnd: st.bx + 1}
			} else {
				cur.baseEnd = st.bx + 1
			}
		case opIns:
			if cur == nil {
				cur = &editHunk{baseStart: st.bx, baseEnd: st.bx, repl: []string{target[st.ty]}}
			} else {
				cur.repl = append(cur.repl, target[st.ty])
			}
		}
	}
	flush()
	return hunks
}
