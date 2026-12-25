package mrs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	domainSetVersion byte = 1
	complexWildcard       = "+"

	maxMrsWords  = 1 << 22 // 32 MiB per bitmap
	maxMrsLabels = 1 << 25 // 32 MiB label bytes
)

var (
	mrsMask      [65]uint64
	mrsRMaskUpto [64]uint64
	select8LUT   [256 * 8]uint8
)

func init() {
	for i := range 65 {
		mrsMask[i] = (1 << uint(i)) - 1
	}
	for i := range 64 {
		maskUpto := (uint64(1) << uint(i+1)) - 1
		mrsRMaskUpto[i] = ^maskUpto
	}
	for i := range 256 {
		w := uint8(i)
		for j := range 8 {
			x := bits.TrailingZeros8(w)
			w &= w - 1
			select8LUT[i*8+j] = uint8(x)
		}
	}
}

// domainSet implements Mihomo's LOUDS succinct DomainSet binary format
// (component/trie/domain_set.go and domain_set_bin.go).
type domainSet struct {
	leaves      []uint64
	labelBitmap []uint64
	labels      []byte
	ranks       []int32
	selects     []int32
}

// buildDomainSet builds a Mihomo DomainSet from exact (full:) and suffix
// (domain:) rules. In Mihomo syntax, a suffix rule "+.example.com" stores
// both "example.com" and "+.example.com" reversed.
func buildDomainSet(exact, suffix []string) (*domainSet, error) {
	keys := make([]string, 0, len(exact)+2*len(suffix))
	for _, d := range exact {
		d = strings.ToLower(strings.TrimSpace(d))
		if d == "" || strings.ContainsRune(d, '/') {
			return nil, fmt.Errorf("mrs: invalid domain %q", d)
		}
		keys = append(keys, reverseDomain(d))
	}
	for _, d := range suffix {
		d = strings.ToLower(strings.TrimSpace(d))
		d = strings.TrimPrefix(d, "+.")
		d = strings.TrimPrefix(d, ".")
		if d == "" || strings.ContainsRune(d, '/') {
			return nil, fmt.Errorf("mrs: invalid domain suffix %q", d)
		}
		keys = append(keys, reverseDomain(d))
		keys = append(keys, reverseDomain(complexWildcard+"."+d))
	}
	if len(keys) == 0 {
		return nil, ErrEmptyRules
	}

	sort.Strings(keys)
	keys = slices.Compact(keys)

	ds := &domainSet{}
	lIdx := 0
	type qElt struct{ s, e, col int }
	queue := []qElt{{0, len(keys), 0}}
	for i := 0; i < len(queue); i++ {
		elt := queue[i]
		if elt.col == len(keys[elt.s]) {
			elt.s++
			setBit(&ds.leaves, i, 1)
		}
		for j := elt.s; j < elt.e; {
			frm := j
			for ; j < elt.e && keys[j][elt.col] == keys[frm][elt.col]; j++ {
			}
			queue = append(queue, qElt{frm, j, elt.col + 1})
			ds.labels = append(ds.labels, keys[frm][elt.col])
			setBit(&ds.labelBitmap, lIdx, 0)
			lIdx++
		}
		setBit(&ds.labelBitmap, lIdx, 1)
		lIdx++
	}
	ds.init()
	return ds, nil
}

func (ds *domainSet) writeBin(w io.Writer) error {
	if _, err := w.Write([]byte{domainSetVersion}); err != nil {
		return err
	}
	if err := writeInt64Uint64Slice(w, ds.leaves); err != nil {
		return err
	}
	if err := writeInt64Uint64Slice(w, ds.labelBitmap); err != nil {
		return err
	}
	if err := binary.Write(w, binary.BigEndian, int64(len(ds.labels))); err != nil {
		return err
	}
	_, err := w.Write(ds.labels)
	return err
}

func readDomainSetBin(r io.Reader) (*domainSet, error) {
	var ver [1]byte
	if _, err := io.ReadFull(r, ver[:]); err != nil {
		return nil, fmt.Errorf("mrs: read domain_set version: %w", err)
	}
	if ver[0] != domainSetVersion {
		return nil, fmt.Errorf("mrs: unsupported domain_set version %d", ver[0])
	}

	leaves, err := readInt64Uint64Slice(r, maxMrsWords)
	if err != nil {
		return nil, fmt.Errorf("mrs: read domain_set leaves: %w", err)
	}
	labelBitmap, err := readInt64Uint64Slice(r, maxMrsWords)
	if err != nil {
		return nil, fmt.Errorf("mrs: read domain_set labelBitmap: %w", err)
	}
	var labelsLen int64
	if err := binary.Read(r, binary.BigEndian, &labelsLen); err != nil {
		return nil, fmt.Errorf("mrs: read domain_set labels length: %w", err)
	}
	if labelsLen < 1 || labelsLen > maxMrsLabels {
		return nil, fmt.Errorf("mrs: invalid domain_set labels length %d", labelsLen)
	}
	labels := make([]byte, labelsLen)
	if _, err := io.ReadFull(r, labels); err != nil {
		return nil, fmt.Errorf("mrs: read domain_set labels: %w", err)
	}

	onesCount := 0
	lastOneIndex := -1
	for wordIndex, word := range labelBitmap {
		onesCount += bits.OnesCount64(word)
		if word != 0 {
			lastOneIndex = wordIndex<<6 | (63 - bits.LeadingZeros64(word))
		}
	}
	zerosCount := lastOneIndex + 1 - onesCount
	if onesCount != zerosCount+1 || len(labels) != zerosCount {
		return nil, errors.New("mrs: malformed domain_set bitmap")
	}
	leavesWordCount := (onesCount + 63) >> 6
	if len(leaves) < leavesWordCount {
		padded := make([]uint64, leavesWordCount)
		copy(padded, leaves)
		leaves = padded
	}

	ds := &domainSet{
		leaves:      leaves,
		labelBitmap: labelBitmap,
		labels:      labels,
	}
	ds.init()
	return ds, nil
}

func (ds *domainSet) keys() ([]string, error) {
	var result []string
	var currentKey []byte
	type frame struct{ nodeId, bmIdx int }

	if len(ds.leaves) > 0 && getBit(ds.leaves, 0) != 0 {
		result = append(result, "")
	}
	bmBits := len(ds.labelBitmap) << 6
	stack := []frame{{0, 0}}
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.bmIdx < 0 || top.bmIdx >= bmBits {
			return nil, errors.New("mrs: malformed domain_set bitmap index")
		}
		if getBit(ds.labelBitmap, top.bmIdx) != 0 {
			stack = stack[:len(stack)-1]
			if len(stack) > 0 {
				currentKey = currentKey[:len(currentKey)-1]
				stack[len(stack)-1].bmIdx++
			}
			continue
		}
		lblIdx := top.bmIdx - top.nodeId
		if lblIdx < 0 || lblIdx >= len(ds.labels) {
			return nil, errors.New("mrs: malformed domain_set label index")
		}
		currentKey = append(currentKey, ds.labels[lblIdx])
		nextNodeId := countZeros(ds.labelBitmap, ds.ranks, top.bmIdx+1)
		if nextNodeId-1 < 0 || (nextNodeId-1)>>5 >= len(ds.selects) {
			return nil, errors.New("mrs: malformed domain_set select index")
		}
		nextBmIdx := selectIthOne(ds.labelBitmap, ds.ranks, ds.selects, nextNodeId-1) + 1
		if nextNodeId < len(ds.leaves)<<6 && getBit(ds.leaves, nextNodeId) != 0 {
			result = append(result, string(currentKey))
		}
		stack = append(stack, frame{nextNodeId, nextBmIdx})
	}
	return result, nil
}

// dump returns canonical full (exact) and suffix (domain:) lists, collapsing
// paired "example.com" + ".example.com" entries into a single domain: rule.
func (ds *domainSet) dump() (fullList, suffixList []string, err error) {
	rawKeys, err := ds.keys()
	if err != nil {
		return nil, nil, err
	}
	exactMap := make(map[string]bool)
	suffixMap := make(map[string]bool)
	for _, k := range rawKeys {
		// Internal suffix-only keys carry a trailing '+' after reversal.
		pattern := reverseDomain(strings.TrimSuffix(k, complexWildcard))
		if pattern == "" {
			continue
		}
		if strings.HasPrefix(pattern, ".") {
			suffix := strings.TrimPrefix(pattern, ".")
			if suffix != "" {
				suffixMap[suffix] = true
			}
		} else {
			exactMap[pattern] = true
		}
	}
	for s := range suffixMap {
		delete(exactMap, s)
		suffixList = append(suffixList, s)
	}
	for d := range exactMap {
		fullList = append(fullList, d)
	}
	sort.Strings(fullList)
	sort.Strings(suffixList)
	return fullList, suffixList, nil
}

func (ds *domainSet) init() {
	ds.selects, ds.ranks = indexSelect32R64(ds.labelBitmap)
}

func writeInt64Uint64Slice(w io.Writer, vals []uint64) error {
	if err := binary.Write(w, binary.BigEndian, int64(len(vals))); err != nil {
		return err
	}
	var word [8]byte
	for _, v := range vals {
		binary.BigEndian.PutUint64(word[:], v)
		if _, err := w.Write(word[:]); err != nil {
			return err
		}
	}
	return nil
}

func readInt64Uint64Slice(r io.Reader, maxCount int64) ([]uint64, error) {
	var length int64
	if err := binary.Read(r, binary.BigEndian, &length); err != nil {
		return nil, err
	}
	if length < 1 || length > maxCount {
		return nil, fmt.Errorf("invalid length %d", length)
	}
	out := make([]uint64, length)
	var word [8]byte
	for i := range out {
		if _, err := io.ReadFull(r, word[:]); err != nil {
			return nil, err
		}
		out[i] = binary.BigEndian.Uint64(word[:])
	}
	return out, nil
}

func setBit(bm *[]uint64, i int, v int) {
	for i>>6 >= len(*bm) {
		*bm = append(*bm, 0)
	}
	(*bm)[i>>6] |= uint64(v) << uint(i&63)
}

func getBit(bm []uint64, i int) uint64 {
	return bm[i>>6] & (1 << uint(i&63))
}

func countZeros(bm []uint64, ranks []int32, i int) int {
	a, _ := rank64(bm, ranks, int32(i))
	return i - int(a)
}

func selectIthOne(bm []uint64, ranks, selects []int32, i int) int {
	a, _ := select32R64(bm, selects, ranks, int32(i))
	return int(a)
}

func rank64(words []uint64, rindex []int32, i int32) (int32, int32) {
	wordI := i >> 6
	j := uint32(i & 63)
	n := rindex[wordI]
	w := words[wordI]
	c1 := n + int32(bits.OnesCount64(w&mrsMask[j]))
	return c1, int32(w>>uint(j)) & 1
}

func indexRank64(words []uint64, trailing bool) []int32 {
	l := len(words)
	if trailing {
		l++
	}
	idx := make([]int32, l)
	n := int32(0)
	for i := range len(words) {
		idx[i] = n
		n += int32(bits.OnesCount64(words[i]))
	}
	if trailing {
		idx[len(words)] = n
	}
	return idx
}

func select32R64(words []uint64, selectIndex, rankIndex []int32, i int32) (int32, int32) {
	a := int32(0)
	l := int32(len(words))
	wordI := selectIndex[i>>5] >> 6
	for ; wordI+1 < int32(len(rankIndex)) && rankIndex[wordI+1] <= i; wordI++ {
	}
	w := words[wordI]
	ww := w
	base := wordI << 6
	findIth := int(i - rankIndex[wordI])
	offset := int32(0)
	ones := bits.OnesCount32(uint32(ww))
	if ones <= findIth {
		findIth -= ones
		offset |= 32
		ww >>= 32
	}
	ones = bits.OnesCount16(uint16(ww))
	if ones <= findIth {
		findIth -= ones
		offset |= 16
		ww >>= 16
	}
	ones = bits.OnesCount8(uint8(ww))
	if ones <= findIth {
		a = int32(select8LUT[(ww>>5)&0x7f8|uint64(findIth-ones)]) + offset + 8
	} else {
		a = int32(select8LUT[(ww&0xff)<<3|uint64(findIth)]) + offset
	}
	a += base
	w &= mrsRMaskUpto[a&63]
	if w != 0 {
		return a, base + int32(bits.TrailingZeros64(w))
	}
	wordI++
	for ; wordI < l; wordI++ {
		w = words[wordI]
		if w != 0 {
			return a, wordI<<6 + int32(bits.TrailingZeros64(w))
		}
	}
	return a, l << 6
}

func indexSelect32R64(words []uint64) ([]int32, []int32) {
	l := len(words) << 6
	sidx := make([]int32, 0, len(words))
	ith := -1
	for i := range l {
		if words[i>>6]&(1<<uint(i&63)) != 0 {
			ith++
			if ith&31 == 0 {
				sidx = append(sidx, int32(i))
			}
		}
	}
	sidx = append(sidx[:0:0], sidx...)
	return sidx, indexRank64(words, true)
}

func reverseDomain(d string) string {
	l := len(d)
	b := make([]byte, l)
	for i := 0; i < l; {
		r, n := utf8.DecodeRuneInString(d[i:])
		i += n
		utf8.EncodeRune(b[l-i:], r)
	}
	return string(b)
}
