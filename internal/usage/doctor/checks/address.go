package checks

import (
	"fmt"
	"net/url"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// address is one place that an organisation's reports go to. Only label is shown: a
// path can hold a key.
type address struct {
	org, whole, label string
	place             int // in the list, from 1
}

// origin is an address without its path, its query and its user.
func origin(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return "an address that cannot be read"
	}
	return u.Scheme + "://" + u.Host
}

// addresses are those of all organisations. One that shares its origin with another of
// the same organisation has its place in the list with it.
func (s Settings) addresses() (all []address) {
	for _, o := range s.Orgs {
		same := map[string]int{}
		for _, endpoint := range o.Endpoints {
			same[origin(endpoint)]++
		}
		for i, endpoint := range o.Endpoints {
			label := origin(endpoint)
			if same[label] > 1 {
				label = fmt.Sprintf("%s (address %d)", label, i+1)
			}
			all = append(all, address{o.Name, endpoint, label, i + 1})
		}
	}
	return all
}

// eachAddress looks at every address, and says so when there is none.
func (s Settings) eachAddress(look func(address) doctor.Finding) []doctor.Finding {
	all := s.addresses()
	if len(all) == 0 {
		return []doctor.Finding{skipped(s.edit(s.Orgs[0].key("endpoints")), "no organisation has an address")}
	}
	return beside(all, func(a address) doctor.Finding { return of(look(a), a.org, a.label) })
}

// signIn is what the daemon knows about the sign-in for an address.
func (a address) signIn(d *daemonv1.UsageServiceStatusResponse) *daemonv1.UsageOrgStatus {
	for _, o := range d.GetOrgs() {
		if o.GetOrg() == a.org {
			return o
		}
	}
	return nil
}

// status is what the daemon knows about an address.
func (a address) status(d *daemonv1.UsageServiceStatusResponse) *daemonv1.UsageAddressStatus {
	for _, one := range a.signIn(d).GetAddresses() {
		if one.GetAddress() == a.whole {
			return one
		}
	}
	return nil
}
