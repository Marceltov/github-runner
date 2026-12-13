// Package naming turns the hostname into the prefix of every runner name.
package naming

import (
	"regexp"
	"strings"
)

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// HostSlug is the short hostname, lowercased, with every run of characters
// outside a-z and 0-9 turned into one "-", as register.sh made it.
func HostSlug(hostname string) string {
	short, _, _ := strings.Cut(hostname, ".")
	return strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(short), "-"), "-")
}
