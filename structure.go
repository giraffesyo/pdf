package pdf

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/giraffesyo/pdf/internal/object"
)

// Reading order from the structure tree.
//
// A tagged PDF records its reading order in a structure tree: elements —
// paragraphs, headings, list items, table rows — in the order they are
// read, each pointing at the marked content on a page that draws it.
// Glyph positions cannot always recover that order: a form's boxes side
// by side, a sidebar beside the text it interrupts. readStructure numbers
// a tree's blocks in reading order, and the content walk notes the content
// each glyph draws; where most of a page's text is tagged, layout reads
// each block by position on its own and the blocks one after another.

// contentKey names content a structure tree can point at: a marked-content
// sequence, by the stream that draws it and its MCID, or a whole
// annotation or form XObject, by its object number. The zero key names
// none.
type contentKey struct {
	owner int32 // the form XObject, annotation, or object; 0: the page's contents
	id    int32 // the sequence's MCID plus one, or wholeObject
}

// wholeObject is the id of a key naming a whole object, which an OBJR in
// the tree points at.
const wholeObject = -1

// mcidKey names the marked-content sequence mcid in the stream owner
// draws. An ID out of range names none.
func mcidKey(owner int32, mcid int) contentKey {
	if !validMCID(int64(mcid)) {
		return contentKey{}
	}
	return contentKey{owner: owner, id: int32(mcid) + 1} //nolint:gosec // validMCID bounds it
}

// objectKey names the object num as a whole. A number out of range names
// none.
func objectKey(num int) contentKey {
	owner, ok := objectOwner(num)
	if !ok {
		return contentKey{}
	}
	return contentKey{owner: owner, id: wholeObject}
}

// objectOwner returns an object number as the owner of content, and
// whether it can be one.
func objectOwner(num int) (int32, bool) {
	if num <= 0 || num > math.MaxInt32 {
		return 0, false
	}
	return int32(num), true
}

// contentRun starts a run of a page's glyphs that draw the same content.
type contentRun struct {
	start int
	key   contentKey
}

// blockRun starts a run of a page's glyphs in the same structure block,
// or in none (-1).
type blockRun struct {
	start int32
	block int32
}

// structure is what a document's structure tree says about reading
// order: the block each piece of content is in, by page, with blocks
// numbered in the order they are read.
type structure struct {
	blocks map[structKey]int32
}

// onlyPage returns the object number of a document's one page, or 0 when
// it has several, or one given inline.
func onlyPage(pages []object.Value) int {
	if len(pages) != 1 {
		return 0
	}
	num, _ := pages[0].ObjectNumber()
	return num
}

type structKey struct {
	page int32 // the page's object number
	contentKey
}

// pageBlocks returns the blocks of a page's runs of content, or nil when
// none of its content is in the tree.
func (s *structure) pageBlocks(page int, runs []contentRun) []blockRun {
	if s == nil || len(runs) == 0 || page <= 0 || page > math.MaxInt32 {
		return nil
	}
	pageKey := int32(page)
	blockOf := func(key contentKey) int32 {
		if key != (contentKey{}) {
			if b, ok := s.blocks[structKey{page: pageKey, contentKey: key}]; ok {
				return b
			}
		}
		return -1
	}
	// Count the merged runs first, so the page's slice is made once.
	n, tagged, last := 0, false, int32(-2)
	for _, r := range runs {
		if r.start > math.MaxInt32 {
			return nil // more glyphs than a page reasonably holds
		}
		if b := blockOf(r.key); b != last {
			n, tagged, last = n+1, tagged || b >= 0, b
		}
	}
	if !tagged {
		return nil
	}
	out := make([]blockRun, 0, n)
	for _, r := range runs {
		if b := blockOf(r.key); len(out) == 0 || out[len(out)-1].block != b {
			out = append(out, blockRun{start: int32(r.start), block: b}) //nolint:gosec // bounded above
		}
	}
	return out
}

// glyphBlocks gives the structure block of a page's glyphs: runs of them
// from their start, over the first n glyphs; any after, and any before
// the first run, are in none. The zero value has no blocks.
type glyphBlocks struct {
	runs []blockRun
	n    int
}

// glyphBlocks returns the page's glyph blocks, or none when the page has
// no structure to read by — it is untagged, or its glyphs are no longer
// the ones extracted.
func (p Page) glyphBlocks() glyphBlocks {
	if len(p.blocks) == 0 || len(p.Glyphs) != p.blockGlyphs+p.OCRGlyphs {
		return glyphBlocks{}
	}
	return glyphBlocks{runs: p.blocks, n: p.blockGlyphs}
}

// at returns the block of glyph i, or -1, and the index of the run it
// is in, which a caller passes back as hint: glyphs along a line mostly
// follow one another, and a hint that still holds skips the search.
func (b glyphBlocks) at(i, hint int) (int32, int) {
	if i >= b.n {
		return -1, hint
	}
	if hint >= 0 && hint < len(b.runs) && int(b.runs[hint].start) <= i &&
		(hint+1 == len(b.runs) || i < int(b.runs[hint+1].start)) {
		return b.runs[hint].block, hint
	}
	k, found := slices.BinarySearchFunc(b.runs, i, func(r blockRun, i int) int { return cmp.Compare(int(r.start), i) })
	if !found {
		k-- // the run before, which i falls in
	}
	if k < 0 {
		return -1, hint
	}
	return b.runs[k].block, k
}

// subset returns the blocks of the glyphs keep selects, in order.
func (b glyphBlocks) subset(total int, keep func(i int) bool) glyphBlocks {
	var out glyphBlocks
	run := 0 // the run glyph i is in, plus one; 0 before the first
	for i := range total {
		for run < len(b.runs) && int(b.runs[run].start) <= i {
			run++
		}
		if !keep(i) {
			continue
		}
		block := int32(-1)
		if run > 0 && i < b.n {
			block = b.runs[run-1].block
		}
		if k := len(out.runs); k == 0 || out.runs[k-1].block != block {
			out.runs = append(out.runs, blockRun{start: int32(out.n), block: block}) //nolint:gosec // a page's glyphs fit
		}
		out.n++
	}
	return out
}

// minTaggedShare is the share of a page's text that must be tagged for the
// page to read in its structure tree's order. Below it the tree describes
// too little of the page to order the rest around.
const minTaggedShare = 0.5

// readsByStructure reports whether glyphs, in the given blocks, read by
// them: most of the text is tagged, in two blocks or more. A page that is
// one block reads by position anyway.
func readsByStructure(glyphs []Glyph, blocks glyphBlocks) bool {
	if len(blocks.runs) == 0 {
		return false
	}
	tagged, total := 0, 0
	first, several := int32(-1), false
	run := -1 // the run glyph i is in, or -1 before the first
	for i := range glyphs {
		for run+1 < len(blocks.runs) && int(blocks.runs[run+1].start) <= i {
			run++
		}
		if blankText(glyphs[i].Text) {
			continue
		}
		total++
		if run < 0 || i >= blocks.n {
			continue
		}
		if b := blocks.runs[run].block; b >= 0 {
			tagged++
			if first < 0 {
				first = b
			} else if b != first {
				several = true
			}
		}
	}
	return several && float64(tagged) >= minTaggedShare*float64(total)
}

// blankText reports whether a glyph's text is all whitespace, as
// strings.TrimSpace finds it, testing ASCII text without decoding it.
func blankText(s string) bool {
	for i := range len(s) {
		switch c := s[i]; {
		case c >= utf8.RuneSelf:
			return strings.TrimSpace(s) == ""
		case c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != '\v' && c != '\f':
			return false
		}
	}
	return true
}

// structureOrder orders a tagged page's lines, given the structure block
// of each glyph: the page reads by position as an untagged one does —
// which knows its columns, and so the order of a paragraph that runs on
// from the foot of one to the head of the next — and its lines then split
// where their text changes block and regroup block by block, in the order
// the structure tree reads the blocks. Text in no block joins the block
// beside it on its line. A line wholly in none — a running header or
// footer, text the tree leaves out — reads where it stands: before the
// blocks when it lies above all their text, after them when below it,
// and otherwise after the last block read among the nearest tagged lines
// above it across the same stretch of the page, or the nearest tagged
// line above it at all.
func structureOrder(lines []layoutLine, blocks glyphBlocks, allGutters bool, sc *orderScratch) []layoutLine {
	ordered := readingOrder(lines, allGutters, sc)
	scratch := &sc.structure
	tagged, loose := scratch.tagged[:0], scratch.loose[:0]
	defer func() { scratch.tagged, scratch.loose = tagged, loose }()
	for i, line := range ordered {
		first := len(tagged)
		tagged = splitByBlock(tagged, line, blocks, i)
		if len(tagged) == first+1 && tagged[first].block < 0 {
			loose = append(loose, tagged[first]) // a line wholly in no block
			tagged = tagged[:first]
		}
	}
	if len(tagged) == 0 {
		return ordered // the tagged text was off the page
	}
	slices.SortStableFunc(tagged, func(a, b blockPiece) int { return cmp.Compare(a.block, b.block) })

	// Each loose line's anchor: the block it reads after, or before or
	// after them all.
	const (
		anchorFirst = -2
		anchorLast  = math.MaxInt32
	)
	if len(loose) > 0 {
		byHeight := scratch.byHeight[:0] // tagged pieces, highest first
		for i := range tagged {
			byHeight = append(byHeight, i)
		}
		scratch.byHeight = byHeight
		slices.SortStableFunc(byHeight, func(a, b int) int {
			return cmp.Compare(lineHeight(tagged[b].line), lineHeight(tagged[a].line))
		})
		top, bottom := lineHeight(tagged[byHeight[0]].line), lineHeight(tagged[byHeight[len(byHeight)-1]].line)
		for i := range loose {
			piece := &loose[i]
			y := lineHeight(piece.line)
			piece.block = anchorFirst
			switch {
			case y > top:
				continue
			case y < bottom:
				piece.block = anchorLast
				continue
			}
			// The tagged pieces above it are byHeight[:above], nearest
			// last. It follows the last block read among the nearest that
			// cross the same stretch of the page: what stands above it
			// there has been read. A note set at the foot of the page but
			// tagged within an early paragraph does not pull it back there.
			above, _ := slices.BinarySearchFunc(byHeight, y, func(k int, y float64) int {
				return cmp.Compare(y, lineHeight(tagged[k].line))
			})
			for k := above - 1; k >= 0 && above-k <= maxAnchorSearch; k-- {
				if t := tagged[byHeight[k]]; spansOverlap(piece.line, t.line) && (piece.block < 0 || t.block > piece.block) {
					piece.block = t.block
				}
			}
			if piece.block == anchorFirst && above > 0 {
				piece.block = tagged[byHeight[above-1]].block
			}
		}
		// Loose lines keep the page's order among themselves.
		slices.SortStableFunc(loose, func(a, b blockPiece) int { return cmp.Compare(a.block, b.block) })
	}

	// The pieces hold what they need of the lines readingOrder returned,
	// so its slice takes the result.
	out := ordered[:0]
	defer func() { sc.ordered = out }()
	next := 0 // the next loose line to place
	appendLoose := func(through int32) {
		for ; next < len(loose) && loose[next].block <= through; next++ {
			out = append(out, loose[next].line)
		}
	}
	appendLoose(anchorFirst)
	joinable := -1 // the index in out of the line the last piece went to
	for i, piece := range tagged {
		if i > 0 && joinable == len(out)-1 && tagged[i-1].source == piece.source &&
			(tagged[i-1].block == piece.block || continuesLine(tagged[i-1].line, piece.line)) {
			// Two pieces of one line, parted by another block's text, are
			// one line of their own block again; the next block read,
			// following on along the line, joins it.
			last := &out[len(out)-1]
			last.glyphs = joinGlyphs(last.glyphs, piece.line.glyphs)
		} else {
			out = append(out, piece.line)
		}
		joinable = len(out) - 1
		if i+1 == len(tagged) || tagged[i+1].block != piece.block {
			appendLoose(piece.block)
		}
	}
	appendLoose(anchorLast)
	return out
}

// joinGlyphs returns a's glyphs followed by b's. Pieces next to each other
// on their line are one stretch of it, which a reaches by extending.
func joinGlyphs(a, b []layoutGlyph) []layoutGlyph {
	if n := len(a); n < cap(a) && len(b) > 0 && &a[:n+1][n] == &b[0] && len(b) <= cap(a)-n {
		return a[:n+len(b)]
	}
	return append(slices.Clip(a), b...)
}

// structureScratch is the working memory structureOrder reuses from page
// to page, pooled with the rest of an orderScratch.
type structureScratch struct {
	tagged, loose []blockPiece
	byHeight      []int
}

// release drops the scratch's hold on a page's glyphs and reports whether
// it is small enough to pool.
func (s *structureScratch) release() bool {
	if cap(s.tagged)+cap(s.loose) > 2*maxPooledLines {
		return false
	}
	clear(s.tagged[:cap(s.tagged)])
	clear(s.loose[:cap(s.loose)])
	return true
}

// maxJoinGapEm is the widest gap, in font sizes, across which the next
// block read joins the line of the one before: a form's line number,
// label, and box number, or a row of checkbox options, set a few ems
// apart. Boxes side by side, each its own paragraph, stand further apart.
const maxJoinGapEm = 5

// continuesLine reports whether b, a piece of the line a is a piece of,
// follows a along it within maxJoinGapEm.
func continuesLine(a, b layoutLine) bool {
	end := glyphProjection(*a.glyphs[len(a.glyphs)-1].Glyph, a.dir, true)
	first := b.glyphs[0]
	gap := glyphProjection(*first.Glyph, a.dir, false) - end
	return gap >= -0.1*max(first.Size, 1) && gap <= maxJoinGapEm*max(first.Size, 1)
}

// blockPiece is a stretch of a line whose text is in one structure block,
// or in none (-1), and the index of the line it came from.
type blockPiece struct {
	line   layoutLine
	block  int32
	source int
}

// splitByBlock appends the pieces of a line, split where its text changes
// block, to pieces. Glyphs in no block, such as spaces and leader dots
// drawn outside marked content, go with the block before them on the
// line, or after them at its start.
func splitByBlock(pieces []blockPiece, line layoutLine, blocks glyphBlocks, source int) []blockPiece {
	start, block, hint := 0, int32(-1), -1
	for i, g := range line.glyphs {
		var b int32
		b, hint = blocks.at(g.index, hint)
		switch {
		case b < 0 || b == block:
		case block < 0:
			block = b // the glyphs so far were in none
		default:
			pieces = append(pieces, blockPiece{line: lineFragment(line, start, i), block: block, source: source})
			start, block = i, b
		}
	}
	return append(pieces, blockPiece{line: lineFragment(line, start, len(line.glyphs)), block: block, source: source})
}

// maxAnchorSearch bounds how many tagged lines above a loose line are
// looked at for the block it follows.
const maxAnchorSearch = 64

// lineHeight is how high on the page a line stands: where its text starts.
func lineHeight(line layoutLine) float64 { return line.glyphs[0].Y }

// spansOverlap reports whether two lines cover some of the same stretch
// across the page.
func spansOverlap(a, b layoutLine) bool {
	aLo, aHi := lineSpan(a)
	bLo, bHi := lineSpan(b)
	return aLo <= bHi && bLo <= aHi
}

func lineSpan(line layoutLine) (float64, float64) {
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, g := range line.glyphs {
		start, end := glyphBaseline(*g.Glyph, line.dir)
		lo, hi = min(lo, start.X, end.X), max(hi, start.X, end.X)
	}
	return lo, hi
}

// Structure-tree budgets. A tree is untrusted input like any other: every
// element and content item read counts against maxStructNodes, and a
// branch deeper than maxStructDepth is not followed. Real trees run to a
// few dozen levels and, for a long book, hundreds of thousands of nodes.
// Vars, not consts, so tests can lower them.
var (
	maxStructNodes = 4 << 20
	maxStructDepth = 256
)

// maxRoleHops bounds a role map chain, which may loop.
const maxRoleHops = 32

var errStructureLimit = errors.New("structure tree exceeds node limit; pages are read by position")

// readStructure reads the document's structure tree, keeping the content
// of the pages whose object numbers are in pages, or of every page when
// pages is nil. Content whose page the tree does not give is on onlyPage,
// a document's one page, if it has one page. It returns nil when the
// document has no tree to read by: none, an empty one, or one its
// producer marked as suspect.
func readStructure(ctx context.Context, r *object.Reader, pages map[int]bool, onlyPage int) (*structure, error) {
	root := r.Trailer().Key("Root")
	if suspects, _ := root.Key("MarkInfo").Key("Suspects").Bool(); suspects {
		return nil, nil
	}
	tree := root.Key("StructTreeRoot")
	if tree.Kind() != object.Dict {
		return nil, nil
	}
	t := &treeReader{
		ctx:     ctx,
		roleMap: tree.Key("RoleMap"),
		roles:   map[roleKey]structRole{},
		pages:   pages,
		blocks:  map[structKey]int32{},
		orphan:  -1,
		visited: make([]uint64, (r.NumObjects()+63)/64),
	}
	if err := t.kids(tree.Key("K"), onlyPage, -1, 0); err != nil {
		return nil, err
	}
	if len(t.blocks) == 0 {
		return nil, nil
	}
	return &structure{blocks: t.blocks}, nil
}

// treeReader walks a structure tree depth first, in reading order.
type treeReader struct {
	ctx     context.Context
	roleMap object.Value
	roles   map[roleKey]structRole
	pages   map[int]bool
	blocks  map[structKey]int32
	next    int32 // the number of the next block
	// orphan is the block of the current run of content in no block
	// element, such as marked content directly under a section; -1 when
	// no such run is open.
	orphan  int32
	visited []uint64 // structure elements met, a bit per object number
	nodes   int
}

// kids reads an element's K entry: one kid or an array of them.
func (t *treeReader) kids(k object.Value, page int, block int32, depth int) error {
	if k.Kind() != object.Array {
		return t.kid(k, page, block, depth)
	}
	for i := range k.Len() {
		if err := t.kid(k.Index(i), page, block, depth); err != nil {
			return err
		}
	}
	return nil
}

// kid reads one kid: a structure element, or a content item — an MCID on
// the page, a marked-content reference (MCR), or an object reference
// (OBJR) — in the given block on the given page, which the item may name
// itself.
func (t *treeReader) kid(v object.Value, page int, block int32, depth int) error {
	if t.nodes++; t.nodes > maxStructNodes {
		return errStructureLimit
	}
	if t.nodes&4095 == 0 {
		if err := t.ctx.Err(); err != nil {
			return err
		}
	}
	num, indirect := v.ObjectNumber()
	switch v.Kind() {
	case object.Integer:
		if mcid, ok := v.Int64(); ok && validMCID(mcid) {
			t.content(page, mcidKey(0, int(mcid)), block)
		}
	case object.Dict:
		if indirect {
			if num < 0 || num/64 >= len(t.visited) {
				return nil // no object the file has
			}
			bit := uint64(1) << (num % 64)
			if t.visited[num/64]&bit != 0 {
				return nil // listed twice, or a cycle
			}
			t.visited[num/64] |= bit
		}
		switch v.Key("Type").Name() {
		case "MCR":
			if p, ok := v.Key("Pg").ObjectNumber(); ok {
				page = p
			}
			owner := int32(0)
			if stm, ok := v.Key("Stm").ObjectNumber(); ok {
				if owner, ok = objectOwner(stm); !ok {
					return nil
				}
			}
			if mcid, ok := v.Key("MCID").Int64(); ok && validMCID(mcid) {
				t.content(page, mcidKey(owner, int(mcid)), block)
			}
		case "OBJR":
			if p, ok := v.Key("Pg").ObjectNumber(); ok {
				page = p
			}
			if obj, ok := v.Key("Obj").ObjectNumber(); ok {
				if key := objectKey(obj); key != (contentKey{}) {
					t.content(page, key, block)
				}
			}
		default:
			return t.element(v, page, block, depth+1)
		}
	}
	return nil
}

func validMCID(mcid int64) bool { return mcid >= 0 && mcid < math.MaxInt32 }

// element reads a structure element. An element that is a block and lies
// in none starts a new one, which everything beneath it joins. Inline
// content in no block — a code listing set as spans, a list's labels and
// bodies with no items around them — reads as one block with the content
// in no block beside it, whatever it holds. A grouping element or another
// block ends that run.
func (t *treeReader) element(v object.Value, page int, block int32, depth int) error {
	if depth > maxStructDepth {
		return nil
	}
	if p, ok := v.Key("Pg").ObjectNumber(); ok {
		page = p
	}
	role := t.role(v)
	inner := block
	if block < 0 {
		switch role {
		case roleBlock:
			t.orphan = -1
			inner = t.next
			t.next++
		case roleInline:
			if t.orphan < 0 {
				t.orphan = t.next
				t.next++
			}
			inner = t.orphan
		case roleGroup:
			t.orphan = -1
		}
	}
	if err := t.kids(v.Key("K"), page, inner, depth); err != nil {
		return err
	}
	if block < 0 && (role == roleGroup || role == roleBlock) {
		t.orphan = -1
	}
	return nil
}

// content records the block of a content item drawn on page.
func (t *treeReader) content(page int, key contentKey, block int32) {
	if page <= 0 || page > math.MaxInt32 {
		return
	}
	if block < 0 {
		if t.orphan < 0 {
			t.orphan = t.next
			t.next++
		}
		block = t.orphan
	}
	if t.pages != nil && !t.pages[page] {
		return
	}
	k := structKey{page: int32(page), contentKey: key}
	if _, ok := t.blocks[k]; !ok {
		t.blocks[k] = block
	}
}

// structRole is what a structure type means for reading order.
type structRole uint8

const (
	// roleGroup holds blocks without being one: a document, section,
	// list, or table. Types the reader does not know count as groups,
	// so the blocks inside them still read in order.
	roleGroup structRole = iota
	// roleBlock is read as a unit, laid out by position: a paragraph,
	// heading, list item, table row, or contents entry.
	roleBlock
	// roleInline is part of the block around it: a span, link, label,
	// or table cell.
	roleInline
	// roleTransparent is as if it were not there (NonStruct): what it
	// holds belongs to the element around it.
	roleTransparent
)

// standardRoles gives the role of each standard structure type of PDF 1.7
// and PDF 2.0; headings H1, H2, … are blocks too. A list item is read as
// a unit with its label, and a table row with its cells, as their parts
// stand on one line.
var standardRoles = map[string]structRole{
	"Document": roleGroup, "DocumentFragment": roleGroup, "Part": roleGroup,
	"Art": roleGroup, "Sect": roleGroup, "Div": roleGroup, "Aside": roleGroup,
	"BlockQuote": roleGroup, "TOC": roleGroup, "Index": roleGroup,
	"NonStruct": roleTransparent, "Private": roleGroup, "L": roleGroup,
	"Table": roleGroup, "THead": roleGroup, "TBody": roleGroup, "TFoot": roleGroup,
	"Artifact": roleGroup,

	"P": roleBlock, "H": roleBlock, "Title": roleBlock, "Caption": roleBlock,
	"LI": roleBlock, "TR": roleBlock, "TOCI": roleBlock, "BibEntry": roleBlock,
	"Note": roleBlock, "FENote": roleBlock, "Figure": roleBlock,
	"Formula": roleBlock, "Form": roleBlock,

	"Span": roleInline, "Quote": roleInline, "Reference": roleInline,
	"Code": roleInline, "Link": roleInline, "Annot": roleInline,
	"Ruby": roleInline, "RB": roleInline, "RT": roleInline, "RP": roleInline,
	"Warichu": roleInline, "WT": roleInline, "WP": roleInline,
	"Lbl": roleInline, "LBody": roleInline, "TH": roleInline, "TD": roleInline,
	"Em": roleInline, "Strong": roleInline, "Sub": roleInline,
}

// standardRole reports the role of a standard structure type, and
// whether name is one.
func standardRole(name string) (structRole, bool) {
	if r, ok := standardRoles[name]; ok {
		return r, true
	}
	if len(name) > 1 && name[0] == 'H' && strings.Trim(name[1:], "0123456789") == "" {
		return roleBlock, true
	}
	return roleGroup, false
}

// The standard structure namespaces of PDF 1.7 and PDF 2.0.
const (
	pdf1Namespace = "http://iso.org/pdf/ssn"
	pdf2Namespace = "http://iso.org/pdf2/ssn"
)

type roleKey struct {
	name      string
	namespace int // the namespace's object number; 0 for none
}

// role returns the role of a structure element's type, mapping a
// producer's own types to standard ones through its namespace's role map
// (PDF 2.0) or the tree's (PDF 1.7).
func (t *treeReader) role(elem object.Value) structRole {
	name := elem.Key("S").Name()
	ns := elem.Key("NS")
	num, indirect := ns.ObjectNumber()
	cacheable := indirect || ns.IsNull()
	key := roleKey{name: name, namespace: num}
	if cacheable {
		if r, ok := t.roles[key]; ok {
			return r
		}
	}
	r := t.resolveRole(name, ns)
	if cacheable {
		t.roles[key] = r
	}
	return r
}

func (t *treeReader) resolveRole(name string, ns object.Value) structRole {
	for range maxRoleHops {
		if ns.Kind() == object.Dict {
			switch ns.Key("NS").RawString() {
			case pdf1Namespace, pdf2Namespace:
				r, _ := standardRole(name)
				return r
			}
			switch mapped := ns.Key("RoleMapNS").Key(name); mapped.Kind() {
			case object.Name: // a type of the default standard namespace
				name, ns = mapped.Name(), object.Value{}
				continue
			case object.Array: // [type namespace]
				name, ns = mapped.Index(0).Name(), mapped.Index(1)
				continue
			}
			// Not mapped in its namespace: try the tree's role map.
		}
		if r, ok := standardRole(name); ok {
			return r
		}
		mapped := t.roleMap.Key(name)
		if mapped.Kind() != object.Name || mapped.Name() == name {
			return roleGroup
		}
		name, ns = mapped.Name(), object.Value{}
	}
	return roleGroup
}
