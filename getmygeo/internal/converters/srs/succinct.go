package srs

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"slices"
	"sort"
	"unicode/utf8"
)

const (
	prefixLabel = '\r'
	rootLabel   = '\n'

	maxSuccinctWords  = 1 << 22 // 32 MiB per bitmap
	maxSuccinctLabels = 1 << 25 // 32 MiB label bytes
)

var (
	succinctMask      [65]uint64
	succinctRMaskUpto [64]uint64
	select8Lookup     [256 * 8]uint8
)

func init() {
	for i := range 65 {
		succinctMask[i] = (1 << uint(i)) - 1
	}
	for i := range 64 {
		maskUpto := (uint64(1) << uint(i+1)) - 1
		succinctRMaskUpto[i] = ^maskUpto
	}
	for i := range 256 {
		w := uint8(i)
		for j := range 8 {
			x := bits.TrailingZeros8(w)
			w &= w - 1
			select8Lookup[i*8+j] = uint8(x)
		}
	}
}

// succinctSet implements sagernet/sing's LOUDS succinct trie wire format
// for sing-box ruleItemDomain (0x02) rules using pure stdlib.
type succinctSet struct {
	leaves      []uint64
	labelBitmap []uint64
	labels      []byte
	ranks       []int32
	selects     []int32
}

// buildDomainMatcher compiles exact domains (full:) and domain suffixes
// (domain:) into a sing-box compatible succinctSet.
func buildDomainMatcher(domains, domainSuffix []string, generateLegacy bool) (*succinctSet, error) {
	domainList := make([]string, 0, len(domains)+2*len(domainSuffix))
	seen := make(map[string]bool, len(domains)+2*len(domainSuffix))

	for _, d := range domainSuffix {
		if d == "" {
			return nil, errors.New("srs: empty domain_suffix entry is not allowed")
		}
		if seen[d] {
			continue
		}
		seen[d] = true
		if d[0] == '.' {
			domainList = append(domainList, reverseDomain(string(prefixLabel)+d))
		} else if generateLegacy {
			domainList = append(domainList, reverseDomain(d))
			suffixDomain := "." + d
			if !seen[suffixDomain] {
				seen[suffixDomain] = true
				domainList = append(domainList, reverseDomain(string(prefixLabel)+suffixDomain))
			}
		} else {
			domainList = append(domainList, reverseDomain(string(rootLabel)+d))
		}
	}
	for _, d := range domains {
		if d == "" {
			return nil, errors.New("srs: empty domain entry is not allowed")
		}
		if seen[d] {
			continue
		}
		seen[d] = true
		domainList = append(domainList, reverseDomain(d))
	}

	sort.Strings(domainList)
	domainList = slices.Compact(domainList)
	if len(domainList) == 0 {
		return nil, errors.New("srs: cannot build empty succinctSet")
	}
	return newSuccinctSet(domainList), nil
}

func newSuccinctSet(keys []string) *succinctSet {
	ss := &succinctSet{}
	lIdx := 0
	type qElt struct{ s, e, col int }
	queue := []qElt{{0, len(keys), 0}}
	for i := 0; i < len(queue); i++ {
		elt := queue[i]
		if elt.col == len(keys[elt.s]) {
			elt.s++
			setBit(&ss.leaves, i, 1)
		}
		for j := elt.s; j < elt.e; {
			frm := j
			for ; j < elt.e && keys[j][elt.col] == keys[frm][elt.col]; j++ {
			}
			queue = append(queue, qElt{frm, j, elt.col + 1})
			ss.labels = append(ss.labels, keys[frm][elt.col])
			setBit(&ss.labelBitmap, lIdx, 0)
			lIdx++
		}
		setBit(&ss.labelBitmap, lIdx, 1)
		lIdx++
	}
	ss.init()
	return ss
}

func (ss *succinctSet) writeTo(bw *bufio.Writer) error {
	if err := bw.WriteByte(0); err != nil {
		return err
	}
	if err := writeUint64Slice(bw, ss.leaves); err != nil {
		return err
	}
	if err := writeUint64Slice(bw, ss.labelBitmap); err != nil {
		return err
	}
	return writeBufBytes(bw, ss.labels)
}

func readSuccinctSet(br *bufio.Reader) (*succinctSet, error) {
	if _, err := br.ReadByte(); err != nil {
		return nil, fmt.Errorf("srs: read succinct version: %w", err)
	}
	leaves, err := readUint64Slice(br)
	if err != nil {
		return nil, fmt.Errorf("srs: read succinct leaves: %w", err)
	}
	labelBitmap, err := readUint64Slice(br)
	if err != nil {
		return nil, fmt.Errorf("srs: read succinct labelBitmap: %w", err)
	}
	labelsLen, err := binary.ReadUvarint(br)
	if err != nil {
		return nil, fmt.Errorf("srs: read succinct labels length: %w", err)
	}
	if labelsLen > maxSuccinctLabels {
		return nil, fmt.Errorf("srs: succinct labels length %d exceeds limit", labelsLen)
	}
	labels := make([]byte, labelsLen)
	if _, err := io.ReadFull(br, labels); err != nil {
		return nil, fmt.Errorf("srs: read succinct labels: %w", err)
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
		return nil, errors.New("srs: malformed succinct set")
	}
	leavesWordCount := (onesCount + 63) >> 6
	if len(leaves) < leavesWordCount {
		padded := make([]uint64, leavesWordCount)
		copy(padded, leaves)
		leaves = padded
	}

	ss := &succinctSet{
		leaves:      leaves,
		labelBitmap: labelBitmap,
		labels:      labels,
	}
	ss.init()
	return ss, nil
}

func (ss *succinctSet) keys() ([]string, error) {
	var result []string
	var currentKey []byte
	type frame struct {
		nodeId, bmIdx int
	}
	if len(ss.leaves) > 0 && getBit(ss.leaves, 0) != 0 {
		result = append(result, "")
	}
	bmBits := len(ss.labelBitmap) << 6
	stack := []frame{{0, 0}}
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.bmIdx < 0 || top.bmIdx >= bmBits {
			return nil, errors.New("srs: malformed succinct bitmap index")
		}
		if getBit(ss.labelBitmap, top.bmIdx) != 0 {
			stack = stack[:len(stack)-1]
			if len(stack) > 0 {
				currentKey = currentKey[:len(currentKey)-1]
				stack[len(stack)-1].bmIdx++
			}
			continue
		}
		lblIdx := top.bmIdx - top.nodeId
		if lblIdx < 0 || lblIdx >= len(ss.labels) {
			return nil, errors.New("srs: malformed succinct label index")
		}
		currentKey = append(currentKey, ss.labels[lblIdx])
		nextNodeId := countZeros(ss.labelBitmap, ss.ranks, top.bmIdx+1)
		if nextNodeId-1 < 0 || (nextNodeId-1)>>5 >= len(ss.selects) {
			return nil, errors.New("srs: malformed succinct select index")
		}
		nextBmIdx := selectIthOne(ss.labelBitmap, ss.ranks, ss.selects, nextNodeId-1) + 1
		if nextNodeId < len(ss.leaves)<<6 && getBit(ss.leaves, nextNodeId) != 0 {
			result = append(result, string(currentKey))
		}
		stack = append(stack, frame{nextNodeId, nextBmIdx})
	}
	return result, nil
}

func (ss *succinctSet) dump() (domainList, prefixList []string, err error) {
	keys, err := ss.keys()
	if err != nil {
		return nil, nil, err
	}
	domainMap := make(map[string]bool)
	prefixMap := make(map[string]bool)
	for _, key := range keys {
		key = reverseDomain(key)
		if len(key) == 0 {
			continue
		}
		switch key[0] {
		case prefixLabel:
			if len(key) > 1 {
				prefixMap[key[1:]] = true
			}
		case rootLabel:
			if len(key) > 1 {
				prefixList = append(prefixList, key[1:])
			}
		default:
			domainMap[key] = true
		}
	}
	for rawPrefix := range prefixMap {
		if rawPrefix[0] == '.' {
			if rootDomain := rawPrefix[1:]; domainMap[rootDomain] {
				delete(domainMap, rootDomain)
				prefixList = append(prefixList, rootDomain)
				continue
			}
		}
		prefixList = append(prefixList, rawPrefix)
	}
	for d := range domainMap {
		domainList = append(domainList, d)
	}
	sort.Strings(domainList)
	sort.Strings(prefixList)
	return domainList, prefixList, nil
}

func (ss *succinctSet) init() {
	ss.selects, ss.ranks = indexSelect32R64(ss.labelBitmap)
}

func writeUint64Slice(bw *bufio.Writer, value []uint64) error {
	if err := writeBufUvarint(bw, uint64(len(value))); err != nil {
		return err
	}
	if len(value) == 0 {
		return nil
	}
	var word [8]byte
	for _, v := range value {
		binary.BigEndian.PutUint64(word[:], v)
		if _, err := bw.Write(word[:]); err != nil {
			return err
		}
	}
	return nil
}

func readUint64Slice(br *bufio.Reader) ([]uint64, error) {
	count, err := binary.ReadUvarint(br)
	if err != nil {
		return nil, err
	}
	if count > maxSuccinctWords {
		return nil, fmt.Errorf("uint64 slice count %d exceeds limit", count)
	}
	if count == 0 {
		return nil, nil
	}
	out := make([]uint64, count)
	var word [8]byte
	for i := range out {
		if _, err := io.ReadFull(br, word[:]); err != nil {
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
	c1 := n + int32(bits.OnesCount64(w&succinctMask[j]))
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
		a = int32(select8Lookup[(ww>>5)&0x7f8|uint64(findIth-ones)]) + offset + 8
	} else {
		a = int32(select8Lookup[(ww&0xff)<<3|uint64(findIth)]) + offset
	}
	a += base
	w &= succinctRMaskUpto[a&63]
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
