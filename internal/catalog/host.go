// Package catalog manages the shared API host rules. No candidate is resolved
// through DNS or requested over the network.
package catalog

import (
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

var ErrHost = errors.New("请输入有效的域名、IP 或 HTTP(S) 地址")

// Normalize discards credentials, port, path, query and fragment before storage.
func Normalize(input string) (string, error) {
	s := strings.TrimSpace(input)
	if s == "" || !utf8.ValidString(s) || len(s) > 8192 || strings.ContainsAny(s, "\\\x00\r\n\t") {
		return "", ErrHost
	}
	if addr, err := netip.ParseAddr(s); err == nil && addr.Zone() == "" {
		return addr.String(), nil
	}
	if !strings.HasPrefix(s, "//") && !strings.HasPrefix(strings.ToLower(s), "http://") && !strings.HasPrefix(strings.ToLower(s), "https://") {
		s = "//" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || strings.HasSuffix(u.Host, ":") || strings.Count(u.Host, ":") > 1 && !strings.HasPrefix(u.Host, "[") {
		return "", ErrHost
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return "", ErrHost
		}
	}
	host := strings.TrimSuffix(u.Hostname(), ".")
	if addr, err := netip.ParseAddr(host); err == nil && addr.Zone() == "" {
		if strings.HasPrefix(u.Host, "[") && !addr.Is6() {
			return "", ErrHost
		}
		return addr.String(), nil
	}
	if strings.HasPrefix(u.Host, "[") || strings.ContainsAny(host, ":%") {
		return "", ErrHost
	}
	host, err = idna.Lookup.ToASCII(host)
	if err != nil || len(host) > 253 || !strings.Contains(host, ".") {
		return "", ErrHost
	}
	// Round-trip international labels so stored rules remain queryable.
	if strings.Contains(host, "xn--") {
		if again, e := idna.Lookup.ToASCII(host); e != nil || again != host {
			return "", ErrHost
		}
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", ErrHost
		}
	}
	// A malformed IP must not turn into a domain rule.
	last := labels[len(labels)-1]
	if len(last) < 2 || !strings.ContainsAny(last, "abcdefghijklmnopqrstuvwxyz") {
		return "", ErrHost
	}
	return strings.ToLower(host), nil
}

type Source struct{ Label, Text string }
type Hit struct {
	Host    string
	Sources []string
}

// URL tokens consume their entire path and query, including nested URL-looking
// values. Restrict bare matches to whole tokens so a password or query string
// never turns into a second reported host.
var (
	setting  = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_])(?:[a-z0-9]+_)*(?:host|url|endpoint|api_base)=$`)
	commaURL = regexp.MustCompile(`(?i),(https?://)`)
	address  = regexp.MustCompile(`(?i)(?:https?://|//)[^\s<>"'` + "`" + `，。！？；、（）【】]+|(?:\[[a-f0-9:.]+\]|(?:[a-f0-9]{0,4}:){2,}[a-f0-9:.]*|[\p{L}\p{N}_-]+(?:\.[\p{L}\p{N}_-]+)+)(?::[0-9]+)?(?:[/?#][^\s<>"'` + "`" + `，。！？；、（）【】]*)?`)
)

// Split adjacent HTTP URLs without interpreting query values as extra hosts.
func adjacent(part string) []string {
	start := 0
	var tokens []string
	for _, pos := range commaURL.FindAllStringIndex(part, -1) {
		if strings.ContainsAny(part[start:pos[0]], "?#") {
			break
		}
		tokens = append(tokens, part[start:pos[0]])
		start = pos[0] + 1
	}
	return append(tokens, part[start:])
}

func boundary(c byte) bool {
	return c >= 128 || strings.ContainsRune(" \r\n\t<>()[]{}`\"',;:|*~", rune(c))
}

// Extract merges repeated occurrences and retains which parts of the selected
// message contained each host. It returns a stable display order.
func Extract(sources []Source) []Hit {
	found := map[string]map[string]bool{}
	for _, src := range sources {
		for _, pair := range address.FindAllStringIndex(src.Text, -1) {
			start, end := pair[0], pair[1]
			part := src.Text[start:end]
			scheme := strings.HasPrefix(strings.ToLower(part), "https://") || strings.HasPrefix(strings.ToLower(part), "http://")
			if start > 0 && !boundary(src.Text[start-1]) && !(src.Text[start-1] == '=' && (scheme || setting.MatchString(src.Text[max(0, start-80):start]))) {
				continue
			}
			if end < len(src.Text) && !boundary(src.Text[end]) && !strings.ContainsRune(".!?", rune(src.Text[end])) {
				continue
			}
			for _, part := range adjacent(part) {
				part = strings.TrimRightFunc(part, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(".,;!)}*~|", r) })
				if !strings.HasPrefix(part, "[") && !strings.Contains(part, ":[") && !strings.Contains(part, "//[") {
					part = strings.TrimRight(part, "]")
				}
				key, err := Normalize(part)
				if err != nil {
					continue
				}
				if found[key] == nil {
					found[key] = map[string]bool{}
				}
				found[key][src.Label] = true
			}
		}
	}
	out := make([]Hit, 0, len(found))
	for key, set := range found {
		item := Hit{Host: key}
		for label := range set {
			item.Sources = append(item.Sources, label)
		}
		sort.Strings(item.Sources)
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}
