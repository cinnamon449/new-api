package common

import (
	"strings"

	kitutil "github.com/QuantumNous/new-api/relaykit/relayconvert/kitutil"
	"golang.org/x/net/publicsuffix"
)

// InterAPI resells upstream providers, so error text masks every host and
// domain, not only the request's upstream address: a provider's own site, docs
// or support address in its error would show which provider answered. A bare
// dotted name counts as a domain only when its last label is an ICANN top-level
// domain, which keeps codes such as reply.blocked readable. Only the last label
// is checked: a full name under a private suffix such as workers.dev reports
// no ICANN suffix and would stay readable.
func init() {
	kitutil.MaskEveryHost = func(domain string) bool {
		tld := strings.ToLower(domain[strings.LastIndexByte(domain, '.')+1:])
		_, icann := publicsuffix.PublicSuffix(tld)
		return icann
	}
}
