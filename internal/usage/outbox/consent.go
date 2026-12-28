package outbox

import (
	"slices"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
)

// consents is a usage.Consents inside a transaction that is open.
type consents struct {
	tx  store.Conn
	org string
}

func (c consents) SignIn() (string, error) {
	person, found, err := store.ReadUsagePerson(c.tx, c.org)
	if err != nil || !found || person.Ended {
		return "", err
	}
	return person.SignIn, nil
}

func (c consents) all() (out []usage.Consent, err error) {
	held, err := store.UsageConsents(c.tx, c.org)
	for _, y := range held {
		out = append(out, usage.Consent{Service: y.Service, SignIn: y.SignIn, Addresses: y.Endpoints, Series: y.Series})
	}
	return out, err
}

func (c consents) Consent(service string) (usage.Consent, bool, error) {
	all, err := c.all()
	i := slices.IndexFunc(all, func(y usage.Consent) bool { return y.Service == service })
	if err != nil || i < 0 {
		return usage.Consent{}, false, err
	}
	return all[i], true, nil
}

func (c consents) Put(y usage.Consent) error {
	return store.PutUsageConsentIn(c.tx, c.org, store.UsageConsent{Service: y.Service, SignIn: y.SignIn, Series: y.Series, Endpoints: y.Addresses})
}

// Agree notes a yes of the person, as usage.Agree has it, in one transaction.
func (o *Outbox) Agree(service string, addresses []string, revision string) error {
	return o.db.Tx(func(tx store.Conn) error { return usage.Agree(consents{tx, o.org}, service, addresses, revision) })
}

// Withdraw takes a yes back, and deletes the reports that wait under it.
func (o *Outbox) Withdraw(service string) error { return store.DropUsageConsent(o.db, o.org, service) }

// Consents returns what the person said yes to, and the name of their sign-in now.
func (o *Outbox) Consents() (all []usage.Consent, signIn string, err error) {
	in := consents{o.db, o.org}
	if signIn, err = in.SignIn(); err == nil {
		all, err = in.all()
	}
	return all, signIn, err
}
