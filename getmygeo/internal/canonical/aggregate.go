package canonical

import (
	"net/netip"
	"sort"
)

// AggregateCIDRs normalizes, deduplicates, removes contained subnets,
// and merges adjacent aligned sibling prefixes for both IPv4 and IPv6.
func AggregateCIDRs(in []netip.Prefix) []netip.Prefix {
	if len(in) == 0 {
		return nil
	}

	var v4, v6 []netip.Prefix
	for _, p := range in {
		if !p.IsValid() {
			continue
		}
		norm := normalizePrefix(p)
		if norm.Addr().Is4() {
			v4 = append(v4, norm)
		} else {
			v6 = append(v6, norm)
		}
	}

	v4 = collapsePrefixes(v4)
	v6 = collapsePrefixes(v6)

	out := make([]netip.Prefix, 0, len(v4)+len(v6))
	out = append(out, v4...)
	out = append(out, v6...)
	return out
}

func normalizePrefix(p netip.Prefix) netip.Prefix {
	addr := p.Addr()
	bits := p.Bits()
	if addr.Is4In6() && bits >= 96 {
		addr = addr.Unmap()
		bits -= 96
	}
	if addr.Is4() && bits > 32 {
		bits = 32
	}
	if addr.Is6() && bits > 128 {
		bits = 128
	}
	if bits < 0 {
		bits = 0
	}
	return netip.PrefixFrom(addr, bits).Masked()
}

func collapsePrefixes(in []netip.Prefix) []netip.Prefix {
	if len(in) < 2 {
		return in
	}

	sort.Slice(in, func(i, j int) bool {
		if c := in[i].Addr().Compare(in[j].Addr()); c != 0 {
			return c < 0
		}
		return in[i].Bits() < in[j].Bits()
	})

	stack := make([]netip.Prefix, 0, len(in))
	for _, cur := range in {
		if len(stack) > 0 && prefixContains(stack[len(stack)-1], cur) {
			continue
		}
		stack = append(stack, cur)
		for len(stack) >= 2 {
			a := stack[len(stack)-2]
			b := stack[len(stack)-1]
			merged, ok := mergeSiblings(a, b)
			if !ok {
				break
			}
			stack[len(stack)-2] = merged
			stack = stack[:len(stack)-1]
		}
	}
	return stack
}

func prefixContains(outer, inner netip.Prefix) bool {
	if outer.Bits() > inner.Bits() {
		return false
	}
	return outer.Contains(inner.Addr())
}

// mergeSiblings combines two prefixes of equal length when they share
// the exact same parent prefix (bit-aligned adjacent halves).
func mergeSiblings(a, b netip.Prefix) (netip.Prefix, bool) {
	bits := a.Bits()
	if bits != b.Bits() || bits == 0 {
		return netip.Prefix{}, false
	}
	parentA := netip.PrefixFrom(a.Addr(), bits-1).Masked()
	parentB := netip.PrefixFrom(b.Addr(), bits-1).Masked()
	if parentA != parentB {
		return netip.Prefix{}, false
	}
	return parentA, true
}

// DedupAndSortDomains deduplicates domain-oriented rules by (Kind, Value),
// merging attribute sets, and returns them in deterministic sorted order.
func DedupAndSortDomains(in []Rule) []Rule {
	if len(in) == 0 {
		return nil
	}

	type key struct {
		kind  RuleKind
		value string
	}
	idx := make(map[key]int, len(in))
	out := make([]Rule, 0, len(in))

	for _, r := range in {
		if !r.Kind.IsDomain() {
			continue
		}
		k := key{kind: r.Kind, value: r.Value}
		if pos, ok := idx[k]; ok {
			out[pos].Attrs = mergeAttrs(out[pos].Attrs, r.Attrs)
			continue
		}
		idx[k] = len(out)
		var attrsCopy []string
		if len(r.Attrs) > 0 {
			attrsCopy = make([]string, len(r.Attrs))
			copy(attrsCopy, r.Attrs)
		}
		out = append(out, Rule{
			Kind:  r.Kind,
			Value: r.Value,
			Attrs: attrsCopy,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Value < out[j].Value
	})
	return out
}
