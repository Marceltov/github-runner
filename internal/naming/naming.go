// Package naming builds runner names: the hostname as prefix, and numbered
// names after the highest one GitHub already has.
package naming

import (
	"fmt"
	"regexp"
	"strconv"
)

// Names returns the names to register. count 0 means one runner named
// host-name; otherwise count names host-name-NN numbered after the highest
// host-name-NN in existing, at least two digits wide.
func Names(host, name string, count int, existing []string) []string {
	prefix := host + "-" + name
	if count == 0 {
		return []string{prefix}
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(prefix) + `-([0-9]+)$`)
	highest := 0
	for _, n := range existing {
		if m := re.FindStringSubmatch(n); m != nil {
			if v, err := strconv.Atoi(m[1]); err == nil && v > highest {
				highest = v
			}
		}
	}
	end := highest + count
	width := max(2, len(strconv.Itoa(end)))
	out := make([]string, 0, count)
	for i := highest + 1; i <= end; i++ {
		out = append(out, fmt.Sprintf("%s-%0*d", prefix, width, i))
	}
	return out
}
