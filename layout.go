package pdf

import (
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// layoutGlyph refers to a page glyph by pointer rather than copying it: a
// Glyph is 160 bytes, and copying every one into per-line slices doubled
// the allocation volume of text reconstruction. The pointer targets the
// caller's slice, which is not resized while layout runs.
type layoutGlyph struct {
	*Glyph
	index int
}

type layoutLine struct {
	glyphs []layoutGlyph
	dir    Point
	normal Point
	offset float64
	first  int
	size   float64 // the largest glyph's size
	end    float64 // the furthest glyph end along dir
}

func reconstructPositionText(page Page, layout LayoutOptions) string {
	var blocks glyphBlocks
	if !layout.IgnoreStructure {
		blocks = page.glyphBlocks()
	}
	return positionText(page.Glyphs, blocks, page.MediaBox, layout)
}

// positionText reconstructs text from glyphs by their positions, and
// block by block in the structure tree's order where blocks gives the
// structure block of each glyph and most of the text is in one.
func positionText(glyphs []Glyph, blocks glyphBlocks, mediaBox Rect, layout LayoutOptions) string {
	if len(glyphs) == 0 {
		return ""
	}
	byStructure := readsByStructure(glyphs, blocks)
	lines := buildLayoutLines(glyphs, layout.KeepDuplicateGlyphs)
	if !layout.KeepOffPageText && pageBoxSet(mediaBox) {
		kept := lines[:0]
		for i := range lines {
			if clipLineToPage(&lines[i], mediaBox) {
				kept = append(kept, lines[i])
			}
		}
		lines = kept
	}
	sc, _ := orderScratchPool.Get().(*orderScratch)
	defer putOrderScratch(sc)
	if byStructure {
		lines = structureOrder(lines, blocks, layout.Mode == LayoutColumns, sc)
	} else {
		lines = readingOrder(lines, layout.Mode == LayoutColumns, sc)
	}

	var b strings.Builder
	for _, line := range lines {
		if !lineHasText(line) {
			continue // space glyphs alone: nothing a reader would see
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		writeLayoutLine(&b, line)
	}
	return b.String()
}

func lineHasText(line layoutLine) bool {
	for _, g := range line.glyphs {
		if strings.TrimSpace(g.Text) != "" {
			return true
		}
	}
	return false
}

// Text wholly outside the media box — a form larger than the page,
// content positioned off it — is on no page, and pdftotext and MuPDF do
// not extract it; a line that starts on the page and runs past its edge
// is kept whole.
//
// offPageGap is the gap, in font sizes, that separates text on the page
// from text beyond its edge that merely shares the baseline: the facing
// page of a spread that every page of an exported spread draws.
const offPageGap = 2.0

// clipLineToPage drops the parts of a line that lie wholly off the page
// and reports whether anything is left. A line that runs on past the
// page's edge stays whole; only stretches of text separated from the
// page's by a gap wider than offPageGap ems go, as the facing page of a
// spread does when both pages' lines share a baseline.
func clipLineToPage(line *layoutLine, box Rect) bool {
	on, off := 0, 0
	for _, g := range line.glyphs {
		if rectsIntersect(glyphRect(*g.Glyph), box) {
			on++
		} else {
			off++
		}
	}
	if off == 0 || on == 0 {
		return on > 0
	}
	gap := offPageGap * max(line.size, 1)
	kept := line.glyphs[:0]
	for i := 0; i < len(line.glyphs); {
		// One stretch: glyphs no further than gap from the furthest end
		// so far.
		j, end, onPage := i, math.Inf(-1), false
		for ; j < len(line.glyphs); j++ {
			g := line.glyphs[j].Glyph
			if j > i && glyphProjection(*g, line.dir, false)-end > gap {
				break
			}
			end = max(end, glyphProjection(*g, line.dir, true))
			onPage = onPage || rectsIntersect(glyphRect(*g), box)
		}
		if onPage {
			kept = append(kept, line.glyphs[i:j]...)
		}
		i = j
	}
	line.glyphs = kept
	line.first = slices.MinFunc(kept, func(a, b layoutGlyph) int { return a.index - b.index }).index
	line.size, line.end = 0, math.Inf(-1)
	for _, g := range kept {
		line.size = max(line.size, g.Size)
		line.end = max(line.end, glyphProjection(*g.Glyph, line.dir, true))
	}
	return true
}

func buildLayoutLines(glyphs []Glyph, keepDuplicates bool) []layoutLine {
	const (
		directionBuckets = 72 // five-degree buckets; exact matching remains below
		offsetCell       = 4.0
		maxLineTolerance = 64.0
	)
	var lines []layoutLine
	lineIndex := make([]map[int][]int, directionBuckets)
	prev := -1 // the line the previous glyph joined
	maxSize := 0.0
	for i, glyph := range glyphs {
		dir := glyphDirection(glyph)
		normal := Point{X: -dir.Y, Y: dir.X}
		start, _ := glyphBaseline(glyph, dir)
		offset := dotPoint(start, normal)
		tol := min(0.55*glyph.Size, maxLineTolerance)
		if tol <= 0 {
			tol = 5
		}
		best := -1
		bestDistance := math.MaxFloat64
		bucket := layoutDirectionBucket(dir, directionBuckets)
		// Consecutive glyphs of a run share a baseline exactly, so the
		// previous glyph's line is at distance zero — nothing can beat it
		// — and the neighborhood search below is skipped.
		if prev >= 0 && offset == lines[prev].offset && dotPoint(dir, lines[prev].dir) >= 0.985 {
			best, bestDistance = prev, 0
		}
		offsetBucket := int(math.Floor(offset / offsetCell))
		offsetRadius := int(math.Ceil(tol/offsetCell)) + 1
		for directionDelta := -3; directionDelta <= 3 && best < 0; directionDelta++ {
			directionBucket := (bucket + directionDelta + directionBuckets) % directionBuckets
			cells := lineIndex[directionBucket]
			if cells == nil {
				continue // most pages run in one direction; skip the empty neighbors
			}
			for offsetDelta := -offsetRadius; offsetDelta <= offsetRadius; offsetDelta++ {
				for _, j := range cells[offsetBucket+offsetDelta] {
					if dotPoint(dir, lines[j].dir) < 0.985 {
						continue
					}
					distance := math.Abs(offset - lines[j].offset)
					if distance <= tol && distance < bestDistance {
						best, bestDistance = j, distance
					}
				}
			}
		}
		if best < 0 && glyph.Size < 0.8*maxSize {
			best = scriptLine(lines, lineIndex, bucket, glyph, dir, offset, offsetCell, maxSize)
		}
		maxSize = max(maxSize, glyph.Size)
		item := layoutGlyph{Glyph: &glyphs[i], index: i}
		if best < 0 {
			lines = append(lines, layoutLine{
				glyphs: []layoutGlyph{item},
				dir:    dir,
				normal: normal,
				offset: offset,
				first:  i,
				size:   glyph.Size,
				end:    glyphProjection(glyph, dir, true),
			})
			if lineIndex[bucket] == nil {
				lineIndex[bucket] = map[int][]int{}
			}
			key := int(math.Floor(offset / offsetCell))
			lineIndex[bucket][key] = append(lineIndex[bucket][key], len(lines)-1)
			prev = len(lines) - 1
			continue
		}
		lines[best].glyphs = append(lines[best].glyphs, item)
		lines[best].size = max(lines[best].size, glyph.Size)
		lines[best].end = max(lines[best].end, glyphProjection(glyph, dir, true))
		prev = best
	}
	for i, n := 0, len(lines); i < n; i++ {
		if layoutLineSorted(&lines[i]) {
			// Text drawn in reading order, the common case.
			if !keepDuplicates {
				lines[i].glyphs = dropDuplicateGlyphs(lines[i].glyphs, lines[i].dir)
			}
			continue
		}
		sortLineGlyphs(&lines[i])
		if !keepDuplicates {
			lines[i].glyphs = dropDuplicateGlyphs(lines[i].glyphs, lines[i].dir)
		}
		lines = append(lines, splitOverlaidRuns(&lines[i])...)
	}
	return lines
}

// sortLineGlyphs orders a line's glyphs along its direction, keeping
// content order among glyphs at the same position.
func sortLineGlyphs(line *layoutLine) {
	slices.SortStableFunc(line.glyphs, func(a, b layoutGlyph) int {
		ap := glyphProjection(*a.Glyph, line.dir, false)
		bp := glyphProjection(*b.Glyph, line.dir, false)
		switch {
		case ap < bp:
			return -1
		case ap > bp:
			return 1
		default:
			return a.index - b.index
		}
	})
	// Kerning can pull a glyph back over the space drawn just before it,
	// and the sort then puts the space after it, splitting the next word
	// instead of this one. Restore the order they were drawn in.
	for i := 1; i < len(line.glyphs); i++ {
		g, space := line.glyphs[i-1], line.glyphs[i]
		if space.index == g.index-1 && strings.TrimSpace(space.Text) == "" &&
			glyphProjection(*space.Glyph, line.dir, false)-glyphProjection(*g.Glyph, line.dir, false) <= 0.1*max(g.Size, 1) {
			line.glyphs[i-1], line.glyphs[i] = space, g
		}
	}
}

// Duplicate tolerances, as fractions of the font size along and across the
// baseline: poppler's dupMaxPriDelta and dupMaxSecDelta.
const (
	duplicateAlong  = 0.1
	duplicateAcross = 0.2
)

// dropDuplicateGlyphs removes glyphs that repeat another on the line —
// the same text at the same place and size — which is how fake bold,
// drop shadows, and fill-then-stroke headings are painted. The glyphs are
// in order along dir, so a duplicate is among the few before it. Of each
// pair it keeps the one drawn first: the copies may sit a hundredth of a
// point apart in either direction, and keeping one copy whole keeps its
// run intact for splitOverlaidRuns. It filters in place.
func dropDuplicateGlyphs(glyphs []layoutGlyph, dir Point) []layoutGlyph {
	kept := glyphs[:0]
	for _, g := range glyphs {
		along := glyphProjection(*g.Glyph, dir, false)
		tol := duplicateAlong * max(g.Size, 1)
		duplicate := false
		for j := len(kept) - 1; j >= 0; j-- {
			k := kept[j]
			if along-glyphProjection(*k.Glyph, dir, false) > tol {
				break
			}
			if isDuplicateGlyph(k.Glyph, g.Glyph, dir) {
				if g.index < k.index {
					kept[j] = g
				}
				duplicate = true
				break
			}
		}
		if !duplicate {
			kept = append(kept, g)
		}
	}
	return kept
}

func isDuplicateGlyph(a, b *Glyph, dir Point) bool {
	if a.Text != b.Text || math.Abs(a.Size-b.Size) > duplicateAlong*max(a.Size, 1) {
		return false
	}
	d := Point{X: b.X - a.X, Y: b.Y - a.Y}
	normal := Point{X: -dir.Y, Y: dir.X}
	size := max(a.Size, 1)
	along := duplicateAlong * size
	if adv := math.Abs(a.Advance); adv > 0 {
		// Never as far as the next glyph, whatever the size claims: a
		// third of the glyph's width, as PDFBox bounds it.
		along = min(along, adv/3)
	}
	return math.Abs(dotPoint(d, dir)) <= along &&
		math.Abs(dotPoint(d, normal)) <= duplicateAcross*size
}

// splitOverlaidRuns separates text painted over other text on the same
// baseline — a stamp or overlay across a line, or two strings placed at
// the same origin — which sorting glyph by glyph would interleave letter
// by letter. The line's glyphs, sorted along its direction, are divided
// into runs as the content stream drew them; a run that lays two or more
// glyphs over text already placed moves to a line of its own, returned
// for the caller to append. Single overlapping glyphs, such as accents
// positioned over their letter, stay in place.
func splitOverlaidRuns(line *layoutLine) []layoutLine {
	if len(line.glyphs) < 4 {
		return nil
	}
	byIndex := slices.Clone(line.glyphs)
	slices.SortFunc(byIndex, func(a, b layoutGlyph) int { return a.index - b.index })

	type run struct {
		glyphs     []layoutGlyph
		start, end float64
	}
	var runs []run
	for i, g := range byIndex {
		start := glyphProjection(*g.Glyph, line.dir, false)
		end := glyphProjection(*g.Glyph, line.dir, true)
		if i > 0 {
			r := &runs[len(runs)-1]
			// A run continues while the pen moves forward; kerning may
			// step back a little.
			if start >= r.end-0.3*max(g.Size, 1) {
				r.glyphs = append(r.glyphs, g)
				r.end = max(r.end, end)
				continue
			}
		}
		runs = append(runs, run{glyphs: []layoutGlyph{g}, start: start, end: end})
	}
	if len(runs) < 2 {
		return nil
	}
	slices.SortStableFunc(runs, func(a, b run) int {
		switch {
		case a.start < b.start:
			return -1
		case a.start > b.start:
			return 1
		}
		return 0
	})

	// Place each run on the first track whose placed runs it does not
	// cover with two or more glyphs.
	type track struct {
		glyphs []layoutGlyph
		ends   []float64 // per placed run: [start, end] pairs
	}
	overlaps := func(t *track, r run) bool {
		for k := 0; k < len(t.ends); k += 2 {
			covered := 0
			for _, g := range r.glyphs {
				start := glyphProjection(*g.Glyph, line.dir, false)
				tol := 0.3 * max(g.Size, 1)
				if start > t.ends[k]-tol && start < t.ends[k+1]-tol {
					covered++
				}
			}
			if covered >= 2 {
				return true
			}
		}
		return false
	}
	var tracks []track
	for _, r := range runs {
		placed := false
		for t := range tracks {
			if !overlaps(&tracks[t], r) {
				tracks[t].glyphs = append(tracks[t].glyphs, r.glyphs...)
				tracks[t].ends = append(tracks[t].ends, r.start, r.end)
				placed = true
				break
			}
		}
		if !placed {
			tracks = append(tracks, track{glyphs: r.glyphs, ends: []float64{r.start, r.end}})
		}
	}
	if len(tracks) < 2 {
		return nil
	}
	extra := make([]layoutLine, 0, len(tracks)-1)
	for t := range tracks {
		split := *line
		split.glyphs = tracks[t].glyphs
		split.first = slices.MinFunc(split.glyphs, func(a, b layoutGlyph) int { return a.index - b.index }).index
		sortLineGlyphs(&split)
		if t == 0 {
			*line = split
			continue
		}
		extra = append(extra, split)
	}
	return extra
}

// scriptLine finds the line a superscript or subscript belongs to: a
// glyph smaller than the line's text, raised by up to half the line's
// size or lowered by up to a quarter of it, drawn where the line ends — a
// footnote marker after its sentence, an exponent after its base. Its own
// small size puts such a glyph outside its line's usual tolerance. It
// returns -1 when no line qualifies; a caption beside a heading is not
// at the heading's end, nor within its baseline's reach.
func scriptLine(lines []layoutLine, index []map[int][]int, bucket int, glyph Glyph, dir Point, offset, cell, maxSize float64) int {
	cells := index[bucket]
	if cells == nil {
		return -1
	}
	start := glyphProjection(glyph, dir, false)
	radius := int(math.Ceil(0.5*maxSize/cell)) + 1
	key := int(math.Floor(offset / cell))
	best, bestDistance := -1, math.MaxFloat64
	for delta := -radius; delta <= radius; delta++ {
		for _, j := range cells[key+delta] {
			line := &lines[j]
			if dotPoint(dir, line.dir) < 0.985 || glyph.Size > 0.8*line.size {
				continue
			}
			rise := offset - line.offset
			if rise > 0.5*line.size || rise < -0.25*line.size {
				continue
			}
			if math.Abs(start-line.end) > 0.5*line.size {
				continue
			}
			if d := math.Abs(rise); d < bestDistance {
				best, bestDistance = j, d
			}
		}
	}
	return best
}

// layoutLineSorted reports whether the line's glyphs, which are in index
// order, already read in order along it: no glyph starts before the glyphs
// ahead of it by more than a tenth of its size. Kerning steps back that
// far — over a space glyph, say — without the line being out of order,
// and sorting would move the space past the glyph kerned over it.
func layoutLineSorted(line *layoutLine) bool {
	reach := math.Inf(-1)
	for _, g := range line.glyphs {
		p := glyphProjection(*g.Glyph, line.dir, false)
		if p < reach-0.1*max(g.Size, 1) {
			return false
		}
		reach = max(reach, p)
	}
	return true
}

func layoutDirectionBucket(dir Point, buckets int) int {
	angle := math.Atan2(dir.Y, dir.X)
	bucket := int(math.Floor((angle + math.Pi) / (2 * math.Pi) * float64(buckets)))
	if bucket >= buckets {
		return 0
	}
	return bucket
}

func compareLayoutLines(a, b layoutLine) int {
	if dotPoint(a.dir, b.dir) >= 0.985 {
		switch {
		case a.offset > b.offset:
			return -1
		case a.offset < b.offset:
			return 1
		}
	}
	return a.first - b.first
}

func writeLayoutLine(b *strings.Builder, line layoutLine) {
	if lineHasRightToLeft(line) {
		writeBidiLine(b, line)
		return
	}
	walkLayoutLine(line, func(text string) { b.WriteString(text) })
}

// walkLayoutLine calls emit with the line's text in order: each glyph's
// text, and a space wherever a gap between glyphs implies one. Whitespace
// at either end of the line is dropped, and so is a space glyph lying
// within a neighbouring glyph that it was not drawn next to — a stray from
// a smaller line whose baseline falls within this one's tolerance, which
// would otherwise split a word. A space drawn between its neighbours stays
// even when kerning pulls them over it, as right-aligned page numbers do.
func walkLayoutLine(line layoutLine, emit func(string)) {
	pending := ""     // whitespace glyphs held until text follows them
	pendingMid := 0.0 // midpoint of the last of them
	pendingIndex := 0 // content index of the last of them
	textEnd := 0.0    // prevEnd before them
	prevIndex := 0    // content index of the last glyph written
	prevText := ""    // its text
	wrote := false
	prevStart, prevEnd := 0.0, 0.0
	joined := false // the glyph's mark came first and took the gap test
	for i, glyph := range line.glyphs {
		start := glyphProjection(*glyph.Glyph, line.dir, false)
		end := glyphProjection(*glyph.Glyph, line.dir, true)
		if strings.TrimSpace(glyph.Text) == "" {
			mid := (start + end) / 2
			if wrote && (prevEnd <= mid || glyph.index == prevIndex+1) {
				if pending == "" {
					textEnd = prevEnd
				}
				pending += glyph.Text
				pendingMid, pendingIndex = mid, glyph.index
				prevEnd = end
			}
			continue
		}
		// A mark — a glyph with no advance drawn within a neighbour —
		// goes with that glyph: leading it, the gap before the pair is
		// tested at the mark from where the glyph starts; trailing it,
		// there is no gap. Either way the gap after the pair is measured
		// from the glyph, not the mark.
		gapStart, leads, trails := start, false, false
		if zeroAdvance(*glyph.Glyph) {
			if i+1 < len(line.glyphs) && marksGlyph(line, glyph, line.glyphs[i+1]) {
				leads = true
				gapStart = glyphProjection(*line.glyphs[i+1].Glyph, line.dir, false)
			} else {
				trails = wrote && start >= min(prevStart, prevEnd) && start < max(prevStart, prevEnd)
			}
		}
		if pending != "" && gapStart < pendingMid && glyph.index != pendingIndex+1 {
			pending, prevEnd = "", textEnd // the space lies within this glyph
		}
		if wrote {
			switch {
			case pending != "":
				emit(pending)
			case joined || trails || strings.HasPrefix(glyph.Text, " "):
			default:
				gap := wordGap(glyph.Size)
				if unspacedScript(prevText) && unspacedScript(glyph.Text) {
					gap = unspacedGap(glyph.Size)
				}
				if gapStart-prevEnd > gap {
					emit(" ")
				}
			}
		}
		text := strings.TrimRightFunc(glyph.Text, unicode.IsSpace)
		emit(text)
		pending = glyph.Text[len(text):]
		pendingMid, pendingIndex = end, glyph.index
		wrote = true
		prevIndex = glyph.index
		joined = leads
		if !leads && !trails {
			prevStart, prevEnd = start, end
			prevText = text
		}
	}
}

// zeroAdvance reports a glyph that takes up no room along its line: a
// combining mark drawn over or under another glyph.
func zeroAdvance(g Glyph) bool {
	return math.Abs(g.Advance) <= 0.01*max(g.Size, 1)
}

// marksGlyph reports whether mark, a glyph with no advance, belongs to
// the glyph g that follows it on the line: g was drawn after it, and it
// lies within g or a little before g's start, where producers that draw
// a mark ahead of its letter often place it.
func marksGlyph(line layoutLine, mark, g layoutGlyph) bool {
	if zeroAdvance(*g.Glyph) || g.index <= mark.index {
		return false
	}
	p := glyphProjection(*mark.Glyph, line.dir, false)
	a := glyphProjection(*g.Glyph, line.dir, false)
	b := glyphProjection(*g.Glyph, line.dir, true)
	return p >= min(a, b)-0.25*max(g.Size, 1) && p < max(a, b)
}

// markWithin reports whether position p along the line, where a mark is
// drawn, lies within glyph g: from its start up to, not including, its
// end, where the next glyph starts.
func markWithin(line layoutLine, g layoutGlyph, p float64) bool {
	if zeroAdvance(*g.Glyph) {
		return false
	}
	a := glyphProjection(*g.Glyph, line.dir, false)
	b := glyphProjection(*g.Glyph, line.dir, true)
	return p >= min(a, b) && p < max(a, b)
}

// minWordGapEm is the gap between glyphs, in font sizes, that separates
// words — poppler's minWordBreakSpace. Wider thresholds join the words of
// condensed faces; measured against pdftotext over some two thousand test
// files, 0.1 agrees best, and adapting it to a line's letter spacing did
// worse.
const minWordGapEm = 0.1

// unspacedGap is the gap between two characters of scripts written
// without spaces between words — Chinese and Japanese — that separates
// them: a full em, a layout gap such as a table's. Justified or
// letter-spaced Japanese sets its characters a quarter em apart, which is
// no word break.
func unspacedGap(size float64) float64 { return max(size, 1) }

// unspacedScript reports whether text is a character of a script written
// without spaces between words: Han, Hiragana, Katakana, CJK punctuation,
// and full-width forms. Hangul is written with spaces and is not one.
func unspacedScript(text string) bool {
	r, _ := utf8.DecodeRuneInString(text)
	switch {
	case r >= 0x3000 && r <= 0x30FF, // CJK punctuation, Hiragana, Katakana
		r >= 0xFF00 && r <= 0xFFEF, // full-width and half-width forms
		r >= 0x31F0 && r <= 0x31FF: // Katakana phonetic extensions
		return true
	}
	return unicode.Is(unicode.Han, r)
}

func wordGap(size float64) float64 {
	if gap := minWordGapEm * size; gap > 0 {
		return gap
	}
	return 1
}

func glyphDirection(g Glyph) Point { return g.direction() }

// glyphBaseline is Baseline for a direction already computed by the
// caller, which every layout pass holds for the line being built.
func glyphBaseline(g Glyph, dir Point) (Point, Point) {
	length := math.Abs(g.Advance)
	start := Point{X: g.X, Y: g.Y}
	return start, Point{X: start.X + dir.X*length, Y: start.Y + dir.Y*length}
}

func glyphProjection(g Glyph, dir Point, end bool) float64 {
	if !end {
		// The origin's projection needs no baseline: this is what
		// glyphBaseline's start would give, without computing its end.
		return g.X*dir.X + g.Y*dir.Y
	}
	_, finish := glyphBaseline(g, dir)
	return dotPoint(finish, dir)
}

func dotPoint(a, b Point) float64 { return a.X*b.X + a.Y*b.Y }

func lineFragment(line layoutLine, start, end int) layoutLine {
	line.glyphs = line.glyphs[start:end]
	line.first = line.glyphs[0].index
	return line
}

// GlyphsIn returns glyphs whose quadrilateral intersects region.
func (p Page) GlyphsIn(region Rect) []Glyph {
	out := make([]Glyph, 0, len(p.Glyphs))
	for _, glyph := range p.Glyphs {
		if rectsIntersect(glyphRect(glyph), region) {
			out = append(out, glyph)
		}
	}
	return out
}

// TextIn reconstructs text from glyphs intersecting region.
func (p Page) TextIn(region Rect, layout LayoutOptions) string {
	if layout.Mode == LayoutContentOrder {
		p.Glyphs = p.GlyphsIn(region)
		return p.TextWithOptions(layout)
	}
	glyphs := p.GlyphsIn(region)
	var blocks glyphBlocks
	if all := p.glyphBlocks(); len(all.runs) > 0 && !layout.IgnoreStructure {
		blocks = all.subset(len(p.Glyphs), func(i int) bool {
			return rectsIntersect(glyphRect(p.Glyphs[i]), region)
		})
	}
	return positionText(glyphs, blocks, p.MediaBox, layout)
}

func glyphRect(g Glyph) Rect {
	rect := Rect{
		MinX: math.MaxFloat64,
		MinY: math.MaxFloat64,
		MaxX: -math.MaxFloat64,
		MaxY: -math.MaxFloat64,
	}
	for _, point := range g.Quad() {
		rect.MinX = min(rect.MinX, point.X)
		rect.MinY = min(rect.MinY, point.Y)
		rect.MaxX = max(rect.MaxX, point.X)
		rect.MaxY = max(rect.MaxY, point.Y)
	}
	return rect
}

func rectsIntersect(a, b Rect) bool {
	return a.MaxX >= b.MinX && b.MaxX >= a.MinX && a.MaxY >= b.MinY && b.MaxY >= a.MinY
}
