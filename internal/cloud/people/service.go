package people

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/origin"
)

// Options is what a Service needs. All of it is needed except Browser, FirstAdminEmail and
// OnlyPerson.
type Options struct {
	Address origin.Address
	// SignIn and Usage check the provider's tokens for the exchange and for the intake
	// of usage. Each knows the one client that its tokens are for.
	SignIn, Usage Verifier
	// Browser is for sign-ins in a browser. Without it there are none.
	Browser Site
	Store   Store
	Changes Changes
	Admins  Admins
	Waiting Waiting
	Rights  Rights
	// Time is the one that the store has too.
	Time Time
	// FirstAdminEmail makes the person with it the first admin, once.
	FirstAdminEmail string
	// OnlyPerson is the id of the one person who can sign in while the installation is closed
	// after a restore. Nobody else is let in then, by any way, and usage has to wait. It is
	// empty for an open installation.
	OnlyPerson string
}

// Service is the use cases. It is safe for use by several requests at once.
type Service struct {
	o          Options
	clock      steady
	challenges challenges
	// attempts are for browsers. They have a key of their own, so neither takes the other.
	attempts challenges
	open     open
	unended  unended
}

// New makes a Service. Challenges of an earlier one do not count: a restart only makes
// people begin the sign-in again.
func New(o Options) (*Service, error) {
	if o.Address == (origin.Address{}) || o.SignIn == nil || o.Usage == nil || o.Store == nil || o.Changes == nil || o.Admins == nil || o.Waiting == nil || o.Rights == nil || o.Time == (Time{}) {
		return nil, errors.New("people: an option is missing")
	}
	if o.Browser != nil && !forBrowser(o.Address) {
		return nil, ErrBrowserAddress
	}
	s := &Service{o: o, clock: o.Time.steady, challenges: newChallenges(o.Address), attempts: newChallenges(o.Address), open: open{all: map[*following]struct{}{}}, unended: unended{all: map[string]*waiting{}, idle: make(chan struct{})}}
	o.Rights.OnLoss(s.cutReaders)
	return s, nil
}

// Tokens is what a computer gets. The texts are nowhere else.
type Tokens struct {
	Access, Renewal string
	// Given is the time here when they were made.
	Given         time.Time
	AccessExpires time.Time
	Mark          time.Time
}

// String keeps the tokens out of a log.
func (Tokens) String() string { return "tokens" }

// GoString does the same for %#v.
func (Tokens) GoString() string { return "tokens" }

// MarshalText does the same for JSON, and so for a log in JSON. An answer that has to
// carry the tokens names them one by one.
func (Tokens) MarshalText() ([]byte, error) { return []byte("tokens"), nil }

// Challenge begins a sign-in. It is stored nowhere, so asking for many costs nothing.
func (s *Service) Challenge() (string, error) {
	now, err := s.clock.now()
	if err != nil {
		return "", err
	}
	return s.challenges.make(now), nil
}

// Exchange turns the provider's token of an interactive sign-in into tokens of the
// Cloud. It uses the challenge up in the same transaction. The computer is the id that the
// computer made for itself, and stays with the sign-in until its end.
func (s *Service) Exchange(ctx context.Context, challenge, token, computer string) (Tokens, error) {
	if !isComputer(computer) {
		return Tokens{}, ErrComputer
	}
	out, err := s.exchange(ctx, challenge, token, computer)
	return out, ofProof(err)
}

// verify asks a verifier while the time is known. A verifier with a wrong clock would
// refuse good tokens, so what it says then does not count.
func (s *Service) verify(ctx context.Context, by Verifier, token string) (Proof, error) {
	if _, err := s.clock.now(); err != nil {
		return Proof{}, err
	}
	proof, err := by.Verify(ctx, token)
	if _, wrong := s.clock.now(); wrong != nil {
		return Proof{}, wrong
	}
	return proof, err
}

func (s *Service) exchange(ctx context.Context, challenge, token, computer string) (Tokens, error) {
	made, err := s.opened(s.challenges, challenge)
	if err != nil {
		return Tokens{}, err
	}
	e, err := s.prove(ctx, s.o.SignIn, challenge, made, token)
	if err != nil {
		return Tokens{}, err
	}
	var out Tokens
	err = s.enter(ctx, e, computer, func(tx Tx, f Family, now time.Time) (err error) {
		out, err = give(tx, f, now, forComputer)
		return err
	})
	if err != nil {
		return Tokens{}, err
	}
	return out, nil
}

// opened gives the time at which a challenge was made, if it is one of these and can still
// count.
func (s *Service) opened(by challenges, challenge string) (time.Time, error) {
	now, err := s.clock.now()
	if err != nil {
		return time.Time{}, err
	}
	made, ok := by.open(challenge, now)
	if !ok || !now.Before(made.Add(challengeLife)) {
		return time.Time{}, refuse(BadChallenge)
	}
	return made, nil
}

// entry is a sign-in that the provider has vouched for. Its challenge is not used up yet.
type entry struct {
	challenge, nonce string
	made             time.Time
	proof            Proof
}

// prove has the token checked, and that it was made for this challenge.
func (s *Service) prove(ctx context.Context, by Verifier, challenge string, made time.Time, token string) (entry, error) {
	proof, err := s.verify(ctx, by, token)
	if err != nil {
		return entry{}, err
	}
	nonce := s.o.Address.Nonce(challenge)
	if subtle.ConstantTimeCompare([]byte(proof.Nonce), []byte(nonce)) != 1 {
		return entry{}, refuse(BadNonce)
	}
	return entry{challenge: challenge, nonce: nonce, made: made, proof: proof}, nil
}

// enter lets somebody in: it uses the challenge up, finds or adds the person, and has the
// new family given what it is for, all in one transaction.
func (s *Service) enter(ctx context.Context, e entry, computer string, give func(Tx, Family, time.Time) error) error {
	made, proof := e.made, e.proof
	err := s.o.Store.Write(ctx, func(ctx context.Context, tx Tx) error {
		now, err := s.clock.now()
		if err != nil {
			return err
		}
		// It is asked here because the check of the token can take its time.
		if !now.Before(made.Add(challengeLife)) {
			return refuse(BadChallenge)
		}
		// It is remembered for as long as the proof could count, whatever the clock does.
		until := made.Add(challengeLife)
		if proof.Expires.After(until) {
			until = proof.Expires
		}
		if fresh, err := tx.Spend(digest(e.challenge), until.Add(Tolerance)); err != nil {
			return err
		} else if !fresh {
			return refuse(BadChallenge)
		}
		inst, err := installation(tx)
		if err != nil {
			return err
		}
		// The nonce shows that the proof is younger than the challenge, and our own
		// clock says when that was.
		person, err := admit(tx, inst, proof, made, now)
		if err != nil {
			return err
		}
		if s.closedFor(person.ID) {
			return refuse(Closed) // It takes back that a new person was added.
		}
		if inst.FirstAdmin == "" && sameEmail(proof.Email, s.o.FirstAdminEmail) {
			if err := tx.SetFirstAdmin(person.ID); err != nil {
				return err
			}
			if err := s.o.Admins.MakeFirst(ctx, person, now); err != nil {
				return err
			}
		}
		f := Family{ID: newID("family"), Person: person.ID, Computer: computer, Client: proof.Client, Nonce: e.nonce, Epoch: inst.Epoch}
		f.vouch(proof, now)
		return give(tx, f, now)
	})
	if err != nil {
		return s.dated(ctx, proof.Identity, err)
	}
	return nil
}

// dated gives an undated end its time, after it refused somebody. The time is the present
// one: it is known now, and it is not before the end. So the next proof can count.
func (s *Service) dated(ctx context.Context, who Identity, err error) error {
	if ReasonOf(err) != EndUndated {
		return err
	}
	if failed := s.o.Store.Write(ctx, func(_ context.Context, tx Tx) error {
		now, err := s.clock.now()
		if err != nil {
			return err
		}
		p, ok, err := tx.PersonBy(who)
		if err != nil || !ok || !p.Undated {
			return err
		}
		p.end(now)
		return tx.SavePerson(p)
	}); failed != nil {
		return failed
	}
	return err
}

// sameEmail ignores the case of ASCII letters only: other letters that fold into them
// are longer.
func sameEmail(a, b string) bool { return a != "" && len(a) == len(b) && strings.EqualFold(a, b) }

// closedFor says whether the installation is closed for this person.
func (s *Service) closedFor(person string) bool {
	return s.o.OnlyPerson != "" && person != s.o.OnlyPerson
}

// installation reads the row, and counts on nothing without an epoch.
func installation(v View) (Installation, error) {
	inst, err := v.Installation()
	if err == nil && inst.Epoch == "" {
		err = errors.New("people: the store has no epoch")
	}
	return inst, err
}

// admit finds the person of a proof or adds them, unless they may not be here. Since is
// a time before which the proof was surely not made.
func admit(tx Tx, inst Installation, proof Proof, since, now time.Time) (Person, error) {
	person, known, err := tx.PersonBy(proof.Identity)
	if err != nil {
		return Person{}, err
	}
	if !known {
		person = Person{ID: tx.NewPersonID(proof.Identity), Identity: proof.Identity, State: Active, Added: now}
	}
	if err := mayEnter(inst, person, since); err != nil {
		return Person{}, err
	}
	return person, person.show(tx, proof)
}

// show keeps the email of a proof that is newer than the one that it came from.
func (p *Person) show(tx Tx, proof Proof) error {
	if !proof.Issued.After(p.EmailFrom) {
		return nil
	}
	p.Email, p.EmailFrom = proof.Email, proof.Issued
	return tx.SavePerson(*p)
}

// end dates an end. It never comes earlier than it was.
func (p *Person) end(now time.Time) {
	if p.Undated = false; now.After(p.Ended) {
		p.Ended = now
	}
}

// mayEnter says whether a proof that is not older than since lets a person in.
func mayEnter(inst Installation, person Person, since time.Time) error {
	switch {
	case person.State != Active:
		return refuse(PersonRemoved)
	case person.Undated:
		return refuse(EndUndated)
	case !since.After(person.Ended):
		return refuse(AccessEnded)
	case !since.After(inst.Since):
		return refuse(OlderEpoch)
	}
	return nil
}

// vouch moves the mark. A provider whose clock is ahead gives nobody more time.
func (f *Family) vouch(proof Proof, now time.Time) {
	from := proof.Issued
	if from.After(now) {
		from = now
	}
	f.Issued, f.Mark = proof.Issued, from.Add(markAfter)
}

// save saves a family that is about to get something. It takes old ones away first.
func save(tx Tx, f Family, now time.Time) error {
	if !now.Before(f.Mark) {
		return refuse(PastMark)
	}
	f.Saved = now
	if err := tx.Forget(now); err != nil {
		return err
	}
	return tx.SaveFamily(f)
}

// pair is the two kinds of tokens that a computer or a tool gets.
type pair struct {
	access, renewal             Kind
	accessPrefix, renewalPrefix string
}

var (
	forComputer = pair{Access, Renewal, accessPrefix, renewalPrefix}
	forTool     = pair{MCPAccess, MCPRenewal, mcpAccessPrefix, mcpRenewalPrefix}
)

// give saves the family and makes a new pair of tokens for it.
func give(tx Tx, f Family, now time.Time, of pair) (Tokens, error) {
	if err := save(tx, f, now); err != nil {
		return Tokens{}, err
	}
	out := Tokens{Access: newSecret(of.accessPrefix), Renewal: newSecret(of.renewalPrefix), Given: now, AccessExpires: now.Add(accessLife), Mark: f.Mark}
	if out.AccessExpires.After(f.Mark) {
		out.AccessExpires = f.Mark
	}
	if err := tx.SaveCredential(Credential{Digest: digest(out.Access), Family: f.ID, Kind: of.access, Expires: out.AccessExpires}); err != nil {
		return Tokens{}, err
	}
	return out, tx.SaveCredential(Credential{Digest: digest(out.Renewal), Family: f.ID, Kind: of.renewal, Expires: f.Mark})
}

// Renew takes a renewal token for a new pair. The mark stays.
func (s *Service) Renew(ctx context.Context, renewal string) (Tokens, error) {
	return s.rotate(ctx, renewal, Renewal, func(Tx, *held, time.Time) error { return nil })
}

// Extend takes a renewal token and a new token of the provider for a new pair and a new
// mark. When the provider's token is not right, the renewal token stays good.
func (s *Service) Extend(ctx context.Context, renewal, token string) (Tokens, error) {
	proof, err := s.verify(ctx, s.o.SignIn, token)
	if err != nil {
		return Tokens{}, ofProof(err)
	}
	return s.rotate(ctx, renewal, Renewal, func(tx Tx, h *held, now time.Time) error {
		f := &h.family
		switch {
		case proof.Identity != h.person.Identity, proof.Client != f.Client:
			return ofProof(refuse(OtherPerson))
		case !proof.Issued.After(f.Issued), now.Sub(proof.Issued) > freshProof:
			return ofProof(refuse(OldProof))
		case proof.Nonce != "" && subtle.ConstantTimeCompare([]byte(proof.Nonce), []byte(f.Nonce)) != 1:
			return ofProof(refuse(BadNonce))
		}
		f.vouch(proof, now)
		return h.person.show(tx, proof)
	})
}

// rotate uses a token for one use up, which is of this kind, for a new pair. The change can
// move the mark of its family, or refuse.
func (s *Service) rotate(ctx context.Context, secret string, kind Kind, change func(Tx, *held, time.Time) error) (Tokens, error) {
	if !s.unended.enter() {
		return Tokens{}, ErrUnavailable
	}
	defer s.unended.leave()
	var out Tokens
	var stolen Family
	err := s.o.Store.Write(ctx, func(ctx context.Context, tx Tx) error {
		now, err := s.clock.now()
		if err != nil {
			return err
		}
		h, err := s.lookUp(tx, secret, kind, now)
		if err != nil {
			return err
		}
		if h.credential.Used {
			// Two hold this token, and one of them should not.
			stolen = h.family
			s.block(stolen)
			return tx.EndFamily(stolen.ID)
		}
		if err := change(tx, &h, now); err != nil {
			return err
		}
		h.credential.Used = true
		if err := tx.SaveCredential(h.credential); err != nil {
			return err
		}
		of := forComputer
		if kind != Renewal {
			of = forTool
		}
		out, err = give(tx, h.family, now, of)
		return err
	})
	if stolen.ID != "" {
		if err == nil {
			s.stored(stolen.ID)
		} else if err = s.endStolen(context.WithoutCancel(ctx), stolen.ID); err != nil {
			// There may be no room for a write, but there is for an end. Whoever asked does not
			// decide whether it happens.
			s.endLater(stolen, firstPause)
		}
		if err == nil {
			err = refuse(Reused)
		}
	}
	if err != nil {
		return Tokens{}, err
	}
	return out, nil
}

type held struct {
	credential Credential
	family     Family
	person     Person
}

// lookUp finds a token that counts now. Whether one for one use was used before is for
// the caller.
func (s *Service) lookUp(v View, token string, kind Kind, now time.Time) (held, error) {
	c, ok, err := v.Credential(digest(token))
	switch {
	case err != nil:
		return held{}, err
	case !ok:
		return held{}, refuse(NoToken)
	case c.Kind != kind:
		return held{}, refuse(WrongKind)
	}
	f, p, err := s.standing(v, c.Family, now)
	if err != nil {
		return held{}, err
	}
	if !now.Before(c.Expires) {
		return held{}, refuse(Expired)
	}
	return held{credential: c, family: f, person: p}, nil
}

// standing gives a family and its person, if both count now.
func (s *Service) standing(v View, id string, now time.Time) (Family, Person, error) {
	if s.unended.has(id) {
		return Family{}, Person{}, refuse(NoToken)
	}
	inst, err := installation(v)
	if err != nil {
		return Family{}, Person{}, err
	}
	f, ok, err := v.Family(id)
	if err != nil {
		return Family{}, Person{}, err
	}
	if !ok {
		return Family{}, Person{}, refuse(NoToken)
	}
	p, ok, err := v.Person(f.Person)
	switch {
	case err != nil:
		return Family{}, Person{}, err
	case !ok:
		return Family{}, Person{}, refuse(NoToken)
	case p.State != Active:
		return Family{}, Person{}, refuse(PersonRemoved)
	case s.closedFor(p.ID):
		return Family{}, Person{}, refuse(Closed)
	case f.Epoch != inst.Epoch:
		return Family{}, Person{}, refuse(OlderEpoch)
	case !now.Before(f.Mark):
		return Family{}, Person{}, refuse(PastMark)
	case f.Saved.After(now.Add(Tolerance)):
		// The clock was set back while nobody was looking, so the mark is too late.
		return Family{}, Person{}, refuse(LaterClock)
	}
	return f, p, nil
}

// Authenticate says who an access token belongs to. Nothing is remembered between two
// requests.
func (s *Service) Authenticate(ctx context.Context, access string) (Subject, error) {
	return s.authenticate(ctx, access, Access, "")
}

// authenticate takes a secret of this one kind, for this resource. It is "" for all but a
// tool. What the subject says of it comes from the store.
func (s *Service) authenticate(ctx context.Context, secret string, kind Kind, resource string) (Subject, error) {
	var out Subject
	err := s.o.Store.Read(ctx, func(_ context.Context, v View) error {
		now, err := s.clock.now()
		if err != nil {
			return err
		}
		h, err := s.lookUp(v, secret, kind, now)
		if err == nil && h.family.Resource != resource {
			err = refuse(OtherTool)
		}
		if err == nil {
			out = Subject{person: h.person.ID, family: h.family.ID, computer: h.family.Computer, generation: h.person.Generation, epoch: h.family.Epoch, until: h.family.Mark, kind: h.credential.Kind}
		}
		return err
	})
	if err != nil {
		return Subject{}, err
	}
	return out, nil
}

// AuthenticateUsage says whose usage a request with a token of the provider brings. The
// token gives nothing else: no session, no reading, and no first admin. Somebody new is
// added without any rights.
func (s *Service) AuthenticateUsage(ctx context.Context, token string) (Subject, error) {
	who, err := s.authenticateUsage(ctx, token)
	return who, ofProof(err)
}

func (s *Service) authenticateUsage(ctx context.Context, token string) (Subject, error) {
	if s.o.OnlyPerson != "" {
		// Not a refusal: the computer keeps what it has, and sends it when all is open.
		return Subject{}, ErrUnavailable
	}
	proof, err := s.verify(ctx, s.o.Usage, token)
	if err != nil {
		return Subject{}, err
	}
	now, err := s.clock.now()
	if err != nil {
		return Subject{}, err
	}
	// Whatever the token says about its end, it counts for an hour.
	until := proof.Issued.Add(usageProof)
	if proof.Expires.Before(until) {
		until = proof.Expires
	}
	until = until.Add(Tolerance)
	if !now.Before(until) {
		return Subject{}, refuse(OldProof)
	}
	// This token has no challenge, so the provider's clock says when it was made. It
	// counts only when it is surely younger than an end.
	since := proof.Issued.Add(-Tolerance)
	var out Subject
	let := func(inst Installation, p Person) {
		out = Subject{person: p.ID, generation: p.Generation, epoch: inst.Epoch, until: until}
	}
	found := false
	err = s.o.Store.Read(ctx, func(_ context.Context, v View) error {
		inst, err := installation(v)
		if err != nil {
			return err
		}
		p, ok, err := v.PersonBy(proof.Identity)
		if err != nil || !ok {
			return err
		}
		if err := mayEnter(inst, p, since); err != nil {
			return err
		}
		found = !proof.Issued.After(p.EmailFrom)
		let(inst, p)
		return nil
	})
	if err == nil && !found {
		err = s.o.Store.Write(ctx, func(_ context.Context, tx Tx) error {
			inst, err := installation(tx)
			if err != nil {
				return err
			}
			p, err := admit(tx, inst, proof, since, now)
			let(inst, p)
			return err
		})
	}
	if err != nil {
		return Subject{}, s.dated(ctx, proof.Identity, err)
	}
	return out, nil
}

// inTime gives the time, if this is somebody and their time is not over.
func (s *Service) inTime(who Subject) (time.Time, error) {
	if who.person == "" {
		return time.Time{}, refuse(NotPresent)
	}
	now, err := s.clock.now()
	if err != nil {
		return now, err
	}
	if !now.Before(who.until) {
		return now, refuse(Expired)
	}
	return now, nil
}

// Confirm says whether a subject still counts. A use case calls it in the transaction
// that writes its result, because the request can have begun before an end.
func (s *Service) Confirm(v View, who Subject) error {
	now, err := s.inTime(who)
	if err != nil {
		return err
	}
	inst, err := installation(v)
	if err != nil {
		return err
	}
	p, ok, err := v.Person(who.person)
	switch {
	case err != nil:
		return err
	case !ok || p.State != Active:
		return refuse(PersonRemoved)
	case p.Generation != who.generation:
		return refuse(AccessEnded)
	case inst.Epoch != who.epoch:
		return refuse(OlderEpoch)
	}
	if who.family != "" {
		_, _, err = s.standing(v, who.family, now)
	}
	return err
}

// Session is a sign-in as it stands in one transaction.
type Session struct {
	Person Person
	// SignedIn is when the provider last vouched for the person. It is later than the last
	// end of their access, also when the provider's clock is behind.
	SignedIn time.Time
	Ends     time.Time
	Now      time.Time
	// Kind is that of the token of the request: Access, Browser or MCPAccess. A browser and
	// an AI tool may do less.
	Kind Kind
}

// Session confirms a subject and says what is known of their sign-in. Somebody who only
// adds usage has none.
func (s *Service) Session(v View, who Subject) (Session, error) {
	if who.family == "" {
		return Session{}, refuse(NotPresent)
	}
	if err := s.Confirm(v, who); err != nil {
		return Session{}, err
	}
	now, err := s.inTime(who)
	if err != nil {
		return Session{}, err
	}
	f, p, err := s.standing(v, who.family, now)
	if err != nil {
		return Session{}, err
	}
	out := Session{Person: p, SignedIn: f.Issued, Ends: f.Mark, Now: now, Kind: who.kind}
	if !out.SignedIn.After(p.Ended) {
		out.SignedIn = p.Ended.Add(time.Millisecond)
	}
	return out, nil
}
