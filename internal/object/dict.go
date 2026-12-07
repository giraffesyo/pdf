package object

// dict is a PDF dictionary: its entries in the order parsed, each key once
// and without its leading slash. Dictionaries hold a handful of entries,
// which a slice holds in a fraction of a map's memory and searches as
// fast; one larger than maxLinearDict gets an index as well, so a hostile
// dictionary of thousands of keys still looks each up in constant time.
// A Reader allocates dictionaries and their entries in blocks (see
// newDict), so parsing one costs no allocation of its own.
type dict struct {
	entries []dictEntry
	index   map[string]int // set for dictionaries over maxLinearDict entries
}

type dictEntry struct {
	key   string
	value any
}

// maxLinearDict is the most entries a dictionary is searched through in
// order; past it, a map is faster.
const maxLinearDict = 16

// get returns the value for key and whether the dictionary has it. A nil
// dictionary has nothing.
func (d *dict) get(key string) (any, bool) {
	if d == nil {
		return nil, false
	}
	if d.index != nil {
		i, ok := d.index[key]
		if !ok {
			return nil, false
		}
		return d.entries[i].value, true
	}
	for i := range d.entries {
		if d.entries[i].key == key {
			return d.entries[i].value, true
		}
	}
	return nil, false
}

// lookup returns the value for key, or nil.
func (d *dict) lookup(key string) any {
	v, _ := d.get(key)
	return v
}

func (d *dict) len() int {
	if d == nil {
		return 0
	}
	return len(d.entries)
}

// newDict returns a dictionary of entries, which it may reorder and
// overwrite: a key given more than once keeps its last value, as a map
// built in order would. The dictionary and its entries come from r's
// blocks when r is not nil.
func newDict(r *Reader, entries []dictEntry) *dict {
	entries = dedupeEntries(entries)
	var d *dict
	if r == nil {
		d = &dict{entries: append([]dictEntry(nil), entries...)}
	} else {
		d = r.allocDict()
		d.entries = r.allocEntries(entries)
	}
	if len(d.entries) > maxLinearDict {
		d.index = make(map[string]int, len(d.entries))
		for i, e := range d.entries {
			d.index[e.key] = i
		}
	}
	return d
}

// dedupeEntries removes repeated keys in place, keeping the first
// position and the last value, and returns the shortened slice.
func dedupeEntries(entries []dictEntry) []dictEntry {
	if len(entries) > maxLinearDict {
		at := make(map[string]int, len(entries))
		k := 0
		for _, e := range entries {
			if j, ok := at[e.key]; ok {
				entries[j].value = e.value
				continue
			}
			at[e.key] = k
			entries[k] = e
			k++
		}
		return entries[:k]
	}
	k := 0
	for _, e := range entries {
		j := 0
		for j < k && entries[j].key != e.key {
			j++
		}
		if j < k {
			entries[j].value = e.value
			continue
		}
		entries[k] = e
		k++
	}
	return entries[:k]
}

// allocDict returns a zero dictionary from r's current block of them.
func (r *Reader) allocDict() *dict {
	if len(r.dicts) == cap(r.dicts) {
		r.dicts = make([]dict, 0, nextBlock(cap(r.dicts), 1, 128))
	}
	r.dicts = append(r.dicts, dict{})
	return &r.dicts[len(r.dicts)-1]
}

// allocEntries copies entries into r's current block of them and returns
// the copy, its capacity clipped so that appending to it reallocates
// rather than overwrite the next dictionary's entries.
func (r *Reader) allocEntries(entries []dictEntry) []dictEntry {
	n := len(entries)
	if n == 0 {
		return nil
	}
	if cap(r.entries)-len(r.entries) < n {
		r.entries = make([]dictEntry, 0, nextBlock(cap(r.entries), n, 128))
	}
	start := len(r.entries)
	r.entries = append(r.entries, entries...)
	return r.entries[start : start+n : start+n]
}

// newArray returns an array of a copy of items. The array and its
// elements come from r's blocks when r is not nil, so parsing one costs
// no allocation of its own.
func (r *Reader) newArray(items []Value) *[]Value {
	if r == nil {
		a := append([]Value(nil), items...)
		return &a
	}
	n := len(items)
	var elems []Value
	if n > 0 {
		if cap(r.elements)-len(r.elements) < n {
			r.elements = make([]Value, 0, nextBlock(cap(r.elements), n, 128))
		}
		start := len(r.elements)
		r.elements = append(r.elements, items...)
		elems = r.elements[start : start+n : start+n]
	}
	if len(r.arrays) == cap(r.arrays) {
		r.arrays = make([][]Value, 0, nextBlock(cap(r.arrays), 1, 128))
	}
	r.arrays = append(r.arrays, elems)
	return &r.arrays[len(r.arrays)-1]
}

// Literal strings are interned up to this length, and this many per
// reader: enough for the values a document repeats — a structure tree's
// language tags, a form's appearance strings — without holding every
// distinct string of one that repeats none.
const (
	maxInternedString  = 32
	maxInternedStrings = 256
)

// internString returns a literal string, given its bytes, as a value. A
// short string read before by r is the same value, allocated once.
func (r *Reader) internString(raw []byte) any {
	if r == nil || len(raw) > maxInternedString {
		return string(raw)
	}
	if v, ok := r.strs[string(raw)]; ok {
		return v
	}
	s := string(raw)
	var v any = s
	if len(r.strs) < maxInternedStrings {
		if r.strs == nil {
			r.strs = make(map[string]any)
		}
		r.strs[s] = v
	}
	return v
}

// nextBlock returns the length of a slab's next block, which must hold
// need elements, given the length of its last. Blocks double from small
// ones, so a small document leaves little unused in its last, up to
// largest elements — about 4 KiB — which amortizes their allocation.
func nextBlock(last, need, largest int) int {
	return max(need, min(max(2*last, 8), largest))
}
