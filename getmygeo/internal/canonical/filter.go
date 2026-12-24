package canonical

import (
	"fmt"
	"strings"
)

// AttrFilter matches rules against v2fly-style attribute predicates:
//
//	@cn   / cn    → rule MUST have attribute "cn"
//	@-ads / -ads  → rule MUST NOT have attribute "ads"
//
// A nil or empty AttrFilter matches every rule.
type AttrFilter map[string]bool

// ParseAttrFilter parses attribute filter tokens into an AttrFilter.
func ParseAttrFilter(tokens []string) (AttrFilter, error) {
	if len(tokens) == 0 {
		return nil, nil
	}
	f := make(AttrFilter, len(tokens))
	for _, raw := range tokens {
		t := strings.ToLower(strings.TrimSpace(raw))
		if t == "" {
			continue
		}
		t = strings.TrimPrefix(t, "@")
		want := true
		if strings.HasPrefix(t, "-") {
			want = false
			t = strings.TrimPrefix(t, "-")
		}
		if !ValidAttrName(t) {
			return nil, fmt.Errorf("invalid attr filter %q", raw)
		}
		f[t] = want
	}
	if len(f) == 0 {
		return nil, nil
	}
	return f, nil
}

// Match reports whether ruleAttrs satisfies every predicate in f.
func (f AttrFilter) Match(ruleAttrs []string) bool {
	if len(f) == 0 {
		return true
	}
	if len(ruleAttrs) == 0 {
		for _, want := range f {
			if want {
				return false
			}
		}
		return true
	}
	for name, want := range f {
		has := hasSortedAttr(ruleAttrs, name)
		if has != want {
			return false
		}
	}
	return true
}

func hasSortedAttr(attrs []string, target string) bool {
	lo, hi := 0, len(attrs)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if attrs[mid] < target {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo < len(attrs) && attrs[lo] == target
}

// mergeAttrs unions two sorted, deduplicated attribute slices.
func mergeAttrs(a, b []string) []string {
	if len(a) == 0 {
		if len(b) == 0 {
			return nil
		}
		out := make([]string, len(b))
		copy(out, b)
		return out
	}
	if len(b) == 0 {
		return a
	}
	out := make([]string, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] < b[j]:
			out = append(out, a[i])
			i++
		case b[j] < a[i]:
			out = append(out, b[j])
			j++
		default:
			out = append(out, a[i])
			i++
			j++
		}
	}
	out = append(out, a[i:]...)
	out = append(out, b[j:]...)
	return out
}
