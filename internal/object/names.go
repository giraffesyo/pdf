package object

import "strings"

// internedNames are the names PDF dictionaries use most — the spec's keys
// and common values, and the standard structure types — each held once,
// with its boxed value. Lexing one allocates neither the string nor, as a
// value, the interface that holds it; every other name costs both.
var internedNames = func() map[string]internedName {
	m := map[string]internedName{}
	for _, s := range strings.Fields(commonNames) {
		m[s] = internedName{str: s, value: name(s)}
	}
	return m
}()

type internedName struct {
	str   string
	value any // name(str), boxed
}

const commonNames = `
A AA AIS AP ASCII85Decode ASCIIHexDecode AcroForm ActualText Alt Alternate Annot
Annots Art ArtBox Artifact Ascent Aside Author AvgWidth B BBox BC BG BG2 BM
BS Background BaseEncoding BaseFont BibEntry BitsPerComponent BlackIs1 BleedBox
Block BlockQuote Border Bottom Btn C CA CCITTFaxDecode CI CIDFontType0
CIDFontType0C CIDFontType2 CIDSet CIDSystemInfo CIDToGIDMap CO CS CalGray
CalRGB CapHeight Caption Catalog Ch CharProcs CharSet ClassMap Code ColSpan
ColorSpace Colors Column Columns Contents Count CreationDate Creator CropBox
Crypt D DA DCTDecode DR DV DW DW2 Decode DecodeParms Dest Dests DeviceCMYK
DeviceGray DeviceN DeviceRGB Differences Div Document DocumentFragment Dur E
EarlyChange Em Encoding Encrypt ExtGState Extends F FENote FL FT Ff Fields
Figure Filter First Fit FitB FitBH FitBV FitH FitR FitV Flags FlateDecode Font
FontBBox FontDescriptor FontFamily FontFile FontFile2 FontFile3 FontMatrix
FontName FontStretch FontWeight Footer Form Formula FreeText Function
FunctionType Functions GoTo Group H H1 H2 H3 H4 H5 H6 HT Header Headers Height
Helv Highlight I ICCBased ID IDTree Identity Identity-H Identity-V Image
ImageB ImageC ImageI ImageMask Index Indexed Info Ink Inline Intent
Interpolate ItalicAngle JBIG2Decode JPXDecode JS JavaScript K Keywords Kids L
LBody LC LI LJ LW LZWDecode Lab Lang Last LastChar Launch Layout Lbl Leading
Length Length1 Length2 Length3 Limits Line Link M MCID MCR MK ML MMType1
MacExpertEncoding MacRomanEncoding MarkInfo Marked Mask Matrix MaxWidth
MediaBox Metadata MissingWidth ModDate Multiply N NM NS Named Names Namespace
Namespaces NeedAppearances Next NonStruct Normal Note Nums O OBJR OC OCG OCGs
OCMD OCProperties OFF ON OP OPM Obj ObjStm Off On OneColumn OpenAction
OpenType Opt Ordering Outlines P PDF Page PageLabels PageLayout PageMode
Pages Parent ParentTree ParentTreeNextKey Part Pattern PatternType Pg
Placement Popup Predictor Prev Print Private ProcSet Producer Properties Q
Quote R RB RI RP RT Rect Reference Registry Resources RoleMap RoleMapNS Root
Rotate Row RowSpan Ruby RunLengthDecode S SA SM SMask Scope Sect Separation
Shading ShadingType Sig SigFlags Size Span Square StandardEncoding StemH StemV
Stm StmOwn StrikeOut Strong StructElem StructParent StructParents
StructTreeRoot Style Sub Subject Subtype Supplement Suspects T TBody TD TFoot
TH THead TI TK TM TOC TOCI TR TR2 TU Table Tabs Text Thumb Title ToUnicode
Top Trans Transparency TrimBox TrueType Tx Type Type0 Type1 Type1C Type3 U
UCR UCR2 URI Underline Usage UseNone UseOutlines UserUnit V Version View
ViewerPreferences W W2 WP WT Warichu Width Widget WinAnsiEncoding XHeight
XML XObject XRef XYZ Yes ZaDb
`
