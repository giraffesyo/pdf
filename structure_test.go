package pdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/giraffesyo/pdf/internal/object"
	"github.com/giraffesyo/pdf/pdftest"
)

// structureDoc builds a one-page tagged PDF: content drawn with /F1, the
// page's extra entries and resources, the structure tree root's entries,
// and further objects numbered from 7. Object 3 is the page, 5 the font,
// and 6 the structure tree root.
func structureDoc(content, pageExtra, resources, root string, extra ...string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /MarkInfo << /Marked true >> /StructTreeRoot 6 0 R >>",
		pdftest.Pages(3),
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 5 0 R >> " +
			resources + " >> /Contents 4 0 R /StructParents 0 " + pageExtra + " >>",
		pdftest.Stream("", content),
		pdftest.Helvetica(),
		"<< /Type /StructTreeRoot " + root + " >>",
	}
	return pdftest.Build(1, append(objs, extra...)...)
}

// untaggedDoc builds the same page with no structure tree.
func untaggedDoc(content string) []byte {
	return pdftest.Build(1,
		pdftest.Catalog(2),
		pdftest.Pages(3),
		pdftest.Page(2, 4, "<< /Font << /F1 5 0 R >> >>"),
		pdftest.Stream("", content),
		pdftest.Helvetica(),
	)
}

// show draws text at (x, y) in 10pt Helvetica.
func show(x, y float64, text string) string {
	return fmt.Sprintf("BT /F1 10 Tf %g %g Td (%s) Tj ET\n", x, y, text)
}

// mcid marks body as the marked-content sequence with the given ID.
func mcid(id int, body string) string {
	return fmt.Sprintf("/P << /MCID %d >> BDC\n%sEMC\n", id, body)
}

// elem renders a structure element on page 3 holding kids.
func elem(typ, kids string) string {
	return fmt.Sprintf("<< /S /%s /Pg 3 0 R /K %s >>", typ, kids)
}

func pageText(t *testing.T, data []byte, opts Options) string {
	t.Helper()
	doc, err := extractOptions(t, data, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Pages) != 1 {
		t.Fatalf("pages = %d", len(doc.Pages))
	}
	return doc.Pages[0].Text()
}

// TestStructureOrderOverridesPosition: the tree reads the lower paragraph
// first, and a producer's own type, role-mapped to P, is a block.
func TestStructureOrderOverridesPosition(t *testing.T) {
	content := mcid(0, show(72, 700, "the paragraph set higher")) +
		mcid(1, show(72, 600, "the paragraph read first"))
	data := structureDoc(content, "", "",
		"/RoleMap << /Para /P >> /K [ "+elem("Para", "1")+" "+elem("P", "0")+" ]")
	if got, want := pageText(t, data, Options{}), "the paragraph read first\nthe paragraph set higher"; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}

// TestStructureOrderFormBoxes: three boxes side by side, as a form's
// header sets them, share baselines that position alone reads across.
// The tree reads them box by box, and IgnoreStructure reads the page as
// an untagged one.
func TestStructureOrderFormBoxes(t *testing.T) {
	content := mcid(0, show(40, 740, "Form W-9")+show(40, 728, "(Rev. 2024)")) +
		mcid(1, show(200, 740, "Request for Taxpayer")+show(200, 728, "Identification Number")) +
		mcid(2, show(450, 740, "Give form to the")+show(450, 728, "requester.")) +
		mcid(3, show(40, 700, "Before you begin."))
	data := structureDoc(content, "", "",
		"/K [ "+elem("P", "0")+" "+elem("P", "1")+" "+elem("P", "2")+" "+elem("P", "3")+" ]")
	want := "Form W-9\n(Rev. 2024)\nRequest for Taxpayer\nIdentification Number\nGive form to the\nrequester.\nBefore you begin."
	if got := pageText(t, data, Options{}); got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}

	untagged := pageText(t, untaggedDoc(content), Options{})
	if untagged == want {
		t.Fatal("the page reads in tree order by position alone; the test shows nothing")
	}
	if got := pageText(t, data, Options{Layout: LayoutOptions{IgnoreStructure: true}}); got != untagged {
		t.Errorf("IgnoreStructure text =\n%s\nwant the untagged text\n%s", got, untagged)
	}
	doc, err := extractOptions(t, data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Pages[0].TextWithOptions(LayoutOptions{IgnoreStructure: true}); got != untagged {
		t.Errorf("TextWithOptions(IgnoreStructure) =\n%s\nwant\n%s", got, untagged)
	}
	// A region keeps the tree's order among what it holds.
	region := Rect{MinX: 0, MinY: 720, MaxX: 612, MaxY: 760}
	if got, want := doc.Pages[0].TextIn(region, LayoutOptions{}), "Form W-9\n(Rev. 2024)\nRequest for Taxpayer\nIdentification Number\nGive form to the\nrequester."; got != want {
		t.Errorf("TextIn =\n%s\nwant\n%s", got, want)
	}
	// Glyphs the caller changed are no longer the ones the tree named.
	page := doc.Pages[0]
	page.Glyphs = page.Glyphs[1:]
	if got := page.Text(); !strings.Contains(got, "requester.") {
		t.Errorf("text of changed glyphs = %q", got)
	}
}

// TestStructureOrderParagraphAcrossColumns: a paragraph that runs on from
// the foot of the left column to the head of the right reads its start
// first, though its end stands higher on the page.
func TestStructureOrderParagraphAcrossColumns(t *testing.T) {
	left := []string{
		"the first paragraph opens the left column",
		"and runs on for a few lines of its text",
		"before the second paragraph begins below",
		"the second paragraph starts down here and",
		"keeps on going to the foot of the column",
	}
	right := []string{
		"then carries on at the head of the right",
		"column until it ends on this very line.",
		"A third paragraph follows it in the right",
		"column and closes the page with its text.",
	}
	var b strings.Builder
	b.WriteString(mcid(0, show(50, 700, left[0])+show(50, 688, left[1])+show(50, 676, left[2])))
	b.WriteString(mcid(1, show(50, 664, left[3])+show(50, 652, left[4])))
	b.WriteString(mcid(2, show(320, 700, right[0])+show(320, 688, right[1])))
	b.WriteString(mcid(3, show(320, 676, right[2])+show(320, 664, right[3])))
	data := structureDoc(b.String(), "", "",
		"/K [ "+elem("P", "0")+" "+elem("P", "[1 2]")+" "+elem("P", "3")+" ]")
	want := strings.Join(append(append([]string(nil), left...), right...), "\n")
	if got := pageText(t, data, Options{}); got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
}

// TestStructureOrderLooseText: text the tree leaves out reads where it
// stands — a running header first, a footer last, and a caption below the
// second paragraph after it, though a footnote of the first paragraph,
// tagged within it, stands between them.
func TestStructureOrderLooseText(t *testing.T) {
	content := show(72, 760, "Running header") +
		mcid(0, show(72, 700, "The first paragraph has a note.1")) +
		mcid(1, show(72, 650, "The second paragraph follows it.")) +
		show(72, 630, "An untagged caption") +
		mcid(2, show(72, 100, "1 The note at the foot of the page.")) +
		show(72, 80, "Untagged footer line") +
		mcid(3, show(72, 60, "tagged links at the bottom"))
	note := "<< /S /Note /Pg 3 0 R /K 2 >>"
	data := structureDoc(content, "", "",
		"/K [ "+elem("P", "[0 "+note+"]")+" "+elem("P", "1")+" "+elem("Sect", "["+elem("Link", "3")+"]")+" ]")
	want := "Running header\nThe first paragraph has a note.1\n1 The note at the foot of the page.\n" +
		"The second paragraph follows it.\nAn untagged caption\nUntagged footer line\ntagged links at the bottom"
	if got := pageText(t, data, Options{}); got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
}

// TestStructureOrderJoinsRows: a form tags its line number, label, and
// box number apart; read in turn along a row, they stay on one line, while
// boxes far apart on a row stay apart.
func TestStructureOrderJoinsRows(t *testing.T) {
	content := mcid(0, show(40, 700, "7")) +
		mcid(1, show(60, 700, "Wages, salaries")) +
		mcid(2, show(170, 700, "7")) +
		mcid(3, show(40, 680, "Name")) +
		mcid(4, show(400, 680, "Address"))
	data := structureDoc(content, "", "",
		"/K [ "+elem("P", "0")+" "+elem("P", "1")+" "+elem("P", "2")+" "+elem("P", "3")+" "+elem("P", "4")+" ]")
	if got, want := pageText(t, data, Options{}), "7 Wages, salaries 7\nName\nAddress"; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}

// TestStructureOrderContentItems: the tree names a form XObject's marked
// content by its stream (MCR /Stm) and an annotation's appearance by the
// annotation (OBJR), and reads them in its own order. A form XObject
// without StructParents, and an ActualText replacement, keep the content
// around them.
func TestStructureOrderContentItems(t *testing.T) {
	content := mcid(0, show(72, 700, "page text")) +
		"q 1 0 0 1 72 600 cm /Fm1 Do Q\n" +
		mcid(1, "q 1 0 0 1 72 550 cm /Fm2 Do Q\n") +
		"/Span << /MCID 2 /ActualText (replaced text) >> BDC\n" + show(72, 450, "glyphs") + "EMC\n"
	data := structureDoc(content, "/Annots [9 0 R]", "/XObject << /Fm1 7 0 R /Fm2 8 0 R >>",
		"/K [ "+
			elem("P", "<< /Type /OBJR /Obj 9 0 R >>")+" "+
			elem("P", "2")+" "+
			elem("P", "<< /Type /MCR /Stm 7 0 R /MCID 0 >>")+" "+
			elem("P", "1")+" "+
			elem("P", "0")+" ]",
		pdftest.Stream("/Type /XObject /Subtype /Form /BBox [0 0 300 20] /StructParents 1 /Resources << /Font << /F1 5 0 R >> >>",
			mcid(0, show(0, 5, "form text"))),
		pdftest.Stream("/Type /XObject /Subtype /Form /BBox [0 0 300 20] /Resources << /Font << /F1 5 0 R >> >>",
			mcid(5, show(0, 5, "nested form text"))),
		"<< /Type /Annot /Subtype /FreeText /Rect [72 500 372 520] /StructParent 2 /AP << /N 10 0 R >> >>",
		pdftest.Stream("/Type /XObject /Subtype /Form /BBox [0 0 300 20] /Resources << /Font << /F1 5 0 R >> >>",
			show(0, 5, "annotation text")),
	)
	want := "annotation text\nreplaced text\nform text\nnested form text\npage text"
	if got := pageText(t, data, Options{}); got != want {
		t.Errorf("text =\n%s\nwant\n%s", got, want)
	}
}

// TestStructureOrderFallsBack: a page reads by position when the tree
// says too little about it, says it may be wrong, or is malformed.
func TestStructureOrderFallsBack(t *testing.T) {
	content := mcid(0, show(72, 700, "the paragraph set higher")) +
		mcid(1, show(72, 600, "the paragraph set lower"))
	untagged := pageText(t, untaggedDoc(content), Options{})
	reversed := "/K [ " + elem("P", "1") + " " + elem("P", "0") + " ]"
	cases := map[string][]byte{
		"suspect": pdftest.Build(1,
			"<< /Type /Catalog /Pages 2 0 R /MarkInfo << /Marked true /Suspects true >> /StructTreeRoot 6 0 R >>",
			pdftest.Pages(3),
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 5 0 R >> >> /Contents 4 0 R >>",
			pdftest.Stream("", content),
			pdftest.Helvetica(),
			"<< /Type /StructTreeRoot "+reversed+" >>"),
		"one block":    structureDoc(content, "", "", "/K [ "+elem("P", "[1 0]")+" ]"),
		"bad kids":     structureDoc(content, "", "", "/K [ (text) /Name 2.5 -1 [0 1] << /S /P /Pg 3 0 R /K (x) >> ]"),
		"half tagged":  structureDoc(content+show(72, 500, "a long line of untagged text that outweighs the rest of it"), "", "", reversed),
		"empty":        structureDoc(content, "", "", ""),
		"deep, cycled": structureDoc(content, "", "", "/K 7 0 R", "<< /S /Sect /K [7 0 R 8 0 R] >>", "<< /S /Div /K [8 0 R 7 0 R] >>"),
	}
	for name, data := range cases {
		got := pageText(t, data, Options{})
		if name == "half tagged" {
			untagged := pageText(t, untaggedDoc(content+show(72, 500, "a long line of untagged text that outweighs the rest of it")), Options{})
			if got != untagged {
				t.Errorf("%s: text =\n%s\nwant\n%s", name, got, untagged)
			}
			continue
		}
		if got != untagged {
			t.Errorf("%s: text =\n%s\nwant\n%s", name, got, untagged)
		}
	}

	// A role map that loops reads its types as groups.
	data := structureDoc(content, "", "", "/RoleMap << /A /B /B /A >> /K [ "+elem("A", "1")+" "+elem("A", "0")+" ]")
	if got := pageText(t, data, Options{}); !strings.Contains(got, "higher") || !strings.Contains(got, "lower") {
		t.Errorf("looping role map: text = %q", got)
	}
}

// TestStructureWithoutPages: a tree that names no page for its content
// orders a document's one page, and cannot order several.
func TestStructureWithoutPages(t *testing.T) {
	content := mcid(0, show(72, 700, "the paragraph set higher")) +
		mcid(1, show(72, 600, "the paragraph set lower"))
	reversed := "/K [ << /S /P /K 1 >> << /S /P /K 0 >> ]"
	if got, want := pageText(t, structureDoc(content, "", "", reversed), Options{}),
		"the paragraph set lower\nthe paragraph set higher"; got != want {
		t.Errorf("one page: text = %q, want %q", got, want)
	}
	data := pdftest.Build(1,
		"<< /Type /Catalog /Pages 2 0 R /MarkInfo << /Marked true >> /StructTreeRoot 8 0 R >>",
		pdftest.Pages(3, 6),
		pdftest.Page(2, 4, "<< /Font << /F1 5 0 R >> >>"),
		pdftest.Stream("", content),
		pdftest.Helvetica(),
		pdftest.Page(2, 7, "<< /Font << /F1 5 0 R >> >>"),
		pdftest.Stream("", content),
		"<< /Type /StructTreeRoot "+reversed+" >>",
	)
	doc, err := extractOptions(t, data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := doc.Pages[0].Text(), pageText(t, untaggedDoc(content), Options{}); got != want {
		t.Errorf("two pages: text = %q, want %q", got, want)
	}
}

// TestStructureLimits: a tree past its budget is not read, with a
// warning; one nested past the depth limit is read down to it.
func TestStructureLimits(t *testing.T) {
	content := mcid(0, show(72, 700, "the paragraph set higher")) +
		mcid(1, show(72, 600, "the paragraph set lower"))
	data := structureDoc(content, "", "", "/K [ "+elem("P", "1")+" "+elem("P", "0")+" ]")
	untagged := pageText(t, untaggedDoc(content), Options{})

	defer func(nodes, depth int) { maxStructNodes, maxStructDepth = nodes, depth }(maxStructNodes, maxStructDepth)
	maxStructNodes = 3
	doc, err := extractOptions(t, data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Pages[0].Text(); got != untagged {
		t.Errorf("over budget: text = %q, want %q", got, untagged)
	}
	limited := false
	for _, w := range doc.Warnings {
		limited = limited || w.Code == WarningWorkLimit && errors.Is(w, errStructureLimit)
	}
	if !limited {
		t.Errorf("over budget: warnings = %v", doc.Warnings)
	}
	var strict *StrictError
	if _, err := extractOptions(t, data, Options{Strict: true}); !errors.As(err, &strict) {
		t.Errorf("over budget, strict: err = %v", err)
	}

	maxStructNodes, maxStructDepth = 1<<20, 2
	deep := structureDoc(content, "", "", "/K [ << /S /Sect /K [ << /S /Sect /K [ "+elem("P", "1")+" "+elem("P", "0")+" ] >> ] >> ]")
	if got := pageText(t, deep, Options{}); got != untagged {
		t.Errorf("too deep: text = %q, want %q", got, untagged)
	}
}

// TestStructureRoles: the blocks a tree's elements fall into, with types
// mapped through a PDF 2.0 namespace's role map and the tree's.
func TestStructureRoles(t *testing.T) {
	ns := "<< /Type /Namespace /NS (https://example.com/ns) /RoleMapNS << /para [/P 8 0 R] /word /Span /chain [/para 7 0 R] >> >>"
	std := "<< /Type /Namespace /NS (http://iso.org/pdf2/ssn) >>"
	kids := strings.Join([]string{
		"<< /S /para /NS 7 0 R /Pg 3 0 R /K [0 << /S /word /NS 7 0 R /K 1 >>] >>", // one block
		"<< /S /word /NS 7 0 R /Pg 3 0 R /K 2 >>",                                 // inline content in none: a run
		"<< /S /Span /Pg 3 0 R /K [3 << /S /Formula /K 4 >>] >>",                  // the same run, whatever it holds
		"<< /S /NonStruct /Pg 3 0 R /K 5 >>",                                      // as if not there: the same run
		"<< /S /Sect /Pg 3 0 R /K 6 >>",                                           // a group ends the run
		"<< /S /Custom /Pg 3 0 R /K 7 >>",                                         // mapped to P by the tree's role map
		"<< /S /H7 /Pg 3 0 R /K 8 >>",                                             // a heading
		"<< /S /Title /NS 8 0 R /Pg 3 0 R /K 9 >>",                                // PDF 2.0's own type
		"<< /S /chain /NS 7 0 R /Pg 3 0 R /K 10 >>",                               // chain → para → P
	}, " ")
	data := structureDoc("", "", "", "/RoleMap << /Custom /P >> /K [ "+kids+" ]", ns, std)
	r, err := object.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	s, err := readStructure(context.Background(), r, nil, 0)
	if err != nil || s == nil {
		t.Fatalf("readStructure = %v, %v", s, err)
	}
	block := func(id int) int32 {
		b, ok := s.blocks[structKey{page: 3, contentKey: mcidKey(0, id)}]
		if !ok {
			t.Fatalf("MCID %d is in no block", id)
		}
		return b
	}
	same := [][]int{{0, 1}, {2, 3, 4, 5}}
	for _, group := range same {
		for _, id := range group[1:] {
			if block(id) != block(group[0]) {
				t.Errorf("MCIDs %d and %d are in blocks %d and %d", group[0], id, block(group[0]), block(id))
			}
		}
	}
	order := []int{0, 2, 6, 7, 8, 9, 10}
	for i := 1; i < len(order); i++ {
		if block(order[i]) <= block(order[i-1]) {
			t.Errorf("MCID %d's block %d does not follow MCID %d's %d", order[i], block(order[i]), order[i-1], block(order[i-1]))
		}
	}
	for _, name := range []string{"H", "H1", "H12", "P", "TR", "LI", "TOCI"} {
		if r, ok := standardRole(name); !ok || r != roleBlock {
			t.Errorf("standardRole(%s) = %v, %v", name, r, ok)
		}
	}
	for _, name := range []string{"Hx", "Section"} {
		if r, ok := standardRole(name); ok || r != roleGroup {
			t.Errorf("standardRole(%s) = %v, %v", name, r, ok)
		}
	}
}
